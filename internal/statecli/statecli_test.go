package statecli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func fixture(t *testing.T) string {
	return fixtureProduct(t, "DEMO")
}

func fixtureProduct(t *testing.T, product string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "aplec-db")
	store, err := core.OpenProduct(path, product)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for i, req := range []core.Request{

		{Action: "task.create", Task: &core.Task{ID: product + "-000001", Project: "DEMO", Title: "Bounded task", SpecificationState: "planned", Scope: "test", Steps: []string{"Implement", "Check"}, AcceptanceCriteria: []string{"Works"}}},
		{Action: "queue.add", TaskID: product + "-000001"},
	} {
		req.OperationID = fmt.Sprintf("fixture-%d", i)
		if _, err = store.Apply(req); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestNoteMetadataFileUsesOriginalObservationAndRejectsTrailingValues(t *testing.T) {
	path := fixture(t)
	snapshot, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"DEMO-000001", "note", "--store", path, "--file", "-", "--expected-revision", fmt.Sprint(snapshot.Revision), "--expected-commit", snapshot.AuthorityCommit}
	var output bytes.Buffer
	if err := Run(args, strings.NewReader(`{"status":"Current progress","criterion":{"index":0,"checked":true}}`), &output); err != nil {
		t.Fatal(err)
	}
	after, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if task := after.Tasks["DEMO-000001"]; task.Status != "Current progress" || !task.CheckedCriteria["0"] {
		t.Fatalf("metadata lost: %+v", task)
	}
	beforeRejectedOutput := output.String()
	if err := Run(args, strings.NewReader(`{"notes":"first"} {"notes":"second"}`), &output); err == nil || !strings.Contains(err.Error(), "expected exactly one YAML or JSON document") {
		t.Fatalf("trailing metadata accepted: %v", err)
	}
	unchanged, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.Revision != after.Revision || unchanged.AuthorityCommit != after.AuthorityCommit || !reflect.DeepEqual(unchanged.Tasks["DEMO-000001"], after.Tasks["DEMO-000001"]) || output.String() != beforeRejectedOutput {
		t.Fatal("rejected trailing metadata changed the task, authority or output")
	}
}

