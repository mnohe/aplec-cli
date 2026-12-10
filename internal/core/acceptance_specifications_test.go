package core

import (
	"strings"
	"testing"
)

// TestAcceptanceConformanceSelection exercises AUC-026 with two obligations in
// one real workflow, so checking only the first unit cannot produce a pass.
func TestAcceptanceConformanceSelection(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	r := specFixture()
	r.Requirements[0].Variants = []string{"nominal", "alternate"}
	recordSpecification(t, s, r)
	units := []AcceptanceUnit{{"UC-001", "nominal"}, {"UC-001", "alternate"}}
	const id = "PROJ-000080"
	apply(t, s, Request{Action: "task.create", Task: &Task{ID: id, Project: "PROJ",
		Title: "Implement both observable outcomes", Specifications: []SpecBinding{{ID: r.ID, Baseline: fixtureRevision(t, s, r.ID), Units: units}}}})
	apply(t, s, Request{Action: "policy.set", ExpectedRevision: revision(t, s), AgentCLIs: []string{"first", "second"}, Policy: &Policy{}})
	apply(t, s, Request{Action: "queue.add", TaskID: id})
	claim(t, s, id, "worker", "implementer")
	artifact := OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}
	apply(t, s, Request{Action: "task.submit", TaskID: id, ExecutionKey: "worker", Output: &artifact,
		Evidence: []Evidence{{Summary: "Retained exact implementation"}}})
	implementation := snap(t, s).Tasks[id].Claim
	apply(t, s, Request{Action: "task.settle", TaskID: id, ExpectedClaim: implementation.OperationID, Reason: "Implementation fixture settled"})
	claim(t, s, id, "checker", "verifier")
	verification := snap(t, s).Tasks[id].Claim
	checks := func() []Evidence {
		var result []Evidence
		for _, unit := range units {
			result = append(result, Evidence{Summary: "Observed the selected outcome", Reference: "evidence/" + unit.Variant + ".json",
				Check: &ConformanceCheck{SpecID: r.ID, Baseline: fixtureRevision(t, s, r.ID), Unit: unit,
					Artifact: artifact, Name: "observable-result", Environment: "deterministic isolated fixture", Outcome: "passed"}})
		}
		return result
	}
	for name, change := range map[string]func([]Evidence) []Evidence{
		"incomplete": func(e []Evidence) []Evidence { return e[:1] },
		"baseline":   func(e []Evidence) []Evidence { e[1].Check.Baseline = strings.Repeat("b", 64); return e },
		"artifact":   func(e []Evidence) []Evidence { e[1].Check.Artifact.Value = strings.Repeat("b", 64); return e },
		"unit":       func(e []Evidence) []Evidence { e[1].Check.Unit.Variant = "unselected"; return e },
		"skipped":    func(e []Evidence) []Evidence { e[1].Check.Outcome = "skipped"; return e },
		"unavailable": func(e []Evidence) []Evidence {
			e[1].Check.Outcome = "unavailable"
			return e
		},
	} {
		t.Run(name, func(t *testing.T) {
			rejects(t, s, Request{Action: "task.verify", TaskID: id, ExecutionKey: "checker",
				ExpectedClaim: verification.OperationID, Outcome: "passed", Evidence: change(checks())})
		})
	}
	apply(t, s, Request{Action: "task.verify", TaskID: id, ExecutionKey: "checker", ExpectedClaim: verification.OperationID,
		Outcome: "passed", Evidence: checks()})
	apply(t, s, Request{Action: "task.settle", TaskID: id, ExpectedClaim: verification.OperationID, Reason: "Verifier fixture settled"})
	items, err := SpecCoverage(snap(t, s), r.ID)
	if err != nil || len(items) != 2 {
		t.Fatal("missing selected coverage", err)
	}
	for _, item := range items {
		if item.Status != "passed" || len(item.Evidence) != 1 {
			t.Fatalf("complete independent observations were not retained: %+v", item)
		}
	}
}

