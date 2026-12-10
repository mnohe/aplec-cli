package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

// TestAcceptanceContactProbeProcess is the configured adapter, executed as a
// separate bounded process with the coordinator's actual exact-attempt input.
func TestAcceptanceContactProbeProcess(t *testing.T) {
	if os.Getenv("APLEC_WORKER_PID") == "" {
		return
	}
	file := os.Args[len(os.Args)-1]
	raw, err := os.ReadFile(os.Getenv("APLEC_CONTEXT_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	var delivered WorkerContext
	if err := json.Unmarshal(raw, &delivered); err != nil {
		t.Fatal(err)
	}
	if delivered.Task.Claim == nil || delivered.Task.ID != os.Getenv("APLEC_TASK_ID") || delivered.SessionID != os.Getenv("APLEC_SESSION_ID") || delivered.Task.Claim.OperationID != os.Getenv("APLEC_CLAIM_ID") || delivered.StoreID != os.Getenv("APLEC_STORE_ID") {
		t.Fatal("contact adapter did not receive the exact attempt")
	}
	status, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(status) == "available" {
		if err := os.WriteFile(file+".confirmed", []byte(delivered.Task.Claim.OperationID), 0600); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	fmt.Println("New output does not establish provider contact")
	os.Exit(1)
}

func contactAcceptanceFixture(t *testing.T) (string, Config, string) {
	t.Helper()
	path, cfg := workflowFixture(t, false)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	status := filepath.Join(t.TempDir(), "adapter-state")
	if err := os.WriteFile(status, []byte("available"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.ContactTimeoutSeconds = 20
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "cancel-hold"
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = filepath.Join(t.TempDir(), "running")
	cfg.Commands[0].ContactProbe = &ContactProbe{Executable: executable, Args: []string{"-test.run=^TestAcceptanceContactProbeProcess$", "--", status}, TimeoutSeconds: 5, IntervalSeconds: .05}
	return path, cfg, status
}

func TestAcceptanceConfiguredContactRecoveryAndLateOutcome(t *testing.T) {
	path, cfg, status := contactAcceptanceFixture(t)
	var drained atomic.Bool
	cfg.DrainRequested = drained.Load
	cfg.SessionStarted = func(context.Context, Session) func(Session) {
		return func(session Session) { drained.Store(true) }
	}
	stage := 0
	var original Session
	cfg.ScanCompleted = func() error {
		sessions := sessionFiles(t, path)
		if len(sessions) == 0 {
			return nil
		}
		observed := sessions[0]
		if stage == 0 {
			if _, err := os.Stat(status + ".confirmed"); err != nil {
				return nil
			}
			original = observed
			stage = 1
			return os.WriteFile(status, []byte("unavailable"), 0600)
		}
		if stage == 1 && observed.Status == "stalled" {
			work := taskState(t, path)
			if work.Claim == nil || work.Claim.Retired || work.Claim.OperationID != original.ClaimOperationID || work.Outcome != "" {
				return fmt.Errorf("loss of contact concealed or released the ongoing attempt")
			}
			stage = 2
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	if err := Run(ctx, cfg, true); err != nil || ctx.Err() != nil {
		t.Fatal(err, ctx.Err())
	}
	if stage != 2 {
		t.Fatal("actual adapter did not confirm contact then expose stalled custody")
	}
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	observed, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	work := observed.Tasks[original.TaskID]
	if work.Claim != nil || work.Outcome != "" || core.QueuePosition(observed, work.ID) == 0 || processAlive(original.PID) {
		t.Fatal("contact recovery did not stop and settle while preserving queue intent")
	}
	late := core.Request{Action: "task.submit", TaskID: work.ID, ExecutionKey: original.ExecutionKey, ExpectedClaim: original.ClaimOperationID, OperationID: "late-before-replacement", Evidence: []core.Evidence{{Summary: "Late old result"}}}
	if _, err := store.Apply(late); err == nil {
		t.Fatal("retired late result was accepted")
	}
	replacement := apply(t, store, core.Request{Action: "task.resume", TaskID: work.ID, Role: original.Role, ExecutionKey: original.ExecutionKey})
	late.OperationID = "late-after-replacement"
	if _, err := store.Apply(late); err == nil {
		t.Fatal("late result mutated a new claim in the retained conversation")
	}
	apply(t, store, core.Request{Action: "task.settle", TaskID: work.ID, ExpectedClaim: replacement.Task.Claim.OperationID, Reason: "Synthetic replacement launched no process"})
}

func TestAcceptanceContactCleanupFailureRetainsQuarantine(t *testing.T) {
	path, cfg, status := contactAcceptanceFixture(t)
	if err := os.WriteFile(status, []byte("unavailable"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg.ContactTimeoutSeconds = 5
	file := filepath.Join(t.TempDir(), "coordinator.json")
	if err := atomicJSON(file, cfg); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, executable, "-test.run=^TestAcceptanceCoordinatorProcess$")
	command.Env = environment(map[string]string{"APLEC_ACCEPTANCE_COORDINATOR_CONFIG": file, "APLEC_ACCEPTANCE_CLEANUP_FAILURE": "1"})
	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "cleanup accounting remains uncertain") {
		t.Fatalf("contact cleanup failure was hidden: %v\n%s", err, output)
	}
	before := sessionFiles(t, path)
	work := taskState(t, path)
	if len(before) != 1 || before[0].Status != "uncertain" || work.Claim == nil || !work.Claim.Retired || work.Outcome != "" {
		t.Fatal("uncertain cleanup lost retired custody", work, before)
	}
	runOnce(t, cfg)
	after := sessionFiles(t, path)
	if len(after) != 1 || after[0].Attempt != before[0].Attempt || taskState(t, path).Claim == nil {
		t.Fatal("quarantined contact loss was redispatched")
	}
}
