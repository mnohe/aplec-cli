package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func semanticFixture(t *testing.T) (*Store, AssessmentRecord, string) {
	t.Helper()
	st := gitSpecificationStore(t)
	writeGitSpecification(t, st, "= Feature\nReturn 42 for API and UI.\n")
	if _, e := gitText(context.Background(), st.path, "add", "specs"); e != nil {
		t.Fatal(e)
	}
	if _, e := gitText(context.Background(), st.path, "-c", "user.name=Acceptance", "-c", "user.email=acceptance@example.invalid", "commit", "-qm", "Specify feature"); e != nil {
		t.Fatal(e)
	}
	product := filepath.Join(t.TempDir(), "product")
	if e := os.MkdirAll(product, 0700); e != nil {
		t.Fatal(e)
	}
	if _, e := gitText(context.Background(), product, "init", "-q"); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(product, "value.txt"), []byte("41\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := gitText(context.Background(), product, "add", "."); e != nil {
		t.Fatal(e)
	}
	if _, e := gitText(context.Background(), product, "-c", "user.name=Acceptance", "-c", "user.email=acceptance@example.invalid", "commit", "-qm", "Fixture"); e != nil {
		t.Fatal(e)
	}
	input, e := CaptureProduct(context.Background(), "product", product, "")
	if e != nil {
		t.Fatal(e)
	}
	s := snap(t, st)
	tree, e := CurrentAssessmentSpecTree(st.path)
	if e != nil {
		t.Fatal(e)
	}
	doc, _ := assessmentDocument(s, "demo:feature")
	ev := AssessmentEvidence{ID: "actual-check", Component: "product", Argv: []string{"fixture-check"}, ExitCode: 1, Output: "actual=41 expected=42", ExecutableDigest: strings.Repeat("a", 64), EnvironmentDigest: strings.Repeat("b", 64), Directory: product, StartedAt: "2026-12-10T00:00:00Z", CompletedAt: "2026-12-10T00:00:01Z"}
	SealAssessmentEvidence(&ev)
	a := AssessmentRecord{ID: "semantic-1", StoreID: s.StoreID, SpecID: "demo:feature", SpecTree: tree, SpecDigest: SpecDigest(doc), Products: []ProductInput{input}, Provider: "test-provider", Model: "test-model", SessionID: "fixture-session", StartedAt: "2026-12-10T00:00:00Z", CompletedAt: "2026-12-10T00:01:00Z", ExecutionDigest: strings.Repeat("a", 64), Usage: map[string]any{}, Evidence: []AssessmentEvidence{ev}, Limitations: []string{"synthetic test fixture, no real provider qualification"}, Findings: []AssessmentFinding{{ID: "api-result", Requirement: "UC-001", Variant: "api", Verdict: "violation", Confidence: "high", Requires: "42", Observed: "41", Remediation: "Return 42", Evidence: []string{"actual-check"}}, {ID: "ui-result", Requirement: "UC-001", Variant: "ui", Verdict: "insufficient_evidence", Confidence: "low", Requires: "42", Observed: "No UI behaviour observed", Evidence: []string{}}}}
	return st, a, product
}
func retainSemantic(t *testing.T, st *Store, a AssessmentRecord) {
	t.Helper()
	if _, e := st.Apply(Request{OperationID: "retain-" + a.ID, Action: "assessment.record", Assessment: &a}); e != nil {
		t.Fatal(e)
	}
}
func saveSemanticPlan(t *testing.T, st *Store, a AssessmentRecord, direction string) RemediationPlan {
	t.Helper()
	p, e := NewRemediationPlan(snap(t, st), []string{a.ID}, direction)
	if e != nil {
		t.Fatal(e)
	}
	result, e := st.Apply(Request{OperationID: "save-" + p.ID, Action: "assessment.plan", RemediationPlan: &p})
	if e != nil {
		t.Fatal(e)
	}
	return *result.RemediationPlan
}