// TestAcceptanceGoverningChangePreservesAttempt covers AUC-027's transitive
// input change while the selected leaf baseline and active task remain intact.
func TestAcceptanceGoverningChangePreservesAttempt(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	governing := specFixture()
	governing.ID = "demo:governing"
	recordSpecification(t, s, governing)
	leaf := specFixture()
	leaf.Governing = []SpecBinding{{ID: governing.ID, Baseline: fixtureRevision(t, s, governing.ID)}}
	recordSpecification(t, s, leaf)
	specRequest(t, s, Request{Action: "spec.reconcile", SpecID: leaf.ID})
	var id string
	for key := range snap(t, s).Tasks {
		id = key
	}
	apply(t, s, Request{Action: "queue.add", TaskID: id})
	claim(t, s, id, "worker", "implementer")
	before := snap(t, s).Tasks[id]
	specRequest(t, s, Request{Action: "spec.reconcile", SpecID: leaf.ID})
	current := snap(t, s)
	if len(current.Tasks) != 1 || current.Tasks[id].Claim == nil || current.Tasks[id].Claim.OperationID != before.Claim.OperationID {
		t.Fatal("reconciliation duplicated or replaced existing active work")
	}
	governing.Files[governing.EntryPoint] += "Revised governing obligation.\n"
	recordSpecification(t, s, governing)
	after := snap(t, s)
	if after.Specifications[leaf.ID].Current == before.Specifications[0].Baseline || after.Tasks[id].Claim == nil || after.Tasks[id].Claim.OperationID != before.Claim.OperationID {
		t.Fatal("governing change failed to identify new intent or erased active custody")
	}
	if SpecificationProblem(after, after.Tasks[id]) == "" || len(SpecificationInputs(after, after.Tasks[id])) != 2 {
		t.Fatal("governing change was not exposed alongside retained execution inputs")
	}
	rejects(t, s, Request{Action: "task.submit", TaskID: id, ExecutionKey: "worker", ExpectedClaim: before.Claim.OperationID,
		Output: &OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}, Evidence: []Evidence{{Summary: "Obsolete governing contract"}}})
	if work, err := ProposedSpecWork(after, leaf.ID); err != nil || len(work) != 1 {
		t.Fatal("reconciliation did not expose new work for revised governing inputs", work, err)
	}
}

// TestAcceptanceConformanceExceptions keeps an authorised exception distinct
// from an observed passing check of the selected specification obligation.
func TestAcceptanceConformanceExceptions(t *testing.T) {
	for _, mode := range []string{"recorded_check", "disabled", "waived"} {
		t.Run(mode, func(t *testing.T) {
			s, _ := newStore(t)
			migrateWorkflow(t, s)
			r := specFixture()
			recordSpecification(t, s, r)
			specRequest(t, s, Request{Action: "spec.reconcile", SpecID: r.ID})
			var id string
			for key := range snap(t, s).Tasks {
				id = key
			}
			policy := &Policy{}
			if mode == "disabled" {
				policy.Verification = Bool(false)
			}
			apply(t, s, Request{Action: "policy.set", Policy: policy, AgentCLIs: []string{"first", "second"}, ExpectedRevision: revision(t, s)})
			apply(t, s, Request{Action: "queue.add", TaskID: id})
			claim(t, s, id, "worker", "implementer")
			artifact := OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}
			apply(t, s, Request{Action: "task.submit", TaskID: id, ExecutionKey: "worker", Output: &artifact, Evidence: []Evidence{{Summary: "Retained implementation"}}})
			owned := snap(t, s).Tasks[id].Claim
			apply(t, s, Request{Action: "task.settle", TaskID: id, ExpectedClaim: owned.OperationID, Reason: "Implementation settled"})
			if mode == "recorded_check" {
				claim(t, s, id, "worker", "verifier")
				apply(t, s, Request{Action: "task.verify", TaskID: id, ExecutionKey: "worker", Outcome: "passed", Evidence: []Evidence{{Summary: "Exception check", Reference: "evidence/exception.json", Check: &ConformanceCheck{SpecID: r.ID, Baseline: fixtureRevision(t, s, r.ID), Unit: AcceptanceUnit{"UC-001", "nominal"}, Artifact: artifact, Name: "result", Environment: "isolated fixture", Outcome: "passed"}}}})
				owned = snap(t, s).Tasks[id].Claim
				apply(t, s, Request{Action: "task.settle", TaskID: id, ExpectedClaim: owned.OperationID, Reason: "Exception check settled"})
			} else if mode == "waived" {
				apply(t, s, Request{Action: "task.verification.skip", TaskID: id, Reason: "Owner accepts the explicit waiver"})
			}
			apply(t, s, Request{Action: "task.complete", TaskID: id, ExecutionKey: "worker"})
			coverage, err := SpecCoverage(snap(t, s), r.ID)
			if mode == "recorded_check" {
				if err != nil || len(coverage) != 1 || coverage[0].Status != "passed" {
					t.Fatal("recorded check required a caller identity", coverage, err)
				}
				return
			}
			if err != nil || len(coverage) != 1 || coverage[0].Status == "passed" || len(coverage[0].Evidence) != 0 {
				t.Fatalf("%s fabricated independent conformance: %+v %v", mode, coverage, err)
			}
		})
	}
}
