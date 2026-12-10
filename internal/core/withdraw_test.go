package core

import "testing"

func TestQuestionWithdrawalPreservesVerdictsAndBindsTheExactGate(t *testing.T) {
	store, _ := newStore(t)
	const id = "PROJ-009100"
	newTask(t, store, id)
	ready(t, store, id)
	claim(t, store, id, "worker", "implementer")
	asked := apply(t, store, Request{Action: "task.wait", TaskID: id, ExecutionKey: "worker", WaitGate: &WaitGate{Kind: "question", Value: "Is another preparatory approval required?"}})
	settleFixture(t, store, id)
	before := snap(t, store)
	withdraw := Request{Action: "task.withdraw", TaskID: id, GateID: asked.Task.WaitGate.ID, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, OperationID: "withdraw-obsolete-question", Reason: "Owner withdrew this prerequisite; bounded preparation remains authorized", Evidence: []Evidence{{Summary: "Recorded owner correction", Reference: "retained-owner-correction"}}}
	staleObservation := withdraw
	staleObservation.ExpectedCommit = "unobserved"
	rejects(t, store, staleObservation)
	missingEvidence := withdraw
	missingEvidence.Evidence = nil
	rejects(t, store, missingEvidence)
	result := apply(t, store, withdraw)
	if result.Task.State != "ready" || result.Task.WaitGate != nil || result.Task.Verification != "" || result.Task.Review != "" || result.Task.Submitted {
		t.Fatal("withdrawal invented a submission, verdict, or outstanding gate")
	}
	event := result.Task.History[len(result.Task.History)-1]
	if event.Action != "task.withdraw" || event.WaitGate == nil || event.WaitGate.ID != asked.Task.WaitGate.ID {
		t.Fatal("withdrawal history lost the exact retired question")
	}
	claim(t, store, id, "worker", "implementer")
	next := apply(t, store, Request{Action: "task.wait", TaskID: id, ExecutionKey: "worker", WaitGate: &WaitGate{Kind: "question", Value: "Which release bounds apply?"}})
	if replay := apply(t, store, withdraw); replay.Revision != result.Revision {
		t.Fatal("withdrawal retry created another event")
	}
	if current := snap(t, store).Tasks[id]; current.WaitGate.ID != next.Task.WaitGate.ID {
		t.Fatal("old withdrawal cleared the new question")
	}
	stale := withdraw
	stale.OperationID = "late-obsolete-withdrawal"
	current := snap(t, store)
	stale.ExpectedCommit = current.AuthorityCommit
	stale.ExpectedRevision = &current.Revision
	rejects(t, store, stale)
}
