package core

import (
	"reflect"
	"testing"
)

func TestStageEnvironmentRejectsFailureWithoutMutation(t *testing.T) {
	baseline := func() Snapshot {
		return Snapshot{Stages: map[string]Stage{"S": {ID: "S", Title: "Stage"}}, Tasks: map[string]Task{"PROJ-000001": {ID: "PROJ-000001", StageID: "S"}}}
	}
	for _, outcome := range []string{"failed", "skipped", "unavailable", "waived", "cleared", "unknown"} {
		state := baseline()
		if err := transition(&state, Request{Action: "stage.environment", StageID: "S", Outcome: outcome, Reason: "external observation"}); err == nil {
			t.Fatalf("accepted %s", outcome)
		}
		if !reflect.DeepEqual(state, baseline()) {
			t.Fatalf("failed %s mutated stage/member", outcome)
		}
	}
	for _, outcome := range []string{"", "passed"} {
		state := Snapshot{Stages: map[string]Stage{"S": {ID: "S", Title: "Stage"}}, Tasks: map[string]Task{"PROJ-000001": {ID: "PROJ-000001", StageID: "S"}}}
		if err := transition(&state, Request{Action: "stage.environment", StageID: "S", Outcome: outcome, Reason: "external observation"}); err != nil {
			t.Fatal(err)
		}
		if state.Stages["S"].Environment != "passed" || state.Tasks["PROJ-000001"].Environment != "passed" {
			t.Fatal("successful shared observation missing")
		}
	}
}

func TestAuthoredPayloadsRejectWrongOperation(t *testing.T) {
	requests := []Request{
		{Action: "stage.create", Stage: &Stage{ID: "S", Title: "Stage"}, Policy: &Policy{Review: Bool(true)}},
		{Action: "stage.update", Stage: &Stage{ID: "S", Title: "Stage"}, AgentCLIs: []string{}},
		{Action: "stage.create", Stage: &Stage{ID: "S", Title: "Stage"}, StageID: "OTHER"},
		{Action: "stage.create", Stage: &Stage{ID: "S", Title: "Stage"}, TaskID: "PROJ-000001"},
		{Action: "policy.set", Policy: &Policy{}, Stage: &Stage{ID: "S", Title: "Stage"}},
		{Action: "policy.set", Policy: &Policy{}, Task: &Task{ID: "PROJ-000001"}},
		{Action: "policy.set", Policy: &Policy{}, Snapshot: &Snapshot{}},
		{Action: "policy.set", Policy: &Policy{}, Resource: &Resource{}},
	}
	for _, request := range requests {
		state := Snapshot{Stages: map[string]Stage{"S": {ID: "S", Title: "Original"}}}
		if err := transition(&state, request); err == nil {
			t.Fatalf("accepted wrong operation payload %+v", request)
		}
		if len(state.Stages) != 1 || state.Stages["S"].Title != "Original" || state.Policy.Review != nil {
			t.Fatal("rejected envelope mutated state")
		}
	}
	state := Snapshot{Stages: map[string]Stage{}}
	if err := transition(&state, Request{Action: "stage.create", Stage: &Stage{ID: "S", Title: "Stage", Policy: &Policy{Review: Bool(true)}}}); err != nil {
		t.Fatal(err)
	}
	if !enabled(state.Stages["S"].Policy.Review) {
		t.Fatal("nested stage policy lost")
	}
}

func TestTaskAndProductPolicySelectorsCannotRetargetEdits(t *testing.T) {
	for _, action := range []string{"task.create", "task.update", "task.plan"} {
		state := Snapshot{Tasks: map[string]Task{"PROJ-000001": {ID: "PROJ-000001", Title: "Original"}}}
		if err := transition(&state, Request{Action: action, TaskID: "PROJ-000002", Task: &Task{ID: "PROJ-000001", Title: "Replacement"}}); err == nil {
			t.Fatalf("%s ignored conflicting task selector", action)
		}
		if state.Tasks["PROJ-000001"].Title != "Original" {
			t.Fatal("conflicting selector partially edited target")
		}
	}
	for _, selector := range []Request{{TaskID: "PROJ-000001"}, {StageID: "S"}, {Project: "group"}, {SpecID: "contract"}} {
		selector.Action, selector.Policy = "policy.set", &Policy{Review: Bool(true)}
		state := Snapshot{}
		if err := transition(&state, selector); err == nil {
			t.Fatalf("scoped selector silently changed product policy: %+v", selector)
		}
		if state.Policy.Review != nil {
			t.Fatal("rejected selector changed product policy")
		}
	}
}

