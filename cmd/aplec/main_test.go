package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/mnohe/aplec/internal/core"
	"os"
	"path/filepath"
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
func createInspectionStore(t *testing.T, path, title string) {
	t.Helper()
	invoke(t, "", "store", "init", "--store", path, "--product", "DEMO")
	data, _ := json.Marshal(core.Task{ID: "DEMO-000001", Title: title, Scope: "Bounded scope", Steps: []string{"Implement", "Check"}, AcceptanceCriteria: []string{"Demonstrated"}})
	invoke(t, string(data), "task", "create", "--store", path, "--file", "-")
}
func TestFinalAPIRetiredCommandsRefused(t *testing.T) {
	for _, name := range []string{"state", "plan", "show", "logs", "apply", "project", "stage", "policy", "ids", "product", "init", "export", "backup", "restore", "monitor", "board", "tool", "guard", "measure"} {
		var out bytes.Buffer
		if err := run([]string{name, "--store", filepath.Join(t.TempDir(), "absent")}, strings.NewReader(""), &out); err == nil {
			t.Fatalf("retired %s accepted", name)
		}
	}
	for _, name := range []string{"export", "backup", "restore", "skill"} {
		if err := run([]string{"store", name}, strings.NewReader(""), &bytes.Buffer{}); err == nil {
			t.Fatal(name)
		}
	}
}
func TestFinalTaskSelectionCompositionAndAtomicValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store")
	invoke(t, "", "store", "init", "--store", path, "--product", "DEMO")
	for _, id := range []string{"DEMO-000002", "DEMO-000001"} {
		invoke(t, fmt.Sprintf(`{"id":%q,"title":"Work","scope":"Scope","acceptance_criteria":["Works"],"specification_state":"planned","tags":["group","value:a"]}`, id), "task", "create", "--store", path, "--file", "-")
	}
	if got := invoke(t, "", "task", "list", "--tag", "group", "--tag", "value:a", "--format", "ids", "--store", path); got != "DEMO-000001\nDEMO-000002\n" {
		t.Fatal(got)
	}
	invoke(t, "", "task", "DEMO-*", "tag", "--add", "value:b", "--remove", "value:a", "--store", path)
	if got := invoke(t, "", "task", "list", "--tag", "value:a", "--format", "ids", "--store", path); got != "" {
		t.Fatal(got)
	}
	ids := invoke(t, "", "task", "list", "--tag", "value:b", "--format", "ids", "--store", path)
	invoke(t, ids, "queue", "add", "--stdin", "--operation-id", "compose", "--store", path)
	if got := invoke(t, ids, "queue", "add", "--stdin", "--operation-id", "compose", "--store", path); !strings.Contains(got, "compose") {
		t.Fatal(got)
	}
	before, _ := core.ReadSnapshot(path)
	for _, input := range []string{"", "DEMO-000001\nDEMO-999999\n", "DEMO-*\n"} {
		if err := run([]string{"queue", "add", "--stdin", "--store", path}, strings.NewReader(input), &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted stdin %q", input)
		}
	}
	for _, selector := range []string{"", "DEMO-?", "DEMO-[0]", "missing"} {
		if err := run([]string{"task", selector, "tag", "--add", "x", "--store", path}, strings.NewReader(""), &bytes.Buffer{}); err == nil {
			t.Fatal(selector)
		}
	}
	after, _ := core.ReadSnapshot(path)
	if after.AuthorityCommit != before.AuthorityCommit {
		t.Fatal("invalid selection mutated store")
	}
	for _, args := range [][]string{{"task", "list", "--fields", "unknown"}, {"task", "list", "--format", "invalid"}, {"task", "DEMO-*", "tag", "--add", "x", "--remove", "x"}} {
		args = append(args, "--store", path)
		if err := run(args, strings.NewReader(""), &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
func TestFinalRPCDurableIdentityReplayAndAllowlist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store")
	invoke(t, "", "store", "init", "--store", path, "--product", "DEMO")
	input := `{"jsonrpc":"2.0","id":1,"method":"operation.execute","params":{"action":"task.create","operation_id":"create-one","task":{"id":"DEMO-000001","title":"One"}}}`
	first := invoke(t, input, "rpc", "--store", path)
	retry := invoke(t, strings.Replace(input, `"id":1`, `"id":2`, 1), "rpc", "--store", path)
	var a, b map[string]any
	json.Unmarshal([]byte(first), &a)
	json.Unmarshal([]byte(retry), &b)
	ar, _ := json.Marshal(a["result"])
	br, _ := json.Marshal(b["result"])
	if !bytes.Equal(ar, br) || a["error"] != nil {
		t.Fatalf("replay %s %s", first, retry)
	}
	for _, request := range []string{`{"jsonrpc":"2.0","id":3,"method":"operation.execute","params":{"action":"task.cancel","task_id":"DEMO-000001"}}`, `{"jsonrpc":"2.0","id":4,"method":"operation.execute","params":{"action":"policy.set","operation_id":"retired"}}`, strings.Replace(input, `"One"`, `"Changed"`, 1)} {
		if response := invoke(t, request, "rpc", "--store", path); !strings.Contains(response, `"error"`) {
			t.Fatal(response)
		}
	}
	observed := invoke(t, `{"jsonrpc":"2.0","id":5,"method":"store.inspect"}`, "rpc", "--store", path)
	if !strings.Contains(observed, `"store_format"`) || !strings.Contains(observed, `"authority_commit"`) {
		t.Fatal(observed)
	}
}
func TestFinalStoreDiscoveryAndReadSafety(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(root, "daemons"))
	path := filepath.Join(root, "aplec-db")
	invoke(t, "", "store", "init", "--store", path, "--product", "DEMO")
	if !strings.Contains(invoke(t, "", "store", "inspect"), `"store_id"`) {
		t.Fatal("store not found")
	}
	absent := filepath.Join(root, "absent")
	if err := run([]string{"store", "inspect", "--store", absent}, strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("absent store accepted")
	}
	if _, err := os.Stat(absent); !os.IsNotExist(err) {
		t.Fatal("read initialized absent store")
	}
}
func TestStructuredInputRejectsExtraValuesAndUnknownFields(t *testing.T) {
	var v struct{ ID string }
	for _, input := range []string{`{"ID":"a"}{"ID":"b"}`, `{"ID":"a","surprise":1}`} {
		if readJSON("-", strings.NewReader(input), &v) == nil {
			t.Fatal(input)
		}
	}
}
