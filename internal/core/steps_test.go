package core

import (
	"reflect"
	"slices"
	"testing"
)

func TestOptionalStepsPreserveClaimSubmissionAndVerdict(t *testing.T) {
	s, _ := newStore(t)
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"impl", "verify"}, ExpectedRevision: revision(t, s)})
	const id = "PROJ-007001"
	handoff := Task{ID: id, Project: "PROJ", Title: "Supply a checked result",
		Scope: "Prepare the bounded result", AcceptanceCriteria: []string{"The independent check passes"}}
	apply(t, s, Request{Action: "task.create", Task: &handoff})
	ready(t, s, id)
	claim(t, s, id, "worker", "implementer")
	before := snap(t, s)
	first := before.Tasks[id]
	plan := Request{Action: "task.steps", ExecutionKey: "worker", TaskID: id, OperationID: "implementation-plan",
		ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit,
		StepPlan: &StepPlan{Steps: []string{"Check the fixture before writing"}}}
	planned := apply(t, s, plan).Task
	if planned.Claim == nil || !reflect.DeepEqual(planned.Claim, first.Claim) || planned.State != "ongoing" ||
		AuthoredTaskDigest(*planned) != AuthoredTaskDigest(first) || LegacyAuthoredTaskDigest(*planned) == LegacyAuthoredTaskDigest(first) {
		t.Fatal("an optional plan must change the legacy digest only and keep the active implementation claim")
	}
	before = snap(t, s)
	waited := apply(t, s, Request{Action: "task.wait", ExecutionKey: "worker", TaskID: id,
		ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit,
		StepPlan: &StepPlan{Steps: []string{"Check the intended fixture"}},
		WaitGate: &WaitGate{Kind: "question", Value: "Which fixture applies?"}}).Task
	if waited.WaitGate == nil || !slices.Equal(waited.Steps, []string{"Check the intended fixture"}) ||
		waited.Sessions["worker"] != first.Claim.SessionID {
		t.Fatal("a wait did not retain the plan and the same implementation continuation together")
	}
	settleFixture(t, s, id)
	apply(t, s, Request{Action: "task.answer", TaskID: id, GateID: waited.WaitGate.ID, Reason: "Use the supplied fixture"})
	apply(t, s, Request{Action: "task.resume", ExecutionKey: "worker", TaskID: id})
	before = snap(t, s)
	submission := Request{Action: "task.submit", ExecutionKey: "worker", TaskID: id,
		ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit,
		StepPlan: &StepPlan{Steps: []string{"Prepare and check the supplied fixture"}}}
	rejects(t, s, submission)
	if unchanged := snap(t, s).Tasks[id]; !slices.Equal(unchanged.Steps, waited.Steps) || unchanged.Submitted {
		t.Fatal("an invalid submission applied its step plan")
	}
	submission.Evidence = []Evidence{{Summary: "Bounded fixture check passed"}}
	receipt := apply(t, s, submission)
	if !receipt.Task.Submitted || !slices.Equal(receipt.Task.Steps, submission.StepPlan.Steps) {
		t.Fatal("a submission did not apply its step plan atomically")
	}
	claim(t, s, id, "checker", "verifier")
	before = snap(t, s)
	verification := before.Tasks[id]
	rejects(t, s, Request{Action: "task.wait", TaskID: id, ExecutionKey: "checker", ExpectedRevision: &before.Revision,
		ExpectedCommit: before.AuthorityCommit, StepPlan: &StepPlan{Steps: []string{"Replace the implementer's plan"}},
		WaitGate: &WaitGate{Kind: "question", Value: "What is needed?"}})
	update := verification
	update.Steps = []string{"Record the reviewed result after checking"}
	updated := apply(t, s, Request{Action: "task.update", Task: &update, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit}).Task
	if updated.Claim == nil || !reflect.DeepEqual(updated.Claim, verification.Claim) || !updated.Submitted || updated.Verification != "pending" {
		t.Fatal("step-only replacement disturbed the submitted result or active verifier")
	}
	apply(t, s, Request{Action: "task.verify", ExecutionKey: "checker", TaskID: id, Outcome: "passed", Evidence: []Evidence{{Summary: "Independently checked the result"}}})
	settleFixture(t, s, id)
	before = snap(t, s)
	update = before.Tasks[id]
	update.Steps = nil
	scoped := apply(t, s, Request{Action: "task.update", Task: &update, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit}).Task
	if !scoped.Submitted || scoped.Verification != "passed" || len(scoped.Steps) != 0 ||
		scoped.Sessions["worker"] != first.Claim.SessionID || scoped.Sessions["checker"] != verification.Claim.SessionID {
		t.Fatal("clearing optional steps changed retained submission or verification facts")
	}
	apply(t, s, Request{Action: "task.complete", TaskID: id})
	before = snap(t, s)
	archived := apply(t, s, Request{Action: "task.steps", TaskID: id, ExpectedRevision: &before.Revision,
		ExpectedCommit: before.AuthorityCommit, StepPlan: &StepPlan{Steps: []string{"Note the recorded method"}}}).Task
	if archived.State != "done" || !archived.Submitted || archived.Verification != "passed" {
		t.Fatal("adding planning context reopened a completed submission")
	}
}

