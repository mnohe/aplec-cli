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

func TestBoardQuestionGlyphDistinguishesOperatorInterventions(t *testing.T) {
	for _, tc := range []struct {
		name      string
		blockers  []core.Blocker
		gate      *core.WaitGate
		wantLane  string
		wantGlyph string
	}{
		{name: "incomplete handoff", blockers: []core.Blocker{{ID: "specification", Kind: "specification", Reason: "specification is still planning", NeedsAttention: true}}, wantLane: "Pending"},
		{name: "sign in", blockers: []core.Blocker{{ID: "login", Kind: "resource", Reason: "Sign in on worker0", NeedsAttention: true}}, wantLane: "Needs attention", wantGlyph: "!"},
		{name: "resource refresh", blockers: []core.Blocker{{ID: "host", Kind: "resource", Reason: "Availability observation expired"}}, wantLane: "Pending"},
		{name: "decision", blockers: []core.Blocker{{ID: "decision", Kind: "decision", Reason: "Choose an outcome", NeedsAttention: true}}, wantLane: "Needs attention", wantGlyph: "!"},
		{name: "manual action", blockers: []core.Blocker{{ID: "action", Kind: "action", Reason: "Perform the action", NeedsAttention: true}}, wantLane: "Needs attention", wantGlyph: "!"},
		{name: "question", blockers: []core.Blocker{{ID: "format", Kind: "question", Reason: "Which format?", NeedsAttention: true}}, wantLane: "Needs attention", wantGlyph: "?"},
		{name: "question alongside login", blockers: []core.Blocker{{ID: "login", Kind: "resource", Reason: "Sign in", NeedsAttention: true}, {ID: "format", Kind: "question", Reason: "Which format?", NeedsAttention: true}}, wantLane: "Needs attention", wantGlyph: "?"},
		{name: "question gate", gate: &core.WaitGate{ID: "format", Kind: "question", Value: "Which format?"}, wantLane: "Pending", wantGlyph: "?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := Row{TaskID: "DEMO-000001", SpecificationState: "planned", State: "blocked", Status: "blocked", ExecutionState: "blocked", Blockers: tc.blockers, WaitGate: tc.gate}
			board := &cardBoard{}
			if lane := laneName(row); lane != tc.wantLane {
				t.Fatalf("lane = %q, want %q", lane, tc.wantLane)
			}
			if card := board.card(row, nil, ""); card.Glyph != tc.wantGlyph {
				t.Fatalf("glyph = %q, want %q", card.Glyph, tc.wantGlyph)
			}
		})
	}
}

func TestPlanningBoardProjectionKeepsQueueIntentSeparate(t *testing.T) {
	task := core.Task{ID: "DEMO-000001", IDProfile: "imported-v1", SpecificationState: "planning", Scope: "Refine the run", AcceptanceCriteria: []string{"Record evidence"}}
	snapshot := core.Snapshot{SchemaVersion: core.SchemaVersion, Queue: &core.TaskQueue{Tasks: []string{task.ID}}}
	row := taskRow("store", snapshot, task)
	if row.State != "planning" || row.ExecutionState != "blocked" || row.QueuePosition != 1 || laneName(row) != "Pending" {
		t.Fatalf("planning task presented as executable work: %#v", row)
	}
	board := newCardBoard(syntheticBoard(5), nil)
	board.taskctlDefaults()
	for _, layout := range []string{"lanes", "graph"} {
		board.setLayout(layout)
		if board.visible(row) {
			t.Fatalf("%s: retained queue intent exposed planning task", layout)
		}
		board.states["planning"] = true
		if !board.visible(row) {
			t.Fatalf("%s: explicit planning filter did not reveal task", layout)
		}
		unqueued := row
		unqueued.ExecutionState, unqueued.QueuePosition = "", 0
		if !board.visible(unqueued) {
			t.Fatalf("%s: explicit planning filter hid unqueued planning work", layout)
		}
	}
	if !(Filters{States: []string{"planning"}}).matches(row) || (Filters{States: []string{"blocked"}}).matches(row) {
		t.Fatal("state filter confused the handoff with calculated execution status")
	}
	for _, retired := range []bool{false, true} {
		task.Claim = &core.Claim{ExecutionKey: "worker", SessionID: "session", Retired: retired}
		row = taskRow("store", snapshot, task)
		board.states["planning"] = false
		if row.State != "ongoing" || laneName(row) != "In progress" || !board.visible(row) {
			t.Fatalf("planning concealed active custody: %#v", row)
		}
	}
}
