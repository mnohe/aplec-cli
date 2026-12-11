package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func specFixture() SpecRevision {
	return SpecRevision{ID: "demo:behaviour", Title: "Observable behaviour", EntryPoint: "spec.adoc", Files: map[string]string{"spec.adoc": "= Behaviour\n\nReturn the declared result.\n"}, Requirements: []SpecRequirement{{ID: "UC-001", Title: "Return result", Path: "spec.adoc", Variants: []string{"nominal"}}}}
}

func TestSpecificationCoverageRetainsNegativeObservations(t *testing.T) {
	r := specFixture()
	baseline := SpecDigest(r)
	unit := AcceptanceUnit{"UC-001", "nominal"}
	artifact := OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}
	snapshot := Snapshot{Specifications: map[string]Specification{r.ID: {ID: r.ID, Current: baseline, Revisions: map[string]SpecRevision{baseline: r}}}, Tasks: map[string]Task{}}
	for _, outcome := range []string{"failed", "skipped", "unavailable", "passed"} {
		check := &ConformanceCheck{SpecID: r.ID, Baseline: baseline, Unit: unit, Artifact: artifact, Name: "behaviour", Environment: "qualified fixture", Outcome: outcome}
		evidence := []Evidence{{Summary: "Named observation", Reference: "evidence/result.json", Check: check}}
		verdict := "failed"
		if outcome == "passed" {
			verdict = "passed"
		}
		task := Task{ID: "work", Specifications: []SpecBinding{{ID: r.ID, Baseline: baseline, Units: []AcceptanceUnit{unit}}}, Submitted: true, Output: &artifact, Verification: verdict, Implementers: []string{"worker"}, History: []Event{{Action: "task.verify", ExecutionKey: "checker", Evidence: evidence}}}
		snapshot.Tasks[task.ID] = task
		items, e := SpecCoverage(snapshot, r.ID)
		if e != nil || len(items) != 1 || items[0].Status != outcome || len(items[0].Evidence) != 1 {
			t.Fatalf("lost %s observation: %+v %v", outcome, items, e)
		}
		if outcome != "passed" && validateConformance(snapshot, task, Request{Action: "task.verify", Outcome: "passed", Evidence: evidence}) == nil {
			t.Fatal("negative or unknown evidence promoted to a passing verdict")
		}
	}
}

func TestSpecificationSharedGoverningGraphIsResolvedOnce(t *testing.T) {
	snapshot := Snapshot{Specifications: map[string]Specification{}}
	var latest SpecRevision
	for i := 0; i < 35; i++ {
		latest = specFixture()
		latest.ID = fmt.Sprintf("dag-%02d", i)
		for previous := max(0, i-2); previous < i; previous++ {
			id := fmt.Sprintf("dag-%02d", previous)
			latest.Governing = append(latest.Governing, SpecBinding{ID: id, Baseline: snapshot.Specifications[id].Current})
		}
		baseline := SpecDigest(latest)
		snapshot.Specifications[latest.ID] = Specification{ID: latest.ID, Current: baseline, Revisions: map[string]SpecRevision{baseline: latest}}
	}
	task := Task{Specifications: []SpecBinding{{ID: latest.ID, Baseline: SpecDigest(latest), Units: []AcceptanceUnit{{"UC-001", "nominal"}}}}}
	if why := SpecificationProblem(snapshot, task); why != "" {
		t.Fatal(why)
	}
}

func TestSpecificationBoundWorkCanBeGroupedAndExplicitlyDeferred(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	r := specFixture()
	r.Requirements[0].Variants = append(r.Requirements[0].Variants, "failure")
	recordSpecification(t, s, r)
	task := Task{ID: "PROJ-000010", Project: "PROJ", Title: "Implement the coherent result contract", Specifications: []SpecBinding{{ID: r.ID, Baseline: fixtureRevision(t, s, r.ID), Units: []AcceptanceUnit{{"UC-001", "nominal"}, {"UC-001", "failure"}}}}}
	apply(t, s, Request{Action: "task.create", Task: &task})
	specRequest(t, s, Request{Action: "spec.reconcile", SpecID: r.ID})
	if len(snap(t, s).Tasks) != 1 {
		t.Fatal("grouped work was duplicated by reconciliation")
	}
	apply(t, s, Request{Action: "queue.add", TaskID: task.ID})
	apply(t, s, Request{Action: "task.defer", TaskID: task.ID, Reason: "Refine the execution decomposition"})
	v := snap(t, s)
	if SpecificationStatus(v, v.Tasks[task.ID]) != "planning" || len(TaskBlockers(v, v.Tasks[task.ID])) == 0 {
		t.Fatal("specification binding overrode an explicit planning hold")
	}
	rejects(t, s, Request{Action: "task.claim", TaskID: task.ID, ExecutionKey: "worker", Role: "implementer", SessionID: "deferred"})
	apply(t, s, Request{Action: "task.planned", TaskID: task.ID})
	if SpecificationStatus(snap(t, s), snap(t, s).Tasks[task.ID]) != "planned" {
		t.Fatal("explicitly planned work did not resume readiness")
	}
}

