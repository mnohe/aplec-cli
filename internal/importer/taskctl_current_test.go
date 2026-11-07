package importer

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCurrentTaskctlLifecycleCannotSilentlyBecomeReady(t *testing.T) {
	for _, tc := range []struct{ name, attrs, state, unresolved string }{
		{"current-done", ":state: done", "done", ""},
		{"historical-done", ":status: done", "done", ""},
		{"agree", ":state: done\n:status: done", "done", ""},
		{"conflict", ":state: done\n:status: ready", "paused", "conflicting"},
		{"missing", "", "paused", "unmapped source state"},
		{"question", ":state: question", "paused", "unmapped source state"},
		{"review", ":state: review", "paused", "unmapped source state"},
		{"merging", ":state: merging", "paused", "unmapped source state"},
		{"stacked", ":state: ready\n:depends-on: DEMO-2 (stacked)", "paused", "qualified dependency"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "taskdb.yaml"), []byte("protocol: 1\n"), 0600); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, "DEMO", "tasks")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "DEMO", "project.yaml"), []byte("name: Demo\n"), 0600); err != nil {
				t.Fatal(err)
			}
			body := []byte("= Preserved result\n" + tc.attrs + "\n\n== Steps\n. Check result\n\n== Acceptance criteria\n* Result exists\n")
			path := filepath.Join(dir, "DEMO-1.adoc")
			if err := os.WriteFile(path, body, 0600); err != nil {
				t.Fatal(err)
			}
			report, err := Import(root, "taskctl", "sample")
			if err != nil {
				t.Fatal(err)
			}
			task := report.Snapshot.Tasks["DEMO-1"]
			if task.State != tc.state || (tc.unresolved != "" && !strings.Contains(strings.Join(task.Unresolved, " "), tc.unresolved)) {
				t.Fatalf("unexpected import: %+v", task)
			}
			if tc.unresolved == "" && len(task.Unresolved) > 0 {
				t.Fatalf("terminal state quarantined: %+v", task)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(body, after) {
				t.Fatal("source changed")
			}
			if task.Claim != nil || task.SessionID != "" {
				t.Fatal("import allocated execution authority")
			}
		})
	}
}
