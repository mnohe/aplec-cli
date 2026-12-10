package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func TestAcceptanceImmediateStopCleanupFailureRetainsQueueAndCustody(t *testing.T) {
	path, cfg := workflowFixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "cancel-hold"
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = filepath.Join(t.TempDir(), "running")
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
	command.Env = environment(map[string]string{"APLEC_ACCEPTANCE_COORDINATOR_CONFIG": file, "APLEC_ACCEPTANCE_CLEANUP_FAILURE": "1", "APLEC_ACCEPTANCE_IMMEDIATE_STOP": "1"})
	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "cleanup accounting remains uncertain") {
		t.Fatalf("immediate shutdown hid unsafe cleanup: %v\n%s", err, output)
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
	work := observed.Tasks["DEMO-000001"]
	sessions := sessionFiles(t, path)
	if work.Claim == nil || !work.Claim.Retired || core.QueuePosition(observed, work.ID) == 0 || len(sessions) != 1 || sessions[0].Status != "uncertain" {
		t.Fatal("failed immediate cleanup cleared membership or outcome custody", work, sessions)
	}
	late := core.Request{Action: "task.submit", TaskID: work.ID, ExpectedClaim: work.Claim.OperationID, ExecutionKey: work.Claim.ExecutionKey, OperationID: "late-after-immediate-stop", Evidence: []core.Evidence{{Summary: "Late output from the retired process"}}}
	if _, err := store.Apply(late); err == nil {
		t.Fatal("immediate stop left the retired outcome writable")
	}
	runOnce(t, cfg)
	if len(sessionFiles(t, path)) != 1 || taskState(t, path).Claim == nil {
		t.Fatal("restart discarded unknown cleanup or started replacement execution")
	}
}
