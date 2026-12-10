package core

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestOrderedQueuePlacementAndDependencies(t *testing.T) {
	s, _ := newStore(t)
	const parent, mid, child, anchor = "PROJ-000003", "PROJ-000002", "PROJ-000001", "PROJ-000004"
	newTask(t, s, parent)
	newTask(t, s, mid, parent)
	newTask(t, s, child, mid)
	newTask(t, s, anchor)
	for _, id := range []string{parent, mid, child, anchor} {
		apply(t, s, Request{Action: "task.planned", TaskID: id})
	}
	apply(t, s, Request{Action: "queue.add", TaskID: anchor})
	rejects(t, s, Request{Action: "queue.place", TaskID: parent, Before: anchor, Dependents: true})
	place := Request{Action: "queue.place", OperationID: "select-parent", TaskID: parent, Before: anchor}
	selected := apply(t, s, place)
	if !slices.Equal(selected.Queue.Tasks, []string{parent, anchor}) {
		t.Fatal("placement admitted unselected dependents", selected.Queue)
	}
	apply(t, s, Request{Action: "queue.add", TaskID: mid, Before: anchor})
	apply(t, s, Request{Action: "queue.add", TaskID: child, Before: anchor})
	apply(t, s, Request{Action: "queue.move", TaskID: child, Before: parent})
	observed := snap(t, s)
	if !slices.Equal(observed.Queue.Tasks, []string{child, parent, mid, anchor}) || len(Eligibility(observed, observed.Tasks[child])) == 0 {
		t.Fatal("priority reordered dependencies or bypassed their admission gate")
	}
	apply(t, s, Request{Action: "queue.remove", TaskID: parent})
	observed = snap(t, s)
	if !slices.Equal(observed.Queue.Tasks, []string{child, mid, anchor}) || len(Eligibility(observed, observed.Tasks[child])) == 0 {
		t.Fatal("prerequisite removal altered dependent intent or eligibility")
	}
	rejects(t, s, Request{Action: "queue.move", TaskID: child, Before: child})
	apply(t, s, Request{Action: "queue.add", TaskID: parent, Before: child})
	claim(t, s, parent, "worker", "implementer")
	asked := apply(t, s, Request{Action: "task.wait", ExecutionKey: "worker", TaskID: parent, WaitGate: &WaitGate{Kind: "question", Value: "Which artifact?"}})
	if QueuePosition(snap(t, s), parent) != 1 {
		t.Fatal("question lost priority")
	}
	settleFixture(t, s, parent)
	apply(t, s, Request{Action: "task.answer", TaskID: parent, GateID: asked.OperationID, Reason: "Use sample A"})
	claim(t, s, parent, "worker", "implementer")
	submit(t, s, parent)
	apply(t, s, Request{Action: "task.complete", TaskID: parent})
	apply(t, s, Request{Action: "task.cancel", TaskID: mid, Reason: "Retired"})
	if !slices.Equal(QueueTaskIDs(snap(t, s)), []string{child, anchor}) {
		t.Fatal("terminal decisions lost or reordered unrelated membership")
	}
	if retry := apply(t, s, place); !sameSemantic(retry, selected) {
		t.Fatal("retry changed original selection receipt")
	}
}

