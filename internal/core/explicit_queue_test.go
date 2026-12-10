package core

import "testing"

func TestAutomaticRefillCannotPublishQueueMembership(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-008001")
	apply(t, s, Request{Action: "task.planned", TaskID: "PROJ-008001"})
	before := snap(t, s)
	_, err := s.Apply(Request{Action: "queue.refill", Schedule: true, OperationID: "unsupported-refill", ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "A scan cannot schedule work"})
	if err == nil {
		t.Fatal("automatic refill accepted")
	}
	after := snap(t, s)
	if after.AuthorityCommit != before.AuthorityCommit || len(QueueTaskIDs(after)) != 0 {
		t.Fatal("unsupported operation published queue membership", path)
	}
}
