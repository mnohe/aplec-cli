package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func decisionFixture(t *testing.T) (*Store, string) {
	t.Helper()
	store, path := newStore(t)
	apply(t, store, Request{Action: "task.create", Task: &Task{ID: "PROJ-000001", Project: "PROJ", Title: "Choose approach", State: "ready", Decision: &Decision{Question: "Which approach applies?", Outcomes: []DecisionOutcome{{Name: "A"}, {Name: "B"}}}}})
	for _, id := range []string{"PROJ-000002", "PROJ-000003", "PROJ-000004", "PROJ-000005"} {
		newTask(t, store, id, "PROJ-000001")
		ready(t, store, id)
	}
	snapshot := snap(t, store)
	decision := snapshot.Tasks["PROJ-000001"]
	decision.Decision = &Decision{Question: decision.Decision.Question, Outcomes: []DecisionOutcome{{Name: "A", Tasks: []string{"PROJ-000002", "PROJ-000004"}}, {Name: "B", Tasks: []string{"PROJ-000003", "PROJ-000004"}}}}
	apply(t, store, Request{Action: "task.update", Task: &decision, ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit})
	ready(t, store, decision.ID)
	return store, path
}

func decisionRequest(t *testing.T, store *Store, action, outcome string) Request {
	t.Helper()
	snapshot := snap(t, store)
	return Request{Action: action, TaskID: "PROJ-000001", Outcome: outcome, ExecutionKey: "human", Reason: "Reviewed the available approaches", ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit}
}

func TestDecisionEvaluationAndAtomicFinalization(t *testing.T) {
	store, path := decisionFixture(t)
	before := snap(t, store)
	if len(Eligibility(before, before.Tasks["PROJ-000001"])) == 0 {
		t.Fatal("decision was worker-pickable")
	}
	if len(Eligibility(before, before.Tasks["PROJ-000002"])) == 0 {
		t.Fatal("unselected branch became eligible")
	}
	request := decisionRequest(t, store, "task.decide", "A")
	request.OperationID = "choose-A"
	apply(t, store, request)
	evaluated := snap(t, store)
	if len(Eligibility(evaluated, evaluated.Tasks["PROJ-000002"])) != 0 || len(Eligibility(evaluated, evaluated.Tasks["PROJ-000004"])) != 0 || len(Eligibility(evaluated, evaluated.Tasks["PROJ-000003"])) == 0 {
		t.Fatalf("outcome scope incorrect: %+v", evaluated.TaskProblems)
	}
	if len(Eligibility(evaluated, evaluated.Tasks["PROJ-000005"])) == 0 {
		t.Fatal("unconditional dependant ran before the decision was final")
	}
	claim(t, store, "PROJ-000002", "worker", "implementer")
	rejects(t, store, decisionRequest(t, store, "task.decide", "B"))
	apply(t, store, Request{Action: "task.release", TaskID: "PROJ-000002", ExecutionKey: "worker", Reason: "Stopped before final choice"})
	settleFixture(t, store, "PROJ-000002")
	close := decisionRequest(t, store, "task.decide.close", "A")
	close.OperationID = "finalize-A"
	result := apply(t, store, close)
	after, err := ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Tasks["PROJ-000001"].State != "done" || after.Tasks["PROJ-000003"].State != "cancelled" || after.Tasks["PROJ-000004"].State != "ready" || len(result.RelatedTasks) != 1 {
		t.Fatal("decision close did not publish its exact cascade")
	}
	if len(after.TaskProblems) != 0 {
		t.Fatalf("native decision has proof problems: %+v", after.TaskProblems)
	}
	if len(Eligibility(after, after.Tasks["PROJ-000005"])) != 0 {
		t.Fatal("final decision did not release its unconditional dependant")
	}
	if QueuePosition(after, "PROJ-000001") != 0 || QueuePosition(after, "PROJ-000003") != 0 {
		t.Fatal("closed decision branches retained execution queue membership")
	}
	child := after.Tasks["PROJ-000003"]
	if len(child.History) == 0 || child.History[len(child.History)-1].OperationID != close.OperationID {
		t.Fatal("cascade lost operation attribution")
	}
	replay, err := store.Apply(close)
	if err != nil {
		t.Fatal(err)
	}
	x, _ := json.Marshal(result)
	y, _ := json.Marshal(replay)
	if string(x) != string(y) || snap(t, store).Revision != after.Revision {
		t.Fatal("decision close retry repeated or changed its effects")
	}
}

func TestDecisionReceiptsRejectForgedInputsAndDefinitionEdits(t *testing.T) {
	store, _ := decisionFixture(t)
	apply(t, store, decisionRequest(t, store, "task.decide", "A"))
	snapshot := snap(t, store)
	find := submissionResults(func() []receipt {
		_, _, receipts, err := loadAuthority(context.Background(), store.path)
		if err != nil {
			t.Fatal(err)
		}
		return receipts
	}())
	decision := snapshot.Tasks["PROJ-000001"]
	copy := *decision.Decision
	copy.Question = "Changed after the operator's evaluation"
	decision.Decision = &copy
	snapshot.Tasks[decision.ID] = decision
	problems := dependencyReceiptProblems(snapshot, find)
	if !strings.Contains(problems[decision.ID], "recorded definition") {
		t.Fatalf("forged decision remained valid: %+v", problems)
	}
	request := decisionRequest(t, store, "task.decide", "unknown")
	rejects(t, store, request)
	request = decisionRequest(t, store, "task.decide", "B")
	request.ExpectedRevision = nil
	rejects(t, store, request)
}

func TestCancelledOrderingDoesNotSupplyAnImplementationArtifact(t *testing.T) {
	parent := Task{ID: "PROJ-000001", State: "cancelled"}
	child := Task{ID: "PROJ-000002", Dependencies: []string{parent.ID}}
	snapshot := Snapshot{Tasks: map[string]Task{parent.ID: parent, child.ID: child}}
	if reasons := DependencyReasons(snapshot, child); len(reasons) != 0 {
		t.Fatalf("retired ordering prerequisite blocked work: %v", reasons)
	}
	child.DependencyMilestones = map[string]string{parent.ID: "implementation_finished"}
	for _, role := range []string{"implementer", "verifier"} {
		if reasons := DependencyReasonsForRole(snapshot, child, role); len(reasons) == 0 {
			t.Fatalf("cancellation fabricated an artifact for %s", role)
		}
	}
}
