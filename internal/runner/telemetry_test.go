package runner

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestSessionObservationPreservesExecutionOutcome(t *testing.T) {
	path, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "stall"
	started, finished := 0, 0
	cfg.SessionStarted = func(_ context.Context, initial Session) func(Session) {
		started++
		if initial.SessionID == "" || initial.PID == 0 {
			t.Fatal("observed before successful launch")
		}
		return func(final Session) {
			finished++
			if final.SessionID != initial.SessionID || final.ExitCode == nil || final.EndedAt == "" {
				t.Fatal("incomplete terminal observation")
			}
			// The callback runs after reconciliation, not merely after Wait.
			if task := taskState(t, path); task.State != "waiting" || task.Claim != nil || task.Submitted {
				t.Fatal("observed before settlement or manufactured task success")
			}
		}
	}
	runOnce(t, cfg)
	if started != 1 || finished != 1 {
		t.Fatalf("duplicate or missing lifecycle event: %d %d", started, finished)
	}
}

func TestExecutionDoesNotInheritDaemonExportConfiguration(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=private")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector.invalid")
	t.Setenv("OTEL_LOGS_EXPORTER", "otlp")
	for _, value := range environment(nil) {
		if strings.HasPrefix(strings.ToUpper(value), "OTEL_") {
			t.Fatal("daemon telemetry configuration leaked to child")
		}
	}
	if !slices.Contains(environment(map[string]string{"OTEL_METRICS_EXPORTER": "none"}), "OTEL_METRICS_EXPORTER=none") {
		t.Fatal("explicit execution binding was lost")
	}
}