func TestSemanticAssessmentExactPlansBothDirectionsAndConcurrentRetry(t *testing.T) {
	for _, direction := range []string{"product", "spec"} {
		t.Run(direction, func(t *testing.T) {
			st, a, _ := semanticFixture(t)
			retainSemantic(t, st, a)
			p := saveSemanticPlan(t, st, a, direction)
			if p.Applied || len(p.Tasks) != 1 || len(snap(t, st).Tasks) != 0 || p.Tasks[0].ID == "" {
				t.Fatal("preview did not freeze exact single discrepancy task", p)
			}
			var wg sync.WaitGroup
			errs := make(chan error, 2)
			for _, op := range []string{"apply-a", "apply-b"} {
				wg.Add(1)
				go func(op string) {
					defer wg.Done()
					_, e := st.Apply(Request{OperationID: op, Action: "assessment.materialize", PlanID: p.ID})
					errs <- e
				}(op)
			}
			wg.Wait()
			close(errs)
			for e := range errs {
				if e != nil {
					t.Fatal(e)
				}
			}
			s := snap(t, st)
			if len(s.Tasks) != 1 || !s.RemediationPlans[p.ID].Applied {
				t.Fatal("retry duplicated tasks or lost applied plan")
			}
			task := s.Tasks[p.Tasks[0].ID]
			if task.Title != p.Tasks[0].Title || task.Scope != p.Tasks[0].Scope || strings.Join(task.AcceptanceCriteria, "\n") != strings.Join(p.Tasks[0].AcceptanceCriteria, "\n") {
				t.Fatal("saved authored tasks changed during materialisation")
			}
			if QueuePosition(s, task.ID) != 0 {
				t.Fatal("reconciliation silently enqueued task")
			}
			if _, e := st.Apply(Request{OperationID: "apply-a", Action: "assessment.materialize", PlanID: p.ID}); e != nil {
				t.Fatal("durable replay failed", e)
			}
		})
	}
}
func TestSemanticAssessmentTruthfulnessAndFreshness(t *testing.T) {
	st, a, product := semanticFixture(t)
	s := snap(t, st)
	if e := ValidateAssessment(s, a); e != nil {
		t.Fatal(e)
	}
	for _, mutate := range []func(*AssessmentRecord){func(a *AssessmentRecord) { a.Findings[1].Verdict = "conformant" }, func(a *AssessmentRecord) { a.Findings = a.Findings[:1] }, func(a *AssessmentRecord) { a.Findings[0].Evidence = nil }, func(a *AssessmentRecord) { a.SpecDigest = strings.Repeat("b", 64) }} {
		raw := a
		raw.Findings = append([]AssessmentFinding(nil), a.Findings...)
		mutate(&raw)
		if e := ValidateAssessment(s, raw); e == nil {
			t.Fatal("accepted unsupported assessment", raw)
		}
	}
	retainSemantic(t, st, a)
	p := saveSemanticPlan(t, st, a, "product")
	if e := os.WriteFile(filepath.Join(product, "value.txt"), []byte("43\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := st.Apply(Request{OperationID: "stale-product", Action: "assessment.materialize", PlanID: p.ID}); e == nil || !strings.Contains(e.Error(), "stale") {
		t.Fatal("stale product plan accepted", e)
	}
	if len(snap(t, st).Tasks) != 0 {
		t.Fatal("stale apply mutated tasks")
	}
}
func TestSemanticFindingDismissalInvalidatesPlanWithoutPass(t *testing.T) {
	st, a, _ := semanticFixture(t)
	retainSemantic(t, st, a)
	p := saveSemanticPlan(t, st, a, "product")
	d := FindingDisposition{ID: "dismissal", AssessmentID: a.ID, FindingID: a.Findings[0].ID, Kind: "dismissed", Reason: "Operator accepts this behaviour", At: "2026-12-10T00:02:00Z"}
	if _, e := st.Apply(Request{OperationID: "dismiss", Action: "assessment.disposition", Disposition: &d}); e != nil {
		t.Fatal(e)
	}
	if _, e := st.Apply(Request{OperationID: "stale-disposition", Action: "assessment.materialize", PlanID: p.ID}); e == nil {
		t.Fatal("changed finding decision did not fence saved plan")
	}
	s := snap(t, st)
	if s.Assessments[a.ID].Findings[0].Verdict != "violation" {
		t.Fatal("dismissal turned violation into verified conformance")
	}
	next, e := NewRemediationPlan(s, []string{a.ID}, "spec")
	if e != nil || len(next.Tasks) != 0 {
		t.Fatal("explicit dismissal not respected", e, next)
	}
}
func TestSemanticAssessmentAuthoredSpecChangeFencesPlan(t *testing.T) {
	st, a, _ := semanticFixture(t)
	retainSemantic(t, st, a)
	p := saveSemanticPlan(t, st, a, "spec")
	writeGitSpecification(t, st, "= Feature\nReturn 99 now.\n")
	if _, e := st.Apply(Request{OperationID: "stale-spec", Action: "assessment.materialize", PlanID: p.ID}); e == nil {
		t.Fatal("uncommitted specification change did not invalidate saved plan")
	}
}
