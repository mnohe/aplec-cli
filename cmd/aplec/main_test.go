package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func invoke(t *testing.T, input string, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := run(args, strings.NewReader(input), &out); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out.String()
}

func TestAuthoringLifecycleAndRecoveryThroughCLI(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "state.db")
	invoke(t, "", "init", "--store", db, "--supervisor", "owner")
	invoke(t, `{"id":"worker","kind":"agent"}`, "actor", "add", "--store", db, "--actor", "owner", "--file", "-")
	invoke(t, `{"id":"APLC","title":"Bootstrap"}`, "project", "create", "--store", db, "--actor", "worker", "--file", "-")
	invoke(t, `{"id":"APLC-0001","project_id":"APLC","title":"First work","scope":"A checkable result","steps":["Do the work"],"acceptance_criteria":["The result works"]}`, "task", "create", "--store", db, "--actor", "worker", "--file", "-")
	invoke(t, "", "task", "ready", "APLC-0001", "--store", db, "--actor", "worker")
	claimArgs := []string{"task", "claim", "APLC-0001", "--store", db, "--actor", "worker", "--session", "session-1", "--operation-id", "claim-1"}
	first := invoke(t, "", claimArgs...)
	second := invoke(t, "", claimArgs...)
	if first != second {
		t.Fatal("retry changed the operation receipt")
	}
	invoke(t, "", "task", "submit", "APLC-0001", "--store", db, "--actor", "worker", "--evidence", "Checks passed")
	invoke(t, "", "task", "complete", "APLC-0001", "--store", db, "--actor", "worker")
	var task map[string]any
	if err := json.Unmarshal([]byte(invoke(t, "", "show", "APLC-0001", "--store", db)), &task); err != nil {
		t.Fatal(err)
	}
	if task["state"] != "done" || task["verification"] != "unavailable" {
		t.Fatalf("unexpected default closure: %v", task)
	}
	backup := filepath.Join(dir, "backup.json")
	invoke(t, "", "backup", "--store", db, "--output", backup)
	copyDB := filepath.Join(dir, "restored.db")
	invoke(t, "", "restore", "--store", copyDB, "--file", backup)
	if invoke(t, "", "show", "APLC-0001", "--store", copyDB) != invoke(t, "", "show", "APLC-0001", "--store", db) {
		t.Fatal("restore changed task state")
	}
	var out bytes.Buffer
	if err := run([]string{"restore", "--store", copyDB, "--file", backup}, strings.NewReader(""), &out); err == nil {
		t.Fatal("restore overwrote an existing database")
	}
	claimArgs[4] = copyDB
	if restoredReceipt := invoke(t, "", claimArgs...); restoredReceipt != first {
		t.Fatal("restore lost idempotency receipts")
	}
}

func TestUnknownCommandDoesNotCreateStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unexpected.db")
	var out bytes.Buffer
	if run([]string{"nonsense", "--store", path}, strings.NewReader(""), &out) == nil {
		t.Fatal("accepted unknown command")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("unknown command created a database")
	}
}

func TestStructuredInputRejectsExtraValuesAndUnknownFields(t *testing.T) {
	var v struct{ ID string }
	for _, input := range []string{`{"ID":"a"}{"ID":"b"}`, `{"ID":"a","surprise":1}`} {
		if readJSON("-", strings.NewReader(input), &v) == nil {
			t.Fatalf("accepted %s", input)
		}
	}
}

func TestInspectionDoesNotInitializeAnEmptyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"show", "export", "board"} {
		var out bytes.Buffer
		if err := run([]string{command, "--store", path}, strings.NewReader(""), &out); err == nil {
			t.Fatalf("%s accepted an uninitialized database", command)
		}
		data, err := os.ReadFile(path)
		if err != nil || len(data) != 0 {
			t.Fatalf("%s changed the input: %v", command, err)
		}
	}
}

func TestNativeAutomaticIDsAndMigrationCLI(t *testing.T) {
	db := filepath.Join(t.TempDir(), "native.db")
	invoke(t, "", "init", "--store", db, "--supervisor", "owner")
	invoke(t, `{"id":"DEMO","title":"Native"}`, "project", "create", "--store", db, "--actor", "owner", "--file", "-")
	args := []string{"task", "create", "--store", db, "--actor", "owner", "--operation-id", "automatic-cli", "--file", "-"}
	input := `{"project_id":"DEMO","title":"Automatic"}`
	first := invoke(t, input, args...)
	if retry := invoke(t, input, args...); first != retry {
		t.Fatal("CLI changed allocation retry receipt")
	}
	var receipt struct {
		Task struct {
			ID string `json:"id"`
		} `json:"task"`
	}
	if err := json.Unmarshal([]byte(first), &receipt); err != nil {
		t.Fatal(err)
	}
	if len(receipt.Task.ID) != 9 || !strings.HasPrefix(receipt.Task.ID, "DEMO-") {
		t.Fatalf("unexpected generated ID %s", receipt.Task.ID)
	}
	var out bytes.Buffer
	if run([]string{"project", "create", "--store", db, "--actor", "owner", "--file", "-"}, strings.NewReader(`{"id":"bad","title":"Reject"}`), &out) == nil {
		t.Fatal("CLI accepted invalid native project")
	}
	if run([]string{"task", "create", "--store", db, "--actor", "owner", "--file", "-"}, strings.NewReader(`{"id":"DEMO-descriptive","project_id":"DEMO","title":"Reject"}`), &out) == nil {
		t.Fatal("CLI accepted invalid native task")
	}
	var snapshot struct {
		Revision int64 `json:"revision"`
	}
	json.Unmarshal([]byte(invoke(t, "", "show", "--store", db)), &snapshot)
	plan := fmt.Sprintf(`{"projects":{"DEMO":"NEXT"},"tasks":{%q:"NEXT-A1B2"}}`, receipt.Task.ID)
	invoke(t, plan, "ids", "migrate", "--store", db, "--actor", "owner", "--expected-revision", strconv.FormatInt(snapshot.Revision, 10), "--reason", "Reviewed canonical migration", "--file", "-")
	if !strings.Contains(invoke(t, "", "show", "NEXT-A1B2", "--store", db), `"project_id": "NEXT"`) {
		t.Fatal("CLI migration missing")
	}
}
