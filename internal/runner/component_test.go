package runner

import (
	"path/filepath"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestComponentRoutingUsesOnlyItsConfiguredWorkspace(t *testing.T) {
	path, config := fixture(t, false)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	before, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	task := before.Tasks["DEMO-000001"]
	task.Component = "android"
	apply(t, store, core.Request{Action: "task.update", Task: &task, TaskID: task.ID, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit})
	base := config.Commands[0]
	website := base
	website.Name = "website"
	website.Component = "website"
	website.Directory = t.TempDir()
	android := base
	android.Name = "android"
	android.Component = "android"
	android.Directory = t.TempDir()
	config.Commands = []Command{base, website, android}
	runOnce(t, config)
	sessions := sessionFiles(t, path)
	if len(sessions) != 1 || sessions[0].ExecutionKey != "android" || filepath.Clean(sessions[0].Directory) != filepath.Clean(android.Directory) {
		t.Fatalf("component escaped its configured command/workspace: %+v", sessions)
	}
	if got := taskState(t, path); got.Outcome != "done" || got.Claim != nil {
		t.Fatalf("component work did not settle: %+v", got)
	}
}
