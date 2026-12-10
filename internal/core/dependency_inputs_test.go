package core

import (
	"strings"
	"testing"
)

func TestImplementationFinishedDependencyUsesPublishedInputs(t *testing.T) {
	s, _ := newStore(t)
	const parent, child, grandchild = "PROJ-0001A0", "PROJ-0001B0", "PROJ-0001C0"
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"implementer", "verifier"}, ExpectedRevision: revision(t, s)})
	newTask(t, s, parent)
	ready(t, s, parent)
	for _, edge := range []struct{ child, parent string }{{child, parent}, {grandchild, child}} {
		apply(t, s, Request{Action: "task.create", Task: &Task{ID: edge.child, Project: "PROJ", Title: edge.child, State: "ready", Scope: "Use the submitted fixture", AcceptanceCriteria: []string{"Fixture checks pass"}, Dependencies: []string{edge.parent}, DependencyMilestones: map[string]string{edge.parent: "implementation_finished"}}})
		ready(t, s, edge.child)
	}
	output := &OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}
	evidence := []Evidence{{Summary: "Checked the fixture and its digest"}}
	claim(t, s, parent, "worker", "implementer")
	submit(t, s, parent)
	now := snap(t, s)
	if len(Eligibility(now, now.Tasks[child])) == 0 {
		t.Fatal("unbound submission released early edge")
	}
	attach := Request{Action: "task.output", TaskID: parent, ExecutionKey: "human", ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit, Reason: "Published the submitted fixture", Evidence: evidence, Output: output}
	apply(t, s, attach)
	now = snap(t, s)
	if len(Eligibility(now, now.Tasks[child])) != 0 || len(DependencyReasonsForRole(now, now.Tasks[child], "verifier")) == 0 {
		t.Fatal("early handoff opened wrong roles")
	}
	attach.ExpectedRevision, attach.ExpectedCommit = &now.Revision, now.AuthorityCommit
	attach.Output = &OutputReference{Kind: "sha256", Value: strings.Repeat("b", 64)}
	rejects(t, s, attach)
	claim(t, s, child, "other", "implementer")
	now = snap(t, s)
	active := now.Tasks[child].Claim
	childSubmit := Request{Action: "task.submit", TaskID: child, ExecutionKey: "other", ExpectedClaim: active.OperationID, Evidence: evidence, Output: output}
	claim(t, s, parent, "checker", "verifier")
	apply(t, s, Request{Action: "task.verify", ExecutionKey: "checker", TaskID: parent, Outcome: "passed", Evidence: evidence})
	settleFixture(t, s, parent)
	apply(t, s, Request{Action: "task.complete", TaskID: parent})
	now = snap(t, s)
	if problem := ClaimDependencyProblem(now, now.Tasks[child]); problem != "" {
		t.Fatal(problem)
	}
	apply(t, s, childSubmit)
	claim(t, s, grandchild, "other", "implementer")
	claim(t, s, child, "checker", "verifier")
	now = snap(t, s)
	check := Request{Action: "task.verify", ExecutionKey: "checker", TaskID: child, Outcome: "passed", ExpectedClaim: now.Tasks[child].Claim.OperationID, Evidence: evidence}
	apply(t, s, Request{Action: "task.reopen", TaskID: parent, Reason: "Replace prerequisite"})
	ready(t, s, parent)
	claim(t, s, parent, "worker", "implementer")
	apply(t, s, Request{Action: "task.submit", TaskID: parent, ExecutionKey: "worker", Output: output, Evidence: evidence})
	claim(t, s, parent, "checker", "verifier")
	apply(t, s, Request{Action: "task.verify", TaskID: parent, ExecutionKey: "checker", Outcome: "passed", Evidence: evidence})
	settleFixture(t, s, parent)
	apply(t, s, Request{Action: "task.complete", TaskID: parent})
	now = snap(t, s)
	if ClaimDependencyProblem(now, now.Tasks[child]) == "" || ClaimDependencyProblem(now, now.Tasks[grandchild]) == "" {
		t.Fatal("replacement between scans escaped the transitive fence")
	}
	rejects(t, s, check)
	check.Outcome = "failed"
	rejects(t, s, check)
	g := now.Tasks[grandchild]
	rejects(t, s, Request{Action: "task.submit", TaskID: grandchild, ExecutionKey: "other", ExpectedClaim: g.Claim.OperationID, Evidence: evidence})
	apply(t, s, Request{Action: "task.release", TaskID: child, ExecutionKey: "checker", Reason: "Checkpoint for reconciliation"})
	settleFixture(t, s, child)
	now = snap(t, s)
	original := now.Tasks[child]
	result := apply(t, s, Request{Action: "task.reverify", TaskID: child, Reason: "Test the retained output on revised inputs", ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit, Evidence: evidence}).Task
	if result.SubmissionOrigin != original.SubmissionOrigin || !sameOutput(result.Output, original.Output) {
		t.Fatal("reverification discarded the implementation")
	}
	next := apply(t, s, Request{Action: "task.resume", Role: "verifier", TaskID: child, ExecutionKey: "checker"}).Task.Claim
	rejects(t, s, check)
	check.ExpectedClaim, check.Outcome = next.OperationID, "passed"
	apply(t, s, check)
	now = snap(t, s)
	if now.Tasks[child].VerificationFailures != 0 || ClaimDependencyProblem(now, now.Tasks[grandchild]) == "" {
		t.Fatal("old result accepted after reconcile")
	}
}

