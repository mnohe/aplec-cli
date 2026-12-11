package core

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func selectedInspectionFixture(t *testing.T, format int) (string, Task) {
	t.Helper()
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"symbolic-ref", "HEAD", AuthorityRef}} {
		if _, err := gitRun(context.Background(), root, gitOptions{}, args...); err != nil {
			t.Fatal(err)
		}
	}
	task := Task{ID: "QA-000001", Title: "Original", Scope: "Selected scope", SpecificationState: "planned", ExecutionState: "blocked", Dependencies: []string{"QA-000002"}}
	doc, err := renderDocument(task, "task", task.ID, task.Title, nil)
	if err != nil {
		t.Fatal(err)
	}
	meta := map[string]any{"format": CanonicalFormat, "format_version": format, "schema_version": SchemaVersion, "store_id": "selected-store", "product_id": "QA", "revision": 7}
	meta["additional_task_reservations"] = map[string]any{"QA-FFFFFF": "invalid unrelated reservation"}
	marker, err := marshalYAML(meta)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{markerPath: marker, taskRecordPath(task): doc, "tasks/QA-000002.adoc": []byte("malformed unrelated task\n"), "receipts/broken.yaml": []byte("malformed receipt\n"), "histories/store/events.yaml": []byte("malformed store history\n"), taskHistoryPath(task.ID): []byte("malformed own history\n"), "migrations/broken.yaml": []byte("malformed reservation reconstruction input\n")}
	for name, data := range files {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	selectedFixtureCommit(t, root)
	return root, task
}
func selectedFixtureCommit(t *testing.T, root string) {
	t.Helper()
	if _, err := gitRun(context.Background(), root, gitOptions{}, "add", "--all"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitRun(context.Background(), root, gitOptions{}, "-c", "user.name=Selected inspection test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgSign=false", "commit", "-qm", "Record inspection fixture"); err != nil {
		t.Fatal(err)
	}
}
func TestSelectedInspectionIgnoresUnrelatedRecordsAndReservations(t *testing.T) {
	for _, format := range []int{CanonicalFormatVersion} {
		t.Run(fmt.Sprint(format), func(t *testing.T) {
			root, task := selectedInspectionFixture(t, format)
			for _, selector := range []string{task.ID, "QA-000001*"} {
				result, err := InspectSelectedTasks(root, selector, false)
				if err != nil {
					t.Fatal(err)
				}
				if result.FormatVersion != format || result.Revision != 7 || result.StoreID != "selected-store" || len(result.Tasks) != 1 {
					t.Fatal(result)
				}
				if got := result.Tasks[0].Task; got.ExecutionState != "blocked" || got.State != "ready" || got.Title != "Original" || len(got.History) != 0 {
					t.Fatalf("unexpected selected projection: %+v", got)
				}
			}
			edited := task
			edited.Title = "Edited"
			edited.ExecutionState = "ongoing"
			edited.Outcome = "done"
			edited.Claim = &Claim{OperationID: "forged-working-claim"}
			document, err := renderDocument(edited, "task", edited.ID, edited.Title, nil)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, filepath.FromSlash(taskRecordPath(task)))
			if err = os.WriteFile(path, document, 0600); err != nil {
				t.Fatal(err)
			}
			result, err := InspectSelectedTasks(root, task.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			got := result.Tasks[0]
			if !got.WorkingChanged || got.Task.Title != "Edited" || got.Task.Claim != nil || got.Task.Outcome != "" || got.Task.ExecutionState != "blocked" {
				t.Fatalf("working authoring replaced execution facts: %+v", got)
			}
			broken := []byte("unfinished selected authoring\n")
			if err = os.WriteFile(path, broken, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = InspectSelectedTasks(root, task.ID, false); err == nil {
				t.Fatal("malformed selected authoring parsed")
			}
			raw, err := InspectSelectedTasks(root, task.ID, true)
			if err != nil || !bytes.Equal(raw.Tasks[0].Document, broken) {
				t.Fatalf("raw inspection: %v", err)
			}
		})
	}
}
func TestSelectedInspectionValidatesSelectionAndDeterministicFilenames(t *testing.T) {
	root, task := selectedInspectionFixture(t, 2)
	for _, selector := range []string{"", " ", "-", "QA-?", "QA-[0]", "missing", "000001"} {
		if _, err := InspectSelectedTasks(root, selector, false); err == nil {
			t.Fatalf("accepted selector %q", selector)
		}
	}
	if _, err := InspectSelectedTasks(root, "*", false); err == nil {
		t.Fatal("selected corrupt neighbour was ignored")
	}
	if _, err := InspectSelectedTasks(root, "*", true); err == nil {
		t.Fatal("raw multi-selection accepted")
	}
	invalid := filepath.Join(root, "tasks", "nested", "QA-000003.adoc")
	if err := os.MkdirAll(filepath.Dir(invalid), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(invalid, []byte("invalid reserved filename"), 0600); err != nil {
		t.Fatal(err)
	}
	selectedFixtureCommit(t, root)
	if _, err := InspectSelectedTasks(root, task.ID, false); err != nil {
		t.Fatal("exact inspection enumerated unrelated task paths:", err)
	}
	if _, err := InspectSelectedTasks(root, "QA-000001*", false); err == nil {
		t.Fatal("wildcard discovery accepted nested managed filename")
	}
}
