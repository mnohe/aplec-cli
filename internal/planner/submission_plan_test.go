package planner

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func TestSubmissionAndVerificationPassHaveSeparateForecastDates(t *testing.T) {
	parent := planTask("BASE-0001", "BASE", "PT1H", 0)
	parent.Planning.VerificationEstimate = estimate("PT4H")
	child := planTask("WORK-000001", "WORK", "PT1H", 1)
	child.Planning.VerificationEstimate = estimate("PT1H")
	child.Dependencies = []string{parent.ID}
	child.DependencyMilestones = map[string]string{parent.ID: "submitted"}
	needsPass := planTask("WORK-000002", "WORK", "PT1H", 1)
	needsPass.Planning.VerificationEstimate = estimate("PT1H")
	needsPass.VerificationDependencies = []string{parent.ID}
	options := Options{AsOf: anchor, Tags: []string{"project:WORK"}, Workers: map[string]int{implementer: 3, verifier: 3}}
	result, err := Build([]core.Snapshot{observed(parent, child, needsPass)}, options)
	if err != nil {
		t.Fatal(err)
	}
	checkTimes(t, findRow(t, result, parent.ID), anchor, anchor.Add(5*time.Hour))
	checkTimes(t, findRow(t, result, child.ID), anchor.Add(time.Hour), anchor.Add(3*time.Hour))
	checked := findRow(t, result, needsPass.ID)
	checkTimes(t, checked, anchor, anchor.Add(6*time.Hour))
	if len(checked.Phases) != 2 || !checked.Phases[1].Start.Equal(anchor.Add(5*time.Hour)) ||
		!slices.Equal(checked.VerificationDependencies, []string{parent.ID}) || len(checked.Dependencies) != 0 ||
		!slices.Contains(checked.ForecastConditions, parent.ID+" passes independent verification") || !findRow(t, result, parent.ID).DependencyOnly {
		t.Fatalf("verification wait became an implementation or full closure dependency: %+v", checked)
	}

	parent.Planning.VerificationEstimate = nil
	result, err = Build([]core.Snapshot{observed(parent, child, needsPass)}, options)
	if err != nil {
		t.Fatal(err)
	}
	checkTimes(t, findRow(t, result, child.ID), anchor.Add(time.Hour), anchor.Add(3*time.Hour))
	checked = findRow(t, result, needsPass.ID)
	if len(checked.Phases) != 1 || checked.FinishForecast || !checked.Phases[0].Start.Equal(anchor) {
		t.Fatalf("unknown predecessor PASS suppressed implementation or invented a verification date: %+v", checked)
	}
	if !slices.ContainsFunc(result.Diagnostics, func(d Diagnostic) bool {
		return d.Task == needsPass.ID && d.Role == verifier && strings.Contains(d.Message, "verification pass")
	}) {
		t.Fatal("missing diagnostic for undated verifier-only prerequisite")
	}
	parent.Policy = &core.Policy{Verification: core.Bool(false)}
	result, err = Build([]core.Snapshot{observed(parent, child, needsPass)}, options)
	if err != nil {
		t.Fatal(err)
	}
	if !findRow(t, result, parent.ID).FinishForecast || findRow(t, result, needsPass.ID).FinishForecast {
		t.Fatal("a modeled completion without verification released a verifier-only pass wait")
	}
}

func TestVerifierWaitAllowsCrossPhaseOrdering(t *testing.T) {
	a := planTask("ACTV-0001", "ACTV", "PT1H", 0)
	b := planTask("ACTV-0002", "ACTV", "PT1H", 1)
	a.Planning.VerificationEstimate, b.Planning.VerificationEstimate = estimate("PT1H"), estimate("PT1H")
	a.VerificationDependencies = []string{b.ID}
	b.Dependencies, b.DependencyMilestones = []string{a.ID}, map[string]string{a.ID: "submitted"}
	result, err := Build([]core.Snapshot{observed(a, b)}, Options{AsOf: anchor})
	if err != nil {
		t.Fatal(err)
	}
	checkTimes(t, findRow(t, result, a.ID), anchor, anchor.Add(4*time.Hour))
	checkTimes(t, findRow(t, result, b.ID), anchor.Add(time.Hour), anchor.Add(3*time.Hour))
}

