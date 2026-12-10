package runner

import (
	"context"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func TestAnsweringAnEarlierQueueQuestionInvalidatesTheDispatchScan(t *testing.T) {
	path, _ := fixture(t, false)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	question := apply(t, store, core.Request{Action: "task.wait", ExecutionKey: "operator", TaskID: "DEMO-000001", WaitGate: &core.WaitGate{Kind: "question", Value: "Which acceptance criterion applies?"}})
	apply(t, store, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{ID: "DEMO-000002", Project: "DEMO", Title: "Later priority", Scope: "Synthetic work", AcceptanceCriteria: []string{"Checked"}, SpecificationState: "planned"}})
	apply(t, store, core.Request{Action: "queue.add", ExecutionKey: "operator", TaskID: "DEMO-000002"})
	before, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	order := core.QueueTaskIDs(before)
	if dispatchQueueChanged(before, before.AuthorityCommit, order) {
		t.Fatal("an unchanged observation invalidated its scan")
	}
	apply(t, store, core.Request{Action: "task.answer", ExecutionKey: "operator", TaskID: "DEMO-000001", GateID: question.OperationID, Reason: "Keep the recorded acceptance criterion", ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit})
	after, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(core.QueueTaskIDs(after), order) || after.Tasks["DEMO-000001"].State != "ready" || !dispatchQueueChanged(after, before.AuthorityCommit, order) {
		t.Fatal("a newly runnable earlier task did not invalidate the later admission observation")
	}
}

func TestMonitorDispatchesThePersistedQueueBeforeAlphabeticalTaskOrder(t *testing.T) {
	path, cfg := fixture(t, false)
	cfg.MaxWorkers = 1
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{ID: "DEMO-000002", Project: "DEMO", Title: "First queued work", Scope: "Synthetic worker only", AcceptanceCriteria: []string{"Record a checked handoff"}, SpecificationState: "planned"}})
	apply(t, store, core.Request{Action: "queue.place", ExecutionKey: "operator", TaskID: "DEMO-000002", Before: "DEMO-000001"})
	store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if err := Run(ctx, cfg, true); err != nil || ctx.Err() != nil {
		t.Fatalf("queue did not drain: %v / %v", err, ctx.Err())
	}
	sessions := sessionFiles(t, path)
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].StartedAt < sessions[j].StartedAt })
	if len(sessions) != 2 || sessions[0].TaskID != "DEMO-000002" || sessions[1].TaskID != "DEMO-000001" {
		t.Fatalf("worker order ignored the queue: %+v", sessions)
	}
	observed, err := core.ReadSnapshot(path)
	if err != nil || len(core.QueueTaskIDs(observed)) != 0 || observed.Tasks["DEMO-000001"].State != "done" || observed.Tasks["DEMO-000002"].State != "done" {
		t.Fatalf("completed work remained queued: %v", err)
	}
}

func TestEmptyQueueRemainsInertUntilExplicitMembership(t *testing.T) {
	path, cfg := fixture(t, false)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "queue.remove", ExecutionKey: "operator", TaskID: "DEMO-000001"})
	before, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"queue.policy", "queue.refill"} {
		focus := true
		request := core.Request{Action: action, OperationID: id(), ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit}
		if action == "queue.policy" {
			request.QueueFocusMode = &focus
		}
		if _, err := store.Apply(request); err == nil {
			t.Fatalf("retired %s enabled implicit membership", action)
		}
	}
	store.Close()
	runOnce(t, cfg)
	observed, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	waiting := observed.Tasks["DEMO-000001"]
	if observed.AuthorityCommit != before.AuthorityCommit || observed.Revision != before.Revision || len(core.QueueTaskIDs(observed)) != 0 || waiting.SpecificationState != "planned" || waiting.Claim != nil || waiting.WaitGate != nil || len(waiting.RequestedResources) != 0 || len(sessionFiles(t, path)) != 0 {
		t.Fatalf("empty queue changed planned work or discovered implicit membership: %+v", waiting)
	}
	store, err = core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "queue.add", ExecutionKey: "operator", TaskID: "DEMO-000001"})
	store.Close()
	runOnce(t, cfg)
	finished := taskState(t, path)
	if finished.State != "done" || len(sessionFiles(t, path)) != 1 {
		t.Fatalf("explicitly selected work did not complete: %+v", finished)
	}
	for _, event := range finished.History {
		if event.Action == "queue.refill" || event.Action == "queue.policy" || event.WaitGate != nil && event.WaitGate.Value == core.QueueWaitResource {
			t.Fatal("explicit dispatch manufactured a retired refill operation or queue wait")
		}
	}
}

func TestQuestionAtQueueHeadDoesNotDispatchOrStarveLaterWork(t *testing.T) {
	path, cfg := fixture(t, false)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	question := apply(t, store, core.Request{Action: "task.wait", ExecutionKey: "operator", TaskID: "DEMO-000001", WaitGate: &core.WaitGate{Kind: "question", Value: "Which acceptance criterion applies?"}})
	apply(t, store, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{ID: "DEMO-000002", Project: "DEMO", Title: "Independent queued work", Scope: "Synthetic worker only", AcceptanceCriteria: []string{"Record a checked handoff"}, SpecificationState: "planned"}})
	apply(t, store, core.Request{Action: "queue.add", ExecutionKey: "operator", TaskID: "DEMO-000002"})
	store.Close()
	runOnce(t, cfg)
	observed, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	head := observed.Tasks["DEMO-000001"]
	if head.State != "waiting" || head.WaitGate == nil || head.WaitGate.ID != question.OperationID || head.Claim != nil || observed.Tasks["DEMO-000002"].State != "done" {
		t.Fatal("queue scan changed the unanswered question or starved independent work")
	}
	sessions := sessionFiles(t, path)
	if len(sessions) != 1 || sessions[0].TaskID != "DEMO-000002" || core.QueuePosition(observed, head.ID) != 1 {
		t.Fatal("blocked queue head lost its place or started a worker")
	}
}
