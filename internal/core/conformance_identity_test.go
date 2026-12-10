package core

import (
	"strings"
	"testing"
)

func TestBoundConformanceRejectsBlankObservationIdentities(t *testing.T) {
	store, _ := newStore(t)
	declaration := specFixture()
	declaration.Files["other.adoc"] = "Unrelated v1"
	declaration.Requirements[0].Inputs = []string{"spec.adoc"}
	recordSpecification(t, store, declaration)
	from := fixtureRevision(t, store, declaration.ID)
	// Retain the source revision through an actual reconciled unit binding.
	specRequest(t, store, Request{Action: "spec.reconcile", SpecID: declaration.ID})
	declaration.Files["other.adoc"] = "Unrelated v2"
	recordSpecification(t, store, declaration)
	to := fixtureRevision(t, store, declaration.ID)
	registry := snap(t, store)
	unit := AcceptanceUnit{Requirement: "UC-001", Variant: "nominal"}
	artifact := OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}
	original := Evidence{Summary: "Observed exact bound unit", Reference: "checks/result.json", Check: &ConformanceCheck{SpecID: declaration.ID, Baseline: from, Unit: unit, Artifact: artifact, Name: "behaviour", Environment: "isolated", Outcome: "passed"}}
	fixture := func(evidence Evidence) (Snapshot, Task, ReassessmentSelection) {
		task := Task{ID: "PROJ-000001", Submitted: true, Verification: "passed", Output: &artifact, Specifications: []SpecBinding{{ID: declaration.ID, Baseline: from, Units: []AcceptanceUnit{unit}}}, History: []Event{{Action: "task.verify", OperationID: "observed-check", Evidence: []Evidence{evidence}}}}
		state := registry
		state.Tasks = map[string]Task{task.ID: task}
		state.EvidenceApplicability = nil
		selection := ReassessmentSelection{TaskID: task.ID, ObservationOperationID: "observed-check", SourceBaseline: from, TargetBaseline: to, Unit: unit, EvidenceReference: evidence.Reference}
		return state, task, selection
	}
	state, task, selection := fixture(original)
	if err := validateConformance(state, task, Request{Action: "task.verify", Outcome: "passed", Evidence: []Evidence{original}}); err != nil {
		t.Fatal("positive bound check", err)
	}
	if _, err := eligibleReassessment(state, declaration.ID, selection); err != nil {
		t.Fatal("positive unchanged-input reassessment", err)
	}
	for _, field := range []string{"name", "environment", "reference"} {
		for _, blank := range []string{" ", "\t\r\n"} {
			bad := original
			check := *original.Check
			bad.Check = &check
			switch field {
			case "name":
				check.Name = blank
			case "environment":
				check.Environment = blank
			case "reference":
				bad.Reference = blank
			}
			state, task, selection := fixture(bad)
			before := digestTaskProjection(state)
			if err := validateConformance(state, task, Request{Action: "task.verify", Outcome: "passed", Evidence: []Evidence{bad}}); err == nil {
				t.Fatalf("blank %s supplied passing bound conformance", field)
			}
			request := Request{Action: "spec.reassess", SpecID: declaration.ID, ExpectedRevision: &state.Revision, ExpectedCommit: state.AuthorityCommit, Reason: "Only unrelated inputs changed", Reassessment: &SpecReassessment{Selections: []ReassessmentSelection{selection}}}
			if err := applySpecReassessment(&state, request); err == nil {
				t.Fatalf("blank %s carried forward historical check", field)
			}
			if digestTaskProjection(state) != before {
				t.Fatal("rejected check/reassessment partially mutated facts")
			}
		}
	}
}
