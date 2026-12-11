package runner

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func TestCommandlessCoordinatorPreservesQueueAndUnsettledClaim(t *testing.T) {
	path, cfg := fixture(t, false)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	apply(t, store, core.Request{Action: "task.create", Task: &core.Task{ID: "DEMO-000002", Title: "Retained attempt", Scope: "Preserve unsettled custody", AcceptanceCriteria: []string{"Claim preserved"}}})
	apply(t, store, core.Request{Action: "task.planned", TaskID: "DEMO-000002"})
	apply(t, store, core.Request{Action: "queue.add", TaskID: "DEMO-000002"})
	apply(t, store, core.Request{Action: "task.claim", TaskID: "DEMO-000002", Role: "implementer", SessionID: "retained-before-command-removal"})
	before, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Commands = nil
	cfg.SessionStarted = func(context.Context, Session) func(Session) {
		t.Error("commandless coordinator launched a provider")
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := Run(ctx, cfg, true); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("commandless scan failed to finish within its bound")
	}
	after, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(core.QueueTaskIDs(before), core.QueueTaskIDs(after)) {
		t.Fatalf("queue changed: before %v, after %v", core.QueueTaskIDs(before), core.QueueTaskIDs(after))
	}
	if !reflect.DeepEqual(before.Tasks["DEMO-000002"].Claim, after.Tasks["DEMO-000002"].Claim) {
		t.Fatal("commandless coordination changed unsettled custody")
	}
	for id, task := range after.Tasks {
		if task.Submitted || task.Outcome != "" || id == "DEMO-000001" && task.Claim != nil {
			t.Fatalf("commandless scan manufactured execution or outcome: %+v", task)
		}
	}
	sessions, err := filepath.Glob(filepath.Join(path+".runtime", "*.session.json"))
	if err != nil || len(sessions) != 0 {
		t.Fatalf("unexpected provider sessions: %v, %v", sessions, err)
	}
}
