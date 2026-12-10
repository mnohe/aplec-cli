package runner

import (
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestVerifierOnlyGateIsWaitingRatherThanRepeatedUnclaimedLaunch(t *testing.T) {
	parent := core.Task{ID: "UPSTREAM", State: "ready", Submitted: true, Verification: "pending"}
	snapshot := core.Snapshot{Tasks: map[string]core.Task{parent.ID: parent}}
	child := core.Task{ID: "CHILD", State: "ready", Submitted: true, Verification: "pending", VerificationDependencies: []string{parent.ID}}
	if got := unresolvedDispatchResource(snapshot, child); got != "dependency:"+parent.ID {
		t.Fatalf("verifier gate = %q", got)
	}
	child.Submitted = false
	if got := unresolvedDispatchResource(snapshot, child); got != "" {
		t.Fatalf("verifier-only condition blocked implementation: %q", got)
	}
}
