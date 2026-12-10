package telemetry

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	metric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Publisher owns the daemon's exporters. Each signal can be configured independently.
type Publisher struct {
	resource *resource.Resource
	metrics  metric.Exporter
	logs     *sdklog.LoggerProvider
	traces   *sdktrace.TracerProvider
	runtime  *runtimeMetrics
}

// Enabled is the startup gate. Disabled callers must bypass New and all
// observation hooks, rather than installing no-op SDK providers.
func Enabled() bool {
	if strings.EqualFold(os.Getenv("OTEL_SDK_DISABLED"), "true") {
		return false
	}
	return signalEnabled("METRICS") || signalEnabled("LOGS") || signalEnabled("TRACES")
}

func signalEnabled(signal string) bool {
	return setting(signal, "ENDPOINT") != "" && !strings.EqualFold(os.Getenv("OTEL_"+signal+"_EXPORTER"), "none")
}

// MetricsEnabled lets callers avoid datastore reads, token scans and forecasts
// when only events or traces were requested.
func (p *Publisher) MetricsEnabled() bool { return p.metrics != nil }

func setting(signal, key string) string {
	if v := os.Getenv("OTEL_EXPORTER_OTLP_" + signal + "_" + key); v != "" {
		return v
	}
	return os.Getenv("OTEL_EXPORTER_OTLP_" + key)
}

// New enables only signals with a configured endpoint and returns initialization
// errors separately so that a bad signal cannot stop the worker loop.
func New(ctx context.Context) (*Publisher, error) {
	return NewService(ctx, "aplec-daemon")
}

// NewService constructs only explicitly configured exporters for this process.
// Providers are private: unrelated libraries cannot export through global hooks.
func NewService(ctx context.Context, service string) (*Publisher, error) {
	if !Enabled() {
		return nil, nil
	}
	res, err := resource.New(ctx,
		resource.WithAttributes(attribute.String("service.name", service), attribute.String("service.instance.id", rand.Text())),
		resource.WithHost(), resource.WithProcessPID(), resource.WithFromEnv())
	if err != nil {
		return nil, errors.New("telemetry resource configuration is invalid")
	}
	p := &Publisher{resource: res}
	var problems []error
	for _, signal := range []string{"METRICS", "LOGS", "TRACES"} {
		if !signalEnabled(signal) {
			continue
		}
		selector := strings.TrimSpace(strings.ToLower(os.Getenv("OTEL_" + signal + "_EXPORTER")))
		if selector != "" && selector != "otlp" {
			problems = append(problems, fmt.Errorf("unsupported %s exporter; use otlp or none", signal))
			continue
		}
		endpoint, parseErr := url.Parse(setting(signal, "ENDPOINT"))
		if parseErr != nil || endpoint.Host == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
			problems = append(problems, fmt.Errorf("invalid %s endpoint; use an HTTP(S) URL and configure credentials in headers", signal))
			continue
		}
		protocol := setting(signal, "PROTOCOL")
		if protocol == "" {
			protocol = "http/protobuf"
		}
		if protocol != "http/protobuf" && protocol != "grpc" {
			problems = append(problems, fmt.Errorf("unsupported %s protocol; use http/protobuf or grpc", signal))
			continue
		}
		var err error
		switch signal {
		case "METRICS":
			if protocol == "grpc" {
				p.metrics, err = otlpmetricgrpc.New(ctx)
			} else {
				p.metrics, err = otlpmetrichttp.New(ctx)
			}
		case "LOGS":
			var exp sdklog.Exporter
			if protocol == "grpc" {
				exp, err = otlploggrpc.New(ctx)
			} else {
				exp, err = otlploghttp.New(ctx)
			}
			if err == nil {
				p.logs = sdklog.NewLoggerProvider(sdklog.WithResource(p.resource), sdklog.WithProcessor(sdklog.NewBatchProcessor(safeLogExporter{exp},
					sdklog.WithMaxQueueSize(512), sdklog.WithExportMaxBatchSize(128), sdklog.WithExportTimeout(3*time.Second))))
			}
		case "TRACES":
			var exp sdktrace.SpanExporter
			if protocol == "grpc" {
				exp, err = otlptracegrpc.New(ctx)
			} else {
				exp, err = otlptracehttp.New(ctx)
			}
			if err == nil {
				p.traces = sdktrace.NewTracerProvider(sdktrace.WithResource(p.resource), sdktrace.WithBatcher(safeTraceExporter{exp},
					sdktrace.WithMaxQueueSize(512), sdktrace.WithMaxExportBatchSize(128), sdktrace.WithExportTimeout(3*time.Second)))
			}
		}
		if err != nil {
			if signal == "METRICS" {
				p.metrics = nil
			}
			// SDK errors can include URLs or headers. Keep configuration diagnostics
			// useful without reflecting credentials from invalid configuration.
			problems = append(problems, fmt.Errorf("configure %s exporter failed; check endpoint, protocol and credentials", signal))
		}
	}
	if p.metrics == nil && p.logs == nil && p.traces == nil {
		p = nil
	} else if p.metrics != nil {
		p.runtime = newRuntimeMetrics(p.resource)
	}
	return p, errors.Join(problems...)
}

// Background processor diagnostics must not reflect endpoint/header values or
// receiver bodies (which may echo submitted credentials).
type safeLogExporter struct{ sdklog.Exporter }

func (e safeLogExporter) Export(ctx context.Context, records []sdklog.Record) error {
	if e.Exporter.Export(ctx, records) != nil {
		return errors.New("OTLP log export failed")
	}
	return nil
}

type safeTraceExporter struct{ sdktrace.SpanExporter }

func (e safeTraceExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if e.SpanExporter.ExportSpans(ctx, spans) != nil {
		return errors.New("OTLP trace export failed")
	}
	return nil
}

// Close flushes queued log records and spans before releasing exporter resources.
func (p *Publisher) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var errs []error
	if p.runtime != nil {
		errs = append(errs, p.exportRuntime(ctx), p.runtime.provider.Shutdown(ctx))
	}
	if p.metrics != nil {
		errs = append(errs, p.metrics.Shutdown(ctx))
	}
	if p.logs != nil {
		errs = append(errs, p.logs.Shutdown(ctx))
	}
	if p.traces != nil {
		errs = append(errs, p.traces.Shutdown(ctx))
	}
	return errors.Join(errs...)
}
func (p *Publisher) logCycle(ctx context.Context, products int, plannerState string, err error) {
	if p.logs == nil {
		return
	}
	var r log.Record
	r.SetTimestamp(time.Now())
	r.SetEventName("aplec.telemetry.collect")
	r.AddAttributes(attribute.Int("aplec.products", products), attribute.String("aplec.planner.status", plannerState))
	if err != nil {
		r.SetSeverity(log.SeverityError)
		r.SetBody(attribute.StringValue("Portfolio collection failed or was partial"))
	} else {
		r.SetSeverity(log.SeverityInfo)
		r.SetBody(attribute.StringValue("Portfolio collection completed"))
	}
	p.logs.Logger("aplec.daemon").Emit(ctx, r)
}
