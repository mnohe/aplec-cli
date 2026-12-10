package core

import (
	"errors"
	"testing"
	"time"
)

func TestElapsedPlanningDuration(t *testing.T) {
	d, err := ParseElapsedDuration("P1DT2H30M0.25S")
	if err != nil || d != 26*time.Hour+30*time.Minute+250*time.Millisecond {
		t.Fatalf("elapsed duration = %s, %v", d, err)
	}
	for _, invalid := range []string{"P", "P1DT", "P1M", "PT-2H", "P999999999D", "PT0.0000000001S"} {
		if _, err := ParseElapsedDuration(invalid); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
}

func TestTaskPlanIsGuardedAndPreservesSubmission(t *testing.T) {
	store, _ := newStore(t)
	id := "PROJ-000001"
	newTask(t, store, id)
	ready(t, store, id)
	claim(t, store, id, "worker", "implementer")
	submit(t, store, id)
	apply(t, store, Request{Action: "task.wait", TaskID: id, WaitGate: &WaitGate{Kind: "question", Value: "Confirm the launch window."}})
	observed := snap(t, store)
	priority := 0
	update := Request{
		OperationID: "change-estimate", Action: "task.plan", ExecutionKey: "human",
		Task: &Task{ID: id, Planning: &TaskPlanning{
			Priority: &priority, Estimate: &PlanEstimate{Duration: "PT1H", At: "2026-12-03T10:00:00+01:00", By: "Owner"},
		}},
	}
	if _, err := store.Apply(update); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unguarded estimate edit returned %v", err)
	}
	update.ExpectedRevision, update.ExpectedCommit = &observed.Revision, observed.AuthorityCommit
	stale := update
	stale.ExpectedCommit = "unobserved"
	if _, err := store.Apply(stale); !errors.Is(err, ErrStale) {
		t.Fatalf("stale estimate edit returned %v", err)
	}
	first := apply(t, store, update)
	replay := apply(t, store, update)
	after := snap(t, store)
	task := after.Tasks[id]
	if first.Revision != replay.Revision || after.Revision != observed.Revision+1 {
		t.Fatalf("edit did not retain an exact receipt: %#v %#v", first, replay)
	}
	if !task.Submitted || task.Verification != observed.Tasks[id].Verification ||
		task.Planning == nil || *task.Planning.Priority != 0 || task.Planning.Estimate.By != "Owner" ||
		len(after.TaskProblems[id]) != 0 {
		t.Fatalf("planning edit invalidated task handoff or lost estimate: %#v", task)
	}
	event := task.History[len(task.History)-1]
	if event.Action != "task.plan" || event.WaitGate != nil || task.WaitGate == nil || task.WaitGate.ID != observed.Tasks[id].WaitGate.ID {
		t.Fatal("estimate edit omitted its audit event or changed an existing gate")
	}
	update.OperationID = "stale-estimate"
	if _, err := store.Apply(update); !errors.Is(err, ErrStale) {
		t.Fatalf("stale estimate edit returned %v", err)
	}
}
