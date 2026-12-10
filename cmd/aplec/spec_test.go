package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/agentcli"
	"github.com/mnohe/aplec/internal/assessment"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/processutil"
)

// TestSemanticCLIProviderHelper is a protocol fixture and actual local check.
// These tests do not claim independent or paid provider qualification.
func TestSemanticCLIProviderHelper(t *testing.T) {
	if os.Getenv("APLEC_SEMANTIC_CLI_FIXTURE") == "" {
		return
	}
	if os.Args[len(os.Args)-1] == "check" {
		raw, err := os.ReadFile("value.txt")
		if err != nil {
			os.Exit(3)
		}
		fmt.Printf("actual=%s expected=42\n", strings.TrimSpace(string(raw)))
		if strings.TrimSpace(string(raw)) != "42" {
			os.Exit(1)
		}
		os.Exit(0)
	}
	path := ""
	for i, arg := range os.Args {
		if arg == "--output-last-message" && i+1 < len(os.Args) {
			path = os.Args[i+1]
		}
	}
	if path == "" {
		os.Exit(2)
	}
	marker := os.Getenv("APLEC_SEMANTIC_CLI_MARKER")
	prior, _ := os.ReadFile(marker)
	_ = os.WriteFile(marker, append(prior, []byte("provider\n")...), 0600)
	response := map[string]any{"limitations": []string{"Protocol fixture only; no genuine provider qualification."}, "findings": []core.AssessmentFinding{{ID: "result-value", Requirement: "REQ-001", Variant: "nominal", Verdict: "violation", Confidence: "high", Requires: "Return 42", Observed: "The actual check returned 41", Remediation: "Return the required 42", Evidence: []string{"value-check"}}, {ID: "unobserved", Requirement: "REQ-001", Variant: "unobserved", Verdict: "insufficient_evidence", Confidence: "low", Requires: "Return 42 through the other interface", Observed: "No behaviour observed for that interface", Evidence: []string{}}}}
	raw, _ := json.Marshal(response)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		os.Exit(3)
	}
	fmt.Printf("{\"type\":\"thread.started\",\"thread_id\":\"fixture-session-%d\"}\n", len(prior))
	fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":8,"output_tokens":3}}`)
	os.Exit(0)
}

func semanticCLIGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	processutil.HideWindow(cmd)
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, raw)
	}
}