func TestRoleSessionBindingsSurviveAlternatingRoles(t *testing.T) {
	task := Task{Sessions: map[string]string{"agent": "last"}, RoleSessions: map[string]map[string]string{"implementer": {"agent": "implementation"}, "verifier": {"agent": "verification"}}}
	if RetainedTaskSession(task, "agent", "implementer") != "implementation" || RetainedTaskSession(task, "agent", "verifier") != "verification" {
		t.Fatal("roles share the last session")
	}
	delete(task.RoleSessions, "implementer")
	if RetainedTaskSession(task, "agent", "implementer") != "" {
		t.Fatal("role inherited another conversation")
	}
	task.RoleSessions = nil
	if RetainedTaskSession(task, "agent", "implementer") != "last" {
		t.Fatal("legacy continuation missing")
	}
}

func TestPendingEarlySubmissionWaitsWithoutBecomingStale(t *testing.T) {
	output := &OutputReference{Kind: "git_commit", Value: strings.Repeat("a", 40)}
	parent := Task{ID: "up", Submitted: true, State: "ready", SubmissionOrigin: "submit-up", Output: output, Verification: "pending"}
	child := Task{ID: "down", Submitted: true, State: "ready", SubmissionOrigin: "submit-down", Dependencies: []string{parent.ID}, DependencyMilestones: map[string]string{parent.ID: "implementation_finished"}, Verification: "pending"}
	s := Snapshot{Tasks: map[string]Task{parent.ID: parent, child.ID: child}}
	child.DependencyInputs = newDependencyAudit(s).inputs(child)
	s.Tasks[child.ID] = child
	if reason := SubmissionDependencyProblem(s, child); reason != "" {
		t.Fatal(reason)
	}
	if reason := newDependencyAudit(s).decisionReason(child); reason == "" {
		t.Fatal("pending parent released closure")
	}
	parent.State = "done"
	s.Tasks[parent.ID] = parent
	if reason := newDependencyAudit(s).decisionReason(child); reason != "" {
		t.Fatal(reason)
	}
	parent.SubmissionOrigin = "replacement"
	s.Tasks[parent.ID] = parent
	child.ReverificationInputs = newDependencyAudit(s).inputs(child)
	if reason := newDependencyAudit(s).verificationReason(child); reason != "" {
		t.Fatal(reason)
	}
	if reason := newDependencyAudit(s).decisionReason(child); reason == "" {
		t.Fatal("reverification request alone released closure")
	}
}

func TestOutputProofRejectsCanonicalEdits(t *testing.T) {
	e := Event{OperationID: "submit", Action: "task.submit", TaskID: "T", ExecutionKey: "a", Revision: 1}
	output := &OutputReference{Kind: "sha256", Value: strings.Repeat("d", 64)}
	task := Task{ID: "T", State: "ready", Submitted: true, SubmissionOrigin: e.OperationID, History: []Event{e}, Scope: "Original", Output: output}
	s := Snapshot{Revision: 1, StoreID: "example", History: []Event{e}, Tasks: map[string]Task{"T": task}}
	find := func(id string) (Result, bool) {
		return Result{OperationID: id, Action: e.Action, Revision: 1, StoreID: s.StoreID, Task: &task}, id == e.OperationID
	}
	expected := newDependencyAudit(s)
	if reason := expected.receiptProblem(task, find); reason != "" {
		t.Fatal(reason)
	}
	for _, modify := range []func(*Task){
		func(t *Task) { t.Output = &OutputReference{Kind: "sha256", Value: strings.Repeat("e", 64)} },
		func(t *Task) { t.Output = nil; t.SubmissionOrigin = "" },
		func(t *Task) { t.SubmissionOrigin = "borrowed" },
		func(t *Task) { t.Scope = "Modified" },
	} {
		copy := task
		modify(&copy)
		if reason := expected.receiptProblem(copy, find); reason == "" {
			t.Fatal("edited task was accepted against the original receipt")
		}
	}
}
