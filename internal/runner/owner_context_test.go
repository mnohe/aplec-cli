package runner

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestOwnerInstructionsValidation(t *testing.T) {
	for _, invalid := range [][]string{{" "}, {"bad\x00text"}, {string([]byte{0xff})}, {strings.Repeat("x", 64<<10+1)}, make([]string, 65)} {
		if ValidateOwnerInstructions(invalid) == nil {
			t.Fatal("invalid or unbounded owner text accepted")
		}
	}
	if err := ValidateOwnerInstructions([]string{strings.Repeat("x", 64<<10)}); err != nil {
		t.Fatal("exact text bound refused", err)
	}
}

func TestAcceptanceRunnerRetainsOriginalOwnerInstructions(t *testing.T) {
	path, cfg := workflowFixture(t, true)
	original := []string{"Owner authorises this disposable fixture only.\nPreserve retained data."}
	for i := range cfg.Commands {
		cfg.Commands[i].OwnerInstructions = slices.Clone(original)
	}
	runOnce(t, cfg)
	observed := sessionFiles(t, path)
	if len(observed) != 2 {
		t.Fatalf("expected implementation and check attempts, got %d", len(observed))
	}
	for _, session := range observed {
		if !slices.Equal(session.OwnerInstructions, original) {
			t.Fatal("session lost original scoped owner text")
		}
		data, err := os.ReadFile(session.ContextPath)
		if err != nil {
			t.Fatal(err)
		}
		var delivered WorkerContext
		if err := json.Unmarshal(data, &delivered); err != nil || !slices.Equal(delivered.OwnerInstructions, original) {
			t.Fatal("worker initial context did not retain the exact configured owner instruction", err)
		}
	}
}
