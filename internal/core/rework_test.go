package core

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
)

func TestSupervisorReworkCountsConfirmedInvalidationAndRestartsImplementation(t *testing.T) {
	const id = "PROJ-000001"
	store, err := OpenProduct(filepath.Join(t.TempDir(), "authority"), "PROJ")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	apply(t, store, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"impl", "verify"}, ExpectedRevision: revision(t, store)})
	task := Task{ID: id, Project: "PROJ", Title: "Historical correction", State: "ready",
		Scope: "Prepare and then inspect a corrected deliverable", Steps: []string{"Prepare", "Inspect"},
		AcceptanceCriteria: []string{"Independent checks pass"}, VerificationFailures: 2,
		StepResources: map[string][]string{"0": {"prepare-host"}, "1": {"inspect-host"}}}
	apply(t, store, Request{Action: "import", ExpectedRevision: revision(t, store), Snapshot: &Snapshot{
		SchemaVersion: SchemaVersion,
		Tasks:         map[string]Task{id: task},
	}})
	advanceAndSubmit := func() {
		t.Helper()
		claim(t, store, id, "worker", "implementer")
		next := 1
		waited := apply(t, store, Request{Action: "task.step", TaskID: id, ExecutionKey: "worker", Step: &next}).Task
		if waited.WaitGate == nil || waited.WaitGate.Value != "inspect-host" {
			t.Fatalf("step advance did not yield for the next resource: %+v", waited)
		}
		settleFixture(t, store, id)
		apply(t, store, Request{Action: "task.resume", TaskID: id, ExecutionKey: "worker", GateID: waited.WaitGate.ID})
		submit(t, store, id)
		claim(t, store, id, "checker", "verifier")
	}
	advanceAndSubmit()
	witness := apply(t, store, Request{Action: "task.wait", TaskID: id, ExecutionKey: "checker", OperationID: "question-A",
		WaitGate: &WaitGate{Kind: "question", Value: "Does the recorded finding invalidate the accepted result?"}}).Task
	if witness.CurrentStep != 1 || witness.VerificationFailures != 2 || !witness.Submitted {
		t.Fatal("an unresolved verifier question changed the implementation cursor or failure count")
	}
	settleFixture(t, store, id)
	observed := snap(t, store)
	rework := Request{Action: "task.rework", TaskID: id, ExecutionKey: "human", OperationID: "confirmed-rework-A", GateID: witness.WaitGate.ID,
		ExpectedRevision: &observed.Revision, ExpectedCommit: observed.AuthorityCommit,
		Reason:   "The reviewed finding invalidates the submitted result. Authorize one correction.",
		Evidence: []Evidence{{Summary: "Supervisor reviewed the retained verifier finding against the accepted criterion"}}}
	staleObservation := rework
	staleObservation.ExpectedCommit = "unobserved"
	rejects(t, store, staleObservation)
	incomplete := rework
	incomplete.Reason = ""
	rejects(t, store, incomplete)
	fabricated := rework
	fabricated.Outcome = "failed"
	rejects(t, store, fabricated)
	result := apply(t, store, rework)
	after := result.Task
	if after.Claim != nil || after.Submitted || after.Verification != "" || after.State != "ready" ||
		after.WaitGate != nil || after.VerificationFailures != 3 || after.CurrentStep != 0 ||
		!slices.Equal(TaskResources(*after), []string{"prepare-host"}) {
		t.Fatalf("authorized rework did not ready one correction at its first step: %+v", after)
	}
	event := after.History[len(after.History)-1]
	if event.Action != "task.rework" || event.WaitGate == nil || *event.WaitGate != *witness.WaitGate ||
		AuthoredTaskDigest(*after) != AuthoredTaskDigest(*witness) ||
		after.Sessions["worker"] != witness.Sessions["worker"] || after.Sessions["checker"] != witness.Sessions["checker"] {
		t.Fatalf("rework changed authorship, sessions, or the retained question: %+v", event)
	}
	if retry := apply(t, store, rework); retry.Revision != result.Revision || retry.Task.VerificationFailures != 3 {
		t.Fatal("retry counted a confirmed invalidation twice")
	}
	advanceAndSubmit()
	requested := apply(t, store, Request{Action: "task.wait", TaskID: id, ExecutionKey: "checker",
		WaitGate: &WaitGate{Kind: "resource", Value: "verification-device"}}).Task
	settleFixture(t, store, id)
	apply(t, store, Request{Action: "task.resume", TaskID: id, ExecutionKey: "checker", Role: "verifier", GateID: requested.WaitGate.ID})
	failed := apply(t, store, Request{Action: "task.verify", TaskID: id, ExecutionKey: "checker", Outcome: "failed",
		Evidence: []Evidence{{Summary: "Independently reproduced the acceptance failure"}}}).Task
	settleFixture(t, store, id)
	settledFailure := snap(t, store).Tasks[id]
	failed = &settledFailure
	if failed.VerificationFailures != 4 || failed.WaitGate == nil || failed.WaitGate.Kind != "question" ||
		failed.CurrentStep != 0 || !slices.Equal(TaskResources(*failed), []string{"prepare-host"}) {
		t.Fatalf("next definitive failure did not preserve the breaker and restart at the first resource: %+v", failed)
	}
	later := snap(t, store)
	stale := rework
	stale.OperationID = "late-rework-A"
	stale.ExpectedRevision, stale.ExpectedCommit = &later.Revision, later.AuthorityCommit
	if _, err := store.Apply(stale); !errors.Is(err, ErrStale) {
		t.Fatalf("an old question rework should be stale, got %v", err)
	}
	if retry := apply(t, store, rework); retry.Revision != result.Revision ||
		snap(t, store).Tasks[id].WaitGate.ID != failed.WaitGate.ID {
		t.Fatal("old rework receipt changed the later question")
	}
}