func TestQueueRefillWaitAndDurablePolicy(t *testing.T) {
	s, _ := newStore(t)
	const id = "PROJ-000010"
	newTask(t, s, id)
	apply(t, s, Request{Action: "task.planned", TaskID: id})
	for _, action := range []string{"queue.policy", "queue.refill"} {
		rejects(t, s, Request{Action: action})
	}
	if len(QueueRefillCandidates(snap(t, s))) != 0 || QueuePosition(snap(t, s), id) != 0 {
		t.Fatal("idle discovery selected unqueued work")
	}
	current := snap(t, s)
	wait := apply(t, s, Request{Action: "task.wait", TaskID: id, Schedule: true, Role: "implementer", ExpectedRevision: &current.Revision, ExpectedCommit: current.AuthorityCommit, WaitGate: &WaitGate{Kind: "resource", Value: QueueWaitResource}})
	if len(wait.Task.RequestedResources) != 0 {
		t.Fatal("queue wait acquired a physical resource")
	}
	rejects(t, s, Request{Action: "task.claim", TaskID: id, ExecutionKey: "worker", Role: "implementer", SessionID: "fixture", GateID: wait.OperationID})
	selectWork := Request{Action: "queue.add", TaskID: id, OperationID: "explicit-selection"}
	selected := apply(t, s, selectWork)
	claim := apply(t, s, Request{Action: "task.claim", TaskID: id, ExecutionKey: "worker", Role: "implementer", SessionID: "fixture", GateID: wait.OperationID})
	if retry := apply(t, s, selectWork); !sameSemantic(retry, selected) {
		t.Fatal("selection retry changed its receipt")
	}
	rejects(t, s, Request{Action: "task.park", TaskID: id, ExecutionKey: "worker", ExpectedClaim: "obsolete", Reason: "Pause"})
	parked := apply(t, s, Request{Action: "task.park", TaskID: id, ExecutionKey: "worker", ExpectedClaim: claim.OperationID, Reason: "Pause"})
	if QueuePosition(snap(t, s), id) != 0 || parked.Task.Claim == nil || !parked.Task.Claim.Yielded || parked.Task.WaitGate == nil {
		t.Fatal("parking lost its exact unsettled attempt or retained dispatch intent")
	}
	settleFixture(t, s, id)
	apply(t, s, Request{Action: "task.unpark", TaskID: id, GateID: parked.OperationID})
	if QueuePosition(snap(t, s), id) != 0 {
		t.Fatal("unparking silently selected work")
	}
}

func TestQueueBackupMigrationAndReceiptIntegrity(t *testing.T) {
	s, path := newStore(t)
	const id = "PROJ-000001"
	newTask(t, s, id)
	ready(t, s, id)
	before := snap(t, s)
	r := Request{Action: "ids.migrate", ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Relocate selected task", IDMigration: &IDMigrationPlan{Tasks: map[string]string{id: "PROJ-00FADE"}}}
	move := apply(t, s, r)
	if move.Queue == nil || !slices.Equal(move.Queue.Tasks, []string{"PROJ-00FADE"}) {
		t.Fatal("ID migration did not remap selection")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "archive")
	if err := Backup(path, file); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dest := filepath.Join(dir, "restore")
	if err := Restore(dest, f); err != nil {
		t.Fatal(err)
	}
	recovered, err := ReadSnapshot(dest)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.SchemaVersion != SchemaVersion || !sameTaskQueue(recovered.Queue, move.Queue) {
		t.Fatal("restored wrong queue/schema")
	}
	damaged := recovered
	damaged.Queue = &TaskQueue{Tasks: []string{}}
	if err := validateQueueReceipt(damaged, move); err == nil {
		t.Fatal("queue reordered or erased without a matching receipt")
	}
	publishTestFiles(t, dest, func(files map[string]canonicalFile) {
		f := files[markerPath]
		var metadata map[string]any
		if err := unmarshalYAML(f.Data, &metadata); err != nil {
			t.Fatal(err)
		}
		metadata["queue"] = map[string]any{"tasks": []string{}}
		var err error
		f.Data, err = marshalYAML(metadata)
		if err != nil {
			t.Fatal(err)
		}
		files[markerPath] = f
	})
	if _, err := ReadSnapshot(dest); err == nil {
		t.Fatal("read accepted an unaudited modification of the committed queue")
	}
}

func TestQueueTransitiveOrderAcrossUnselectedTasks(t *testing.T) {
	s := fresh()
	s.Tasks = map[string]Task{"parent": {ID: "parent", State: "ready"}, "mid": {ID: "mid", State: "done", Dependencies: []string{"parent"}}, "child": {ID: "child", State: "ready", Dependencies: []string{"mid"}}}
	s.Queue = &TaskQueue{Tasks: []string{"parent", "child"}}
	s.SchemaVersion = SchemaVersion
	if err := newQueueGraph(s).validate([]string{"child", "parent"}); err != nil {
		t.Fatal("explicit priority was incorrectly constrained to dependency order", err)
	}
	p := s.Tasks["parent"]
	p.VerificationDependencies = []string{"child"}
	s.Tasks[p.ID] = p
	if err := validateTaskQueue(s); err != nil {
		t.Fatal("phase-specific verification wait became an ordering edge", err)
	}
}
