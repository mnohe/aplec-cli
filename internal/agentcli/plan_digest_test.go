package agentcli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
)

func TestPlanEditsPreserveCurrentAndLegacyInvocationBindings(t *testing.T) {
	original := core.Task{
		ID: "DEMO-000001", Project: "DEMO", State: "ongoing",
		Scope: "Export the selected rows", AcceptanceCriteria: []string{"Export matches the selection"},
		Steps:         []string{"Write exporter", "Check output"},
		StepResources: map[string][]string{"1": {"test-device"}},
		Claim:         &core.Claim{ExecutionKey: "worker", Role: "implementer", SessionID: "retained"},
		History:       []core.Event{{Action: "task.claim", Revision: 12}},
	}
	w := runner.WorkerContext{Task: original, ExecutionKey: "worker", Role: "implementer", SessionID: "retained"}
	updated := original
	updated.Steps = []string{"Prepare", "Implement", "Check output"}
	updated.StepResources = map[string][]string{"2": {"test-device"}}
	for _, inv := range []invocation{
		{ClaimRevision: 12, ContentDigest: core.LegacyAuthoredTaskDigest(original)},
		{ClaimRevision: 12, ContentDigestVersion: 1, ContentDigest: core.LegacyAuthoredTaskDigest(original)},
		{ClaimRevision: 12, ContentDigestVersion: contentDigestVersion, ContentDigest: authored(original)},
	} {
		if !contentMatches(w, updated, &inv) {
			t.Fatalf("plan edit invalidated digest version %d", inv.ContentDigestVersion)
		}
		for _, change := range []string{"scope", "acceptance", "resource"} {
			changed := updated
			switch change {
			case "scope":
				changed.Scope = "Export every row"
			case "acceptance":
				changed.AcceptanceCriteria = []string{"Different result"}
			case "resource":
				changed.StepResources = map[string][]string{"2": {"different-device"}}
			}
			if contentMatches(w, changed, &inv) {
				t.Fatalf("version %d accepted changed %s", inv.ContentDigestVersion, change)
			}
		}
	}
	legacy := invocation{ClaimRevision: 12, ContentDigest: core.LegacyAuthoredTaskDigest(original)}
	wrongContext := w
	wrongContext.Task = updated
	if contentMatches(wrongContext, updated, &legacy) {
		t.Fatal("an unrelated dispatch context reinterpreted the old plan hash")
	}
	legacy.ClaimRevision = 11
	if contentMatches(w, updated, &legacy) {
		t.Fatal("an original context was reused across claim attempts")
	}
	if contentMatches(w, updated, &invocation{ContentDigestVersion: 99, ContentDigest: authored(updated)}) {
		t.Fatal("unknown digest version accepted")
	}
}

func TestPendingPlanRevisionPublishesOnceWithoutAnotherProvider(t *testing.T) {
	c, w, contextPath, marker := fixture(t, "codex")
	if err := config(&c); err != nil {
		t.Fatal(err)
	}
	binding := c
	binding.TimeoutSeconds, binding.MaxOutputBytes = 0, 0
	dir, nativePath := statePaths(w)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	inv := invocation{ID: uuid(), ClaimRevision: claimRevision(w.Task), ClaimOperationID: w.Task.Claim.OperationID, ContentDigest: authored(w.Task), ContentDigestVersion: contentDigestVersion,
		PromptPlanDigest: planDigest(w.Task),
		NativeSessionID:  "retained-plan-thread", Status: "final",
		Outcome: &Outcome{Outcome: "submitted", Summary: "Acceptance fulfilled using a revised plan", Evidence: []string{"Checked output against acceptance"},
			StepPlan: &WorkerStepPlan{Steps: []string{"Implement a smaller solution", "Check acceptance"}}}}
	native := nativeState{Version: 1, Provider: c.Provider, ConfigDigest: digest(binding), StoreID: w.StoreID, TaskID: w.Task.ID, ExecutionKey: w.ExecutionKey,
		Role: w.Role, SessionID: w.SessionID, Directory: w.Directory, NativeSessionID: inv.NativeSessionID, Invocation: inv.ID}
	if err := writeJSON(filepath.Join(dir, inv.ID+".json"), inv); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(nativePath, native); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := Run(context.Background(), c, contextPath, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	after := task(t, w)
	if !after.Submitted || after.Claim == nil || !after.Claim.Yielded || after.Claim.OperationID != w.Task.Claim.OperationID || after.Steps[0] != "Implement a smaller solution" || len(calls(t, marker)) != 0 {
		t.Fatalf("plan replay lost work or started another provider: %+v", after)
	}
}

func TestAttachedPlansCannotOverwriteAConcurrentPlanOnCASRetry(t *testing.T) {
	original := core.Task{Steps: []string{"Original plan"}}
	changed := original
	changed.Steps = []string{"Supervisor's revised plan"}
	inv := invocation{PromptPlanDigest: planDigest(original), Outcome: &Outcome{StepPlan: &WorkerStepPlan{Steps: []string{"Worker's proposal"}}}}
	if err := pendingPlanCurrent(original, &inv); err != nil {
		t.Fatal(err)
	}
	if err := pendingPlanCurrent(changed, &inv); err == nil {
		t.Fatal("an outcome overwrote a newer plan under fresh CAS tokens")
	}
	inv.Outcome.StepPlan = nil
	if err := pendingPlanCurrent(changed, &inv); err != nil {
		t.Fatal("ordinary acceptance evidence was invalidated by an advisory plan edit")
	}
}

func TestWorkerPlansCannotChangeVerifierInstructionsOrHideResourceBindings(t *testing.T) {
	plan := &WorkerStepPlan{Steps: []string{"Prepare", "Use device"}, StepResources: []StepResourceBinding{{Step: 1, Resources: []string{"device"}}}}
	outcome := Outcome{Outcome: "submitted", Summary: "Finished", Evidence: []string{"Checks pass"}, StepPlan: plan}
	if err := validateOutcome(outcome, "implementer"); err != nil {
		t.Fatal(err)
	}
	if err := validateOutcome(outcome, "verifier"); err == nil {
		t.Fatal("verifier revised the implementation plan")
	}
	plan.StepResources = append(plan.StepResources, StepResourceBinding{Step: 1, Resources: []string{"other"}})
	if err := validateOutcome(outcome, "implementer"); err == nil {
		t.Fatal("duplicate plan binding silently replaced an earlier requirement")
	}
}
