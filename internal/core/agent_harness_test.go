package core

import (
	"path/filepath"
	"testing"
)

func TestAgentHarnessAuthoringAndProductConfigurationStayGuarded(t *testing.T) {
	s, err := OpenProduct(filepath.Join(t.TempDir(), "store"), "DEMO")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	initial := snap(t, s)
	name := "codex-product"
	if _, err := s.Apply(Request{Action: "store.configure", OperationID: "unguarded-harness", AgentHarness: &name}); err == nil {
		t.Fatal("unguarded product replacement accepted")
	}
	apply(t, s, Request{Action: "store.configure", OperationID: "product-harness", ExpectedRevision: &initial.Revision, ExpectedCommit: initial.AuthorityCommit, AgentHarness: &name})
	created := apply(t, s, Request{Action: "task.create", Task: &Task{ID: "DEMO-000001", Title: "Harness selection", AgentHarness: "claude-task", Scope: "Fixture", AcceptanceCriteria: []string{"selected profile"}}})
	current := snap(t, s)
	if current.AgentHarness != name || current.Tasks[created.Task.ID].AgentHarness != "claude-task" || SelectedAgentHarness(current, *created.Task) != "claude-task" {
		t.Fatal("selection was not retained", current.AgentHarness, created.Task.AgentHarness)
	}
	without := *created.Task
	without.AgentHarness = ""
	if SelectedAgentHarness(current, without) != name || AuthoredTaskDigest(without) == AuthoredTaskDigest(*created.Task) {
		t.Fatal("task override did not affect its authored contract")
	}
	stale := initial
	other := "other"
	if _, err := s.Apply(Request{Action: "store.configure", OperationID: "stale-harness", ExpectedRevision: &stale.Revision, ExpectedCommit: stale.AuthorityCommit, AgentHarness: &other}); err == nil {
		t.Fatal("stale product configuration replaced newer state")
	}
	current = snap(t, s)
	bad := "../machine-path"
	if _, err := s.Apply(Request{Action: "store.configure", OperationID: "invalid-harness", ExpectedRevision: &current.Revision, ExpectedCommit: current.AuthorityCommit, AgentHarness: &bad}); err == nil {
		t.Fatal("path accepted as portable harness name")
	}
}
