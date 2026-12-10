package agentcli

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/processutil"
)

func TestAcceptanceProviderRecordsSpecificationBoundChecks(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			c, w, path, _ := fixture(t, provider)
			t.Cleanup(func() {
				for _, root := range []string{w.Store, w.Directory} {
					_ = filepath.WalkDir(filepath.Join(root, ".git"), func(path string, entry os.DirEntry, err error) error {
						if err == nil && entry.Type().IsRegular() {
							_ = os.Chmod(path, 0600)
						}
						return nil
					})
				}
			})
			c.Model = "fixture-model"
			for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Acceptance", "-c", "user.email=acceptance@example.invalid", "commit", "--allow-empty", "-qm", "Completion fixture"}} {
				cmd := exec.Command("git", args...)
				cmd.Dir = w.Directory
				processutil.HideWindow(cmd)
				if raw, e := cmd.CombinedOutput(); e != nil {
					t.Fatalf("fixture Git: %v: %s", e, raw)
				}
			}
			store, err := core.Open(w.Store)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			// The fixture's original task is unrelated. Create the actual checked
			// task through Git specification reconciliation, not copied prose.
			directory := filepath.Join(w.Store, "specs")
			if err := os.Mkdir(directory, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(directory, "behaviour.adoc"), []byte("= Behaviour\nReturn the checked fixture.\n"), 0600); err != nil {
				t.Fatal(err)
			}
			declaration := core.SpecDeclaration{ID: "fixture:behaviour", Title: "Behaviour", EntryPoint: "specs/behaviour.adoc", Requirements: []core.SpecRequirement{{ID: "UC-001", Title: "Return checked fixture", Path: "specs/behaviour.adoc", Variants: []string{"nominal"}}}}
			if err := writeJSON(filepath.Join(directory, "behaviour.aplec.json"), declaration); err != nil {
				t.Fatal(err)
			}
			_, token, err := core.ReadWorkingSpecifications(w.Store)
			if err != nil {
				t.Fatal(err)
			}
			guarded := func(request core.Request) core.Result {
				t.Helper()
				observed, err := store.Snapshot()
				if err != nil {
					t.Fatal(err)
				}
				request.ExpectedRevision, request.ExpectedCommit, request.Reason = &observed.Revision, observed.AuthorityCommit, "Verify the actual specification-bound provider result"
				if request.Action == "spec.reconcile" {
					request.ExpectedReconciled = &observed.ReconciledCommit
				}
				return applyTest(t, store, request)
			}
			guarded(core.Request{Action: "spec.commit", SpecCommit: &core.SpecCommit{ExpectedContent: token}})
			created := guarded(core.Request{Action: "spec.reconcile", SpecID: declaration.ID})
			var id string
			for key := range created.RelatedTasks {
				id = key
			}
			if id == "" {
				t.Fatal("no reconciled obligation")
			}
			applyTest(t, store, core.Request{Action: "queue.add", TaskID: id})
			implementation := applyTest(t, store, core.Request{Action: "task.claim", TaskID: id, ExecutionKey: "implementer", Role: "implementer", SessionID: "implementation-session"})
			artifact := core.OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}
			applyTest(t, store, core.Request{Action: "task.submit", TaskID: id, ExpectedClaim: implementation.OperationID, Output: &artifact, Evidence: []core.Evidence{{Summary: "Immutable fixture retained"}}})
			applyTest(t, store, core.Request{Action: "task.settle", TaskID: id, ExpectedClaim: implementation.OperationID, Reason: "Fixture implementation has stopped"})
			verifier := applyTest(t, store, core.Request{Action: "task.claim", TaskID: id, Role: "verifier", ExecutionKey: w.ExecutionKey, SessionID: w.SessionID})
			w.Task, w.Role = *verifier.Task, "verifier"
			if err := writeJSON(path, w); err != nil {
				t.Fatal(err)
			}
			binding := w.Task.Specifications[0]
			result := Outcome{Outcome: "passed", Summary: "Observed declared fixture result", Checks: []CheckEvidence{{Summary: "Exact selected result checked", Reference: "checks/fixture.json", Check: core.ConformanceCheck{SpecID: binding.ID, Baseline: binding.Baseline, Unit: binding.Units[0], Artifact: artifact, Name: "fixture-result", Environment: "isolated deterministic provider subprocess", Outcome: "passed"}}}}
			result.Assessments = []AssessmentDraft{{SpecID: binding.ID, Findings: []core.AssessmentFinding{{ID: "fixture-judgment", Requirement: "UC-001", Variant: "nominal", Verdict: "insufficient_evidence", Confidence: "low", Requires: "Return checked fixture", Observed: "Protocol fixture alone does not demonstrate product conformance", Evidence: []string{}}}, Evidence: []AssessmentCheck{}, Limitations: []string{"Synthetic provider protocol fixture; no real product qualification."}}}
			outcomePath := filepath.Join(t.TempDir(), "outcome.json")
			if err := writeJSON(outcomePath, result); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGENTCLI_FAKE_OUTCOME", outcomePath)
			if err := Run(context.Background(), c, path, io.Discard); err != nil {
				t.Fatal(err)
			}
			observed, err := store.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			coverage, err := core.SpecCoverage(observed, binding.ID)
			if err != nil || len(coverage) != 1 || coverage[0].Status != "passed" || len(coverage[0].Evidence) != 1 {
				t.Fatal("provider check did not reach qualified coverage", coverage, err)
			}
			if claim := observed.Tasks[id].Claim; claim == nil || !claim.Yielded {
				t.Fatal("check verdict discarded unsettled provider custody")
			}
			if len(observed.Assessments) != 1 {
				t.Fatal("ordinary completion did not retain same-format semantic record")
			}
			for _, a := range observed.Assessments {
				if a.TaskID != id || a.ClaimOperationID != verifier.OperationID || a.ExecutionKey != w.ExecutionKey || a.Provider != provider || a.Model != c.Model || a.SessionID == "" || a.Findings[0].Verdict != "insufficient_evidence" {
					t.Fatal("completion record lost attempt/provider identity or invented pass", a)
				}
				if err := core.AssessmentFreshness(w.Store, observed, a); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestConformanceOutcomeValidation(t *testing.T) {
	check := CheckEvidence{Summary: "Observed result", Reference: "checks/result.json"}
	for _, result := range []Outcome{
		{Outcome: "submitted", Summary: "Implemented", Checks: []CheckEvidence{check}},
		{Outcome: "passed", Summary: "Checked", Checks: []CheckEvidence{{Reference: "checks/result.json"}}},
		{Outcome: "passed", Summary: "Checked", Checks: []CheckEvidence{{Summary: "No retained reference"}}},
	} {
		if err := validateOutcome(result, "verifier"); err == nil {
			t.Fatal("invalid structured check accepted")
		}
	}
}