func TestStepsRemapKeepsActiveResourceAndWaitGate(t *testing.T) {
	s, _ := newStore(t)
	const id = "PROJ-007002"
	task := Task{ID: id, Project: "PROJ", Title: "Prepare and check", Scope: "Use the two fixtures", State: "ready",
		AcceptanceCriteria: []string{"Both fixtures checked"}, Steps: []string{"Build the result", "Inspect it"},
		StepResources: map[string][]string{"0": {"build-host"}, "1": {"inspection-device"}}}
	apply(t, s, Request{Action: "task.create", Task: &task})
	claim(t, s, id, "worker", "implementer")
	before := snap(t, s)
	active := before.Tasks[id]
	revisionAtEdit := before.Revision
	cursor := 1
	desired := StepPlan{Steps: []string{"Inspect it later", "Build the result now"}, CurrentStep: &cursor,
		StepResources: map[string][]string{"0": {"inspection-device"}, "1": {"build-host"}}}
	edit := Request{Action: "task.steps", ExecutionKey: "worker", TaskID: id, OperationID: "remap-held-plan",
		ExpectedRevision: &revisionAtEdit, ExpectedCommit: before.AuthorityCommit, StepPlan: &desired}
	for _, invalid := range []struct {
		actor string
		plan  StepPlan
	}{
		{"other", desired},
		{"worker", StepPlan{Steps: desired.Steps, CurrentStep: &cursor}},
		{"worker", StepPlan{Steps: desired.Steps, StepResources: desired.StepResources}},
		{"worker", StepPlan{Steps: desired.Steps, CurrentStep: &cursor, StepResources: map[string][]string{"1": {"build-host"}}}},
	} {
		bad := edit
		bad.ExecutionKey, bad.StepPlan = invalid.actor, &invalid.plan
		rejects(t, s, bad)
	}
	updated := apply(t, s, edit)
	if updated.Task.CurrentStep != 1 || updated.Task.Claim == nil || !reflect.DeepEqual(updated.Task.Claim, active.Claim) ||
		!slices.Equal(TaskResources(*updated.Task), []string{"build-host"}) ||
		AuthoredTaskDigest(*updated.Task) != AuthoredTaskDigest(active) {
		t.Fatal("resource remap changed the contract or current lease")
	}
	waited := apply(t, s, Request{Action: "task.wait", ExecutionKey: "worker", TaskID: id,
		WaitGate: &WaitGate{Kind: "resource", Value: "build-host"}}).Task
	before = snap(t, s)
	otherStep := 0
	changeWaiting := edit
	changeWaiting.OperationID = "orphan-held-resource-gate"
	changeWaiting.ExecutionKey = "human"
	changeWaiting.ExpectedRevision, changeWaiting.ExpectedCommit = &before.Revision, before.AuthorityCommit
	changeWaiting.StepPlan = &StepPlan{Steps: desired.Steps, CurrentStep: &otherStep, StepResources: desired.StepResources}
	rejects(t, s, changeWaiting)
	reword := *waited
	reword.Steps = []string{"Inspect the result when built", "Build the same checked result now"}
	held := apply(t, s, Request{Action: "task.update", Task: &reword, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit}).Task
	if held.WaitGate == nil || *held.WaitGate != *waited.WaitGate || held.History[len(held.History)-1].WaitGate != nil {
		t.Fatal("a step-only replacement changed or reopened the existing resource gate")
	}
	if again := apply(t, s, edit); again.Revision != updated.Revision || snap(t, s).Tasks[id].WaitGate.ID != waited.WaitGate.ID {
		t.Fatal("that exact old plan edit changed a later resource gate")
	}
}

