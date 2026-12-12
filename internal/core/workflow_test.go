package core

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func migrateWorkflow(t *testing.T, s *Store) {
	t.Helper()
	v := snap(t, s)
	if v.SchemaVersion != SchemaVersion {
		t.Fatal("fixture must use the first-release workflow")
	}
}

func TestWorkflowExplicitQueueAndSpecification(t *testing.T) {
	s, path := newStore(t)
	migrateWorkflow(t, s)
	const parent, child = "PROJ-000011", "PROJ-000012"
	newTask(t, s, parent)
	newTask(t, s, child, parent)
	for _, id := range []string{parent, child} {
		apply(t, s, Request{Action: "task.planned", TaskID: id})
	}
	v := snap(t, s)
	if len(QueueTaskIDs(v)) != 0 || len(QueueRefillCandidates(v)) != 0 {
		t.Fatal("planned work entered the queue")
	}
	apply(t, s, Request{Action: "queue.add", TaskID: child})
	apply(t, s, Request{Action: "queue.add", TaskID: parent})
	v = snap(t, s)
	if !slices.Equal(QueueTaskIDs(v), []string{child, parent}) {
		t.Fatal("priority was topologically reordered")
	}
	if v.Tasks[child].ExecutionState != "blocked" || v.Tasks[parent].ExecutionState != "ready" {
		t.Fatalf("unexpected execution states: %#v", v.Tasks)
	}
	apply(t, s, Request{Action: "queue.remove", TaskID: parent})
	v = snap(t, s)
	if QueuePosition(v, child) != 1 || v.Tasks[parent].ExecutionState != "" {
		t.Fatal("removing prerequisite lost dependent or retained execution status")
	}
	data, err := os.ReadFile(filepath.Join(path, TaskRecordPath(v.Tasks[child])))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "\nstate:") || !strings.Contains(string(data), "specification_state: planned") {
		t.Fatalf("legacy writable state in new record: %s", data)
	}
}

func TestWorkflowMultipleBlockersAndOwnedAttempt(t *testing.T) {
	task := Task{ID: "PROJ-000001", SpecificationState: "planned", Scope: "Scope", AcceptanceCriteria: []string{"Result"}, Blockers: []Blocker{
		{ID: "login", Kind: "resource", Reason: "sign-in required", NeedsAttention: true},
		{ID: "approval", Kind: "question", Reason: "owner decision pending", NeedsAttention: true},
	}}
	s := Snapshot{SchemaVersion: SchemaVersion, Queue: &TaskQueue{Tasks: []string{task.ID}}, Tasks: map[string]Task{task.ID: task}}
	if got := CalculateExecutionStatus(s, task, true); got != "blocked" {
		t.Fatal(got)
	}
	task.Blockers = task.Blockers[1:]
	if got := CalculateExecutionStatus(s, task, true); got != "blocked" {
		t.Fatal("sign-in cleared approval", got)
	}
	task.Claim = &Claim{SessionID: "session"}
	if got := CalculateExecutionStatus(s, task, true); got != "ongoing" {
		t.Fatal("blocker concealed active execution", got)
	}
	if got := CalculateExecutionStatus(s, task, false); got != "stalled" {
		t.Fatal(got)
	}
	s.Queue.Tasks = nil
	if got := CalculateExecutionStatus(s, task, false); got != "" {
		t.Fatal("unqueued task has execution status", got)
	}
}

func TestPlanningQueueAdmissionRejectsImportedAndNativeTasks(t *testing.T) {
	const id = "PROJ-000002"
	for _, profile := range []string{"imported-v1", "native-v1"} {
		for _, action := range []string{"queue.add", "queue.place", "queue.move"} {
			t.Run(profile+"/"+action, func(t *testing.T) {
				task := Task{ID: id, IDProfile: profile, SpecificationState: "planning"}
				s := Snapshot{SchemaVersion: SchemaVersion, Queue: &TaskQueue{Tasks: []string{id}}, Tasks: map[string]Task{id: task}}
				if err := transition(&s, Request{Action: action, TaskID: id, First: action != "queue.place"}); err == nil || !strings.Contains(err.Error(), "only planned unfinished tasks") {
					t.Fatalf("planning work was not rejected by the admission gate: %v", err)
				}
				if err := transition(&s, Request{Action: "queue.clear"}); err != nil {
					t.Fatal(err)
				}
				if err := transition(&s, Request{Action: action, TaskID: id, First: action != "queue.place"}); err == nil || !strings.Contains(err.Error(), "only planned unfinished tasks") {
					t.Fatalf("cleared queue bypassed the admission gate: %v", err)
				}
			})
		}
	}
}