func TestSpecificationBackupRestoreAndExactReceipt(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	r := specFixture()
	token := writeFixtureSpecification(t, s, r)
	v := snap(t, s)
	req := Request{Action: "spec.commit", OperationID: "retained-spec", SpecCommit: &SpecCommit{ExpectedContent: token}, ExpectedRevision: &v.Revision, ExpectedCommit: v.AuthorityCommit, Reason: "Preserve declared intent"}
	result, err := s.Apply(req)
	if err != nil {
		t.Fatal(err)
	}
	specRequest(t, s, Request{Action: "spec.reconcile", SpecID: r.ID})
	backup := filepath.Join(t.TempDir(), "backup.json")
	if err = s.Backup(backup); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "restored")
	if err = Restore(destination, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	after := snap(t, restored)
	if after.Specifications[r.ID].Current != fixtureRevision(t, s, r.ID) || len(after.Tasks) != 1 {
		t.Fatal("restore lost baseline or derived work")
	}
	replayed, err := restored.Apply(req)
	if err != nil || !sameSemantic(result, replayed) {
		t.Fatalf("restored specification receipt: %v", err)
	}
	for _, task := range after.Tasks {
		if len(SpecificationInputs(after, task)) != 1 {
			t.Fatal("restore lost execution input")
		}
	}
}

func TestSpecificationConcurrentReconcileUsesObservedGuard(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	r := specFixture()
	recordSpecification(t, s, r)
	v := snap(t, s)
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, operation := range []string{"reconcile-a", "reconcile-b"} {
		wg.Add(1)
		go func(operation string) {
			defer wg.Done()
			_, err := s.Apply(Request{Action: "spec.reconcile", SpecID: r.ID, OperationID: operation, ExecutionKey: "human", ExpectedRevision: &v.Revision, ExpectedCommit: v.AuthorityCommit, ExpectedReconciled: &v.ReconciledCommit, Reason: "Apply observed proposal"})
			results <- err
		}(operation)
	}
	wg.Wait()
	close(results)
	passed := 0
	for err := range results {
		if err == nil {
			passed++
		}
	}
	if passed != 1 || len(snap(t, s).Tasks) != 1 {
		t.Fatal("concurrent stale reconciliation duplicated work")
	}
}

func TestSpecificationChangeFencesLiveAttemptWithoutErasingCustody(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	r := specFixture()
	recordSpecification(t, s, r)
	specRequest(t, s, Request{Action: "spec.reconcile", SpecID: r.ID})
	v := snap(t, s)
	var id string
	for key := range v.Tasks {
		id = key
	}
	apply(t, s, Request{Action: "queue.add", TaskID: id})
	claim(t, s, id, "worker", "implementer")
	before := snap(t, s).Tasks[id]
	r.Files["spec.adoc"] += "New intended behaviour.\n"
	recordSpecification(t, s, r)
	after := snap(t, s).Tasks[id]
	if after.Claim == nil || after.Claim.OperationID != before.Claim.OperationID || len(SpecificationInputs(snap(t, s), after)) != 1 {
		t.Fatal("new intent erased live custody or immutable inputs")
	}
	artifact := OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}
	rejects(t, s, Request{Action: "task.submit", TaskID: id, ExecutionKey: "worker", Output: &artifact, Evidence: []Evidence{{Summary: "stale attempt"}}})
	if ClaimDependencyProblem(snap(t, s), after) == "" {
		t.Fatal("monitor cannot observe stale specification")
	}
}

func specRequest(t *testing.T, s *Store, r Request) Result {
	t.Helper()
	v := snap(t, s)
	r.ExpectedRevision = &v.Revision
	r.ExpectedCommit = v.AuthorityCommit
	if r.Action == "spec.reconcile" {
		tag := v.ReconciledCommit
		r.ExpectedReconciled = &tag
	}
	r.Reason = "Exercise specification contract"
	return apply(t, s, r)
}