func TestStateUsesAplecDBInCurrentDirectoryWhenStoreIsOmitted(t *testing.T) {
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(t.TempDir(), "empty-daemon"))
	path := fixture(t)
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(previous); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	})

	var out bytes.Buffer
	if err = Run([]string{"DEMO-000001"}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"authority_commit"`) {
		t.Fatalf("default store was not read: %s", out.String())
	}
}

func call(t *testing.T, path string, args ...string) string {
	t.Helper()
	if len(args) > 1 {
		snapshot, err := core.ReadSnapshot(path)
		if err != nil {
			t.Fatal(err)
		}
		if claim := snapshot.Tasks[args[0]].Claim; claim != nil {
			hasClaim := false
			for _, arg := range args {
				if arg == "--expected-claim" {
					hasClaim = true
				}
			}
			switch args[1] {
			case "submit", "verify", "wait", "pause", "release", "step", "steps":
				if !hasClaim {
					args = append(args, "--expected-claim", claim.OperationID)
				}
			}
		}
	}
	args = append(args, "--store", path)
	var out bytes.Buffer
	if err := Run(args, strings.NewReader(""), &out); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	if len(args) > 1 {
		snapshot, err := core.ReadSnapshot(path)
		if err != nil {
			t.Fatal(err)
		}
		if claim := snapshot.Tasks[args[0]].Claim; claim != nil && claim.Yielded {
			store, err := core.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			_, err = store.Apply(core.Request{Action: "task.settle", TaskID: args[0], OperationID: fmt.Sprintf("fixture-cleanup-%d", snapshot.Revision), ExpectedClaim: claim.OperationID, Reason: "Fixture execution cleanup confirmed"})
			store.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	return out.String()
}

func TestQuestionAnswerRetryCannotResolveLaterGate(t *testing.T) {
	path := fixture(t)
	call(t, path, "DEMO-000001", "claim", "--session", "retained-session")
	call(t, path, "DEMO-000001", "wait", "--kind", "question", "--value", "First question?", "--operation-id", "question-A")
	before, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	gateA := before.Tasks["DEMO-000001"].WaitGate.ID
	args := []string{"DEMO-000001", "answer", "--gate-id", gateA, "--reason", "First answer", "--operation-id", "answer-A"}
	first := call(t, path, args...)
	if again := call(t, path, args...); again != first {
		t.Fatal("exact retry changed response")
	}
	call(t, path, "DEMO-000001", "resume")
	call(t, path, "DEMO-000001", "wait", "--kind", "question", "--value", "Second question?", "--operation-id", "question-B")
	var out bytes.Buffer
	stale := append(append([]string{}, args...), "--store", path)
	for i, arg := range stale {
		if arg == "answer-A" {
			stale[i] = "different-late-answer"
		}
	}
	if err = Run(stale, strings.NewReader(""), &out); err == nil {
		t.Fatal("stale answer cleared current gate")
	}
	after, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Tasks["DEMO-000001"].WaitGate.Value != "Second question?" {
		t.Fatal("current question changed")
	}
	if again := call(t, path, args...); again != first {
		t.Fatal("receipt retry changed after later question")
	}
}

func TestStateCLIRequiresExplicitTargetAndGateIdentity(t *testing.T) {
	path := fixture(t)
	for _, args := range [][]string{
		{"DEMO-000001", "ready"},
		{"DEMO-000001", "ready", "--store", path},
		{"DEMO-000001", "answer", "--store", path},
		{"DEMO-000001", "ready", "--store", path, "--store", path},
		{"DEMO-000001", "ready", "--store", path, "--expected-revision", "1"},
	} {
		if err := Run(args, strings.NewReader(""), &bytes.Buffer{}); err == nil {
			t.Fatalf("invalid request accepted: %v", args)
		}
	}
	if out := call(t, path, "DEMO-000001"); !strings.Contains(out, "authority_commit") {
		t.Fatal("inspection lacks observation tokens")
	}
}

func TestReworkCLIRequiresObservedGate(t *testing.T) {
	args := []string{"DEMO-000001", "rework", "--store", fixture(t),
		"--reason", "Confirm the disputed submission needs correction", "--evidence", "Supervisor review"}
	if err := Run(args, strings.NewReader(""), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "requires --gate-id") {
		t.Fatalf("expected the rework gate argument error, got %v", err)
	}
}

func TestPolicyEvidenceDoesNotImplicitlyAnswerQuestion(t *testing.T) {
	path := fixture(t)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Apply(core.Request{OperationID: "review-policy", Action: "policy.set", ExecutionKey: "owner", ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit, Policy: &core.Policy{Review: core.Bool(true)}})
	store.Close()
	if err != nil {
		t.Fatal(err)
	}
	call(t, path, "DEMO-000001", "claim", "--session", "implementation")
	call(t, path, "DEMO-000001", "submit", "--evidence", "Implementation checked")
	call(t, path, "DEMO-000001", "wait", "--kind", "question", "--value", "Does this pass review?")
	snapshot, err = core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	gate := snapshot.Tasks["DEMO-000001"].WaitGate.ID
	call(t, path, "DEMO-000001", "review", "--gate-id", gate, "--outcome", "passed", "--evidence", "Review criteria checked")
	snapshot, err = core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if task := snapshot.Tasks["DEMO-000001"]; task.Review != "passed" || task.WaitGate == nil || task.WaitGate.ID != gate {
		t.Fatal("evidence lost or implicitly answered question")
	}
	call(t, path, "DEMO-000001", "answer", "--gate-id", gate, "--reason", "Review has passed")
	call(t, path, "DEMO-000001", "complete")
}
