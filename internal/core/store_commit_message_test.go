package core

import (
	"context"
	"testing"
)

func TestStoreCommitMessage(t *testing.T) {
	for _, c := range []struct {
		name, want string
		result     Result
	}{
		{"task", "task.wait(APLEC-2F4245): Open task chat in a new window\n\nOperation-ID: op\nRevision: 58",
			Result{OperationID: "op", Revision: 58, Task: &Task{ID: "APLEC-2F4245", Title: "Open task chat\nin a  new window"}}},
		{"resource", "resource.observe(login)\n\nOperation-ID: op\nRevision: 1",
			Result{OperationID: "op", Revision: 1, Resource: &Resource{Name: "login"}}},
		{"related tasks", "queue.add: A-1, A-2, A-3 and 1 more\n\nOperation-ID: op\nRevision: 2",
			Result{OperationID: "op", Revision: 2, RelatedTasks: map[string]Task{"A-4": {}, "A-2": {}, "A-1": {}, "A-3": {}}}},
		{"no scope", "spec.commit\n\nOperation-ID: op\nRevision: 3", Result{OperationID: "op", Revision: 3}},
	} {
		action := map[string]string{"task": "task.wait", "resource": "resource.observe", "related tasks": "queue.add", "no scope": "spec.commit"}[c.name]
		if got := storeCommitMessage(action, c.result); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestStoreCommitAction(t *testing.T) {
	for subject, want := range map[string]string{
		"task.wait(APLEC-2F4245): Title: with colon (and parens)": "task.wait",
		"queue.add: A-1, A-2": "queue.add",
		"spec.commit":         "spec.commit",
	} {
		if got := storeCommitAction(subject); got != want {
			t.Errorf("storeCommitAction(%q) = %q, want %q", subject, got, want)
		}
	}
}

func TestStoreCommitSubjectPublished(t *testing.T) {
	s, path := newStore(t)
	apply(t, s, Request{Action: "task.create", Task: &Task{ID: "PROJ-000091", Project: "PROJ", Title: "Name the operation"}})
	subject, err := gitText(context.Background(), path, "log", "-1", "--format=%s", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if subject != "task.create(PROJ-000091): Name the operation" {
		t.Fatalf("published subject %q", subject)
	}
}
