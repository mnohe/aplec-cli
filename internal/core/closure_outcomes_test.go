package core

import "testing"

func TestAcceptanceNegativeClosureOutcomesCannotBecomePassed(t *testing.T) {
	const id = "PROJ-000001"
	for _, action := range []string{"task.environment", "task.pr", "task.merge"} {
		for _, outcome := range []string{"failed", "skipped", "unavailable", "waived", "unknown"} {
			snapshot := fresh()
			snapshot.ProductID = "PROJ"
			snapshot.Tasks[id] = Task{ID: id, Title: "Retained result", Scope: "Close only actually successful gates", AcceptanceCriteria: []string{"Required gates pass"}, SpecificationState: "planned", State: "ready", Submitted: true}
			request := Request{Action: action, TaskID: id, OperationID: "negative-closure", Outcome: outcome, Evidence: []Evidence{{Summary: "Observed negative gate result"}}}
			if err := transition(&snapshot, request); err == nil {
				t.Fatalf("%s converted %s into success", action, outcome)
			}
			observed := snapshot.Tasks[id]
			if observed.Environment != "" || observed.PR != "" || observed.Merge != "" {
				t.Fatal("rejected negative result changed a closure gate")
			}
			request.Outcome = "passed"
			if err := transition(&snapshot, request); err != nil {
				t.Fatal("actual positive gate result was refused", err)
			}
		}
	}
}
