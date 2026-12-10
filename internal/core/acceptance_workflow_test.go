package core

import (
	"slices"
	"sync"
	"testing"
	"time"
)

func TestAcceptanceWorkflowPriorityAndOwnedAttempt(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	const parent, child, independent = "PROJ-000085", "PROJ-000086", "PROJ-000087"
	newTask(t, s, parent)
	newTask(t, s, child, parent)
	newTask(t, s, independent)
	for _, id := range []string{parent, child, independent} {
		apply(t, s, Request{Action: "task.planned", TaskID: id})
		apply(t, s, Request{Action: "queue.add", TaskID: id})
	}
	moves := []struct {
		request Request
		want    []string
	}{
		{Request{TaskID: child, First: true}, []string{child, parent, independent}},
		{Request{TaskID: parent, Last: true}, []string{child, independent, parent}},
		{Request{TaskID: parent, Before: independent}, []string{child, parent, independent}},
		{Request{TaskID: parent, After: independent}, []string{child, independent, parent}},
	}
	for _, move := range moves {
		move.request.Action = "queue.move"
		apply(t, s, move.request)
		if !slices.Equal(QueueTaskIDs(snap(t, s)), move.want) {
			t.Fatal("explicit priority was replaced with dependency order")
		}
	}
	for _, bad := range []Request{{TaskID: parent, Before: parent}, {TaskID: parent, After: "PROJ-00FFFF"}, {TaskID: parent, First: true, Last: true}} {
		bad.Action = "queue.move"
		rejects(t, s, bad)
	}
	claim(t, s, parent, "worker", "implementer")
	owned := snap(t, s).Tasks[parent].Claim
	apply(t, s, Request{Action: "queue.move", TaskID: parent, First: true})
	after := snap(t, s)
	if after.Tasks[parent].Claim == nil || after.Tasks[parent].Claim.OperationID != owned.OperationID || after.Tasks[parent].Claim.Retired {
		t.Fatal("priority movement pre-empted an active attempt")
	}
	apply(t, s, Request{Action: "queue.remove", TaskID: parent})
	after = snap(t, s)
	if QueuePosition(after, child) == 0 || after.Tasks[child].ExecutionState != "blocked" {
		t.Fatal("removing a prerequisite removed its dependent or forgot its requirements")
	}
}

func TestAcceptanceExplicitWorkflowAdmission(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	const incomplete, ready = "PROJ-000081", "PROJ-000082"
	apply(t, s, Request{Action: "task.create", Task: &Task{ID: incomplete, Project: "PROJ", Title: "Not yet specified"}})
	initial := snap(t, s).Tasks[incomplete]
	if initial.SpecificationState != "" || initial.ExecutionState != "" || initial.Outcome != "" || SpecificationStatus(snap(t, s), initial) != "planning" {
		t.Fatal("missing defaults did not mean planning, unqueued and unfinished")
	}
	rejects(t, s, Request{Action: "queue.add", TaskID: incomplete})
	rejects(t, s, Request{Action: "task.planned", TaskID: incomplete})
	newTask(t, s, ready)
	apply(t, s, Request{Action: "task.planned", TaskID: ready})
	if QueuePosition(snap(t, s), ready) != 0 {
		t.Fatal("planning completion implicitly admitted execution")
	}
	apply(t, s, Request{Action: "queue.add", TaskID: ready})
	apply(t, s, Request{Action: "queue.add", TaskID: ready})
	if v := snap(t, s); len(QueueTaskIDs(v)) != 1 || QueuePosition(v, ready) != 1 {
		t.Fatal("repeated explicit admission duplicated or reordered work")
	}
	apply(t, s, Request{Action: "task.cancel", TaskID: ready, Reason: "No longer pursue the fixture"})
	cancelled := snap(t, s)
	if cancelled.Tasks[ready].Outcome != "cancelled" || cancelled.Tasks[ready].Claim != nil || QueuePosition(cancelled, ready) != 0 {
		t.Fatal("pending cancellation retained dispatch intent, fabricated a claim or lost its outcome")
	}
	rejects(t, s, Request{Action: "queue.add", TaskID: ready})
}

