package core

import (
	"crypto/rand"
	"reflect"
	"slices"
	"testing"
)

func TestTagSetKeepsContractAndExecutionCustody(t *testing.T) {
	claim := &Claim{OperationID: "attempt", ExecutionKey: "worker", Retired: true}
	task := Task{ID: "PROJ-000001", Project: "old grouping", Title: "Retained", State: "done", Outcome: "done", Claim: claim, Tags: []string{"type:a", "type:b", "free form"}}
	digest := AuthoredTaskDigest(task)
	s := Snapshot{ProductID: "PROJ", Tasks: map[string]Task{task.ID: task}}
	if err := transition(&s, Request{Action: "task.tag", TaskID: task.ID, Tags: &TaskTagEdit{Add: []string{"type:c", "type:c"}, Remove: []string{"type:a"}}}); err != nil {
		t.Fatal(err)
	}
	got := s.Tasks[task.ID]
	if got.Project != "" || !slices.Equal(got.Tags, []string{"free form", "project:old grouping", "type:b", "type:c"}) {
		t.Fatal(got.Tags)
	}
	if got.Claim != claim || got.State != task.State || got.Outcome != task.Outcome || AuthoredTaskDigest(got) != digest {
		t.Fatal("tag edit changed contract or custody")
	}
	for _, edit := range []*TaskTagEdit{nil, {}, {Add: []string{""}}, {Add: []string{"x"}, Remove: []string{"x"}}} {
		if err := validateTagEdit(edit); err == nil {
			t.Fatal(edit)
		}
	}
}
func TestSelectionStableExactAndUnsupportedSyntax(t *testing.T) {
	ids := []string{"B", "A", "A"}
	got, err := SelectIDs("*", ids)
	if err != nil || !slices.Equal(got, []string{"A", "B"}) {
		t.Fatalf("%v %v", got, err)
	}
	for _, selector := range []string{"", " ", "-", "?", "[A]", "{A}", "absent"} {
		if _, err = SelectIDs(selector, ids); err == nil {
			t.Fatal(selector)
		}
	}
	s := Snapshot{Tasks: map[string]Task{"A": {ID: "A"}}}
	before := s
	_, err = evaluateSelection(&s, Request{Action: "task.tag", TaskIDs: []string{"A", "missing"}, Tags: &TaskTagEdit{Add: []string{"x"}}}, rand.Reader, nil)
	if err == nil || !reflect.DeepEqual(s, before) {
		t.Fatal("selection failed after mutation")
	}
}

func TestSelectedTaskStateTransitions(t *testing.T) {
	s := Snapshot{SchemaVersion: SchemaVersion, ProductID: "PROJ", StoreID: "store", Tasks: map[string]Task{}, Queue: &TaskQueue{Tasks: []string{}}}
	for _, id := range []string{"PROJ-000001", "PROJ-000002"} {
		s.Tasks[id] = Task{ID: id, Title: "Work", State: "planning", SpecificationState: "planning", Scope: "Scope", AcceptanceCriteria: []string{"Checked"}}
	}
	for _, destination := range []string{"planned", "cancelled"} {
		result, err := evaluateSelection(&s, Request{OperationID: destination, Action: "task.state", TaskSelector: "PROJ-*", Destination: destination, Reason: "Operator choice"}, rand.Reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.RelatedTasks) != 2 {
			t.Fatal(result)
		}
		for _, task := range s.Tasks {
			if destination == "planned" && task.SpecificationState != "planned" || destination == "cancelled" && task.State != "cancelled" {
				t.Fatalf("%s: %+v", destination, task)
			}
		}
	}
}
