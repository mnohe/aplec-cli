package core

import (
	"reflect"
	"testing"
)

func TestTaskResourcesSelectCurrentRoleAndImplementationStep(t *testing.T) {
	task := Task{RequiredResources: []string{"shared"}, RoleResources: map[string][]string{
		"implementer": {"build-host"}, "verifier": {"test-device", "shared"},
	}, Steps: []string{"build", "inspect"}, StepResources: map[string][]string{"1": {"camera"}}, CurrentStep: 1}
	if got := TaskResources(task); !reflect.DeepEqual(got, []string{"shared", "build-host", "camera"}) {
		t.Fatalf("implementation resource set: %v", got)
	}
	task.Submitted = true
	if got := TaskResources(task); !reflect.DeepEqual(got, []string{"shared", "test-device"}) {
		t.Fatalf("verification inherited implementation-only resources: %v", got)
	}
	task.RoleResources["typo"] = []string{"host"}
	if validateTaskResources(task) == nil {
		t.Fatal("unknown execution role accepted")
	}
}

func TestVerificationResourceEditPreservesSubmissionAndClaimSafety(t *testing.T) {
	store, _ := newStore(t)
	apply(t, store, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"impl", "verify"}, ExpectedRevision: revision(t, store)})
	const id = "PROJ-008000"
	task := Task{ID: id, Project: "PROJ", Title: "Inspect output", Scope: "Produce a checked file", State: "ready", Steps: []string{"Write file"}, AcceptanceCriteria: []string{"File opens"}, RoleResources: map[string][]string{"implementer": {"build-host"}, "verifier": {"device-old"}}}
	apply(t, store, Request{Action: "task.create", Task: &task})
	claim(t, store, id, "worker", "implementer")
	submit(t, store, id)
	before := snap(t, store)
	digest := AuthoredTaskDigest(before.Tasks[id])
	edit := Request{Action: "task.resources", TaskID: id, RoleResources: map[string][]string{"implementer": {"build-host"}, "verifier": {"device-new"}}, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Verification moved to another device", OperationID: "move-verification-device"}
	stale := edit
	stale.ExpectedCommit = "unobserved"
	rejects(t, store, stale)
	result := apply(t, store, edit)
	if !result.Task.Submitted || result.Task.Verification != "pending" || AuthoredTaskDigest(*result.Task) != digest {
		t.Fatal("verification scheduling edit invalidated the submitted implementation")
	}
	if replay := apply(t, store, edit); replay.Revision != result.Revision {
		t.Fatal("exact resource edit retry created another event")
	}
	claim(t, store, id, "checker", "verifier")
	active := snap(t, store)
	unsafe := edit
	unsafe.OperationID = "change-active-lease"
	unsafe.ExpectedCommit, unsafe.ExpectedRevision = active.AuthorityCommit, &active.Revision
	unsafe.RoleResources = map[string][]string{"implementer": {"build-host"}, "verifier": {"another-device"}}
	rejects(t, store, unsafe)
	apply(t, store, Request{Action: "task.verify", ExecutionKey: "checker", TaskID: id, Outcome: "passed", Evidence: []Evidence{{Summary: "Checked the submitted file"}}})
	settleFixture(t, store, id)
	if complete := apply(t, store, Request{Action: "task.complete", TaskID: id}); complete.Task.State != "done" {
		t.Fatal("submission receipt stopped matching after verification resource edit")
	}
}

func TestRoleResourceContentAndVerifierRequestLifetime(t *testing.T) {
	store, _ := newStore(t)
	apply(t, store, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"impl", "verify"}, ExpectedRevision: revision(t, store)})
	const id = "PROJ-008001"
	newTask(t, store, id)
	ready(t, store, id)
	claim(t, store, id, "worker", "implementer")
	submit(t, store, id)
	before := snap(t, store)
	rejects(t, store, Request{Action: "task.resources", TaskID: id, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Change implementation execution", RoleResources: map[string][]string{"implementer": {"new-build-host"}}})
	claim(t, store, id, "checker", "verifier")
	wait := apply(t, store, Request{Action: "task.wait", ExecutionKey: "checker", TaskID: id, WaitGate: &WaitGate{Kind: "resource", Value: "camera"}})
	settleFixture(t, store, id)
	apply(t, store, Request{Action: "task.resume", ExecutionKey: "checker", TaskID: id, GateID: wait.Task.WaitGate.ID, Role: "verifier"})
	failed := apply(t, store, Request{Action: "task.verify", ExecutionKey: "checker", TaskID: id, Outcome: "failed", Evidence: []Evidence{{Summary: "File could not be opened"}}})
	if failed.Task.Submitted || contains(TaskResources(*failed.Task), "camera") {
		t.Fatal("verification-only requested lease leaked into the next implementation")
	}
}

func TestRoleResourceEditPreservesCurrentResourceGate(t *testing.T) {
	store, _ := newStore(t)
	const id = "PROJ-008002"
	task := Task{
		ID: id, Project: "PROJ", Title: "Inspect output", Scope: "Use a checked fixture",
		State: "ready", Steps: []string{"Inspect"}, AcceptanceCriteria: []string{"Fixture checked"},
		RoleResources: map[string][]string{"implementer": {"original-device"}},
	}
	apply(t, store, Request{Action: "task.create", Task: &task})
	apply(t, store, Request{Action: "task.planned", TaskID: id})
	wait := apply(t, store, Request{Action: "task.wait", TaskID: id, WaitGate: &WaitGate{Kind: "resource", Value: "original-device"}})
	observed := snap(t, store)
	edit := Request{
		Action: "task.resources", TaskID: id, ExpectedRevision: &observed.Revision, ExpectedCommit: observed.AuthorityCommit,
		RoleResources: map[string][]string{"implementer": {"new-device"}}, Reason: "Change implementation device",
	}
	rejects(t, store, edit)
	after := snap(t, store).Tasks[id]
	if after.WaitGate == nil || after.WaitGate.ID != wait.Task.WaitGate.ID || !contains(TaskResources(after), "original-device") {
		t.Fatal("rejected role change modified the named-resource wait")
	}
	replacement := after
	replacement.RoleResources = edit.RoleResources
	rejects(t, store, Request{
		Action: "task.update", Task: &replacement, ExpectedRevision: edit.ExpectedRevision, ExpectedCommit: edit.ExpectedCommit,
	})
	edit.RoleResources["verifier"] = []string{"other-device"}
	edit.RoleResources["implementer"] = []string{"original-device"}
	result := apply(t, store, edit)
	if result.Task.WaitGate == nil || result.Task.WaitGate.ID != wait.Task.WaitGate.ID {
		t.Fatal("unrelated role edit replaced the current gate")
	}
}
