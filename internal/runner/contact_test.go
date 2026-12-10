package runner

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func TestContactProbeHelper(t *testing.T) {
	if os.Getenv("APLEC_WORKER_PID") == "" {
		return
	}
	os.Exit(1) // Deterministic token-free loss of adapter contact.
}

func TestContactDeadlineUsesConfirmationOnly(t *testing.T) {
	now := time.Now().UTC()
	s := &Session{StartedAt: now.Add(-time.Hour).Format(time.RFC3339Nano), LastContactAt: now.Add(-time.Minute).Format(time.RFC3339Nano)}
	if contactExpired(s, now, 2*time.Minute) {
		t.Fatal("deadline ignored successful confirmation")
	}
	s.Detail = "arbitrary new log output"
	if !contactExpired(s, now, 30*time.Second) {
		t.Fatal("output extended confirmation deadline")
	}
}

func workflowFixture(t *testing.T, verify bool) (string, Config) {
	t.Helper()
	path, cfg := fixture(t, verify)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	snapshot, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.SchemaVersion != core.SchemaVersion || snapshot.Queue == nil {
		t.Fatal("fixture must use the first-release explicit workflow")
	}
	return path, cfg
}

func TestWorkflowRunnerSettlesImplementationAndVerification(t *testing.T) {
	path, cfg := workflowFixture(t, true)
	runOnce(t, cfg)
	task := taskState(t, path)
	if task.Outcome != "done" || task.Claim != nil || task.ExecutionState != "" {
		t.Fatalf("workflow did not finish: %#v", task)
	}
	settled := 0
	for _, event := range task.History {
		if event.Action == "task.settle" {
			settled++
		}
	}
	if settled != 2 {
		t.Fatalf("want separate implementation and verification settlement, got %d", settled)
	}
}

func TestWorkflowContactTimeoutRetiresBeforeCleanup(t *testing.T) {
	path, cfg := workflowFixture(t, false)
	cfg.ContactTimeoutSeconds = .1
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "cancel-hold"
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = filepath.Join(t.TempDir(), "started")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Commands[0].ContactProbe = &ContactProbe{Executable: executable, Args: []string{"-test.run=^TestContactProbeHelper$"}, TimeoutSeconds: 1, IntervalSeconds: .01}
	var drained atomic.Bool
	cfg.DrainRequested = drained.Load
	cfg.SessionStarted = func(context.Context, Session) func(Session) {
		return func(s Session) {
			drained.Store(true)
			if processAlive(s.PID) {
				t.Error("settlement callback ran before process stopped")
			}
		}
	}
	runOnce(t, cfg)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	snapshot, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	task := snapshot.Tasks["DEMO-000001"]
	if task.Claim != nil || core.QueuePosition(snapshot, task.ID) != 1 || task.Outcome != "" || task.WaitGate != nil {
		t.Fatalf("timeout lost queue intent or invented a question/outcome: %#v", task)
	}
	retired, settled := int64(0), int64(0)
	for _, event := range task.History {
		if event.Action == "task.retire" {
			retired = event.Revision
		}
		if event.Action == "task.settle" {
			settled = event.Revision
		}
	}
	if retired == 0 || settled <= retired {
		t.Fatal("cleanup did not fence the old attempt first")
	}
	for _, session := range sessionFiles(t, path) {
		if session.RecoveryFailures != nil && *session.RecoveryFailures != 0 {
			t.Fatal("contact recovery consumed provider failure budget")
		}
	}
}

func TestWorkflowDaemonShutdownSettlesBeforeChangingQueue(t *testing.T) {
	for _, mode := range []string{"drain", "immediate-stop", "immediate-restart"} {
		t.Run(mode, func(t *testing.T) {
			path, cfg := workflowFixture(t, true)
			cfg.CoordinatorKey = "operator"
			var requested atomic.Bool
			immediate := mode != "drain"
			cfg.StopRequested = func() (bool, bool) { return requested.Load(), immediate }
			cfg.ClearQueueOnStop = func() bool { return mode == "immediate-stop" }
			cfg.SessionStarted = func(context.Context, Session) func(Session) { requested.Store(true); return nil }
			if immediate {
				cfg.Commands[0].Env["APLEC_TEST_MODE"] = "cancel-hold"
				cfg.Commands[0].Env["APLEC_TEST_MARKER"] = filepath.Join(t.TempDir(), "started")
			}
			runOnce(t, cfg)
			store, err := core.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			snapshot, err := store.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			task := snapshot.Tasks["DEMO-000001"]
			if task.Claim != nil || task.Outcome != "" {
				t.Fatal("shutdown lost unsettled custody or invented an outcome")
			}
			queued := core.QueuePosition(snapshot, task.ID) > 0
			if queued != (mode != "immediate-stop") {
				t.Fatalf("unexpected queue intent for %s", mode)
			}
			if mode == "drain" && (!task.Submitted || task.Verification != "pending") {
				t.Fatal("drain did not retain verification as next work")
			}
			if sessions := sessionFiles(t, path); len(sessions) != 1 {
				t.Fatalf("shutdown started another attempt: %#v", sessions)
			} else if processAlive(sessions[0].PID) {
				t.Fatal("shutdown released live execution")
			}
		})
	}
}
