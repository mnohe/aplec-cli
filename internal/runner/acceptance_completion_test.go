package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

// TestAcceptanceCorrectionChecksTheReplacementArtifact executes both actual
// implementation and verification processes, retaining S1's failed findings
// while requiring a fresh verdict for the different immutable S2 artefact.
func TestAcceptanceCorrectionChecksTheReplacementArtifact(t *testing.T) {
	path, cfg := workflowFixture(t, true)
	directory := t.TempDir()
	for i := range cfg.Commands {
		cfg.Commands[i].Env["APLEC_TEST_MODE"] = "correction"
		cfg.Commands[i].Env["APLEC_TEST_ARTIFACT"] = filepath.Join(directory, "result")
		cfg.Commands[i].Env["APLEC_TEST_CORRECTED"] = filepath.Join(directory, "corrected")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := Run(ctx, cfg, true); err != nil || ctx.Err() != nil {
		t.Fatal("four role attempts did not settle", err, ctx.Err())
	}
	result := taskState(t, path)
	if result.Outcome != "done" || result.Verification != "passed" || result.VerificationFailures != 1 || result.Claim != nil {
		t.Fatalf("correction did not settle with one preserved failure and a fresh pass: %+v", result)
	}
	submitted, verified, failures := 0, 0, 0
	for _, event := range result.History {
		if event.Action == "task.submit" {
			submitted++
		}
		if event.Action == "task.verify" {
			verified++
			for _, evidence := range event.Evidence {
				if strings.Contains(evidence.Summary, "S1: unchecked result") {
					failures++
				}
			}
		}
	}
	if submitted != 2 || verified != 2 || failures != 1 {
		t.Fatalf("replacement lost the earlier finding or reused its verdict: submissions=%d checks=%d failures=%d", submitted, verified, failures)
	}
	content, err := os.ReadFile(filepath.Join(directory, "result"))
	if err != nil || string(content) != "S2: checked result" || result.Output == nil {
		t.Fatal("the final completed result does not identify S2", err)
	}
	for _, session := range sessionFiles(t, path) {
		if session.Attempt != 2 || processAlive(session.PID) {
			t.Fatal("correction did not retain and settle each role's continuation", session)
		}
	}
}

func TestAcceptanceInterruptedCheckRetainsSubmission(t *testing.T) {
	path, cfg := workflowFixture(t, true)
	var stop atomic.Bool
	cfg.StopRequested = func() (bool, bool) { return stop.Load(), true }
	cfg.Commands[1].Env["APLEC_TEST_MODE"] = "cancel-hold"
	cfg.Commands[1].Env["APLEC_TEST_MARKER"] = filepath.Join(t.TempDir(), "checking")
	cfg.SessionStarted = func(_ context.Context, session Session) func(Session) {
		if session.Role == "verifier" {
			stop.Store(true)
		}
		return nil
	}
	runOnce(t, cfg)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	observed, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	result := observed.Tasks["DEMO-000001"]
	if !result.Submitted || result.Verification != "pending" || result.Claim != nil || result.Outcome != "" || core.QueuePosition(observed, result.ID) == 0 {
		t.Fatal("interrupted check lost submission, queue intent or invented a pass", result)
	}
	for _, event := range result.History {
		if event.Action == "task.verify" {
			t.Fatal("interrupted verifier fabricated a check observation")
		}
	}
	for _, session := range sessionFiles(t, path) {
		if processAlive(session.PID) {
			t.Fatal("verifier custody was released before process disposition")
		}
	}
}
