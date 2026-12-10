package core

import (
	"strings"
	"testing"
)

func TestCompletionReasonsSharesPolicyGatesWithoutActorAuthority(t *testing.T) {
	snapshot := fresh()
	snapshot.AgentCLIs = []string{"first", "second"}
	snapshot.Policy = Policy{Verification: Bool(true), Review: Bool(true), Environment: Bool(true), PR: Bool(true), Merge: Bool(true)}
	task := Task{ID: "PROJ-000001", State: "waiting", Submitted: true, Verification: "pending"}
	reasons := CompletionReasons(snapshot, task)
	if len(reasons) != 5 || !strings.Contains(strings.Join(reasons, ";"), "verification") {
		t.Fatalf("pending closure gates missing: %v", reasons)
	}
	task.Verification, task.Review, task.Environment, task.PR, task.Merge = "passed", "passed", "passed", "passed", "passed"
	if reasons := CompletionReasons(snapshot, task); len(reasons) != 0 {
		t.Fatalf("valid closure blocked: %v", reasons)
	}
	snapshot.TaskProblems = map[string][]string{task.ID: {"content changed after submission"}}
	if reasons := CompletionReasons(snapshot, task); len(reasons) != 1 {
		t.Fatalf("stale authored observation not blocked: %v", reasons)
	}
	snapshot.TaskProblems = nil
	task.Claim = &Claim{ExecutionKey: "checker", Role: "verifier", SessionID: "verification"}
	if reasons := CompletionReasons(snapshot, task); len(reasons) == 0 {
		t.Fatal("active verification claim did not block completion")
	}
}
