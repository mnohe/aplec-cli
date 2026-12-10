package statecli

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestStepsCommandPreservesTheCurrentClaimAndExactRetry(t *testing.T) {
	path := fixture(t)
	call(t, path, "DEMO-000001", "claim", "--session", "retained-plan-session")
	before, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"DEMO-000001", "steps", "--store", path, "--file", "-",
		"--expected-claim", before.Tasks["DEMO-000001"].Claim.OperationID,
		"--expected-revision", fmt.Sprint(before.Revision), "--expected-commit", before.AuthorityCommit, "--operation-id", "edit-only-plan"}
	var first, retry bytes.Buffer
	const plan = `{"steps":["Try a smaller implementation","Check acceptance"]}`
	if err := Run(args, strings.NewReader(plan), &first); err != nil {
		t.Fatal(err)
	}
	if err := Run(args, strings.NewReader(plan), &retry); err != nil || first.String() != retry.String() {
		t.Fatalf("exact plan retry changed: %v", err)
	}
	after, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	task := after.Tasks["DEMO-000001"]
	if task.Claim == nil || task.Claim.SessionID != "retained-plan-session" || task.Steps[0] != "Try a smaller implementation" || task.State != "ongoing" {
		t.Fatalf("plan edit changed execution ownership: %+v", task)
	}
}

func TestStepPlanInputIsAnExplicitSinglePlan(t *testing.T) {
	for _, raw := range []string{`{}`, `null`, `{"steps":null}`, `{"steps":[],"scope":"different"}`, `{"steps":[]} {}`} {
		if _, err := readStepPlan("-", strings.NewReader(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	if plan, err := readStepPlan("-", strings.NewReader(`{"steps":[]}`)); err != nil || plan.Steps == nil {
		t.Fatalf("explicit empty plan rejected: %v", err)
	}
}
