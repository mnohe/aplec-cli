package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"aplec/internal/console"
	"aplec/internal/core"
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

func createInspectionStore(t *testing.T, path, title string) {
	t.Helper()
	invoke(t, "", "init", "--store", path, "--supervisor", "owner")
	invoke(t, `{"id":"DEMO","title":"Demo project"}`, "project", "create", "--store", path, "--actor", "owner", "--file", "-")
	payload, err := json.Marshal(core.Task{ID: "DEMO-0001", ProjectID: "DEMO", Title: title, Scope: "Bounded scope", Steps: []string{"Implement", "Check"}, AcceptanceCriteria: []string{"Demonstrated"}})
	if err != nil {
		t.Fatal(err)
	}
	invoke(t, string(payload), "task", "create", "--store", path, "--actor", "owner", "--file", "-")
}

func TestBoardRepeatedCombinedFiltersAndQualifiedJSON(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.db"), filepath.Join(dir, "b.db")
	createInspectionStore(t, a, "First task")
	createInspectionStore(t, b, "Second task")
	invoke(t, "", "task", "ready", "DEMO-0001", "--store", a, "--actor", "owner")
	beforeA := invoke(t, "", "show", "--store", a)
	beforeB := invoke(t, "", "show", "--store", b)
	base := []string{"board", "--store", b, "--store", a, "--format", "json"}
	for _, tc := range []struct {
		args []string
		want int
	}{
		{nil, 2},
		{[]string{"--project", "DEMO", "--project=UNKNOWN", "--state", "ready", "--state=planning"}, 2},
		{[]string{"--project=DEMO", "--state=eligible"}, 1},
		{[]string{"--state=ready"}, 1},
		{[]string{"--project=UNKNOWN", "--state=ready", "--state=planning"}, 0},
	} {
		args := append(append([]string{}, base...), tc.args...)
		var v console.View
		if err := json.Unmarshal([]byte(invoke(t, "", args...)), &v); err != nil {
			t.Fatal(err)
		}
		if len(v.Tasks) != tc.want || len(v.Stores) != 2 || v.Tasks == nil || v.Stores[0].Path != a || v.Stores[1].Path != b || v.Stores[0].StoreID == v.Stores[1].StoreID {
			t.Fatalf("invalid qualified selection for %v: %+v", tc.args, v)
		}
		for _, row := range v.Tasks {
			index := 0
			if row.StorePath == b {
				index = 1
			}
			if row.TaskID != "DEMO-0001" || row.StorePath != v.Stores[index].Path || row.StoreID != v.Stores[index].StoreID {
				t.Fatalf("lost task source: %+v", row)
			}
		}
	}
	text := invoke(t, "", "board", "--store", a, "--store", b, "--project", "DEMO", "--state", "eligible")
	if !strings.Contains(text, "First task") || strings.Contains(text, "Second task") || !strings.Contains(text, a) || !strings.Contains(text, b) {
		t.Fatalf("text filter/qualification missing: %s", text)
	}
	text = invoke(t, "", "board", "--store", a, "--store", b, "--project", "UNKNOWN")
	if !strings.Contains(text, "No tasks.") || !strings.Contains(text, a) || !strings.Contains(text, b) {
		t.Fatalf("no-match text lost stores: %s", text)
	}
	if beforeA != invoke(t, "", "show", "--store", a) || beforeB != invoke(t, "", "show", "--store", b) {
		t.Fatal("inspection changed source snapshots")
	}
}

