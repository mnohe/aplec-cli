package core

import (
	"strings"
	"testing"
)

func TestQuestionResolutionBindsCurrentGateAndReceipt(t *testing.T) {
	s, _ := newStore(t)
	const id = "PROJ-004000"

	created := apply(t, s, Request{Action: "task.create", Task: &Task{ID: id, Project: "PROJ", Title: "Choose a format", Scope: "Write the report", Steps: []string{"Choose format", "Export"}, AcceptanceCriteria: []string{"Export opens"}, State: "ready"}})
	if created.Task.SpecificationState != "" || created.Task.State != "planning" {
		t.Fatal("authoring completeness silently planned or queued work")
	}
	claim(t, s, id, "worker", "implementer")
	ask := Request{Action: "task.wait", ExecutionKey: "worker", TaskID: id, WaitGate: &WaitGate{Kind: "question", Value: "Which format?"}}
	first := apply(t, s, ask).Task
	answer := Request{Action: "task.answer", ExecutionKey: "operator", TaskID: id, GateID: first.WaitGate.ID, Reason: "CSV", OperationID: "answer-first"}
	rejects(t, s, Request{Action: "task.answer", TaskID: id, GateID: "another-question", Reason: "PDF"})
	rejects(t, s, Request{Action: "task.claim", ExecutionKey: "worker", TaskID: id, GateID: first.WaitGate.ID, SessionID: "worker-session"})
	settleFixture(t, s, id)
	resolved := apply(t, s, answer)
	if resolved.Task.WaitGate != nil || resolved.Task.State != "ready" || resolved.Task.History[len(resolved.Task.History)-1].WaitGate.ID != first.WaitGate.ID {
		t.Fatal("answer did not record and close first question")
	}
	resumed := apply(t, s, Request{Action: "task.resume", ExecutionKey: "worker", TaskID: id}).Task
	if resumed.Claim.SessionID != "worker-session" {
		t.Fatal("interrupted session was not retained")
	}
	second := apply(t, s, ask).Task
	if second.WaitGate.ID == first.WaitGate.ID {
		t.Fatal("repeated question reused its first gate ID")
	}
	replayed := apply(t, s, answer)
	if replayed.Revision != resolved.Revision || snap(t, s).Tasks[id].WaitGate.ID != second.WaitGate.ID {
		t.Fatal("replay changed the second question")
	}
	answer.OperationID = "late-answer-first"
	rejects(t, s, answer)
	cancelled := apply(t, s, Request{Action: "task.cancel", TaskID: id, Reason: "No longer needed"}).Task
	if cancelled.WaitGate != nil || cancelled.History[len(cancelled.History)-1].WaitGate.ID != second.WaitGate.ID {
		t.Fatal("cancellation lost the outstanding question")
	}
}