func TestSubmittedMilestoneRequiresCurrentReceiptOrModeledSubmission(t *testing.T) {
	store, err := core.OpenProduct(filepath.Join(t.TempDir(), "store"), "WORK")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	initial, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Apply(core.Request{Action: "policy.set", OperationID: "check-policy", Policy: &core.Policy{Verification: core.Bool(true)}, ExpectedRevision: &initial.Revision, ExpectedCommit: initial.AuthorityCommit}); err != nil {
		t.Fatal(err)
	}
	parent := planTask("WORK-000001", "WORK", "PT1H", 0)
	parent.Scope, parent.AcceptanceCriteria = "Supply the parent handoff", []string{"Provide tested input"}
	parent.Planning.VerificationEstimate = estimate("PT4H")
	child := planTask("WORK-000002", "WORK", "PT1H", 1)
	child.Scope, child.AcceptanceCriteria = "Use the submitted handoff", []string{"Integration passes"}
	child.Policy = &core.Policy{Verification: core.Bool(false)}
	child.Dependencies, child.DependencyMilestones = []string{parent.ID}, map[string]string{parent.ID: "submitted"}
	for _, request := range []core.Request{

		{Action: "task.create", OperationID: "parent", ExecutionKey: "operator", Task: &parent},
		{Action: "task.create", OperationID: "child", ExecutionKey: "operator", Task: &child},
		{Action: "task.planned", OperationID: "plan-parent", TaskID: parent.ID},
		{Action: "queue.add", OperationID: "queue-parent", TaskID: parent.ID},
		{Action: "task.claim", OperationID: "parent-claim", ExecutionKey: "worker", TaskID: parent.ID, Role: implementer, SessionID: "plan-worker"},
		{Action: "task.submit", OperationID: "parent-submit", ExecutionKey: "worker", TaskID: parent.ID, ExpectedClaim: "parent-claim",
			Evidence: []core.Evidence{{Summary: "Tested the submitted input without naming an immutable artifact"}}},
	} {
		if _, err := store.Apply(request); err != nil {
			t.Fatalf("%s: %v", request.Action, err)
		}
	}
	native, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	options := Options{AsOf: time.Now().UTC()}
	result, err := Build([]core.Snapshot{native}, options)
	if err != nil {
		t.Fatal(err)
	}
	checkTimes(t, findRow(t, result, child.ID), options.AsOf, options.AsOf.Add(time.Hour))
	partial := native.Tasks[parent.ID]
	partial.SubmissionOrigin, partial.Output = "", nil
	projected := observed(partial, child)
	result, err = Build([]core.Snapshot{projected}, options)
	if err != nil {
		t.Fatal(err)
	}
	if !findRow(t, result, parent.ID).FinishForecast || findRow(t, result, child.ID).Start != nil {
		t.Fatal("a forecast full completion was substituted for an undated submission")
	}
	options.withoutReceiptProof = true
	result, err = Build([]core.Snapshot{native}, options)
	if err != nil || findRow(t, result, child.ID).Start != nil {
		t.Fatalf("receipt-free projection released a submitted edge: %v", err)
	}
}

func TestAdmissionResourceChecksHealthWithoutReservingCapacity(t *testing.T) {
	first := planTask("ACTV-0001", "ACTV", "PT1H", 0)
	second := planTask("ACTV-0002", "ACTV", "PT1H", 1)
	for _, task := range []*core.Task{&first, &second} {
		task.AdmissionResources = map[string][]string{implementer: {"phone"}}
	}
	input := observed(first, second)
	options := Options{AsOf: anchor, ImplementationOnly: true, Workers: map[string]int{implementer: 2}}
	result, err := Build([]core.Snapshot{input}, options)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Resources) != 1 || result.Resources[0].Name != "phone" {
		t.Fatalf("resource catalog did not discover admission declarations: %+v", result.Resources)
	}
	for _, row := range result.Tasks {
		checkTimes(t, row, anchor, anchor.Add(time.Hour))
		if len(row.Phases[0].Resources) != 0 || !slices.Equal(row.AdmissionResources[implementer], []string{"phone"}) {
			t.Fatalf("admission declaration consumed a phase reservation or disappeared: %+v", row)
		}
	}
	input.Resources = map[string]core.Resource{"phone": {Name: "phone", Capacity: 1, RequiresObservation: true}}
	result, err = Build([]core.Snapshot{input}, options)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range result.Tasks {
		if row.Start != nil || !slices.ContainsFunc(result.Diagnostics, func(d Diagnostic) bool {
			return d.Task == row.ID && d.Role == implementer && d.Code == "admission-resource-unavailable"
		}) {
			t.Fatalf("unobserved admission resource did not leave the task undated: %+v", row)
		}
	}
}
