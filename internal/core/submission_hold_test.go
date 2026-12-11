package core

import (
	"context"
	"testing"
)

func TestWithheldHandoffFencesUnpublishedAttempts(t *testing.T) {
	s, _ := newStore(t)
	const parent = "PROJ-000001"
	const middle = "PROJ-000002"
	const child = "PROJ-000003"
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"implementer", "verifier"}, ExpectedRevision: revision(t, s)})
	newTask(t, s, parent)
	ready(t, s, parent)
	claim(t, s, parent, "worker", "implementer")
	submit(t, s, parent)
	for _, edge := range []struct{ task, dep string }{{middle, parent}, {child, middle}} {
		task, dep := edge.task, edge.dep
		apply(t, s, Request{Action: "task.create", Task: &Task{ID: task, Project: "PROJ", Title: task, Scope: "Build from retained input", AcceptanceCriteria: []string{"Result checked"}, Dependencies: []string{dep}, DependencyMilestones: map[string]string{dep: "submitted"}}})
		ready(t, s, task)
		claim(t, s, task, "worker", "implementer")
		if task == middle {
			original := snap(t, s).Tasks[task].Claim.OperationID
			apply(t, s, Request{Action: "task.submit", TaskID: task, ExecutionKey: "worker", ExpectedClaim: original, Evidence: []Evidence{{Summary: "Retained middle generation"}}})
			settleFixture(t, s, task)
		}
	}
	proof := []Evidence{{Summary: "Recorded independent finding and the exact implementation"}}
	now := snap(t, s)
	original := now.Tasks[parent].SubmissionOrigin
	old := now.Tasks[child].Claim
	wait := Request{Action: "task.wait", ExecutionKey: "human", TaskID: parent, WaitGate: &WaitGate{Kind: "question", Value: "Does this finding invalidate the original work?", WithholdSubmission: true}, Reason: "Disputed completion", Evidence: proof, ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit}
	for _, modify := range []func(*Request){func(r *Request) { r.ExpectedCommit = "" }, func(r *Request) { r.Evidence = nil }, func(r *Request) { r.WaitGate.Kind = "resource" }} {
		bad := wait
		g := *wait.WaitGate
		bad.WaitGate = &g
		modify(&bad)
		rejects(t, s, bad)
	}
	held := apply(t, s, wait)
	now = snap(t, s)
	if !held.Task.Submitted || held.Task.SubmissionOrigin != original || ClaimDependencyProblem(now, now.Tasks[child]) == "" || len(DependencyReasonsForRole(now, now.Tasks[middle], "implementer")) == 0 {
		t.Fatal("hold lost custody or allowed dependent progress")
	}
	auth, _, receipts, err := loadAuthority(context.Background(), s.path)
	if err != nil {
		t.Fatal(err)
	}
	edited := auth.Snapshot.Tasks[parent]
	edited.WaitGate = nil
	if newDependencyAudit(auth.Snapshot).receiptProblem(edited, submissionResults(receipts)) == "" {
		t.Fatal("an edited task cleared its held receipt")
	}
	oldResult := Request{Action: "task.submit", ExecutionKey: "worker", TaskID: child, ExpectedClaim: old.OperationID, Evidence: proof}
	rejects(t, s, oldResult)
	answer := Request{Action: "task.answer", TaskID: parent, ExecutionKey: "human", GateID: held.OperationID, Reason: "Original work stands", Evidence: proof, ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit}
	bad := answer
	bad.GateID = "another-question"
	rejects(t, s, bad)
	bad = answer
	bad.ExpectedRevision = nil
	rejects(t, s, bad)
	apply(t, s, answer)
	now = snap(t, s)
	if now.Tasks[parent].SubmissionOrigin != original || now.Tasks[parent].Verification != "pending" || SubmissionDependencyProblem(now, now.Tasks[middle]) != "" || ClaimDependencyProblem(now, now.Tasks[child]) == "" {
		t.Fatal("restoration did not distinguish accepted handoff from interrupted attempt")
	}
	rejects(t, s, oldResult)
	apply(t, s, Request{Action: "task.release", TaskID: child, ExecutionKey: "worker", ExpectedClaim: old.OperationID, Reason: "Checkpoint interrupted attempt"})
	settleFixture(t, s, child)
	resume := apply(t, s, Request{Action: "task.resume", TaskID: child, ExecutionKey: "worker", Role: "implementer"})
	if resume.Task.Claim.SessionID != old.SessionID || resume.OperationID == old.OperationID {
		t.Fatal("resume lost original conversation or reused interrupted attempt")
	}
	oldResult.ExpectedClaim = resume.OperationID
	apply(t, s, oldResult)
	ordinary := apply(t, s, Request{Action: "task.wait", ExecutionKey: "human", TaskID: parent, WaitGate: &WaitGate{Kind: "question", Value: "Timing of verifier availability?"}})
	now = snap(t, s)
	if reason := DependencyReasonForRole(now, now.Tasks[middle], parent, "implementer"); reason != "" {
		t.Fatal("ordinary question withheld its implementation", reason)
	}
	apply(t, s, Request{Action: "task.answer", ExecutionKey: "human", TaskID: parent, GateID: ordinary.OperationID, Reason: "Tomorrow"})
	now = snap(t, s)
	wait.ExpectedRevision = &now.Revision
	wait.ExpectedCommit = now.AuthorityCommit
	held = apply(t, s, wait)
	now = snap(t, s)
	middleWait := wait
	middleWait.TaskID = middle
	middleWait.ExpectedRevision, middleWait.ExpectedCommit = &now.Revision, now.AuthorityCommit
	middleHeld := apply(t, s, middleWait)
	now = snap(t, s)
	apply(t, s, Request{Action: "task.rework", ExecutionKey: "human", TaskID: parent, GateID: held.OperationID, ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit, Reason: "Finding confirms an actual correction", Evidence: proof})
	now = snap(t, s)
	apply(t, s, Request{Action: "task.withdraw", ExecutionKey: "human", TaskID: middle, GateID: middleHeld.OperationID, ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit, Reason: "Middle finding withdrawn", Evidence: proof})
	now = snap(t, s)
	if now.Tasks[parent].Submitted || now.Tasks[parent].SubmissionOrigin != "" || SubmissionDependencyProblem(now, now.Tasks[middle]) == "" || SubmissionDependencyProblem(now, now.Tasks[child]) == "" {
		t.Fatal("withdrawing a different hold restored a superseded upstream generation")
	}
}

