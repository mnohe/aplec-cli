package console

import (
	"slices"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/tuingo"
)

func TestWorkflowInterventionIsAvailabilityNotCustody(t *testing.T) {
	now := time.Now().UTC()
	task := core.Task{ID: "DEMO-000001", Project: "DEMO", Title: "Test", SpecificationState: "planned", State: "ready", Scope: "Scope", AcceptanceCriteria: []string{"Result"}, AdmissionResources: map[string][]string{"implementer": {"provider-login"}}, Blockers: []core.Blocker{{ID: "approval", Kind: "question", Reason: "Owner approval pending", NeedsAttention: true}}}
	snapshot := core.Snapshot{SchemaVersion: core.SchemaVersion, Queue: &core.TaskQueue{Tasks: []string{task.ID}}, Tasks: map[string]core.Task{task.ID: task}, Resources: map[string]core.Resource{"provider-login": {Name: "provider-login", Capacity: 1, RequiresObservation: true, Observation: &core.ResourceObservation{Available: false, Reason: "Sign-in required on worker0", NeedsAttention: true, At: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano)}}}}
	row := taskRow("store", snapshot, task)
	if row.ExecutionState != "blocked" || laneName(row) != "Needs attention" || len(row.Blockers) != 2 {
		t.Fatalf("intervention: %#v", row)
	}
	if len(core.TaskResources(task)) != 0 {
		t.Fatal("availability prerequisite acquired a lease")
	}
	resource := snapshot.Resources["provider-login"]
	resource.Observation.Available = true
	snapshot.Resources["provider-login"] = resource
	row = taskRow("store", snapshot, task)
	if len(row.Blockers) != 1 || row.Blockers[0].ID != "approval" {
		t.Fatal("authentication cleared the question")
	}
	task.Claim = &core.Claim{SessionID: "active"}
	row = taskRow("store", snapshot, task)
	if laneName(row) != "In progress" {
		t.Fatal("intervention hid active work")
	}
	task.ExecutionState = "stalled"
	if row = taskRow("store", snapshot, task); laneName(row) != "In progress" || row.ExecutionState != "stalled" {
		t.Fatal("stalled work left In progress")
	}
}

func TestWorkflowMenuUsesExplicitQueueAndAuthoredStateOperations(t *testing.T) {
	task := core.Task{ID: "DEMO-000001", SpecificationState: "planned", State: "ongoing", Claim: &core.Claim{SessionID: "active"}}
	snapshot := core.Snapshot{SchemaVersion: core.SchemaVersion, Queue: &core.TaskQueue{Tasks: []string{task.ID}}}
	options := workflowStateOptions(snapshot, task)
	for _, action := range []string{"queue.remove", "queue.move|first", "task.defer", "task.cancel"} {
		if !slices.ContainsFunc(options, func(o tuingo.Option) bool { return o.Key == action }) {
			t.Fatal("missing action", action)
		}
	}
	for _, o := range options {
		if slices.Contains([]string{"task.park", "task.release", "task.ready", "queue.add"}, o.Key) {
			t.Fatal("legacy or duplicate action", o.Key)
		}
	}
}

func TestWorkflowUnqueuedCustodyStaysVisibleUntilSettlement(t *testing.T) {
	for _, outcome := range []string{"", "cancelled"} {
		task := core.Task{ID: "DEMO-000001", SpecificationState: "planned", Outcome: outcome, Claim: &core.Claim{ExecutionKey: "worker", SessionID: "stopping", Retired: true}}
		snapshot := core.Snapshot{SchemaVersion: core.SchemaVersion, Queue: &core.TaskQueue{Tasks: []string{}}}
		row := taskRow("store", snapshot, task)
		board := &cardBoard{focused: true}
		if row.ExecutionState != "" || laneName(row) != "In progress" || row.Status != "stopping" || !board.visible(row) {
			t.Fatalf("unqueued custody was hidden: %#v", row)
		}
	}
}
