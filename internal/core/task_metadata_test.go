package core

import (
	"strings"
	"testing"
)

func TestMetadataRetainsAuthoredContractAndRequiresOriginalObservation(t *testing.T) {
	store, path := newStore(t)
	apply(t, store, Request{Action: "task.create", Task: &Task{ID: "PROJ-000001", Project: "DEMO", Title: "Task", Scope: "Scope", Steps: []string{"Work"}, AcceptanceCriteria: []string{"First", "Second"}, State: "ready"}})
	before := snap(t, store)
	status, notes, branch, worktree := "Progress\nNext step", "== Notes\nPreserve *formatting*", "feature/example", "/example/worktree"
	apply(t, store, Request{Action: "task.note", TaskID: "PROJ-000001", ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit,
		Metadata: &TaskMetadata{Status: &status, Notes: &notes, Branch: &branch, Worktree: &worktree, Criterion: &CriterionMark{Index: 0, Checked: true}}})
	after, err := ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	task := after.Tasks["PROJ-000001"]
	if task.Status != status || task.Notes != notes || !task.CheckedCriteria["0"] || task.Branch != branch || task.Worktree != worktree {
		t.Fatalf("metadata did not round trip: %+v", task)
	}
	if task.Submitted || task.Review == "passed" || task.Verification == "passed" {
		t.Fatal("metadata fabricated a verdict")
	}
	if AuthoredTaskDigest(task) != AuthoredTaskDigest(before.Tasks[task.ID]) {
		t.Fatal("progress note changed authored contract")
	}
	_, err = store.Apply(Request{OperationID: "stale-metadata", Action: "task.note", ExecutionKey: "human", TaskID: task.ID,
		ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Metadata: &TaskMetadata{Notes: &notes}})
	if err == nil {
		t.Fatal("stale metadata edit accepted")
	}
	current := snap(t, store)
	_, err = store.Apply(Request{OperationID: "bad-mark", Action: "task.note", ExecutionKey: "human", TaskID: task.ID,
		ExpectedRevision: &current.Revision, ExpectedCommit: current.AuthorityCommit, Metadata: &TaskMetadata{Criterion: &CriterionMark{Index: 2, Checked: true}}})
	if err == nil || !strings.Contains(err.Error(), "criterion") {
		t.Fatalf("out-of-range mark: %v", err)
	}
	clear := ""
	apply(t, store, Request{Action: "task.note", TaskID: task.ID, ExpectedRevision: &current.Revision, ExpectedCommit: current.AuthorityCommit, Metadata: &TaskMetadata{Status: &clear}})
	if task := snap(t, store).Tasks[task.ID]; task.Status != "" || task.Notes != notes {
		t.Fatal("clearing Status damaged Notes")
	}
}

func TestReturnToPlanningRequiresSupervisorAndReason(t *testing.T) {
	store, _ := newStore(t)
	apply(t, store, Request{Action: "task.create", Task: &Task{ID: "PROJ-000001", Project: "DEMO", Title: "Task", Scope: "Scope", AcceptanceCriteria: []string{"Checked"}, State: "ready"}})
	before := snap(t, store)
	apply(t, store, Request{Action: "task.defer", TaskID: "PROJ-000001", ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Revise the plan"})
	if snap(t, store).Tasks["PROJ-000001"].State != "planning" {
		t.Fatal("task did not return to planning")
	}
}
