package core

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReconciliationExecutionGraphAndAtomicScheduling(t *testing.T) {
	s := productModelStore(t)
	r := specFixture()
	r.Requirements[0].Variants = []string{"api", "ui"}
	recordSpecification(t, s, r)
	plan := &SpecReconciliationPlan{Packages: []SpecWorkPackage{
		{Ref: "api", Units: []AcceptanceUnit{{"UC-001", "api"}}, ExecutionPlan: ExecutionPlan{Steps: []string{"Implement API", "Check API"}}},
		{Ref: "ui", Units: []AcceptanceUnit{{"UC-001", "ui"}}, ExecutionPlan: ExecutionPlan{DependsOn: []PackageDependency{{Package: "api"}}, Steps: []string{"Implement screen"}}},
	}}
	before := snap(t, s)
	plan.Packages[0].DependsOn = []PackageDependency{{Package: "ui"}}
	if _, err := ProposedSpecReconciliation(before, r.ID, plan, ""); err == nil {
		t.Fatal("cycle accepted")
	}
	bad := Request{OperationID: "cyclic-plan", Action: "spec.reconcile", ExecutionKey: "human", SpecID: r.ID, Reconciliation: plan, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Reject cycle"}
	if _, err := s.Apply(bad); err == nil {
		t.Fatal("cyclic application succeeded")
	}
	if got := snap(t, s); got.AuthorityCommit != before.AuthorityCommit || len(got.Tasks) != 0 {
		t.Fatal("failed plan published partial work")
	}
	plan.Packages[0].DependsOn = nil
	result := specRequest(t, s, Request{Action: "spec.reconcile", SpecID: r.ID, Reconciliation: plan})
	var api, ui string
	for id, task := range result.RelatedTasks {
		if len(task.Steps) == 2 {
			api = id
		} else {
			ui = id
		}
	}
	if api == "" || ui == "" || len(result.RelatedTasks[ui].Dependencies) != 1 || result.RelatedTasks[ui].Dependencies[0] != api {
		t.Fatal("package references were not resolved", result.RelatedTasks)
	}
	if len(QueueTaskIDs(snap(t, s))) != 0 {
		t.Fatal("application implicitly scheduled work")
	}
	before = snap(t, s)
	request := Request{OperationID: "schedule-plan", Action: "spec.schedule", ExecutionKey: "human", SpecID: r.ID, SpecSchedule: &SpecSchedule{ReconciliationOperation: result.OperationID, TaskIDs: []string{api, "APLECPRODUCT-FFFFFF"}}, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Queue accepted implementation"}
	if _, err := s.Apply(request); err == nil {
		t.Fatal("out-of-plan task accepted")
	}
	if snap(t, s).AuthorityCommit != before.AuthorityCommit {
		t.Fatal("partial schedule committed")
	}
	request.SpecSchedule.TaskIDs = []string{api, ui}
	queued, err := s.Apply(request)
	if err != nil {
		t.Fatal(err)
	}
	if len(queued.Queue.Tasks) != 2 {
		t.Fatal("selection was not queued")
	}
	if replay, err := s.Apply(request); err != nil || replay.Revision != queued.Revision {
		t.Fatal("schedule replay changed result", err)
	}
}

func reassessmentFixture() (Snapshot, SpecRevision, ReassessmentSelection) {
	a := specFixture()
	a.Files["other.adoc"] = "Unrelated contract v1"
	a.Requirements[0].Inputs = []string{"spec.adoc"}
	b := a
	b.Files = map[string]string{"spec.adoc": a.Files["spec.adoc"], "other.adoc": "Unrelated contract v2"}
	from, to := SpecDigest(a), SpecDigest(b)
	unit := AcceptanceUnit{"UC-001", "nominal"}
	artifact := OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}
	e := Evidence{Summary: "Observed acceptance", Reference: "checks/result.json", Check: &ConformanceCheck{SpecID: a.ID, Baseline: from, Unit: unit, Artifact: artifact, Name: "behaviour", Environment: "isolated", Outcome: "passed"}}
	task := Task{ID: "work", Submitted: true, Verification: "passed", Output: &artifact, Specifications: []SpecBinding{{ID: a.ID, Baseline: from, Units: []AcceptanceUnit{unit}}}, Implementers: []string{"implementation-run"}, History: []Event{{Action: "task.verify", OperationID: "verified", ExecutionKey: "check-run", Evidence: []Evidence{e}}}}
	s := Snapshot{Specifications: map[string]Specification{a.ID: {ID: a.ID, Current: to, Revisions: map[string]SpecRevision{from: a, to: b}}}, Tasks: map[string]Task{"work": task}, Revision: 4}
	p := ReassessmentSelection{TaskID: "work", ObservationOperationID: "verified", SourceBaseline: from, TargetBaseline: to, Unit: unit, EvidenceReference: e.Reference}
	return s, b, p
}

func TestReassessmentCarriesOnlyApplicableOriginalEvidence(t *testing.T) {
	s, b, p := reassessmentFixture()
	preview, err := ProposedSpecReassessment(s, b.ID)
	if err != nil || len(preview) != 1 || !preview[0].Eligible {
		t.Fatal(preview, err)
	}
	r := Request{OperationID: "assessed", Action: "spec.reassess", SpecID: b.ID, Reassessment: &SpecReassessment{Selections: []ReassessmentSelection{p}}, ExpectedRevision: &s.Revision, ExpectedCommit: "observed", Reason: "Only unrelated contract changed"}
	if err := applySpecReassessment(&s, r); err != nil {
		t.Fatal(err)
	}
	coverage, err := SpecCoverage(s, b.ID)
	if err != nil || coverage[0].Status != "passed" || len(coverage[0].Applicability) != 1 {
		t.Fatal(coverage, err)
	}
	if coverage[0].Evidence[0].Check.Baseline != p.SourceBaseline || s.Tasks["work"].Specifications[0].Baseline != p.SourceBaseline {
		t.Fatal("reassessment rewrote history")
	}
	task := s.Tasks["work"]
	changed := *task.Output
	changed.Value = strings.Repeat("b", 64)
	task.Output = &changed
	s.Tasks["work"] = task
	coverage, err = SpecCoverage(s, b.ID)
	if err != nil || coverage[0].Status == "passed" {
		t.Fatal("different artifact inherited a pass", err)
	}
}

func TestReassessmentUsesSubmissionChecksWithoutAnIdentityWorkflow(t *testing.T) {
	s, b, p := reassessmentFixture()
	task := s.Tasks["work"]
	task.Verification = "skipped"
	task.History[0].Action = "task.submit"
	task.History[0].OperationID = "submitted"
	task.History[0].ExecutionKey = "implementation-run"
	s.Tasks["work"] = task
	p.ObservationOperationID = "submitted"
	if _, err := eligibleReassessment(s, b.ID, p); err != nil {
		t.Fatal("passing observation required a prescribed verifier", err)
	}
	b.Files["spec.adoc"] += "include::shared.adoc[]\n"
	b.Files["shared.adoc"] = "Changed shared contract"
	spec := s.Specifications[b.ID]
	spec.Revisions[p.TargetBaseline] = b
	s.Specifications[b.ID] = spec
	if _, err := eligibleReassessment(s, b.ID, p); err == nil {
		t.Fatal("changed included contract was ignored")
	}
}

func TestGitAttributionAndActorFreeRequests(t *testing.T) {
	s := productModelStore(t)
	for _, args := range [][]string{{"config", "user.name", "Configured Operator"}, {"config", "user.email", "operator@example.test"}} {
		if _, err := gitText(context.Background(), s.path, args...); err != nil {
			t.Fatal(err)
		}
	}
	r := specFixture()
	recordSpecification(t, s, r)
	got, err := gitText(context.Background(), s.path, "show", "-s", "--format=%an <%ae>|%cn <%ce>", AuthorityRef)
	if err != nil || got != "Configured Operator <operator@example.test>|Configured Operator <operator@example.test>" {
		t.Fatal("Git attribution was overridden", got, err)
	}
	for _, raw := range []string{`{"action":"spec.record","actor_id":"owner"}`, `{"action":"spec.record","execution_key":"owner"}`, `{"action":"grant.create","grant":{}}`} {
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.DisallowUnknownFields()
		var req Request
		if err := decoder.Decode(&req); err == nil {
			t.Fatal("caller identity accepted", raw)
		}
	}
	before := snap(t, s)
	if _, err := s.Apply(Request{OperationID: "actor-attempt", Action: "actor.register"}); err == nil {
		t.Fatal("actor registration still supported")
	}
	if snap(t, s).AuthorityCommit != before.AuthorityCommit {
		t.Fatal("removed operation mutated the store")
	}
}

func TestReassessmentRefusesChangedUnknownAndSupersededEvidence(t *testing.T) {
	for _, kind := range []string{"acceptance", "inputs", "failed", "superseded", "missing-reference", "governing"} {
		t.Run(kind, func(t *testing.T) {
			s, b, p := reassessmentFixture()
			task := s.Tasks["work"]
			switch kind {
			case "acceptance":
				b.Files["spec.adoc"] += "Changed behaviour"
			case "inputs":
				b.Requirements = append([]SpecRequirement(nil), b.Requirements...)
				b.Requirements[0].Inputs = nil
			case "failed":
				task.Verification = "failed"
			case "superseded":
				task.History = append(task.History, Event{Action: "task.verify", OperationID: "new-verdict"})
			case "missing-reference":
				p.EvidenceReference = "missing"
			case "governing":
				b.Governing = []SpecBinding{{ID: "unknown", Baseline: strings.Repeat("a", 64)}}
			}
			s.Tasks["work"] = task
			spec := s.Specifications[b.ID]
			spec.Revisions[p.TargetBaseline] = b
			s.Specifications[b.ID] = spec
			if _, err := eligibleReassessment(s, b.ID, p); err == nil {
				t.Fatal("inapplicable evidence accepted")
			}
		})
	}
}

func TestTrackingSkillInstalledAndPreservedThroughRestore(t *testing.T) {
	store, err := OpenProduct(filepath.Join(t.TempDir(), "source"), "BUNDLE")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	data, err := os.ReadFile(filepath.Join(store.path, trackingSkillPath))
	if err != nil || !bytes.Contains(data, []byte("name: aplec-tracking")) {
		t.Fatal("skill missing", err)
	}
	guide, err := os.ReadFile(filepath.Join(store.path, "AGENTS.md"))
	if err != nil || !bytes.Contains(guide, []byte("aplec-tracking/SKILL.md")) {
		t.Fatal("discovery missing", err)
	}
	backup := filepath.Join(t.TempDir(), "backup.json")
	if err := store.Backup(backup); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	target := filepath.Join(t.TempDir(), "restored")
	if err := Restore(target, f); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(target, trackingSkillPath))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("restoration changed bundled skill", err)
	}
	files := map[string]canonicalFile{trackingSkillPath: {Mode: "100644", Data: []byte("Local custom instructions")}, "AGENTS.md": {Mode: "100644", Data: []byte("Local database guidance\n")}}
	if err := installTrackingBundle(files, false); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(files["AGENTS.md"].Data), "Local database guidance") {
		t.Fatal("local discovery instructions overwritten")
	}
	if err := installTrackingBundle(files, true); err == nil {
		t.Fatal("custom skill overwritten")
	}
	if string(files[trackingSkillPath].Data) != "Local custom instructions" {
		t.Fatal("custom instructions lost")
	}
}

func TestTrackingSkillUpdatePreservesUncommittedCustomisation(t *testing.T) {
	store := productModelStore(t)
	path := filepath.Join(store.path, trackingSkillPath)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	custom := append(append([]byte(nil), original...), []byte("\nLocal product guidance.\n")...)
	if err := os.WriteFile(path, custom, 0600); err != nil {
		t.Fatal(err)
	}
	before := snap(t, store)
	request := Request{Action: "store.skill.update", OperationID: "update-skill", ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Update bundled guidance"}
	if _, err := store.Apply(request); err == nil {
		t.Fatal("uncommitted skill customisation was overwritten")
	}
	if after := snap(t, store); after.AuthorityCommit != before.AuthorityCommit {
		t.Fatal("refused skill update changed authority")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, custom) {
		t.Fatal("local guidance lost", err)
	}
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	result, err := store.Apply(request)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := store.Apply(request); err != nil || result.Revision != replay.Revision {
		t.Fatal("skill update replay changed its receipt", err)
	}
}