func TestOptionalStepsKeepAcceptanceAndResourceConstraints(t *testing.T) {
	task := Task{ID: "PROJ-007003", Project: "PROJ", Title: "Prepare sound evidence", Scope: "Prepare a checked output",
		State: "ready", Submitted: true, Verification: "passed", AcceptanceCriteria: []string{"Preserve the output"}}
	for _, invalid := range []Task{
		{AcceptanceCriteria: task.AcceptanceCriteria},
		{Scope: task.Scope},
		{Scope: task.Scope, AcceptanceCriteria: []string{" "}},
		{Scope: task.Scope, AcceptanceCriteria: task.AcceptanceCriteria, Unresolved: []string{"An imported hold"}},
	} {
		if err := readyContent(invalid); err == nil {
			t.Fatalf("readiness accepted an incomplete or unresolved contract: %+v", invalid)
		}
	}
	for _, changed := range []Task{
		{Scope: "A different scope", AcceptanceCriteria: task.AcceptanceCriteria},
		{Scope: task.Scope, AcceptanceCriteria: []string{"Check the new output"}},
		{Scope: task.Scope, AcceptanceCriteria: task.AcceptanceCriteria, Steps: []string{"Run against the fixture"},
			StepResources: map[string][]string{"0": {"test-device"}}},
	} {
		changed.ID, changed.Project, changed.Title = task.ID, task.Project, task.Title
		s := Snapshot{Tasks: map[string]Task{task.ID: task}}
		if err := transition(&s, Request{Action: "task.update", ExecutionKey: "worker", Task: &changed}); err != nil {
			t.Fatal(err)
		}
		result := s.Tasks[task.ID]
		if result.Submitted || result.Verification != "" {
			t.Fatalf("authored contract change retained obsolete outcomes: %+v", result)
		}
	}
}

func TestTaskReplacementSeparatesRemovingAllBindingsFromChangingSteps(t *testing.T) {
	task := Task{ID: "PROJ-007004", Project: "PROJ", Title: "Use a prepared fixture", Scope: "Use the fixture and record the result",
		State: "ready", Submitted: true, Verification: "passed", AcceptanceCriteria: []string{"Result is retained"},
		Steps: []string{"Use the fixture"}, StepResources: map[string][]string{"0": {"fixture-device"}}}
	s := Snapshot{Tasks: map[string]Task{task.ID: task}}
	for _, mapping := range []map[string][]string{nil, {}} {
		updated := task
		updated.Steps = []string{"Use the fixture later"}
		updated.StepResources = mapping
		if err := transition(&s, Request{Action: "task.update", ExecutionKey: "worker", Task: &updated}); err == nil {
			t.Fatal("a step replacement omitted all the previously declared bindings")
		}
	}
	updateRequirements := task
	updateRequirements.StepResources = nil
	if err := transition(&s, Request{Action: "task.update", ExecutionKey: "worker", Task: &updateRequirements}); err != nil {
		t.Fatal(err)
	}
	if updated := s.Tasks[task.ID]; updated.Submitted || updated.Verification != "" || len(updated.StepResources) > 0 {
		t.Fatal("changing the resource requirements must invalidate earlier results")
	}
}
