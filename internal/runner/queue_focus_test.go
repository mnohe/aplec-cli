package runner

import (
	"context"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func TestQueueFocusWaitUsesPolicyBeforeOtherDispatchReasons(t *testing.T) {
	root := core.Task{ID: "ROOT", State: "planning"}
	snapshot := core.Snapshot{
		Tasks:      map[string]core.Task{root.ID: root},
		QueueFocus: &core.QueueFocus{ActivationOperationID: "focus-one", Milestone: root.ID},
	}
	for _, role := range []string{"implementer", "verifier"} {
		t.Run(role, func(t *testing.T) {
			task := core.Task{ID: "OUTSIDE", State: "ready", Submitted: role == "verifier", Unresolved: []string{"needs clarification"}}
			if got := unresolvedDispatchResource(snapshot, task); got != "queue-focus:focus-one" {
				t.Fatalf("focus wait = %q", got)
			}
			if question := readyQuestion(snapshot, task); question != "" {
				t.Fatalf("focus was replaced by a question: %q", question)
			}
			task.State = "waiting"
			task.WaitGate = &core.WaitGate{ID: "original-wait", Kind: "resource", Value: role}
			if dispatchableWait(snapshot, task, Command{Role: role}) {
				t.Fatal("an existing resource gate bypassed focus")
			}
			task.WaitGate.Value = "queue-focus:focus-one"
			if dispatchableWait(snapshot, task, Command{Role: role}) {
				t.Fatal("focus gate dispatched while focus was active")
			}
			snapshot.QueueFocus = nil
			if !dispatchableWait(snapshot, task, Command{Role: role}) {
				t.Fatal("released focus remained a physical resource wait")
			}
			snapshot.QueueFocus = &core.QueueFocus{ActivationOperationID: "focus-one", Milestone: root.ID}
		})
	}
}

func TestQueueFocusWaitWithoutWorkerRouteKeepsItsCause(t *testing.T) {
	root := core.Task{ID: "ROOT", State: "planning"}
	snapshot := core.Snapshot{Tasks: map[string]core.Task{root.ID: root}, Policy: core.Policy{Verification: core.Bool(true)}, AgentCLIs: []string{"implementation", "verification"}, QueueFocus: &core.QueueFocus{ActivationOperationID: "focus-one", Milestone: root.ID}}
	st := &storeRun{path: "private-store"}
	for _, role := range []string{"implementer", "verifier"} {
		task := core.Task{ID: "OUTSIDE", Project: "WORK", State: "ready", Submitted: role == "verifier", Verification: "pending"}
		for _, cfg := range []Config{
			{CoordinatorKey: "operator"},
			{Commands: []Command{{Store: st.path, Project: "OTHER", ExecutionKey: "worker", Role: role}}},
		} {
			cmd, resource, configured := readyWaitReason(cfg, st, snapshot, task, nil, 0)
			if !configured || cmd.ExecutionKey == "" || cmd.Role != role || resource != "queue-focus:focus-one" {
				t.Fatalf("%s missing-route focus = %q, configured %t, command %+v", role, resource, configured, cmd)
			}
		}
	}
}

func TestMonitorDefersBothRolesOutsideQueueFocus(t *testing.T) {
	for _, role := range []string{"implementer", "verifier"} {
		t.Run(role, func(t *testing.T) {
			path, cfg := fixture(t, role == "verifier")
			store, err := core.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if role == "verifier" {
				claim := apply(t, store, core.Request{Action: "task.claim", ExecutionKey: "worker-a", TaskID: "DEMO-000001", Role: "implementer", SessionID: "original-implementation"})
				apply(t, store, core.Request{Action: "task.submit", ExecutionKey: "worker-a", TaskID: "DEMO-000001", ExpectedClaim: claim.OperationID, Evidence: []core.Evidence{{Summary: "Synthetic implementation handed off before focus activation"}}})
				apply(t, store, core.Request{Action: "task.settle", TaskID: "DEMO-000001", ExpectedClaim: claim.OperationID, Reason: "Synthetic implementation has no running process"})
			}
			apply(t, store, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{ID: "DEMO-000002", Project: "DEMO", Title: "Focused milestone still being planned"}})
			apply(t, store, core.Request{Action: "queue.remove", ExecutionKey: "operator", TaskID: "DEMO-000001"})
			before, err := store.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			apply(t, store, core.Request{
				Action: "queue.focus.set", ExecutionKey: "operator", ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit,
				Reason:     "Restrict dispatch to the milestone dependency closure",
				QueueFocus: &core.QueueFocus{Milestone: "DEMO-000002", ReleaseCriteria: []string{"milestone-go", "production-gate-reopened"}},
				Evidence:   []core.Evidence{{Summary: "Synthetic Supervisor focus decision", Reference: "fixture:focus"}},
			})
			store.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			if err := Run(ctx, cfg, true); err != nil {
				t.Fatal(err)
			}
			after, err := core.ReadSnapshot(path)
			if err != nil {
				t.Fatal(err)
			}
			task := after.Tasks["DEMO-000001"]
			if task.Claim != nil || core.QueuePosition(after, task.ID) != 0 || task.WaitGate != nil || core.QueueFocusResource(after, task) == "" || len(task.RequestedResources) != 0 {
				t.Fatalf("unselected outside-focus task acquired work or a fabricated wait: %+v", task)
			}
			for _, event := range after.History {
				if event.Revision > before.Revision && (event.Action == "task.claim" || event.Action == "task.resume") {
					t.Fatalf("monitor started work outside focus: %+v", event)
				}
			}
		})
	}
}
