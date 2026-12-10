package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/runner"
	logs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	metrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	traces "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

func cleanConfig(t *testing.T) {
	t.Helper()
	t.Setenv("OTEL_SDK_DISABLED", "false")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
	for _, signal := range []string{"", "METRICS_", "LOGS_", "TRACES_"} {
		for _, key := range []string{"ENDPOINT", "PROTOCOL", "HEADERS", "COMPRESSION"} {
			t.Setenv("OTEL_EXPORTER_OTLP_"+signal+key, "")
		}
	}
	for _, signal := range []string{"METRICS", "LOGS", "TRACES"} {
		t.Setenv("OTEL_"+signal+"_EXPORTER", "otlp")
	}
}

func TestDisabledAndIndependentSignals(t *testing.T) {
	cleanConfig(t)
	if Enabled() {
		t.Fatal("default localhost export enabled")
	}
	if p, err := New(t.Context()); p != nil || err != nil {
		t.Fatalf("disabled provider: %v %v", p, err)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
	for _, signal := range []string{"METRICS", "LOGS", "TRACES"} {
		t.Setenv("OTEL_"+signal+"_EXPORTER", "none")
	}
	if Enabled() {
		t.Fatal("all-none must bypass initialization")
	}
	t.Setenv("OTEL_LOGS_EXPORTER", "otlp")
	p, err := New(t.Context())
	if err != nil || p == nil || p.MetricsEnabled() || p.traces != nil || p.runtime != nil {
		t.Fatalf("unexpected signal activation: %v %v", p, err)
	}
	// An invalid store/planner would fail if log-only mode did any collection.
	if err := p.Publish(t.Context(), []Store{{Path: "nonexistent"}}, "invalid"); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OTEL_SDK_DISABLED", "TRUE")
	if Enabled() {
		t.Fatal("global disable ignored")
	}
}

func TestLifecycleExportCorrelationAndPrivacy(t *testing.T) {
	cleanConfig(t)
	var mu sync.Mutex
	received := map[string][]byte{}
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer local-test" {
			t.Error("missing exporter credential")
		}
		mu.Lock()
		received[r.URL.Path] = data
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer collector.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer%20local-test")
	p, err := New(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const private = "PRIVATE-TRANSCRIPT-AND-CREDENTIAL"
	session := runner.Session{StoreID: "S", TaskID: "T", SessionID: "C", Project: "P", Role: "implementer", Attempt: 2,
		Args: []string{private}, Directory: private, Detail: private, LogPath: private, Executable: private}
	end := p.SessionStarted(t.Context(), session)
	code := 1
	session.ExitCode = &code
	end(session)
	finish := p.Operation(t.Context(), "aplec.cli.task")
	finish(errors.New(private))
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	var m metrics.ExportMetricsServiceRequest
	var l logs.ExportLogsServiceRequest
	var tr traces.ExportTraceServiceRequest
	for path, msg := range map[string]proto.Message{"/v1/metrics": &m, "/v1/logs": &l, "/v1/traces": &tr} {
		if len(received[path]) == 0 {
			t.Fatalf("missing %s", path)
		}
		if err := proto.Unmarshal(received[path], msg); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(msg)
		if strings.Contains(string(data), private) || strings.Contains(string(data), "Bearer") {
			t.Fatalf("private data in %s", path)
		}
	}
	if len(tr.ResourceSpans[0].ScopeSpans[0].Spans) != 2 {
		t.Fatalf("missing spans: %s", &tr)
	}
	span := tr.ResourceSpans[0].ScopeSpans[0].Spans[0]
	var linked bool
	for _, scope := range l.ResourceLogs[0].ScopeLogs {
		for _, record := range scope.LogRecords {
			if string(record.TraceId) == string(span.TraceId) && string(record.SpanId) == string(span.SpanId) {
				linked = true
			}
		}
	}
	if !linked {
		t.Fatal("session events lost trace correlation")
	}
	var histogram bool
	for _, scope := range m.ResourceMetrics[0].ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name == "aplec.session.duration" {
				histogram = metric.GetHistogram() != nil
			}
			if strings.Contains(metric.String(), "aplec.task.id") || strings.Contains(metric.String(), "aplec.session.id") {
				t.Fatal("unbounded identity in metrics")
			}
		}
	}
	if !histogram {
		t.Fatal("missing attempt duration histogram")
	}
}

func TestInvalidEndpointDoesNotLeakOrDisableOtherSignals(t *testing.T) {
	cleanConfig(t)
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "https://private:SECRET@example.invalid/v1/metrics")
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "http://127.0.0.1:1/v1/logs")
	p, err := New(context.Background())
	if err == nil || strings.Contains(err.Error(), "SECRET") || p == nil || p.logs == nil || p.MetricsEnabled() {
		t.Fatalf("partial initialization: %v %v", p, err)
	}
	started := time.Now()
	_ = p.Close()
	if time.Since(started) > 6*time.Second {
		t.Fatal("shutdown exceeded deadline")
	}
}

func TestUnsupportedExporterCannotAccidentallyEnableOTLP(t *testing.T) {
	cleanConfig(t)
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "http://127.0.0.1:1/v1/metrics")
	t.Setenv("OTEL_METRICS_EXPORTER", "console")
	p, err := New(t.Context())
	if p != nil || err == nil {
		t.Fatalf("unsupported selector activated export: %v %v", p, err)
	}
}
