package console

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestTaskDetailsDisplaySelectedRetainedSpecification(t *testing.T) {
	old := core.SpecRevision{ID: "demo:result", Title: "Result", EntryPoint: "result.adoc", Files: map[string]string{"result.adoc": "Return the original result."}, Requirements: []core.SpecRequirement{{ID: "UC-001", Path: "result.adoc", Variants: []string{"nominal"}}}}
	next := old
	next.Files = map[string]string{"result.adoc": "Return a different current result."}
	baseline := core.SpecDigest(old)
	current := core.SpecDigest(next)
	task := core.Task{ID: "DEMO-000001", Project: "DEMO", Title: "Implement result", Specifications: []core.SpecBinding{{ID: old.ID, Baseline: baseline, Units: []core.AcceptanceUnit{{Requirement: "UC-001", Variant: "nominal"}}}}}
	snapshot := core.Snapshot{SchemaVersion: core.SchemaVersion, Specifications: map[string]core.Specification{old.ID: {ID: old.ID, Current: current, Revisions: map[string]core.SpecRevision{baseline: old, current: next}}}, Tasks: map[string]core.Task{task.ID: task}}
	var output bytes.Buffer
	if e := RenderTask(&output, filepath.Join(t.TempDir(), "store"), snapshot, task); e != nil {
		t.Fatal(e)
	}
	for _, want := range []string{old.ID, baseline, "UC-001 / nominal", "Return the original result."} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("missing selected contract %q", want)
		}
	}
	if strings.Contains(output.String(), next.Files["result.adoc"]) {
		t.Fatal("task inspection substituted current content for retained execution inputs")
	}
}
