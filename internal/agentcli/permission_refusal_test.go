package agentcli

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
)

func TestAcceptanceProviderPermissionConfigurationRefusals(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []Config{
		{Provider: "codex", Executable: program, Sandbox: "danger-full-access"},
		{Provider: "claude", Executable: program, PermissionMode: "bypassPermissions"},
		{Provider: "codex", Executable: program, WindowsSandbox: "unsupported-fallback"},
	} {
		if err := Run(context.Background(), candidate, "not-a-context", io.Discard); err == nil || !strings.Contains(err.Error(), "worker config") {
			t.Fatalf("unsafe execution configuration reached context reading or launch: %v", err)
		}
	}
}

// TestAcceptanceProviderDenialPreservesClaim observes the production adapter's
// response to denied provider events. It does not authenticate a remote review
// service; the configured-provider lane records real platform refusals.
func TestAcceptanceProviderDenialPreservesClaim(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			cfg, worker, path, marker := fixture(t, provider)
			original := "Owner authorises only this disposable review-denial fixture. Do not retry with weaker settings."
			worker.OwnerInstructions = []string{original}
			if err := writeJSON(path, worker); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGENTCLI_FAKE_MODE", "denied")
			if err := Run(context.Background(), cfg, path, io.Discard); err == nil {
				t.Fatal("provider denial became a successful result")
			}
			observed := task(t, worker)
			if observed.Claim == nil || observed.Claim.OperationID != worker.Task.Claim.OperationID || observed.Submitted || len(observed.History) != len(worker.Task.History) {
				t.Fatal("denied execution changed task authority, findings or outcome")
			}
			calls := calls(t, marker)
			if len(calls) != 1 || !strings.Contains(calls[0]["prompt"].(string), original) {
				t.Fatal("denial lost owner context or silently retried")
			}
			for _, arg := range calls[0]["args"].([]any) {
				if strings.HasPrefix(arg.(string), "--dangerously") {
					t.Fatal("adapter bypassed execution review")
				}
			}
		})
	}
}
