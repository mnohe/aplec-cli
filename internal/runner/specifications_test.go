package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestSpecificationInputWorkerHelper(t *testing.T) {
	if os.Getenv("APLEC_TEST_SPEC_WORKER") != "1" {
		return
	}
	raw, e := os.ReadFile(os.Getenv("APLEC_CONTEXT_PATH"))
	if e != nil {
		t.Fatal(e)
	}
	var context WorkerContext
	if e = json.Unmarshal(raw, &context); e != nil {
		t.Fatal(e)
	}
	if len(context.Specifications) != 2 || len(context.Task.Specifications) != 1 {
		t.Fatal("worker did not receive complete retained specification context")
	}
	binding := context.Task.Specifications[0]
	spec := context.Specifications[binding.ID+"@"+binding.Baseline]
	if spec.Files["specs/spec.adoc"] != "Retained intended behaviour." || len(spec.Governing) != 1 {
		t.Fatal("worker substituted mutable working content")
	}
	governing := spec.Governing[0]
	if context.Specifications[governing.ID+"@"+governing.Baseline].Files["specs/rules.adoc"] != "Bounded governing rules." {
		t.Fatal("governing input was omitted")
	}
	output := []byte("Implemented fixture from " + spec.Files["specs/spec.adoc"])
	if e = os.WriteFile(os.Getenv("APLEC_TEST_SPEC_RESULT"), output, 0600); e != nil {
		t.Fatal(e)
	}
	digest := sha256.Sum256(output)
	store, e := core.Open(context.Store)
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	_, e = store.Apply(core.Request{OperationID: id(), Action: "task.submit", ExecutionKey: context.ExecutionKey, TaskID: context.Task.ID, ExpectedClaim: context.Task.Claim.OperationID, Output: &core.OutputReference{Kind: "sha256", Value: hex.EncodeToString(digest[:])}, Evidence: []core.Evidence{{Summary: "Produced the retained-contract fixture", Reference: os.Getenv("APLEC_TEST_SPEC_RESULT")}}})
	if e != nil {
		t.Fatal(e)
	}
}

func TestRunnerDeliversRetainedSpecificationsAndGoverningInputs(t *testing.T) {
	path, cfg := fixture(t, false)
	store, e := core.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	guarded := func(request core.Request) {
		t.Helper()
		snapshot, e := store.Snapshot()
		if e != nil {
			t.Fatal(e)
		}
		request.ExecutionKey = "operator"
		request.ExpectedRevision = &snapshot.Revision
		request.ExpectedCommit = snapshot.AuthorityCommit
		request.Reason = "Exercise retained specification dispatch"
		apply(t, store, request)
	}
	governing := core.SpecDeclaration{ID: "demo:rules", Title: "Governing rules", EntryPoint: "specs/rules.adoc", Requirements: []core.SpecRequirement{{ID: "RULE-001", Title: "Bound work", Path: "specs/rules.adoc", Variants: []string{"nominal"}}}}
	source := filepath.Join(path, "specs")
	if e = os.Mkdir(source, 0700); e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(source, "spec.adoc")
	if e = os.WriteFile(file, []byte("Retained intended behaviour."), 0600); e != nil {
		t.Fatal(e)
	}
	spec := core.SpecDeclaration{ID: "demo:behaviour", Title: "Behaviour", EntryPoint: "specs/spec.adoc", Requirements: []core.SpecRequirement{{ID: "UC-001", Title: "Produce the result", Path: "specs/spec.adoc", Variants: []string{"nominal"}}}, Governing: []string{governing.ID}}
	rules, _ := json.Marshal(governing)
	leaf, _ := json.Marshal(spec)
	for name, body := range map[string][]byte{"rules.adoc": []byte("Bounded governing rules."), "rules.aplec.json": rules, "behaviour.aplec.json": leaf} {
		if e = os.WriteFile(filepath.Join(source, name), body, 0600); e != nil {
			t.Fatal(e)
		}
	}
	_, token, e := core.ReadWorkingSpecifications(path)
	if e != nil {
		t.Fatal(e)
	}
	guarded(core.Request{Action: "spec.commit", SpecCommit: &core.SpecCommit{ExpectedContent: token}})
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", path}, args...)...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	tree := git("rev-parse", core.AuthorityRef+":specs")
	git("commit", "--amend", "-m", "Record fixture contract\n\nSpec-Revision-ID: 6fe9d09e-1be1-4653-bf49-f14515df40b7\nSpec-Tree: "+tree)
	snapshot, e := store.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	task := snapshot.Tasks["DEMO-000001"]
	task.Scope = ""
	task.AcceptanceCriteria = nil
	task.Steps = nil
	task.Specifications = []core.SpecBinding{{ID: spec.ID, Baseline: snapshot.Specifications[spec.ID].Current, Units: []core.AcceptanceUnit{{Requirement: "UC-001", Variant: "nominal"}}}}
	guarded(core.Request{Action: "task.update", Task: &task, TaskID: task.ID})
	if e = os.WriteFile(file, []byte("Unrecorded working change."), 0600); e != nil {
		t.Fatal(e)
	}
	output := filepath.Join(t.TempDir(), "result.txt")
	cfg.Commands[0].Args = []string{"-test.run=^TestSpecificationInputWorkerHelper$"}
	cfg.Commands[0].Env = map[string]string{"APLEC_TEST_SPEC_WORKER": "1", "APLEC_TEST_SPEC_RESULT": output}
	runOnce(t, cfg)
	result, e := os.ReadFile(output)
	if e != nil || !strings.Contains(string(result), "Retained intended behaviour.") {
		t.Fatalf("worker did not implement retained inputs: %v; task=%+v; sessions=%+v", e, taskState(t, path), sessionFiles(t, path))
	}
	snapshot, e = store.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	task = snapshot.Tasks[task.ID]
	if task.Outcome != "done" || task.Claim != nil || task.Output == nil {
		t.Fatalf("bound work did not settle through the existing coordinator: %+v", task)
	}
	coverage, e := core.SpecCoverage(snapshot, spec.ID)
	if e != nil || coverage[0].Status == "passed" {
		t.Fatal("unverified implementation was promoted to independent conformance")
	}
}