func TestAcceptanceIndependentAvailabilityAndQuestion(t *testing.T) {
	for _, resourceFirst := range []bool{false, true} {
		t.Run(map[bool]string{true: "resource_first", false: "answer_first"}[resourceFirst], func(t *testing.T) {
			s, _ := newStore(t)
			migrateWorkflow(t, s)
			v := snap(t, s)
			apply(t, s, Request{Action: "resource.define", Resource: &Resource{Name: "login", Capacity: 1, RequiresObservation: true},
				ExpectedRevision: &v.Revision, ExpectedCommit: v.AuthorityCommit, Reason: "Fixture availability"})
			observe := func(available bool) {
				t.Helper()
				v := snap(t, s)
				now := time.Now().UTC()
				apply(t, s, Request{Action: "resource.observe", Resource: &Resource{Name: "login", Observation: &ResourceObservation{
					Available: available, NeedsAttention: !available, Reason: "Sign-in fixture", At: now.Format(time.RFC3339Nano),
					ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano), Evidence: []Evidence{{Summary: "Observed configured availability"}}}},
					ExpectedRevision: &v.Revision, ExpectedCommit: v.AuthorityCommit, Reason: "Availability observation"})
			}
			observe(false)
			const id = "PROJ-000083"
			apply(t, s, Request{Action: "task.create", Task: &Task{ID: id, Project: "PROJ", Title: "Two independent prerequisites",
				Scope: "Return the agreed result", AcceptanceCriteria: []string{"Checked result"}, SpecificationState: "planned",
				AdmissionResources: map[string][]string{"implementer": {"login"}},
				Blockers:           []Blocker{{ID: "approval", Kind: "question", Reason: "Which result?", NeedsAttention: true}}}})
			apply(t, s, Request{Action: "queue.add", TaskID: id})
			before := snap(t, s)
			if blockers := TaskBlockers(before, before.Tasks[id]); len(blockers) != 2 || !blockers[0].NeedsAttention || !blockers[1].NeedsAttention {
				t.Fatalf("coexisting intervention prerequisites were concealed: %+v", blockers)
			}
			answer := func() {
				apply(t, s, Request{Action: "task.answer", TaskID: id, GateID: "approval", Reason: "The agreed result"})
			}
			if resourceFirst {
				observe(true)
			} else {
				answer()
			}
			middle := snap(t, s)
			if len(TaskBlockers(middle, middle.Tasks[id])) != 1 || middle.Tasks[id].ExecutionState != "blocked" {
				t.Fatal("resolving one prerequisite resolved the other")
			}
			if resourceFirst {
				answer()
			} else {
				observe(true)
			}
			final := snap(t, s)
			if len(TaskBlockers(final, final.Tasks[id])) != 0 || QueuePosition(final, id) != 1 || final.Tasks[id].ExecutionState != "ready" {
				t.Fatal("independent resolution changed admission or left a phantom prerequisite")
			}
			apply(t, s, Request{Action: "queue.remove", TaskID: id})
			if v := snap(t, s); v.Tasks[id].ExecutionState != "" || QueuePosition(v, id) != 0 {
				t.Fatal("availability implied queue admission")
			}
		})
	}
}

func TestAcceptanceCompletionCancellationRaceAndReopen(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	apply(t, s, Request{Action: "policy.set", ExpectedRevision: revision(t, s), Policy: &Policy{Verification: Bool(false)}})
	const id = "PROJ-000084"
	newTask(t, s, id)
	apply(t, s, Request{Action: "task.planned", TaskID: id})
	apply(t, s, Request{Action: "queue.add", TaskID: id})
	claim(t, s, id, "worker", "implementer")
	apply(t, s, Request{Action: "task.submit", TaskID: id, ExecutionKey: "worker", Evidence: []Evidence{{Summary: "Retained fixture outcome"}}})
	claim := snap(t, s).Tasks[id].Claim
	apply(t, s, Request{Action: "task.settle", TaskID: id, ExpectedClaim: claim.OperationID, Reason: "Fixture execution settled"})
	v := snap(t, s)
	var workers sync.WaitGroup
	results := make(chan error, 2)
	for _, action := range []string{"task.complete", "task.cancel"} {
		workers.Add(1)
		go func(action string) {
			defer workers.Done()
			_, err := s.Apply(Request{Action: action, ExecutionKey: "human", TaskID: id, OperationID: action,
				ExpectedRevision: &v.Revision, ExpectedCommit: v.AuthorityCommit, Reason: "Competing terminal intent"})
			results <- err
		}(action)
	}
	workers.Wait()
	close(results)
	succeeded := 0
	for err := range results {
		if err == nil {
			succeeded++
		}
	}
	after := snap(t, s)
	task := after.Tasks[id]
	if succeeded != 1 || after.Revision != v.Revision+1 || task.Claim != nil || QueuePosition(after, id) != 0 || (task.Outcome != "done" && task.Outcome != "cancelled") {
		t.Fatal("competing terminal requests lost atomicity or custody")
	}
	history := len(task.History)
	apply(t, s, Request{Action: "task.reopen", TaskID: id, Reason: "Pursue again deliberately"})
	reopened := snap(t, s)
	if reopened.Tasks[id].Outcome != "" || len(reopened.Tasks[id].History) <= history || QueuePosition(reopened, id) != 0 {
		t.Fatal("reopen lost identity/history or implicitly enqueued work")
	}
}