func semanticCLISetup(t *testing.T) (string, string, string, string) {
	t.Helper()
	root := t.TempDir()
	store := filepath.Join(root, "store")
	t.Cleanup(func() {
		for _, checkout := range []string{store, filepath.Join(root, "product")} {
			_ = filepath.WalkDir(filepath.Join(checkout, ".git"), func(path string, entry os.DirEntry, err error) error {
				if err == nil && entry.Type().IsRegular() {
					_ = os.Chmod(path, 0600)
				}
				return nil
			})
		}
	})
	product := filepath.Join(root, "product")
	if err := os.MkdirAll(product, 0700); err != nil {
		t.Fatal(err)
	}
	invoke(t, "", "store", "init", "--store", store, "--product", "SEMANTIC")
	if err := os.MkdirAll(filepath.Join(store, "specs"), 0700); err != nil {
		t.Fatal(err)
	}
	declaration := core.SpecDeclaration{ID: "fixture:feature", Title: "Feature", EntryPoint: "specs/feature.adoc", Requirements: []core.SpecRequirement{{ID: "REQ-001", Title: "Declared result", Path: "specs/feature.adoc", Variants: []string{"nominal", "unobserved"}}}}
	raw, _ := json.Marshal(declaration)
	for name, body := range map[string][]byte{"feature.aplec.yaml": raw, "feature.adoc": []byte("= Feature\nReturn 42 through both interfaces.\n")} {
		if err := os.WriteFile(filepath.Join(store, "specs", name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	semanticCLIGit(t, store, "add", "specs")
	semanticCLIGit(t, store, "-c", "user.name=Acceptance", "-c", "user.email=acceptance@example.invalid", "commit", "-qm", "Declare feature")
	if err := os.WriteFile(filepath.Join(product, "value.txt"), []byte("41\n"), 0600); err != nil {
		t.Fatal(err)
	}
	semanticCLIGit(t, product, "init", "-q")
	semanticCLIGit(t, product, "add", ".")
	semanticCLIGit(t, product, "-c", "user.name=Acceptance", "-c", "user.email=acceptance@example.invalid", "commit", "-qm", "Fixture product")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "provider-calls.log")
	t.Setenv("APLEC_SEMANTIC_CLI_FIXTURE", "1")
	t.Setenv("APLEC_SEMANTIC_CLI_MARKER", marker)
	config := assessment.Config{OwnerInstructions: []string{"Use fixture provider only; no new charges or publication."}, Provider: agentcli.Config{Provider: "codex", Executable: executable, ExecutableArgs: []string{"-test.run=TestSemanticCLIProviderHelper", "--"}, Model: "fixture-model", TimeoutSeconds: 30}, Repositories: map[string]string{"product": product}, Checks: []assessment.Check{{ID: "value-check", Component: "product", Selectors: []string{"fixture:*"}, Argv: []string{executable, "-test.run=TestSemanticCLIProviderHelper", "--", "check"}, TimeoutSeconds: 30}}}
	path := filepath.Join(root, "assessment.yaml")
	raw, err = core.EncodeYAML(config)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return store, product, path, marker
}

func TestSemanticCLIExactPlansJSONLSelectionAndFindingDecisions(t *testing.T) {
	store, product, config, marker := semanticCLISetup(t)
	call := func(input string, args ...string) string {
		t.Helper()
		return invoke(t, input, append(args, "--store", store)...)
	}
	reject := func(input string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		if err := run(append(args, "--store", store), strings.NewReader(input), &out); err == nil {
			t.Fatalf("accepted invalid operation %v", args)
		}
	}
	for _, args := range [][]string{{"spec", "diff"}, {"spec", "missing*", "diff", "--config", config}, {"spec", "fixture:?", "diff", "--config", config}, {"spec", "fixture:*", "diff", "--config", config, "--format", "invalid"}, {"spec", "fixture:*", "diff", "--config", config, "--update", "product"}} {
		reject("", args...)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("invalid selection or options started provider work")
	}
	jsonl := call("", "spec", "*", "diff", "--config", config, "--format", "jsonl", "--operation-id", "first-diff")
	t.Log("explicit selection and actual check/provider assessment completed")
	if strings.Count(strings.TrimSpace(jsonl), "\n") != 0 {
		t.Fatal("assessment JSONL spans more than one line")
	}
	var a core.AssessmentRecord
	if err := json.Unmarshal([]byte(jsonl), &a); err != nil {
		t.Fatal(err)
	}
	if len(a.Findings) != 2 || a.Findings[0].Verdict != "violation" || a.Findings[1].Verdict != "insufficient_evidence" || a.SessionID == "" || a.Evidence[0].ExitCode == 0 {
		t.Fatal("lost actual behaviour or truthful uncertainty", a)
	}
	if got := call("", "spec", "*", "diff", "--config", config, "--format", "jsonl", "--operation-id", "first-diff"); got != jsonl {
		t.Fatal("diff retry changed immutable record")
	}
	preview := call(jsonl, "spec", "-", "reconcile", "--update", "product", "--dry-run", "--operation-id", "preview")
	var p core.RemediationPlan
	if err := json.Unmarshal([]byte(preview), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Tasks) != 1 || p.Applied || p.Tasks[0].ID == "" || len(p.Tasks[0].Specifications) != 1 || len(p.Tasks[0].Specifications[0].Units) != 1 {
		t.Fatal("preview did not bind exact discrepancy task", p)
	}
	if got := call(jsonl, "spec", "-", "reconcile", "--update", "product", "--dry-run", "--operation-id", "preview"); got != preview {
		t.Fatal("preview retry changed exact saved tasks")
	}
	taskIDs := call("", "spec", "fixture:*", "reconcile", "--plan", p.ID)
	if strings.TrimSpace(taskIDs) != p.Tasks[0].ID {
		t.Fatal("apply changed preview IDs", taskIDs, p)
	}
	if got := call("", "spec", "fixture:feature", "reconcile", "--plan", p.ID); got != taskIDs {
		t.Fatal("saved apply retry changed task IDs")
	}
	call(taskIDs, "queue", "add", "--stdin", "--operation-id", "compose-queue")
	t.Log("exact preview/apply/retry and stdin queue composition completed")
	snapshot, err := core.ReadSnapshot(store)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Tasks) != 1 || core.QueuePosition(snapshot, p.Tasks[0].ID) != 1 {
		t.Fatal("stdin composition did not enqueue exactly the planned task")
	}
	var specPlan core.RemediationPlan
	if err = json.Unmarshal([]byte(call("", "spec", "fixture:feature", "reconcile", "--update", "spec", "--dry-run")), &specPlan); err != nil {
		t.Fatal(err)
	}
	if len(specPlan.Tasks) != 1 || !strings.Contains(specPlan.Tasks[0].Scope, "reflect the observed product") || len(specPlan.Tasks[0].Specifications) > 0 {
		t.Fatal("spec direction did not revise intent", specPlan)
	}
	if err = os.WriteFile(filepath.Join(product, "value.txt"), []byte("43\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reject("", "spec", "fixture:feature", "reconcile", "--plan", specPlan.ID)
	if err = os.WriteFile(filepath.Join(product, "value.txt"), []byte("41\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reject("", "spec", "-", "reconcile", "--update", "product")
	reject(strings.Replace(jsonl, a.ID, "unretained", 1), "spec", "-", "reconcile", "--update", "product")
	dismissed := call("", "spec", "fixture:feature", "finding", "result-value", "dismiss", "--reason", "Owner accepts the observed result", "--operation-id", "dismiss")
	if got := call("", "spec", "fixture:feature", "finding", "result-value", "dismiss", "--reason", "Owner accepts the observed result", "--operation-id", "dismiss"); got != dismissed {
		t.Fatal("dismissal retry changed decision")
	}
	var empty core.RemediationPlan
	if err = json.Unmarshal([]byte(call("", "spec", "fixture:feature", "reconcile", "--update", "product", "--dry-run")), &empty); err != nil || len(empty.Tasks) != 0 {
		t.Fatal("dismissal did not suppress this original finding", err, empty)
	}
	challenge := call("", "spec", "fixture:feature", "finding", "result-value", "challenge", "--reason", "Recheck the original actual evidence", "--config", config, "--operation-id", "challenge")
	t.Log("both directions, stale source, dismissal and challenge completed")
	var correction core.AssessmentRecord
	if err = json.Unmarshal([]byte(challenge), &correction); err != nil || correction.Supersedes != a.ID || correction.Findings[0].Verdict != "violation" {
		t.Fatal("challenge did not retain correction or why finding stands", err, correction)
	}
	if got := call("", "spec", "fixture:feature", "finding", "result-value", "challenge", "--reason", "Recheck the original actual evidence", "--config", config, "--operation-id", "challenge"); got != challenge {
		t.Fatal("challenge replay changed record")
	}
	calls, _ := os.ReadFile(marker)
	if strings.Count(string(calls), "provider\n") != 2 {
		t.Fatal("read/retry/plan operations unexpectedly invoked provider", string(calls))
	}
	call("", "spec", "fixture:*", "coverage")
	call("", "spec", "fixture:*", "impact")
	snapshot, err = core.ReadSnapshot(store)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Assessments[a.ID].Findings[0].Verdict != "violation" || len(snapshot.FindingDispositions) != 2 {
		t.Fatal("operator decisions erased assessment truth")
	}
}

func TestSpecDiffNeverInitialisesAnAbsentStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent")
	if err := run([]string{"spec", "fixture:feature", "diff", "--store", path}, strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("absent store accepted")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("assessment created an absent store")
	}
}

type assessmentArrivalReader struct {
	start   func() error
	reader  *strings.Reader
	started bool
}

func (r *assessmentArrivalReader) Read(p []byte) (int, error) {
	if !r.started {
		r.started = true
		if err := r.start(); err != nil {
			return 0, err
		}
	}
	return r.reader.Read(p)
}

func TestSemanticCLIStdinReloadsRecordsPublishedAfterDownstreamStarts(t *testing.T) {
	store, product, _, _ := semanticCLISetup(t)
	snapshot, err := core.ReadSnapshot(store)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := core.CurrentAssessmentSpecTree(store)
	if err != nil {
		t.Fatal(err)
	}
	input, err := core.CaptureProduct(context.Background(), "product", product, "")
	if err != nil {
		t.Fatal(err)
	}
	spec := snapshot.Specifications["fixture:feature"]
	a := core.AssessmentRecord{ID: "arriving-assessment", StoreID: snapshot.StoreID, SpecID: spec.ID, SpecTree: tree, SpecDigest: core.SpecDigest(spec.Revisions[spec.Current]), Products: []core.ProductInput{input}, Provider: "fixture", Model: "fixture", SessionID: "fixture-session", StartedAt: "2026-12-10T00:00:00Z", CompletedAt: "2026-12-10T00:01:00Z", ExecutionDigest: strings.Repeat("a", 64), Limitations: []string{"Synthetic pipeline timing fixture, no real provider qualification."}, Findings: []core.AssessmentFinding{{ID: "one", Requirement: "REQ-001", Variant: "nominal", Verdict: "insufficient_evidence", Confidence: "low", Requires: "42", Observed: "Not observed"}, {ID: "two", Requirement: "REQ-001", Variant: "unobserved", Verdict: "insufficient_evidence", Confidence: "low", Requires: "42", Observed: "Not observed"}}}
	raw, _ := json.Marshal(a)
	reader := &assessmentArrivalReader{reader: strings.NewReader(string(raw) + "\n"), start: func() error {
		st, e := core.Open(store)
		if e != nil {
			return e
		}
		defer st.Close()
		_, e = st.Apply(core.Request{Action: "assessment.record", OperationID: "upstream-arrival", Assessment: &a})
		return e
	}}
	var output bytes.Buffer
	if err := run([]string{"spec", "-", "reconcile", "--update", "product", "--dry-run", "--store", store}, reader, &output); err != nil {
		t.Fatal("downstream rejected an assessment committed by its upstream after startup", err)
	}
	var plan core.RemediationPlan
	if err := json.Unmarshal(output.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Assessments) != 1 || plan.Assessments[0] != a.ID || len(plan.Tasks) != 0 {
		t.Fatal("pipeline did not consume the exact arriving uncertain assessment", plan)
	}
}
