package core

import (
	"path/filepath"
	"strings"
	"testing"
)

func productModelStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenProduct(filepath.Join(t.TempDir(), "store"), "APLECPRODUCT")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	return s
}

func TestGroupingRetainsActiveClaimAndConformance(t *testing.T) {
	s := productModelStore(t)

	r := specFixture()
	recordSpecification(t, s, r)
	specRequest(t, s, Request{Action: "spec.reconcile", SpecID: r.ID})
	var id string
	for key := range snap(t, s).Tasks {
		id = key
	}
	apply(t, s, Request{Action: "policy.set", ExpectedRevision: revision(t, s), Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"first", "second"}})
	apply(t, s, Request{Action: "queue.add", TaskID: id})
	claim(t, s, id, "worker", "implementer")
	before := snap(t, s)
	owned := before.Tasks[id].Claim
	label := "Website / Android"
	apply(t, s, Request{Action: "task.note", TaskID: id, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Metadata: &TaskMetadata{Project: &label}})
	after := snap(t, s).Tasks[id]
	if after.Claim == nil || after.Claim.OperationID != owned.OperationID || after.Claim.Retired || after.Claim.ContractDigest != AuthoredTaskDigest(after) {
		t.Fatal("grouping retired or invalidated active execution")
	}
	artifact := OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}
	apply(t, s, Request{Action: "task.submit", TaskID: id, ExecutionKey: "worker", Output: &artifact, Evidence: []Evidence{{Summary: "Retained implementation"}}})
	apply(t, s, Request{Action: "task.settle", TaskID: id, ExpectedClaim: owned.OperationID, Reason: "Execution settled"})
	claim(t, s, id, "checker", "verifier")
	verifier := snap(t, s).Tasks[id].Claim
	apply(t, s, Request{Action: "task.verify", TaskID: id, ExecutionKey: "checker", Outcome: "passed", Evidence: []Evidence{{Summary: "Checked exact result", Reference: "evidence/result.json", Check: &ConformanceCheck{SpecID: r.ID, Baseline: fixtureRevision(t, s, r.ID), Unit: AcceptanceUnit{"UC-001", "nominal"}, Artifact: artifact, Name: "behaviour", Environment: "isolated fixture", Outcome: "passed"}}}})
	apply(t, s, Request{Action: "task.settle", TaskID: id, ExpectedClaim: verifier.OperationID, Reason: "Verification settled"})
	apply(t, s, Request{Action: "task.complete", TaskID: id, ExecutionKey: "worker"})
	before = snap(t, s)
	label = "Another initiative"
	apply(t, s, Request{Action: "task.note", TaskID: id, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Metadata: &TaskMetadata{Project: &label}})
	coverage, err := SpecCoverage(snap(t, s), r.ID)
	if err != nil || len(coverage) != 1 || coverage[0].Status != "passed" || snap(t, s).Tasks[id].Outcome != "done" {
		t.Fatal("grouping invalidated a verified historical result", err)
	}
}

func TestProductWideSpecificationsAndGroupedReconciliation(t *testing.T) {
	s := productModelStore(t)
	r := specFixture()
	r.Requirements[0].Variants = []string{"nominal", "alternate", "failure"}
	recordSpecification(t, s, r)
	created := apply(t, s, Request{Action: "task.create", Task: &Task{Title: "Existing cross-cutting investigation", Steps: []string{"Review implementation"}, Project: "Observability"}})
	existing := *created.Task
	group := "Commercial launch"
	plan := &SpecReconciliationPlan{Packages: []SpecWorkPackage{
		{Units: []AcceptanceUnit{{"UC-001", "nominal"}}, TaskID: existing.ID, ExpectedTaskDigest: AuthoredTaskDigest(existing)},
		{Units: []AcceptanceUnit{{"UC-001", "alternate"}, {"UC-001", "failure"}}, Title: "Implement both commercial outcomes", Project: &group},
	}}
	before := snap(t, s)
	proposal, err := ProposedSpecReconciliation(before, r.ID, plan, "")
	if err != nil || len(proposal) != 2 || snap(t, s).Revision != before.Revision {
		t.Fatal("preview mutated work or lost grouping", err)
	}
	specRequest(t, s, Request{Action: "spec.reconcile", SpecID: r.ID, Reconciliation: plan})
	after := snap(t, s)
	if after.SchemaVersion != 1 || len(after.Tasks) != 2 || len(QueueTaskIDs(after)) != 0 {
		t.Fatal("reconciliation changed schema or scheduling")
	}
	adopted := after.Tasks[existing.ID]
	if adopted.Project != existing.Project || adopted.Title != existing.Title || len(adopted.Steps) != 1 || adopted.SpecificationState != "planning" || len(adopted.Specifications) != 1 {
		t.Fatal("adoption replaced the existing work package")
	}
	for id, task := range after.Tasks {
		if !NativeTaskID(id, "APLECPRODUCT") {
			t.Fatal("task allocated outside the product namespace", id)
		}
		if id != existing.ID && (task.Project != group || len(task.Specifications[0].Units) != 2) {
			t.Fatal("grouped work was fragmented or misrouted")
		}
	}
	specRequest(t, s, Request{Action: "spec.reconcile", SpecID: r.ID})
	if len(snap(t, s).Tasks) != 2 {
		t.Fatal("cross-group existing bindings duplicated")
	}
}

func TestGroupingIsMetadataNotAcceptance(t *testing.T) {
	s := productModelStore(t)
	created := apply(t, s, Request{Action: "task.create", Task: &Task{Title: "Ungrouped work", Scope: "Return a checked result", AcceptanceCriteria: []string{"Result checked"}}})
	task := *created.Task
	if task.Project != "" {
		t.Fatal("a default project was fabricated")
	}
	digest := AuthoredTaskDigest(task)
	before := snap(t, s)
	label := "Website changes"
	apply(t, s, Request{Action: "task.note", TaskID: task.ID, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Metadata: &TaskMetadata{Project: &label}})
	after := snap(t, s).Tasks[task.ID]
	if after.Project != label || AuthoredTaskDigest(after) != digest || TaskRecordPath(task) != TaskRecordPath(after) || after.Claim != nil || QueuePosition(snap(t, s), task.ID) != 0 {
		t.Fatal("grouping changed acceptance, identity, storage or dispatch")
	}
	apply(t, s, Request{Action: "task.cancel", TaskID: task.ID, Reason: "Preserve terminal metadata semantics"})
	before = snap(t, s)
	label = ""
	apply(t, s, Request{Action: "task.note", TaskID: task.ID, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Metadata: &TaskMetadata{Project: &label}})
	if final := snap(t, s).Tasks[task.ID]; final.Project != "" || final.Outcome != "cancelled" {
		t.Fatal("clearing terminal grouping changed outcome")
	}
}
