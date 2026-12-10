package statecli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatePayloadYAMLKeepsTypedGateAndStepText(t *testing.T) {
	gate, err := readGate("-", strings.NewReader("id: original-question\nkind: question\nvalue: |\n  Original first line\n  Original second line\n"))
	if err != nil || gate.Value != "Original first line\nOriginal second line\n" {
		t.Fatalf("typed question changed: %v", err)
	}
	path := filepath.Join(t.TempDir(), "steps.yaml")
	if err := os.WriteFile(path, []byte("steps:\n  - >-\n    First folded\n    implementation step\n"), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := readStepPlan(path, strings.NewReader(""))
	if err != nil || len(plan.Steps) != 1 || plan.Steps[0] != "First folded implementation step" {
		t.Fatalf("typed implementation plan changed: %v", err)
	}
}