func TestSpecificationReconciliationVerificationAndChange(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	r := specFixture()
	recordSpecification(t, s, r)
	specRequest(t, s, Request{Action: "spec.reconcile", SpecID: r.ID})
	v := snap(t, s)
	if len(v.Tasks) != 1 || len(QueueTaskIDs(v)) != 0 {
		t.Fatal("reconciliation duplicated or scheduled work")
	}
	var id string
	for key, task := range v.Tasks {
		id = key
		if task.Scope != "" || len(task.AcceptanceCriteria) != 0 || len(task.Specifications) != 1 {
			t.Fatal("duplicated authored contract")
		}
	}
	specRequest(t, s, Request{Action: "spec.reconcile", SpecID: r.ID})
	if len(snap(t, s).Tasks) != 1 {
		t.Fatal("reconciliation is not idempotent")
	}
	apply(t, s, Request{Action: "policy.set", ExpectedRevision: revision(t, s), AgentCLIs: []string{"first", "second"}, Policy: &Policy{}})
	apply(t, s, Request{Action: "queue.add", TaskID: id})
	claim(t, s, id, "worker", "implementer")
	artifact := OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}
	apply(t, s, Request{Action: "task.submit", TaskID: id, ExecutionKey: "worker", Output: &artifact, Evidence: []Evidence{{Summary: "Implementation retained"}}})
	implementationClaim := snap(t, s).Tasks[id].Claim
	apply(t, s, Request{Action: "task.settle", TaskID: id, ExpectedClaim: implementationClaim.OperationID, Reason: "Fixture execution and cleanup confirmed"})
	claim(t, s, id, "checker", "verifier")
	verifier := snap(t, s).Tasks[id]
	rejects(t, s, Request{Action: "task.verify", TaskID: id, ExecutionKey: "checker", ExpectedClaim: verifier.Claim.OperationID, Outcome: "passed", Evidence: []Evidence{{Summary: "Unqualified assertion"}}})
	check := &ConformanceCheck{SpecID: r.ID, Baseline: fixtureRevision(t, s, r.ID), Unit: AcceptanceUnit{"UC-001", "nominal"}, Artifact: artifact, Name: "behaviour-e2e", Environment: "isolated fixture", Outcome: "passed"}
	apply(t, s, Request{Action: "task.verify", TaskID: id, ExecutionKey: "checker", Outcome: "passed", Evidence: []Evidence{{Summary: "Observed exact result", Reference: "evidence/result.json", Check: check}}})
	verificationClaim := snap(t, s).Tasks[id].Claim
	apply(t, s, Request{Action: "task.settle", TaskID: id, ExpectedClaim: verificationClaim.OperationID, Reason: "Verifier fixture execution and cleanup confirmed"})
	coverage, err := SpecCoverage(snap(t, s), r.ID)
	if err != nil || len(coverage) != 1 || coverage[0].Status != "passed" {
		t.Fatalf("missing qualified coverage: %+v %v", coverage, err)
	}
	apply(t, s, Request{Action: "task.complete", TaskID: id, ExecutionKey: "worker"})
	if work, err := ProposedSpecWork(snap(t, s), r.ID); err != nil || len(work) != 0 {
		t.Fatalf("applicable independently passed obligations produced new implementation work: %+v %v", work, err)
	}
	r.Files["spec.adoc"] += "Now return the revised result.\n"
	recordSpecification(t, s, r)
	v = snap(t, s)
	if v.Tasks[id].Outcome != "done" || SpecificationProblem(v, v.Tasks[id]) == "" {
		t.Fatal("changed intent erased history or retained current conformance")
	}
	coverage, err = SpecCoverage(v, r.ID)
	if err != nil || coverage[0].Status == "passed" {
		t.Fatal("stale pass remained applicable")
	}
	specRequest(t, s, Request{Action: "spec.reconcile", SpecID: r.ID})
	if len(snap(t, s).Tasks) != 2 {
		t.Fatal("changed intent did not produce bounded new work")
	}
}