func TestInvalidInspectionOptionsFailBeforeReading(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	for _, tc := range []struct {
		args    []string
		message string
	}{
		{[]string{"board", "--state="}, "--state"},
		{[]string{"board", "--state=ready", "--state=unsupported"}, "--state"},
		{[]string{"board", "--project="}, "--project"},
		{[]string{"board", "--state"}, "requires a value"},
		{[]string{"board", "--watch", "--state=unsupported"}, "--state"},
		{[]string{"board", "--format=csv"}, "board format"},
		{[]string{"board", "--watch", "--format=json"}, "watch emits"},
		{[]string{"board", "--tui", "--watch"}, "--tui cannot"},
		{[]string{"board", "--tui", "--format=text"}, "--tui cannot"},
		{[]string{"board", "--tui", "--format=json"}, "--tui cannot"},
		{[]string{"board", "--tui", "--json"}, "--tui cannot"},
		{[]string{"board", "--tui", "--format=text", "--format="}, "--tui cannot"},
		{[]string{"board", "--tui", "--interval=0s"}, "interval must"},
		{[]string{"board", "--tui", "--interval=invalid"}, "interval must"},
		{[]string{"board", "--tui", "--state=unsupported"}, "--state"},
		{[]string{"show", "DEMO-0001", "--format=csv"}, "show format"},
		{[]string{"show", "--format=text"}, "exactly one TASK"},
		{[]string{"show", "DEMO-0001", "DEMO-0002", "--format=text"}, "exactly one TASK"},
		{[]string{"show", "DEMO-0001", "--store", missing}, "only one --store"},
	} {
		var out bytes.Buffer
		args := append(append([]string{}, tc.args...), "--store", missing)
		err := run(args, strings.NewReader(""), &out)
		if err == nil || !strings.Contains(err.Error(), tc.message) || out.Len() != 0 {
			t.Fatalf("%v: expected %q before reading store, got %v / %s", args, tc.message, err, &out)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("invalid inspection created store")
	}
}

func TestShowTextDetailsAndDefaultJSONCompatibility(t *testing.T) {
	db := filepath.Join(t.TempDir(), "detail.db")
	createInspectionStore(t, db, "Task\x1b[2J\nTitle\u009b31m")
	invoke(t, "", "task", "ready", "DEMO-0001", "--store", db, "--actor", "owner")
	invoke(t, "", "task", "claim", "DEMO-0001", "--store", db, "--actor", "owner", "--session", "session-1")
	defaultJSON := invoke(t, "", "show", "DEMO-0001", "--store", db)
	if explicit := invoke(t, "", "show", "DEMO-0001", "--format", "json", "--store", db); explicit != defaultJSON {
		t.Fatal("explicit JSON changed default task output")
	}
	snap, err := core.ReadSnapshot(db)
	if err != nil {
		t.Fatal(err)
	}
	var expected bytes.Buffer
	if err := encode(&expected, snap.Tasks["DEMO-0001"]); err != nil || expected.String() != defaultJSON {
		t.Fatalf("JSON no longer encodes original task: %v", err)
	}
	text := invoke(t, "", "show", "DEMO-0001", "--format", "text", "--store", db)
	for _, want := range []string{"Store path: " + db, "Store ID: " + snap.StoreID, "Project: DEMO", "Task: DEMO-0001", "State: ongoing", "Status: ongoing", "Claim actor: owner", "Claim role: implementer", "Session: session-1", "Submitted: false", "Scope: Bounded scope", "  - Implement", "  - Demonstrated", "Dependencies:", "Gates enabled:", "Evidence:"} {
		if !strings.Contains(text, want) {
			t.Fatalf("detail missing %q: %s", want, text)
		}
	}
	if strings.ContainsAny(text, "\x1b\u009b") || !strings.Contains(text, "Title: Task [2J Title 31m\n") {
		t.Fatalf("unsafe text detail: %q", text)
	}
	invoke(t, "", "task", "submit", "DEMO-0001", "--store", db, "--actor", "owner", "--evidence", "Checked\x1b[2J\nresult")
	text = invoke(t, "", "show", "DEMO-0001", "--format=text", "--store", db)
	if !strings.Contains(text, "Submitted: true") || !strings.Contains(text, "Status: closure") || !strings.Contains(text, "Checked [2J result") || strings.ContainsRune(text, '\x1b') {
		t.Fatalf("missing submission/status/sanitized evidence: %s", text)
	}
	var task core.Task
	if err := json.Unmarshal([]byte(invoke(t, "", "show", "DEMO-0001", "--store", db)), &task); err != nil || task.Title != "Task\x1b[2J\nTitle\u009b31m" || task.Evidence[len(task.Evidence)-1].Summary != "Checked\x1b[2J\nresult" {
		t.Fatalf("text rendering altered JSON content: %+v / %v", task, err)
	}
	if defaultSnapshot := invoke(t, "", "show", "--store", db); defaultSnapshot != invoke(t, "", "show", "--format=json", "--store", db) {
		t.Fatal("snapshot JSON default changed")
	}
	var out bytes.Buffer
	if err := run([]string{"show", "DEMO-FFFF", "--format=text", "--store", db}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "unknown task") {
		t.Fatalf("missing task accepted: %v", err)
	}
}

func TestBackupCLILeavesSchemaOneSourceUnchanged(t *testing.T) {
	source := filepath.Join(t.TempDir(), "legacy # cli.db")
	state := core.Snapshot{SchemaVersion: 1, StoreID: "legacy-cli", Projects: map[string]core.Project{"OLD": {ID: "OLD", Title: "Legacy"}}, Stages: map[string]core.Stage{}, Tasks: map[string]core.Task{"OLD-1": {ID: "OLD-1", ProjectID: "OLD", Title: "Legacy work", State: "planning"}}, Actors: map[string]core.Actor{"owner": {ID: "owner", Kind: "human"}}}
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"CREATE TABLE state (id INTEGER PRIMARY KEY CHECK(id=1), payload BLOB NOT NULL)", "CREATE TABLE receipts (id TEXT PRIMARY KEY, digest TEXT NOT NULL, result BLOB NOT NULL)", "PRAGMA user_version=1"} {
		if _, err = db.Exec(q); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	payload, _ := json.Marshal(state)
	if _, err = db.Exec("INSERT INTO state VALUES(1,?)", payload); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	before, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err = run([]string{"backup", "--store", source}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "--output is required") {
		t.Fatalf("output not validated before store access: %v", err)
	}
	after, _ := os.ReadFile(source)
	if !bytes.Equal(before, after) {
		t.Fatal("invalid backup command upgraded source")
	}
	target := filepath.Join(t.TempDir(), "legacy-backup.json")
	invoke(t, "", "backup", "--store", source, "--output", target)
	after, _ = os.ReadFile(source)
	if !bytes.Equal(before, after) {
		t.Fatal("CLI backup upgraded schema-one source")
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	var b struct {
		Snapshot core.Snapshot `json:"snapshot"`
	}
	if err = json.Unmarshal(raw, &b); err != nil || b.Snapshot.SchemaVersion != 1 || b.Snapshot.StoreID != state.StoreID || b.Snapshot.Tasks["OLD-1"].ID != "OLD-1" {
		t.Fatalf("CLI backup normalized source: %+v %v", b.Snapshot, err)
	}
	if err = run([]string{"backup", "--store", source, "--output", target}, strings.NewReader(""), &out); err == nil {
		t.Fatal("CLI overwrote existing backup")
	}
	outputAfter, _ := os.ReadFile(target)
	after, _ = os.ReadFile(source)
	if !bytes.Equal(before, after) || !bytes.Equal(raw, outputAfter) {
		t.Fatal("failed CLI backup changed source or existing output")
	}
	absent := filepath.Join(t.TempDir(), "absent.db")
	absentOutput := filepath.Join(t.TempDir(), "absent-backup.json")
	if err = run([]string{"backup", "--store", absent, "--output", absentOutput}, strings.NewReader(""), &out); err == nil {
		t.Fatal("CLI initialized absent backup source")
	}
	if _, err = os.Stat(absent); !os.IsNotExist(err) {
		t.Fatal("CLI created missing datastore")
	}
	if _, err = os.Stat(absentOutput); !os.IsNotExist(err) {
		t.Fatal("CLI created output for missing source")
	}
}