func TestWorkflowMigrationPreservesOnlyExplicitSelection(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-000011")
	ready(t, s, "PROJ-000011")
	apply(t, s, Request{Action: "queue.remove", TaskID: "PROJ-000011"})
	migrateWorkflow(t, s)
	v := snap(t, s)
	if v.Tasks["PROJ-000011"].SpecificationState != "planned" || QueuePosition(v, "PROJ-000011") != 0 {
		t.Fatal("migration inferred membership from readiness")
	}
}

func TestWorkflowCancellationRetainsCustodyUntilSettlement(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	newTask(t, s, "PROJ-000011")
	apply(t, s, Request{Action: "task.planned", TaskID: "PROJ-000011"})
	apply(t, s, Request{Action: "queue.add", TaskID: "PROJ-000011"})
	claim(t, s, "PROJ-000011", "worker", "implementer")
	cancelled := apply(t, s, Request{Action: "task.cancel", TaskID: "PROJ-000011", Reason: "Stop pursuing work"})
	if cancelled.Task.Claim == nil || cancelled.Task.Outcome != "cancelled" || QueuePosition(snap(t, s), "PROJ-000011") != 0 {
		t.Fatal("cancellation released unsettled custody")
	}
	rejects(t, s, Request{Action: "task.submit", TaskID: "PROJ-000011", ExpectedClaim: cancelled.Task.Claim.OperationID, ExecutionKey: "worker", Evidence: []Evidence{{Summary: "Late output"}}})
	rejects(t, s, Request{Action: "task.reopen", TaskID: "PROJ-000011", Reason: "Too early"})
	apply(t, s, Request{Action: "task.settle", TaskID: "PROJ-000011", ExpectedClaim: cancelled.Task.Claim.OperationID, Reason: "Process stopped and cleanup checked"})
	reopened := apply(t, s, Request{Action: "task.reopen", TaskID: "PROJ-000011", Reason: "Pursue again"})
	if reopened.Task.Outcome != "" || reopened.Task.SpecificationState != "planned" || QueuePosition(snap(t, s), "PROJ-000011") != 0 {
		t.Fatal("reopening lost specification or requeued work")
	}
}

func TestReturnToPlanningWithdrawsWithoutLosingOtherQueueIntent(t *testing.T) {
	for _, active := range []bool{false, true} {
		t.Run(map[bool]string{false: "pending", true: "active"}[active], func(t *testing.T) {
			store, _ := newStore(t)
			const first, second = "PROJ-000011", "PROJ-000012"
			newTask(t, store, first)
			newTask(t, store, second)
			ready(t, store, first)
			ready(t, store, second)
			if active {
				claim(t, store, first, "worker", "implementer")
			}
			apply(t, store, Request{Action: "task.defer", TaskID: first, Reason: "Refine the handoff"})
			current := snap(t, store)
			task := current.Tasks[first]
			if SpecificationStatus(current, task) != "planning" || !slices.Equal(QueueTaskIDs(current), []string{second}) {
				t.Fatalf("returning to planning retained queue membership or damaged other priorities: %#v", current.Queue)
			}
			if active && (task.Claim == nil || !task.Claim.Retired) {
				t.Fatal("withdrawal lost unsettled execution custody")
			}
			if !active {
				apply(t, store, Request{Action: "task.planned", TaskID: first})
				if current = snap(t, store); QueuePosition(current, first) != 0 || !slices.Equal(QueueTaskIDs(current), []string{second}) {
					t.Fatal("settling the handoff implicitly requeued work")
				}
			}
		})
	}
}
