package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"github.com/mnohe/aplec/internal/telemetry"
	collect "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"
)

func TestDisabledDaemonNeverInstallsHooksOrCollects(t *testing.T) {
	t.Setenv("OTEL_SDK_DISABLED", "true")
	err := runObservedDaemon(t.Context(), runner.Config{}, false, func(_ context.Context, cfg runner.Config, _ bool) error {
		if cfg.SessionStarted != nil {
			t.Fatal("disabled telemetry installed a runner hook")
		}
		return nil
	}, func() ([]telemetry.Store, error) { t.Fatal("disabled telemetry read stores"); return nil, nil }, "not-a-planner")
	if err != nil {
		t.Fatal(err)
	}
}

func TestLogOnlyDaemonDoesNotCollectMetrics(t *testing.T) {
	t.Setenv("OTEL_SDK_DISABLED", "false")
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "http://127.0.0.1:1/v1/logs")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	err := runObservedDaemon(t.Context(), runner.Config{}, false, func(_ context.Context, cfg runner.Config, _ bool) error {
		if cfg.SessionStarted == nil {
			t.Fatal("missing configured lifecycle hook")
		}
		return nil
	}, func() ([]telemetry.Store, error) { t.Fatal("log-only telemetry read stores"); return nil, nil }, "not-a-planner")
	if err != nil {
		t.Fatal(err)
	}
}

func TestCollectorFailureDoesNotBlockDaemonDispatch(t *testing.T) {
	entered := make(chan struct{})
	var first sync.Once
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first.Do(func() { close(entered) })
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer collector.Close()
	t.Setenv("OTEL_SDK_DISABLED", "false")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", collector.URL+"/v1/metrics")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_METRICS_EXPORTER", "otlp")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	started := time.Now()
	err := runObservedDaemon(t.Context(), runner.Config{}, false, func(ctx context.Context, cfg runner.Config, _ bool) error {
		// Wait until the background exporter is retrying, then exercise the
		// execution hook while the receiver remains unavailable.
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("no export")
		}
		before := time.Now()
		finish := cfg.SessionStarted(ctx, runner.Session{Role: "implementer"})
		finish(runner.Session{})
		if time.Since(before) > time.Second {
			t.Fatal("dispatch hook waited for network")
		}
		return nil
	}, func() ([]telemetry.Store, error) { return nil, nil }, "")
	if err != nil || time.Since(started) > 8*time.Second {
		t.Fatalf("export failure changed daemon result/deadline: %v", err)
	}
}

func TestDaemonPublishesPortfolioWithUnavailablePlanner(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(dir, "daemon"))
	var mu sync.Mutex
	paths := map[string]int{}
	var last *collect.ExportMetricsServiceRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		paths[r.URL.Path]++
		if r.Header.Get("Authorization") != "Bearer local-test" {
			t.Error("missing sender header")
		}
		if r.URL.Path == "/v1/metrics" {
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			var request collect.ExportMetricsServiceRequest
			if err := proto.Unmarshal(data, &request); err != nil {
				t.Error(err)
			}
			for _, resource := range request.ResourceMetrics {
				for _, scope := range resource.ScopeMetrics {
					if scope.Scope.Name == "aplec.daemon" {
						last = &request
					}
				}
			}
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer server.Close()
	t.Setenv("OTEL_SDK_DISABLED", "false")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer%20local-test")
	for _, signal := range []string{"METRICS", "LOGS", "TRACES"} {
		t.Setenv("OTEL_"+signal+"_EXPORTER", "otlp")
		for _, key := range []string{"ENDPOINT", "HEADERS", "PROTOCOL", "COMPRESSION"} {
			t.Setenv("OTEL_EXPORTER_OTLP_"+signal+"_"+key, "")
		}
	}
	repo := filepath.Join(dir, "product")
	invoke(t, "", "store", "init", "--product", "DEMO", "--store", repo)

	var created core.Result
	if err := json.Unmarshal([]byte(invoke(t, `{"tags":["project:OPER"],"title":"One"}`, "task", "create", "--store", repo, "--file", "-")), &created); err != nil || created.Task == nil {
		t.Fatal(err)
	}
	snapshot, err := core.ReadSnapshot(repo)
	if err != nil {
		t.Fatal(err)
	}
	cfg := runner.Config{Stores: []string{repo}}
	for range 2 {
		err := runObservedDaemon(t.Context(), cfg, true, func(context.Context, runner.Config, bool) error { return nil }, func() ([]telemetry.Store, error) {
			return []telemetry.Store{{Path: repo, Product: snapshot.ProductID, Store: snapshot.StoreID}}, nil
		}, filepath.Join(dir, "uninstalled-planner"))
		if err != nil {
			t.Fatal(err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	for _, path := range []string{"/v1/metrics", "/v1/logs", "/v1/traces"} {
		if paths[path] < 2 {
			t.Fatalf("missing exports %v", paths)
		}
	}
	got := map[string]int64{}
	for _, res := range last.ResourceMetrics {
		for _, scope := range res.ScopeMetrics {
			for _, m := range scope.Metrics {
				pts := m.GetGauge().GetDataPoints()
				if sum := m.GetSum(); sum != nil {
					if !sum.IsMonotonic {
						t.Error(m.Name)
					}
					pts = sum.DataPoints
				}
				for _, pt := range pts {
					key := m.Name
					labels := map[string]string{}
					for _, attr := range pt.Attributes {
						labels[attr.Key] = attr.Value.GetStringValue()
					}
					if labels["product"] != "DEMO" {
						t.Fatal(labels)
					}
					if state := labels["state"]; state != "" {
						key += "." + state
					}
					got[key] = pt.GetAsInt()
				}
			}
		}
	}
	expected := map[string]int64{"aplec.tasks.open": 1, "aplec.tasks.done": 0, "aplec.task.creations": 1, "aplec.task.completions": 0, "aplec.plan.scheduled.tasks": 0, "aplec.queue.tasks.ready": 0, "aplec.queue.tasks.blocked": 0, "aplec.queue.tasks.active": 0}
	if len(got) != len(expected) {
		t.Fatal(got)
	}
	for k, want := range expected {
		v, ok := got[k]
		if !ok || v != want {
			t.Fatal(k, got)
		}
	}
}