func TestSupervisorDisposesExactTimedDispatchRetry(t *testing.T) {
	s, _ := newStore(t)
	const id = "PROJ-000001"
	newTask(t, s, id)
	ready(t, s, id)
	const future = "2099-12-01T10:00:00Z"
	timer := apply(t, s, Request{Action: "task.wait", ExecutionKey: "human", TaskID: id, WaitGate: &WaitGate{Kind: "resource", Value: "implementer"}, RetryAt: future})
	now := snap(t, s)
	request := Request{Action: "task.wait", ExecutionKey: "human", TaskID: id, GateID: timer.OperationID, WaitGate: &WaitGate{Kind: "question", Value: "Which retained cleanup is required?"}, ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit, Reason: "Scoped worker release supersedes retry", Evidence: []Evidence{{Summary: "Original release and retained cleanup request"}}}
	for _, mutate := range []func(*Request){func(r *Request) { r.GateID = "stale" }, func(r *Request) { r.ExpectedCommit = "" }, func(r *Request) { r.Evidence = nil }, func(r *Request) { r.RetryAt = future }} {
		bad := request
		mutate(&bad)
		rejects(t, s, bad)
	}
	rejects(t, s, Request{Action: "task.resolve", ExecutionKey: "worker", TaskID: id, GateID: timer.OperationID, Role: "implementer"})
	question := apply(t, s, request)
	event := question.Task.History[len(question.Task.History)-1]
	if event.ReplacedGate == nil || event.ReplacedGate.ID != timer.OperationID || event.WaitGate == nil || event.WaitGate.ID != question.OperationID ||
		question.Task.State != "waiting" || question.Task.RetryAt != "" || question.Task.Claim != nil {
		t.Fatal("replacement did not record both gates in one waiting transaction")
	}
	rejects(t, s, Request{Action: "task.resolve", ExecutionKey: "worker", TaskID: id, GateID: timer.OperationID, Role: "implementer"})
	apply(t, s, Request{Action: "task.answer", ExecutionKey: "human", TaskID: id, GateID: question.OperationID, Reason: "Cleanup resolved"})
	timer = apply(t, s, Request{Action: "task.wait", ExecutionKey: "human", TaskID: id, WaitGate: &WaitGate{Kind: "resource", Value: "verifier"}, RetryAt: future})
	now = snap(t, s)
	withdraw := Request{Action: "task.withdraw", ExecutionKey: "human", TaskID: id, GateID: timer.OperationID, ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit, Reason: "Original export recovered", Evidence: request.Evidence}
	retired := apply(t, s, withdraw)
	if retired.Task.State != "ready" || retired.Task.WaitGate != nil || retired.Task.RetryAt != "" || retired.Task.Claim != nil {
		t.Fatal("retiring a timer must only return unclaimed work to ordinary admission")
	}
	physical := apply(t, s, Request{Action: "task.wait", ExecutionKey: "human", TaskID: id, WaitGate: &WaitGate{Kind: "resource", Value: "device"}, RetryAt: future})
	now = snap(t, s)
	for _, bad := range []Request{request, withdraw} {
		bad.GateID, bad.ExpectedRevision, bad.ExpectedCommit = physical.OperationID, &now.Revision, now.AuthorityCommit
		rejects(t, s, bad)
	}
}