func TestSpecificationGuardsReplayAndRetainedInputs(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	r := specFixture()
	token := writeFixtureSpecification(t, s, r)
	v := snap(t, s)
	req := Request{Action: "spec.commit", SpecCommit: &SpecCommit{ExpectedContent: token}, OperationID: "spec-original", ExpectedRevision: &v.Revision, ExpectedCommit: v.AuthorityCommit, Reason: "Record intended behaviour"}
	first, err := s.Apply(req)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.Apply(req)
	if err != nil || first.OperationID != replay.OperationID || first.Revision != replay.Revision {
		t.Fatal("exact receipt replay failed")
	}
	req.SpecCommit = &SpecCommit{ExpectedContent: strings.Repeat("a", 64)}
	if _, err = s.Apply(req); err == nil {
		t.Fatal("changed retry accepted")
	}
	v = snap(t, s)
	req.OperationID = "spec-stale-observation"
	req.ExpectedRevision = &v.Revision
	if _, err = s.Apply(req); err == nil {
		t.Fatal("recording intent accepted a revision and commit from different observations")
	}
	if len(snap(t, s).Specifications[r.ID].Revisions) != 1 {
		t.Fatal("failed operations changed baseline history")
	}
	inputs := SpecificationInputs(snap(t, s), Task{Specifications: []SpecBinding{{ID: r.ID, Baseline: fixtureRevision(t, s, r.ID)}}})
	if len(inputs) != 1 {
		t.Fatal("missing worker input snapshot")
	}
	var export bytes.Buffer
	if err = s.Export(&export); err != nil {
		t.Fatal(err)
	}
}

func TestSpecificationValidationRejectsForgedInputs(t *testing.T) {
	r := specFixture()
	for _, bad := range []string{"../outside", "/absolute", "drive:file", "a\\b"} {
		r = specFixture()
		r.Files = map[string]string{bad: "content"}
		r.EntryPoint = bad
		r.Requirements[0].Path = bad
		if ValidateSpecRevision(r) == nil {
			t.Fatalf("unsafe path accepted: %s", bad)
		}
	}
	r = specFixture()
	r.Files["spec.adoc"] = "include::missing.adoc[]\n"
	if ValidateSpecRevision(r) == nil {
		t.Fatal("undeclared include accepted")
	}
	r = specFixture()
	r.Files["spec.adoc"] = "include::https://example.invalid/a[]\n"
	if ValidateSpecRevision(r) == nil {
		t.Fatal("remote include accepted")
	}
}

// Test fixtures author native Git specifications; they do not emulate the removed ingestion API.
func writeFixtureSpecification(t *testing.T, s *Store, r SpecRevision) string {
	t.Helper()
	prefix := "specs/" + strings.ReplaceAll(r.ID, ":", "_") + "/"
	d := SpecDeclaration{ID: r.ID, Title: r.Title, EntryPoint: prefix + r.EntryPoint, Requirements: append([]SpecRequirement(nil), r.Requirements...)}
	for i := range d.Requirements {
		d.Requirements[i].Path = prefix + d.Requirements[i].Path
		d.Requirements[i].Inputs = append([]string(nil), d.Requirements[i].Inputs...)
		for j := range d.Requirements[i].Inputs {
			d.Requirements[i].Inputs[j] = prefix + d.Requirements[i].Inputs[j]
		}
	}
	for _, binding := range r.Governing {
		d.Governing = append(d.Governing, binding.ID)
	}
	for name, body := range r.Files {
		if name != r.EntryPoint {
			d.Constituents = append(d.Constituents, prefix+name)
		}
		filename := filepath.Join(s.path, filepath.FromSlash(prefix+name))
		if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.path, filepath.FromSlash(prefix+"contract.aplec.json")), data, 0600); err != nil {
		t.Fatal(err)
	}
	_, token, err := ReadWorkingSpecifications(s.path)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func recordSpecification(t *testing.T, s *Store, r SpecRevision) Result {
	t.Helper()
	token := writeFixtureSpecification(t, s, r)
	result := specRequest(t, s, Request{Action: "spec.commit", SpecCommit: &SpecCommit{ExpectedContent: token}})
	// These fixtures deliberately need durable references for manually bound tasks.
	tree, err := gitText(context.Background(), s.path, "rev-parse", AuthorityRef+":specs")
	if err != nil {
		t.Fatal(err)
	}
	message, err := gitText(context.Background(), s.path, "show", "-s", "--format=%B", AuthorityRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = gitText(context.Background(), s.path, "commit", "--amend", "-m", message+"\n\nSpec-Revision-ID: "+newID()+"\nSpec-Tree: "+tree); err != nil {
		t.Fatal(err)
	}
	return result
}

func fixtureRevision(t *testing.T, s *Store, id string) string {
	t.Helper()
	return snap(t, s).Specifications[id].Current
}
