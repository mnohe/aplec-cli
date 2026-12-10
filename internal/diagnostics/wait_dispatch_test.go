package diagnostics

import (
	"strings"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
)

func TestDispatchFollowsReadyVerificationAndExplicitWaitGates(t *testing.T) {
	s := snapshot()
	task := core.Task{ID: "ALPHA-1", Project: "ALPHA", Title: "Submitted", State: "ready", Submitted: true, Verification: "pending", Scope: "test", Steps: []string{"test"}, AcceptanceCriteria: []string{"checked"}, Implementers: []string{"one"}}
	st := inspected{snap: s, sessions: map[string]runner.Session{}}
	cmd := runner.Command{Role: "verifier", ExecutionKey: "two"}
	if action, reasons := dispatchDecision(st, task, cmd, time.Now()); action != "task.claim" || len(reasons) != 0 {
		t.Fatalf("ready verifier rejected: %s %v", action, reasons)
	}
	task.State = "waiting"
	for _, kind := range []string{"question", "parked"} {
		task.WaitGate = &core.WaitGate{ID: "gate", Kind: kind, Value: "text"}
		if action, reasons := dispatchDecision(st, task, cmd, time.Now()); action != "" || len(reasons) == 0 {
			t.Fatalf("%s handoff became dispatchable", kind)
		}
	}
	task.WaitGate = &core.WaitGate{ID: "slot", Kind: "resource", Value: "verifier"}
	if action, reasons := dispatchDecision(st, task, cmd, time.Now()); action != "task.claim" || len(reasons) != 0 {
		t.Fatalf("verifier capacity gate rejected: %s %v", action, reasons)
	}
	task.State = "ready"
	task.WaitGate = nil
	task.Verification = "passed"
	if gates := closureGates(s, task); len(gates) != 1 || gates[0] != "recorded closure gates satisfied; completion still requires an explicit decision and transactional recheck" {
		t.Fatalf("ready completion explanation stale: %v", gates)
	}
}

func TestDispatchQueueFocusAppliesToBothRoles(t *testing.T) {
	const milestone = "ALPHA-1"
	const outside = "ALPHA-2"
	for _, cmd := range []runner.Command{{Role: "implementer", ExecutionKey: "one"}, {Role: "verifier", ExecutionKey: "two"}} {
		t.Run(cmd.Role, func(t *testing.T) {
			s := snapshot()
			task := core.Task{ID: outside, Project: "ALPHA", SpecificationState: "planned", State: "ready", Title: "Outside focus", Scope: "test", Steps: []string{"test"}, AcceptanceCriteria: []string{"checked"}}
			if cmd.Role == "verifier" {
				task.Submitted = true
				task.Verification = "pending"
				task.Implementers = []string{"one"}
			}
			s.Tasks = map[string]core.Task{milestone: {ID: milestone}, outside: task}
			s.QueueFocus = &core.QueueFocus{ActivationOperationID: "focus", Milestone: milestone}
			st := inspected{snap: s}
			if action, reasons := dispatchDecision(st, task, cmd, time.Now()); action != "" || len(reasons) != 1 || reasons[0] != core.QueueFocusReason(s, task) {
				t.Fatalf("outside task was not excluded by focus: %q %v", action, reasons)
			}
			task.State = "waiting"
			task.WaitGate = &core.WaitGate{ID: "slot", Kind: "resource", Value: "queue-focus:focus"}
			if action, reasons := dispatchDecision(st, task, cmd, time.Now()); action != "" || len(reasons) != 1 || reasons[0] != core.QueueFocusReason(s, task) {
				t.Fatalf("outside task's existing wait was treated as dispatchable: %q %v", action, reasons)
			}
			st.snap.QueueFocus = &core.QueueFocus{ActivationOperationID: "focus", Milestone: milestone, AdditionalRoots: []string{outside}}
			st.snap.Queue.Tasks = []string{outside}
			if action, reasons := dispatchDecision(st, task, cmd, time.Now()); action != "task.claim" || len(reasons) != 0 {
				t.Fatalf("focus wait did not become dispatchable after admission: %q %v", action, reasons)
			}
		})
	}
}

func TestDispatchExplainsAllDependencyMilestones(t *testing.T) {
	s := snapshot()
	early := core.Task{ID: "ALPHA-1", State: "ready", Submitted: true, Verification: "pending"}
	ordinary := core.Task{ID: "ALPHA-2", State: "ready"}
	child := core.Task{
		ID: "ALPHA-3", Project: "ALPHA", SpecificationState: "planned", State: "waiting", Scope: "Use upstream artifacts", AcceptanceCriteria: []string{"Integration passes"},
		Dependencies: []string{early.ID, ordinary.ID}, DependencyMilestones: map[string]string{early.ID: "implementation_finished"},
		WaitGate: &core.WaitGate{ID: "start-gate", Kind: "resource", Value: "dependency:" + early.ID},
	}
	s.Tasks = map[string]core.Task{early.ID: early, ordinary.ID: ordinary, child.ID: child}
	s.Queue.Tasks = []string{child.ID}
	st := inspected{snap: s}
	impl := runner.Command{Role: "implementer", ExecutionKey: "one"}
	if action, reasons := dispatchDecision(st, child, impl, time.Now()); action != "" || len(reasons) != 2 {
		t.Fatalf("want both outstanding edges, got %q %v", action, reasons)
	}
	early.SubmissionOrigin = "submitted-upstream"
	early.Output = &core.OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}
	s.Tasks[early.ID] = early
	if action, reasons := dispatchDecision(st, child, impl, time.Now()); action != "" || len(reasons) != 1 || !strings.Contains(reasons[0], ordinary.ID) {
		t.Fatalf("want only outstanding ordinary edge, got %q %v", action, reasons)
	}
	ordinary.State = "done"
	s.Tasks[ordinary.ID] = ordinary
	if action, reasons := dispatchDecision(st, child, impl, time.Now()); action != "task.claim" || len(reasons) != 0 {
		t.Fatalf("implementation should be eligible, got %q %v", action, reasons)
	}
	child.State, child.WaitGate = "ready", nil
	child.Submitted, child.Verification = true, "pending"
	verify := runner.Command{Role: "verifier", ExecutionKey: "two"}
	if action, reasons := dispatchDecision(st, child, verify, time.Now()); action != "" || len(reasons) != 1 || !strings.Contains(reasons[0], early.ID) {
		t.Fatalf("verification should wait for upstream completion, got %q %v", action, reasons)
	}
}
