package core

import "testing"

func TestAcceptanceReleaseRetainsCustodyUntilSettlement(t *testing.T) {
	s, _ := newStore(t)
	const first, second = "PROJ-005501", "PROJ-005502"
	observation := snap(t, s)
	apply(t, s, Request{Action: "resource.define", Resource: &Resource{Name: "shared-device", Capacity: 1}, ExpectedRevision: &observation.Revision, ExpectedCommit: observation.AuthorityCommit, Reason: "Fixture device"})
	for _, id := range []string{first, second} {
		apply(t, s, Request{Action: "task.create", Task: &Task{ID: id, Title: id, Scope: "Use the fixture device", AcceptanceCriteria: []string{"Device result checked"}, RequiredResources: []string{"shared-device"}}})
		ready(t, s, id)
	}
	claim(t, s, first, "worker", "implementer")
	owned := snap(t, s).Tasks[first].Claim
	released := apply(t, s, Request{Action: "task.release", TaskID: first, ExecutionKey: "worker", ExpectedClaim: owned.OperationID, Reason: "Yielding execution"})
	if released.Task.Claim == nil || !released.Task.Claim.Yielded || released.Task.Claim.OperationID != owned.OperationID {
		t.Fatal("release erased unsettled execution custody")
	}
	rejects(t, s, Request{Action: "task.claim", TaskID: second, Role: "implementer", SessionID: "competing", ExecutionKey: "other"})
	rejects(t, s, Request{Action: "task.resume", TaskID: first, Role: "implementer", ExecutionKey: "worker"})
	apply(t, s, Request{Action: "task.settle", TaskID: first, ExpectedClaim: owned.OperationID, Reason: "Fixture execution and cleanup confirmed stopped"})
	claim(t, s, second, "other", "implementer")
	if snap(t, s).Tasks[second].Claim == nil {
		t.Fatal("confirmed settlement did not release physical capacity")
	}
}
