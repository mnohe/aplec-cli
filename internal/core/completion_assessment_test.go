package core

import (
	"strings"
	"testing"
)

func TestCompletionAssessmentRequiresExactBoundAttempt(t *testing.T) {
	s := fresh()
	doc := specFixture()
	s.Specifications = map[string]Specification{doc.ID: {ID: doc.ID, Current: "revision", Revisions: map[string]SpecRevision{"revision": doc}}}
	s.Tasks["task"] = Task{ID: "task", Specifications: []SpecBinding{{ID: doc.ID}}, Claim: &Claim{OperationID: "exact-claim", ExecutionKey: "executor", Role: "implementer"}}
	a := AssessmentRecord{ID: "record", StoreID: s.StoreID, TaskID: "task", ClaimOperationID: "exact-claim", ExecutionKey: "executor", SpecID: doc.ID, SpecTree: strings.Repeat("a", 40), SpecDigest: SpecDigest(doc), Products: []ProductInput{{Component: "product", Root: "fixture", Head: strings.Repeat("b", 40), Digest: strings.Repeat("c", 64)}}, Provider: "fixture", Model: "fixture", SessionID: "session", StartedAt: "2026-12-10T00:00:00Z", CompletedAt: "2026-12-10T00:01:00Z", ExecutionDigest: strings.Repeat("d", 64), Findings: []AssessmentFinding{{ID: "finding", Requirement: "UC-001", Variant: "nominal", Verdict: "insufficient_evidence", Confidence: "low", Requires: "declared result", Observed: "unobserved"}}}
	req := Request{Action: "task.submit", TaskID: "task", ExpectedClaim: "exact-claim", ExecutionKey: "executor", CompletionAssessments: []AssessmentRecord{a}}
	if err := validateCompletionAssessments(s, req); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Request){func(r *Request) { r.ExpectedClaim = "replacement" }, func(r *Request) { r.ExecutionKey = "other" }, func(r *Request) { r.Action = "task.wait" }, func(r *Request) { r.CompletionAssessments[0].TaskID = "other-task" }, func(r *Request) { r.CompletionAssessments[0].SpecID = "unbound" }} {
		bad := req
		bad.CompletionAssessments = append([]AssessmentRecord(nil), req.CompletionAssessments...)
		change(&bad)
		if err := validateCompletionAssessments(s, bad); err == nil {
			t.Fatal("accepted completion assessment outside exact attempt", bad)
		}
	}
}
