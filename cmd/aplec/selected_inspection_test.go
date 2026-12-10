package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestPublicSelectedInspectionSkipsFullAuthorityLoading(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store")
	createInspectionStore(t, path, "Selected")
	for _, name := range []string{"tasks/DEMO-000002.adoc", "histories/store/events.yaml", "histories/tasks/DEMO-000001.yaml", "receipts/corrupt.yaml", "migrations/corrupt.yaml"} {
		target := filepath.Join(path, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("unrelated invalid record\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "--all"}, {"-c", "user.name=Inspection test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgSign=false", "commit", "-qm", "Retain isolated inspection fixture"}} {
		cmd := exec.Command("git", append([]string{"-C", path}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, output)
		}
	}
	for _, selector := range []string{"DEMO-000001", "DEMO-000001*"} {
		var rows []map[string]any
		raw := invoke(t, "", "task", selector, "inspect", "--fields", "id,title,execution_state", "--store", path)
		if err := json.Unmarshal([]byte(raw), &rows); err != nil || len(rows) != 1 {
			t.Fatalf("%s: %v", raw, err)
		}
		if rows[0]["title"] != "Selected" {
			t.Fatal(rows)
		}
		scope, ok := rows[0]["inspection"].(map[string]any)
		if !ok || scope["global_freshness"] != "not_assessed" || scope["history"] != "not_loaded" || scope["execution_projection"] != "persisted" || scope["store_format_version"] != float64(core.CanonicalFormatVersion) {
			t.Fatal(rows)
		}
	}
	selected := filepath.Join(path, "tasks", "DEMO-000001.adoc")
	broken := []byte("unfinished selected authoring\n")
	if err := os.WriteFile(selected, broken, 0600); err != nil {
		t.Fatal(err)
	}
	if got := invoke(t, "", "task", "DEMO-000001", "inspect", "--full", "--store", path); got != string(broken) {
		t.Fatal(got)
	}
	var output bytes.Buffer
	if err := run([]string{"task", "DEMO-000001", "inspect", "--store", path}, strings.NewReader(""), &output); err == nil || output.Len() != 0 {
		t.Fatalf("invalid selected document produced output: %v %s", err, &output)
	}
}
func TestStoreObservationReportsObservedLayout(t *testing.T) {
	for _, version := range []int{core.CanonicalFormatVersion} {
		observation, err := storeObservation(core.Snapshot{StoreID: "existing", FormatVersion: version})
		if err != nil || observation["store_format_version"] != version {
			t.Fatalf("%d: %v %v", version, observation, err)
		}
	}
	if _, err := storeObservation(core.Snapshot{StoreID: "existing"}); err == nil {
		t.Fatal("unknown existing format was replaced with writer format")
	}
}
