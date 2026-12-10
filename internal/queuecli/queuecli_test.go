package queuecli

import (
	"bytes"
	"fmt"
	"github.com/mnohe/aplec/internal/core"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestQueuePlacementKeepsTaskStatesAndReplaysOriginalReceipt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store")
	store, err := core.OpenProduct(path, "QA")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for i, id := range []string{"QA-000001", "QA-000002", "QA-000003"} {
		if _, err = store.Apply(core.Request{Action: "task.create", OperationID: fmt.Sprint(i), Task: &core.Task{ID: id, Title: "Work", SpecificationState: "planned", Scope: "Scope", AcceptanceCriteria: []string{"Checked"}}}); err != nil {
			t.Fatal(err)
		}
	}
	call := func(input string, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := RunInput(append(args, "--store", path), strings.NewReader(input), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	first := call("QA-000002\nQA-000001\n", "add", "--stdin", "--operation-id", "add-two")
	if retry := call("QA-000002\nQA-000001\n", "add", "--stdin", "--operation-id", "add-two"); retry != first {
		t.Fatal("changed receipt")
	}
	call("", "add", "QA-000003")
	call("", "move", "QA-000003", "--first")
	s, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := core.QueueTaskIDs(s); !slices.Equal(got, []string{"QA-000003", "QA-000001", "QA-000002"}) {
		t.Fatal(got)
	}
	for _, task := range s.Tasks {
		if task.SpecificationState != "planned" || task.Claim != nil {
			t.Fatal("placement changed task state")
		}
	}
	before := s.AuthorityCommit
	for _, input := range []string{"", "QA-000001\nunknown\n", "QA-*\n"} {
		if err = RunInput([]string{"add", "--stdin", "--store", path}, strings.NewReader(input), &bytes.Buffer{}); err == nil {
			t.Fatal(input)
		}
	}
	s, _ = core.ReadSnapshot(path)
	if s.AuthorityCommit != before {
		t.Fatal("invalid stdin changed queue")
	}
	call("", "remove", "QA-*")
	s, _ = core.ReadSnapshot(path)
	if len(core.QueueTaskIDs(s)) != 0 {
		t.Fatal("remove pattern failed")
	}
}
func TestQueueRejectsConflictingPlacementOptions(t *testing.T) {
	for _, args := range [][]string{{"QA-000001"}, {"move", "QA-000001", "--before", "x", "--after", "y"}, {"add", "--stdin", "QA-000001"}, {"add", "QA-000001", "--dependents"}, {"remove", "QA-000001", "--first"}} {
		if err := RunInput(args, strings.NewReader(""), &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
func TestQueueHelpAdvertisesExplicitMembership(t *testing.T) {
	var out bytes.Buffer
	if err := Run([]string{"--help"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"queue add SELECTOR", "--stdin", "exact ID", "empty input fails"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(out.String())
		}
	}
}