func TestParkAndResourceAcquisition(t *testing.T) {
	s, _ := newStore(t)
	const first, second = "PROJ-005000", "PROJ-005001"
	newTask(t, s, first)
	rejects(t, s, Request{Action: "task.park", ExecutionKey: "human", TaskID: first, Reason: "later"})
	ready(t, s, first)
	parked := apply(t, s, Request{Action: "task.park", TaskID: first, Reason: "later"}).Task
	if QueuePosition(snap(t, s), first) != 0 || parked.WaitGate == nil {
		t.Fatal("parking failed to retain its gate or withdraw dispatch intent")
	}
	rejects(t, s, Request{Action: "task.unpark", TaskID: first, GateID: "obsolete-gate"})
	apply(t, s, Request{Action: "task.unpark", TaskID: first, GateID: parked.WaitGate.ID, ResumeState: "planning"})
	if snap(t, s).Tasks[first].SpecificationState != "planning" {
		t.Fatal("explicit return to planning was not retained")
	}
	ready(t, s, first)
	claim(t, s, first, "worker", "implementer")
	wait := apply(t, s, Request{Action: "task.wait", ExecutionKey: "worker", TaskID: first, WaitGate: &WaitGate{Kind: "resource", Value: "BV4800"}}).Task
	settleFixture(t, s, first)
	acquired := apply(t, s, Request{Action: "task.resume", ExecutionKey: "worker", TaskID: first, GateID: wait.WaitGate.ID}).Task
	if acquired.State != "ongoing" || !contains(TaskResources(*acquired), "BV4800") {
		t.Fatal("resource grant was not acquired with claim")
	}
	task := Task{ID: second, Project: "PROJ", Title: "Inspect", Scope: "Run checks", Steps: []string{"prepare", "inspect"}, AcceptanceCriteria: []string{"checked"}, State: "ready", StepResources: map[string][]string{"1": {"BV4800"}}}
	apply(t, s, Request{Action: "task.create", Task: &task})
	claim(t, s, second, "checker", "implementer")
	step := 1
	next := apply(t, s, Request{Action: "task.step", TaskID: second, ExecutionKey: "checker", Step: &step}).Task
	if next.CurrentStep != 1 || next.Claim == nil || !next.Claim.Yielded || next.WaitGate.Value != "BV4800" {
		t.Fatal("step advanced without yielding for its required resource")
	}
	resume := Request{Action: "task.resume", TaskID: second, ExecutionKey: "checker", GateID: next.WaitGate.ID}
	rejects(t, s, resume)
	settleFixture(t, s, second)
	rejects(t, s, resume)
	apply(t, s, Request{Action: "task.release", ExecutionKey: "worker", TaskID: first, Reason: "yield device"})
	settleFixture(t, s, first)
	if got := apply(t, s, resume).Task; got.State != "ongoing" || got.WaitGate != nil || got.CurrentStep != 1 {
		t.Fatal("grant did not resume the interrupted step")
	}
	rejects(t, s, Request{Action: "task.resume", TaskID: first, ExecutionKey: "worker"})
}

func TestReadyAndResourceValidation(t *testing.T) {
	s := Snapshot{SchemaVersion: 1, ProductID: "PROJ", Tasks: map[string]Task{}}
	task := Task{ID: "PROJ-006000", Project: "PROJ", Title: "Missing handoff", State: "ready"}
	err := transition(&s, Request{Action: "task.create", Task: &task, ExecutionKey: "human"})
	if err == nil || !strings.Contains(err.Error(), "ready needs scope") {
		t.Fatalf("incomplete ready task accepted or wrong failure: %v", err)
	}
	task.StepResources = map[string][]string{"1": {"device"}}
	if validateTaskResources(task) == nil {
		t.Fatal("out-of-range resource declaration accepted")
	}
}

func TestQuestionAndPolicyEvidenceHaveIndependentEffects(t *testing.T) {
	const id = "PROJ-007000"
	task := Task{ID: id, Project: "PROJ", Title: "Review", State: "ready", Submitted: true, Scope: "Inspect report", Steps: []string{"Inspect"}, AcceptanceCriteria: []string{"Reviewed"}, Policy: &Policy{Review: Bool(true)}}
	s := Snapshot{Tasks: map[string]Task{id: task}}
	action, question := NextPolicyQuestion(s, task)
	if action != "task.review" || question == "" {
		t.Fatal("review policy has no question")
	}
	run := func(r Request) {
		t.Helper()
		r.TaskID, r.ExecutionKey = id, "human"
		if err := transition(&s, r); err != nil {
			t.Fatal(err)
		}
	}
	ask := Request{Action: "task.wait", OperationID: "ask-first", WaitGate: &WaitGate{Kind: "question", Value: question}}
	run(ask)
	run(Request{Action: "task.answer", GateID: "ask-first", Reason: "I read the task"})
	if len(CompletionReasons(s, s.Tasks[id])) == 0 {
		t.Fatal("a plain answer satisfied the review policy")
	}
	ask.OperationID = "ask-again"
	run(ask)
	run(Request{Action: "task.review", Outcome: "passed", Reason: "Independently reviewed", GateID: "ask-again"})
	if s.Tasks[id].Review != "passed" || s.Tasks[id].WaitGate == nil || len(CompletionReasons(s, s.Tasks[id])) == 0 {
		t.Fatal("review decision lost evidence or answered an outstanding question")
	}
	run(Request{Action: "task.answer", GateID: "ask-again", Reason: "Yes"})
	if reasons := CompletionReasons(s, s.Tasks[id]); len(reasons) > 0 {
		t.Fatalf("completed review left blockers: %v", reasons)
	}
}
