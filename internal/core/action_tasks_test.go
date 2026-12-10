package core

import "testing"

func TestManualActionPerformanceChecksAndWaiver(t *testing.T) {
	store, path := newStore(t)
	apply(t, store, Request{Action: "task.create", Task: &Task{ID: "PROJ-000001", Project: "PROJ", Title: "Perform operation", Scope: "Carry out the defined operation", AcceptanceCriteria: []string{"Operation checked"}, State: "ready", Action: &ActionTask{Check: "synthetic-check"}}})
	apply(t, store, Request{Action: "task.planned", TaskID: "PROJ-000001"})
	snapshot := snap(t, store)
	if len(Eligibility(snapshot, snapshot.Tasks["PROJ-000001"])) == 0 {
		t.Fatal("manual action dispatched to implementation worker")
	}
	request := func(action string) Request {
		s := snap(t, store)
		return Request{Action: action, TaskID: "PROJ-000001", ExpectedRevision: &s.Revision, ExpectedCommit: s.AuthorityCommit, Reason: "Observed the operation", Evidence: []Evidence{{Summary: "Retained check evidence", Reference: "synthetic/result"}}}
	}
	performed := apply(t, store, request("task.perform"))
	if !performed.Task.Action.Performed || performed.Task.Action.CheckStatus != "pending" || performed.Task.State != "ready" {
		t.Fatalf("performance bypassed check: %+v", performed.Task)
	}
	rejects(t, store, Request{Action: "task.complete", TaskID: "PROJ-000001"})
	bad := request("task.action.check")
	bad.CheckName, bad.Outcome = "other-check", "passed"
	rejects(t, store, bad)
	failed := request("task.action.check")
	failed.CheckName, failed.Outcome = "synthetic-check", "failed"
	apply(t, store, failed)
	rejects(t, store, Request{Action: "task.complete", TaskID: "PROJ-000001"})
	passed := request("task.action.check")
	passed.CheckName, passed.Outcome = "synthetic-check", "passed"
	apply(t, store, passed)
	before := snap(t, store)
	if len(before.TaskProblems) != 0 {
		t.Fatalf("manual action receipt not retained: %+v", before.TaskProblems)
	}
	apply(t, store, Request{Action: "task.complete", TaskID: "PROJ-000001"})
	final, err := ReadSnapshot(path)
	if err != nil || final.Tasks["PROJ-000001"].State != "done" {
		t.Fatalf("manual completion: %v", err)
	}
	apply(t, store, Request{Action: "task.reopen", TaskID: "PROJ-000001", Reason: "Repeat the operation"})
	ready(t, store, "PROJ-000001")
	apply(t, store, request("task.perform"))
	waived := apply(t, store, request("task.action.waive"))
	if waived.Task.Action.CheckStatus != "waived" || waived.Task.Verification == "passed" {
		t.Fatal("waiver fabricated a passing check")
	}
	apply(t, store, Request{Action: "task.complete", TaskID: "PROJ-000001"})
}

func TestManualActionWithoutCheckClosesOnExplicitPerformance(t *testing.T) {
	store, _ := newStore(t)
	apply(t, store, Request{Action: "task.create", Task: &Task{ID: "PROJ-000001", Project: "PROJ", Title: "Manual operation", Scope: "Perform it", AcceptanceCriteria: []string{"Performed"}, State: "ready", Action: &ActionTask{}}})
	snapshot := snap(t, store)
	result := apply(t, store, Request{Action: "task.perform", TaskID: "PROJ-000001", ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit, Reason: "Performed", Evidence: []Evidence{{Summary: "Operator observation"}}})
	if result.Task.State != "done" || result.Task.Action.CheckStatus != "" || result.Task.Verification == "passed" {
		t.Fatal("manual close fabricated an automated check")
	}
}
