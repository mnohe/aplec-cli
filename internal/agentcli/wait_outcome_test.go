package agentcli

import (
	"encoding/json"
	"testing"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
)

func TestTypedWaitingOutcomesBecomeGuardedGateRequests(t *testing.T) {
	for _, kind := range []string{"question", "resource"} {
		outcome := Outcome{Outcome: "waiting", Summary: "Work cannot continue yet", WaitGate: &core.WaitGate{Kind: kind, Value: "BV4800"}}
		if kind == "question" {
			outcome.WaitGate.Value = "Is the required input ready?"
		}
		if err := validateOutcome(outcome, "implementer"); err != nil {
			t.Fatal(err)
		}
		revision := int64(4)
		request := outcomeRequest(runner.WorkerContext{ExecutionKey: "worker", Task: core.Task{ID: "DEMO-000001"}}, &invocation{ID: "turn", Outcome: &outcome}, "retained.json", &revision, "observed-commit")
		if request.Action != "task.wait" || request.WaitGate == nil || *request.WaitGate != *outcome.WaitGate || request.ExpectedCommit != "observed-commit" || request.ExpectedRevision == nil || *request.ExpectedRevision != 4 {
			t.Fatalf("typed gate lost its guarded observation: %+v", request)
		}
	}
	for _, gate := range []*core.WaitGate{nil, {Kind: "parked", Value: "later"}, {Kind: "question", Value: ""}, {Kind: "resource", Value: "lab", ID: "forged"}} {
		if validateOutcome(Outcome{Outcome: "waiting", Summary: "wait", WaitGate: gate}, "implementer") == nil {
			t.Fatalf("invalid wait gate accepted: %+v", gate)
		}
	}
}

func TestProviderSchemaAdvertisesWaitingNotLegacyOutcomes(t *testing.T) {
	var schema map[string]any
	if err := json.Unmarshal([]byte(outcomeSchema), &schema); err != nil {
		t.Fatal(err)
	}
	enum := schema["properties"].(map[string]any)["outcome"].(map[string]any)["enum"].([]any)
	waiting := false
	for _, value := range enum {
		if value == "question" || value == "blocked" {
			t.Fatal("new schema advertises legacy outcome")
		}
		if value == "waiting" {
			waiting = true
		}
	}
	if !waiting {
		t.Fatal("waiting outcome missing")
	}
	// Existing journals retain their exact outcome and request for receipt replay.
	if validateOutcome(Outcome{Outcome: "question", Summary: "old question"}, "implementer") != nil || validateOutcome(Outcome{Outcome: "blocked", Summary: "old blocker"}, "verifier") != nil {
		t.Fatal("legacy journal outcome became unreadable")
	}
}
