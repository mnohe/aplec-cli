package core

import "testing"

func TestRemediationDirectionLeavesUnrelatedSpecificationsAndFindingsActive(t *testing.T) {
	s := fresh()
	s.Assessments = map[string]AssessmentRecord{"a": {ID: "a", SpecID: "feature:a"}, "b": {ID: "b", SpecID: "feature:b"}}
	ref := func(assessment, finding string) *RemediationReference {
		return &RemediationReference{AssessmentID: assessment, FindingID: finding}
	}
	oldTasks := []Task{{ID: "overlap", Remediation: ref("a", "one")}, {ID: "same-spec-other-finding", Remediation: ref("a", "two")}, {ID: "other-spec", Remediation: ref("b", "one")}}
	for _, task := range oldTasks {
		s.Tasks[task.ID] = task
	}
	cancelled := s.Tasks["overlap"]
	cancelled.Outcome = "cancelled"
	s.Tasks[cancelled.ID] = cancelled
	s.RemediationPlans = map[string]RemediationPlan{"old": {ID: "old", Direction: "product", Assessments: []string{"a", "b"}, Tasks: oldTasks, Applied: true}, "new": {ID: "new", Direction: "spec", Assessments: []string{"a"}, DispositionDigest: dispositionDigest(s, []string{"a"}), Tasks: []Task{{ID: "replacement", Remediation: ref("a", "one")}}}}
	if err := transitionAssessment(&s, Request{Action: "assessment.materialize", PlanID: "new"}); err != nil {
		t.Fatal("unrelated work unnecessarily blocked a scoped direction change", err)
	}
	if len(s.Tasks) != 4 || s.Tasks["same-spec-other-finding"].Outcome != "" || s.Tasks["other-spec"].Outcome != "" {
		t.Fatal("direction change cancelled unrelated work")
	}
}

func TestRemediationPlanAllocationPreservesRequestForReplay(t *testing.T) {
	s := fresh()
	s.ProductID = "DEMO"
	s.Assessments = map[string]AssessmentRecord{"a": {ID: "a", SpecID: "feature", Findings: []AssessmentFinding{{ID: "f", Requirement: "REQ", Variant: "nominal", Verdict: "suspected", Requires: "42", Observed: "41", Remediation: "Return 42"}}}}
	s.Specifications = map[string]Specification{"feature": {ID: "feature", Current: "revision"}}
	p, err := NewRemediationPlan(s, []string{"a"}, "product")
	if err != nil {
		t.Fatal(err)
	}
	before := assessmentDigest(p)
	if err = transitionAssessment(&s, Request{Action: "assessment.plan", RemediationPlan: &p}); err != nil {
		t.Fatal(err)
	}
	if assessmentDigest(p) != before || p.Tasks[0].ID != "" || s.RemediationPlans[p.ID].Tasks[0].ID == "" {
		t.Fatal("task allocation changed the caller's exact request digest")
	}
}

func TestRemediationDirectionChangeRequiresExplicitCancelledTasksWithoutClaims(t *testing.T) {
	for _, test := range []struct {
		name, outcome string
		claim         *Claim
		allowed       bool
	}{{"active", "", nil, false}, {"completed", "done", nil, false}, {"cancelled-custody", "cancelled", &Claim{OperationID: "still-retained"}, false}, {"cancelled-settled", "cancelled", nil, true}} {
		t.Run(test.name, func(t *testing.T) {
			s := fresh()
			s.Tasks["prior"] = Task{ID: "prior", Outcome: test.outcome, Claim: test.claim}
			s.RemediationPlans = map[string]RemediationPlan{"old": {ID: "old", Direction: "product", Assessments: []string{"assessment"}, Tasks: []Task{{ID: "prior"}}, Applied: true}, "new": {ID: "new", Direction: "spec", Assessments: []string{"assessment"}, Tasks: []Task{{ID: "next", Title: "New direction"}}, DispositionDigest: dispositionDigest(s, []string{"assessment"})}}
			err := transitionAssessment(&s, Request{Action: "assessment.materialize", PlanID: "new"})
			if (err == nil) != test.allowed {
				t.Fatal("wrong direction-change admission", err)
			}
			if test.allowed {
				if len(s.Tasks) != 2 || !s.RemediationPlans["new"].Applied || !s.RemediationPlans["old"].Applied || s.Tasks["prior"].Outcome != "cancelled" {
					t.Fatal("direction change erased old plan/tasks or failed to retain exact new task")
				}
			} else {
				if len(s.Tasks) != 1 || s.RemediationPlans["new"].Applied {
					t.Fatal("blocked direction change mutated tasks")
				}
			}
		})
	}
}
