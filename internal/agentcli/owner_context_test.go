package agentcli

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

// TestAcceptanceOwnerScopeAcrossProviderContinuation observes the actual input
// delivered to each provider subprocess, including after a failed provider
// invocation. The fixture establishes adapter behaviour, not remote consent.
func TestAcceptanceOwnerScopeAcrossProviderContinuation(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			c, w, path, marker := fixture(t, provider)
			original := "Owner authorises editing only the disposable example.\nDo not publish or change external resources."
			w.OwnerInstructions = []string{original}
			if err := writeJSON(path, w); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGENTCLI_FAKE_MODE", "nonzero")
			if err := Run(context.Background(), c, path, io.Discard); err == nil {
				t.Fatal("provider failure was accepted")
			}
			if task(t, w).Claim == nil || task(t, w).Submitted {
				t.Fatal("failed provider erased custody or invented submission")
			}
			t.Setenv("AGENTCLI_FAKE_MODE", "question")
			if err := Run(context.Background(), c, path, io.Discard); err != nil {
				t.Fatal(err)
			}
			s, err := core.Open(w.Store)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			answerSavedQuestion(t, s, w.Task.ID)
			resumed := applyTest(t, s, core.Request{Action: "task.resume", TaskID: w.Task.ID, ExecutionKey: w.ExecutionKey})
			w.Task = *resumed.Task
			if err := writeJSON(path, w); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGENTCLI_FAKE_MODE", "submitted")
			if err := Run(context.Background(), c, path, io.Discard); err != nil {
				t.Fatal(err)
			}
			observed := calls(t, marker)
			if len(observed) != 3 {
				t.Fatalf("expected failed, retried and continued invocations; got %d", len(observed))
			}
			for _, call := range observed {
				prompt, _ := call["prompt"].(string)
				if !strings.Contains(prompt, original) || strings.Index(prompt, original) > strings.Index(prompt, "Task with current history") {
					t.Fatal("original owner text was omitted, altered or derived from task prose")
				}
			}
			w.OwnerInstructions = []string{"Different or broader owner scope"}
			if err := writeJSON(path, w); err != nil {
				t.Fatal(err)
			}
			if err := Run(context.Background(), c, path, io.Discard); err == nil || !strings.Contains(err.Error(), "owner instructions") {
				t.Fatalf("changed context silently reused the conversation: %v", err)
			}
			if len(calls(t, marker)) != len(observed) {
				t.Fatal("changed scope reached the provider before binding validation")
			}
		})
	}
}