func TestStageAuthoredEditsPreserveCoordinatedObservations(t *testing.T) {
	observed := Stage{ID: "S", Title: "Original", Review: "passed", Environment: "passed", ReviewedTasks: []string{"PROJ-000001"}, Evidence: []Evidence{{Summary: "Original observation", Reference: "receipt"}}}
	for _, action := range []string{"stage.create", "stage.update"} {
		for _, field := range []string{"review", "environment", "members", "evidence"} {
			state := Snapshot{Stages: map[string]Stage{}}
			if action == "stage.update" {
				state.Stages["S"] = observed
			}
			before := digestTaskProjection(state)
			forged := Stage{ID: "S", Title: "Replacement"}
			switch field {
			case "review":
				forged.Review = "changes-requested"
			case "environment":
				forged.Environment = "forged-pass"
			case "members":
				forged.ReviewedTasks = []string{"OTHER"}
			case "evidence":
				forged.Evidence = []Evidence{{Summary: "Invented observation"}}
			}
			if err := transition(&state, Request{Action: action, Stage: &forged}); err == nil {
				t.Fatalf("%s forged %s", action, field)
			}
			if digestTaskProjection(state) != before {
				t.Fatal("rejected stage content partially mutated state")
			}
		}
	}
	for _, roundtrip := range []bool{false, true} {
		state := Snapshot{Stages: map[string]Stage{"S": observed}}
		edit := Stage{ID: "S", Title: "Edited", Policy: &Policy{Review: Bool(false)}}
		if roundtrip {
			edit = observed
			edit.Title = "Edited"
			edit.Policy = &Policy{Review: Bool(false)}
		}
		if err := transition(&state, Request{Action: "stage.update", Stage: &edit}); err != nil {
			t.Fatal(err)
		}
		after := state.Stages["S"]
		if after.Title != "Edited" || enabled(after.Policy.Review) || after.Review != observed.Review || after.Environment != observed.Environment || !reflect.DeepEqual(after.Evidence, observed.Evidence) || !reflect.DeepEqual(after.ReviewedTasks, observed.ReviewedTasks) {
			t.Fatal("authored edit replaced coordinated observations or lost policy")
		}
	}
}

func TestOutcomeCannotFabricateSuccessOnNonResultOperations(t *testing.T) {
	baseline := func() Snapshot {
		return Snapshot{Tasks: map[string]Task{"PROJ-000001": {ID: "PROJ-000001", Title: "Perform", Scope: "Perform defined operation", AcceptanceCriteria: []string{"Observed performance"}, State: "ready", Action: &ActionTask{}}}}
	}
	revision := int64(0)
	request := Request{Action: "task.perform", TaskID: "PROJ-000001", OperationID: "performed", ExecutionKey: "operator", ExpectedRevision: &revision, ExpectedCommit: "observed", Reason: "Operator observed performance", Evidence: []Evidence{{Summary: "Retained observation"}}}
	state := baseline()
	if err := transition(&state, request); err != nil {
		t.Fatal("positive performance fixture", err)
	}
	if !state.Tasks[request.TaskID].Action.Performed || !state.Tasks[request.TaskID].Submitted {
		t.Fatal("positive fixture did not perform")
	}
	for _, action := range []string{"task.perform", "task.complete", "task.cancel", "task.submit", "task.claim", "task.planned", "task.action.waive", "stage.create", "policy.set"} {
		for _, outcome := range []string{"failed", "passed", "unknown"} {
			state := baseline()
			r := request
			r.Action, r.Outcome = action, outcome
			if err := transition(&state, r); err == nil {
				t.Fatalf("%s ignored %s outcome", action, outcome)
			}
			if !reflect.DeepEqual(state, baseline()) {
				t.Fatal("refused outcome mutated work")
			}
		}
	}
}
