package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicTaskInspectionAndExplicitID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store")
	createInspectionStore(t, path, "Example")
	for _, op := range []string{"inspect", "validate"} {
		if got := invoke(t, "", "task", "DEMO-000001", op, "--store", path); got == "" {
			t.Fatal(op)
		}
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(invoke(t, "", "task", "DEMO-000001", "inspect", "--store", path)), &rows); err != nil || len(rows) != 1 || rows[0]["title"] != "Example" {
		t.Fatalf("%v %v", rows, err)
	}
	if err := run([]string{"task", "DEMO-000001", "show", "--store", path}, strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("show alias accepted")
	}
}
func TestPublicTaskSeesUncommittedEditsAndShowsBrokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store")
	createInspectionStore(t, path, "Original")
	file := filepath.Join(path, "tasks", "DEMO-000001.adoc")
	data, _ := os.ReadFile(file)
	data = bytes.ReplaceAll(data, []byte("Original"), []byte("Edited"))
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	if got := invoke(t, "", "task", "DEMO-000001", "inspect", "--full", "--store", path); !strings.Contains(got, "Edited") {
		t.Fatal(got)
	}
	if err := os.WriteFile(file, []byte("unfinished edit\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := invoke(t, "", "task", "DEMO-000001", "inspect", "--full", "--store", path); got != "unfinished edit\n" {
		t.Fatal(got)
	}
	if err := run([]string{"task", "DEMO-000001", "validate", "--store", path}, strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("broken file validated")
	}
}
func TestPublicStatusFormats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store")
	createInspectionStore(t, path, "Status")
	var value map[string]any
	if err := json.Unmarshal([]byte(invoke(t, "", "status", "--store", path, "--format", "json")), &value); err != nil {
		t.Fatal(err)
	}
	if _, ok := value["stores"]; !ok {
		t.Fatal(value)
	}
}
