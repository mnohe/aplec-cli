package telemetry

import (
	"context"
	"errors"
	"time"

	"github.com/mnohe/aplec/internal/runner"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/trace"
)

type runtimeMetrics struct {
	started    time.Time
	uptime     metric.Float64Gauge
	provider   *sdkmetric.MeterProvider
	reader     *sdkmetric.ManualReader
	attempts   metric.Int64Counter
	duration   metric.Float64Histogram
	operations metric.Int64Counter
	latency    metric.Float64Histogram
}

func newRuntimeMetrics(res *resource.Resource) *runtimeMetrics {
	r := &runtimeMetrics{reader: sdkmetric.NewManualReader(), started: time.Now()}
	r.provider = sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(r.reader), sdkmetric.WithCardinalityLimit(256))
	meter := r.provider.Meter("aplec.runtime")
	// Constant, valid descriptors cannot fail instrument validation.
	r.attempts, _ = meter.Int64Counter("aplec.session.attempts", metric.WithUnit("{attempt}"))
	r.duration, _ = meter.Float64Histogram("aplec.session.duration", metric.WithUnit("s"))
	r.operations, _ = meter.Int64Counter("aplec.operation.count", metric.WithUnit("{operation}"))
	r.latency, _ = meter.Float64Histogram("aplec.operation.duration", metric.WithUnit("s"))
	r.uptime, _ = meter.Float64Gauge("aplec.process.uptime", metric.WithUnit("s"))
	return r
}

// exportRuntime is called by the collection goroutine, or after it has joined.
// Exporters are never called on the dispatch path.
func (p *Publisher) exportRuntime(ctx context.Context) error {
	if p.runtime == nil {
		return nil
	}
	var data metricdata.ResourceMetrics
	p.runtime.uptime.Record(ctx, time.Since(p.runtime.started).Seconds())
	if err := p.runtime.reader.Collect(ctx, &data); err != nil {
		return errors.New("collect runtime metrics failed")
	}
	if len(data.ScopeMetrics) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := p.metrics.Export(ctx, &data); err != nil {
		return errors.New("export runtime metrics failed")
	}
	return nil
}

func (p *Publisher) event(ctx context.Context, name string, failed bool, attrs ...attribute.KeyValue) {
	if p.logs == nil {
		return
	}
	var record log.Record
	record.SetTimestamp(time.Now())
	record.SetEventName(name)
	record.SetBody(attribute.StringValue(name))
	record.SetSeverity(log.SeverityInfo)
	if failed {
		record.SetSeverity(log.SeverityError)
	}
	record.AddAttributes(attrs...)
	p.logs.Logger("aplec.runtime").Emit(ctx, record)
}

// Operation observes an allow-listed operation name supplied by the binding,
// never argv, a task document, free-text errors or process output.
func (p *Publisher) Operation(ctx context.Context, name string) func(error) {
	started := time.Now()
	var span trace.Span
	if p.traces != nil {
		ctx, span = p.traces.Tracer("aplec.runtime").Start(ctx, name)
	}
	p.event(ctx, name+".started", false)
	return func(err error) {
		outcome := "ok"
		if err != nil {
			outcome = "error"
		}
		if p.runtime != nil {
			option := metric.WithAttributes(attribute.String("operation", name), attribute.String("outcome", outcome))
			p.runtime.operations.Add(ctx, 1, option)
			p.runtime.latency.Record(ctx, time.Since(started).Seconds(), option)
		}
		p.event(ctx, name+".finished", err != nil, attribute.String("outcome", outcome))
		if span != nil {
			if err != nil {
				span.SetStatus(codes.Error, "operation failed")
			}
			span.End()
		}
	}
}

// SessionStarted receives lifecycle facts only. It never reads session files,
// provider transcripts or stdout/stderr. The returned hook ends after containment
// cleanup/reconciliation, so process exit alone cannot claim successful cleanup.
func (p *Publisher) SessionStarted(ctx context.Context, s runner.Session) func(runner.Session) {
	role := s.Role
	if role != "implementer" && role != "verifier" {
		role = "other"
	}
	attrs := []attribute.KeyValue{attribute.String("aplec.store.id", s.StoreID), attribute.String("aplec.project.id", s.Project),
		attribute.String("aplec.task.id", s.TaskID), attribute.String("aplec.session.id", s.SessionID),
		attribute.Int("aplec.attempt", s.Attempt), attribute.String("aplec.role", role)}
	var span trace.Span
	if p.traces != nil {
		ctx, span = p.traces.Tracer("aplec.runtime").Start(ctx, "aplec.session", trace.WithAttributes(attrs...))
	}
	started := time.Now()
	p.event(ctx, "aplec.session.started", false, attrs...)
	return func(final runner.Session) {
		outcome := "exited"
		if final.Status == "uncertain" {
			outcome = "uncertain"
		} else if final.ExitCode != nil && *final.ExitCode != 0 {
			outcome = "error"
		}
		if p.runtime != nil {
			// Task/session/attempt identity belongs in events, never metric labels.
			option := metric.WithAttributes(attribute.String("role", role), attribute.String("outcome", outcome))
			p.runtime.attempts.Add(ctx, 1, option)
			p.runtime.duration.Record(ctx, time.Since(started).Seconds(), option)
		}
		p.event(ctx, "aplec.session.finished", outcome != "exited", append(attrs, attribute.String("outcome", outcome))...)
		if span != nil {
			span.SetAttributes(attribute.String("outcome", outcome))
			if outcome != "exited" {
				span.SetStatus(codes.Error, "execution or reconciliation failed")
			}
			span.End()
		}
	}
}
