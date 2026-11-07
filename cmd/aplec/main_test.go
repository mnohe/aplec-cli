package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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

func TestCLIReplacementRequiresObservedCommitAfterHumanEdit(t *testing.T) {
	store := filepath.Join(t.TempDir(), "store.git")
	invoke(t, "", "init", "--store", store, "--supervisor", "owner")
	invoke(t, `{"id":"DEMO","title":"Demo"}`, "project", "create", "--store", store, "--actor", "owner", "--file", "-")
	invoke(t, `{"id":"DEMO-0001","project_id":"DEMO","title":"Initial","scope":"old scope"}`, "task", "create", "--store", store, "--actor", "owner", "--file", "-")
	snapshot, err := core.ReadSnapshot(store)
	if err != nil {
		t.Fatal(err)
	}
	task := snapshot.Tasks["DEMO-0001"]
	task.Title = "Stale proposed title"
	raw, _ := json.Marshal(task)
	path := filepath.Join(store, "projects", "DEMO", "tasks", "DEMO-0001.adoc")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(body, []byte("old scope"), []byte("human revised scope"), 1)
	if bytes.Equal(body, changed) {
		t.Fatal("fixture scope missing")
	}
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "--", path}, {"-c", "user.name=Human editor", "-c", "user.email=editor@example.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=" + t.TempDir(), "commit", "-qm", "docs: clarify task scope"}} {
		command := exec.Command("git", append([]string{"-C", store}, args...)...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", output, err)
		}
	}
	var out bytes.Buffer
	err = run([]string{"task", "update", task.ID, "--store", store, "--actor", "owner", "--expected-revision", strconv.FormatInt(snapshot.Revision, 10), "--expected-commit", snapshot.AuthorityCommit, "--file", "-"}, bytes.NewReader(raw), &out)
	if err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale edit accepted: %v", err)
	}
	current, err := core.ReadSnapshot(store)
	if err != nil {
		t.Fatal(err)
	}
	if current.Revision != snapshot.Revision || current.Tasks[task.ID].Scope != "human revised scope" || current.Tasks[task.ID].Title != "Initial" {
		t.Fatal("human edit lost")
	}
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
		Revision        int64  `json:"revision"`
		AuthorityCommit string `json:"authority_commit"`
	}
	json.Unmarshal([]byte(invoke(t, "", "show", "--store", db)), &snapshot)
	plan := fmt.Sprintf(`{"projects":{"DEMO":"NEXT"},"tasks":{%q:"NEXT-A1B2"}}`, receipt.Task.ID)
	invoke(t, plan, "ids", "migrate", "--store", db, "--actor", "owner", "--expected-revision", strconv.FormatInt(snapshot.Revision, 10), "--expected-commit", snapshot.AuthorityCommit, "--reason", "Reviewed canonical migration", "--file", "-")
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

func TestBackupCLILeavesCanonicalSourceAndHistoricalFilesUnchanged(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "canonical-store")
	invoke(t, "", "init", "--store", source, "--supervisor", "owner")
	before, err := core.ReadSnapshot(source)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err = run([]string{"backup", "--store", source}, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "--output is required") {
		t.Fatalf("missing output: %v", err)
	}
	target := filepath.Join(dir, "backup.json")
	invoke(t, "", "backup", "--store", source, "--output", target)
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	after, err := core.ReadSnapshot(source)
	if err != nil {
		t.Fatal(err)
	}
	beforeJSON, _ := json.Marshal(before)
	afterJSON, _ := json.Marshal(after)
	if !bytes.Equal(beforeJSON, afterJSON) {
		t.Fatal("backup changed authority")
	}
	if err = run([]string{"backup", "--store", source, "--output", target}, strings.NewReader(""), &out); err == nil {
		t.Fatal("overwrote backup")
	}
	outputAfter, _ := os.ReadFile(target)
	if !bytes.Equal(raw, outputAfter) {
		t.Fatal("failed backup changed output")
	}
	restored := filepath.Join(dir, "restored-store")
	invoke(t, "", "restore", "--store", restored, "--file", target)
	copy, err := core.ReadSnapshot(restored)
	if err != nil {
		t.Fatal(err)
	}
	copyJSON, _ := json.Marshal(copy)
	if !bytes.Equal(beforeJSON, copyJSON) {
		t.Fatal("restore changed snapshot")
	}
	historical := filepath.Join(dir, "historical-file.db")
	historicalBytes := []byte("inert historical datastore; final Aplec must not open or upgrade it")
	if err = os.WriteFile(historical, historicalBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if err = run([]string{"backup", "--store", historical, "--output", filepath.Join(dir, "historical-backup.json")}, strings.NewReader(""), &out); err == nil {
		t.Fatal("legacy backend still active")
	}
	unchanged, _ := os.ReadFile(historical)
	if !bytes.Equal(unchanged, historicalBytes) {
		t.Fatal("historical source changed")
	}
	absent := filepath.Join(dir, "absent-store")
	absentOutput := filepath.Join(dir, "absent-backup.json")
	if err = run([]string{"backup", "--store", absent, "--output", absentOutput}, strings.NewReader(""), &out); err == nil {
		t.Fatal("initialized backup source")
	}
	if _, err = os.Stat(absent); !os.IsNotExist(err) {
		t.Fatal("created missing store")
	}
	if _, err = os.Stat(absentOutput); !os.IsNotExist(err) {
		t.Fatal("created missing backup")
	}
}
