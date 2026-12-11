package console

import (
	"path/filepath"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestSnapshotCacheReusesUnchangedStoresAndReloadsChangedOnes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	store(t, path, "first")
	cache := &snapshotCache{}

	first, err := cache.read(path)
	if err != nil {
		t.Fatal(err)
	}
	again, err := cache.read(path)
	if err != nil {
		t.Fatal(err)
	}
	if again.AuthorityCommit != first.AuthorityCommit || len(again.Tasks) != 1 {
		t.Fatalf("unchanged store returned a different snapshot: %+v", again)
	}
	// The reused snapshot shares its records with the first read; a reload would
	// have produced a distinct map.
	first.Tasks["marker"] = core.Task{ID: "marker"}
	reused, err := cache.read(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reused.Tasks["marker"]; !ok {
		t.Fatal("unchanged store was reloaded instead of reused")
	}
	delete(first.Tasks, "marker")

	s, err := core.OpenProduct(path, "DEMO")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Apply(core.Request{Action: "task.create", OperationID: "second", ExecutionKey: "operator", Task: &core.Task{ID: "DEMO-000002", Project: "DEMO", Title: "second"}}); err != nil {
		t.Fatal(err)
	}
	changed, err := cache.read(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed.Tasks) != 2 || changed.AuthorityCommit == first.AuthorityCommit {
		t.Fatalf("publication not picked up: %d tasks", len(changed.Tasks))
	}
}
