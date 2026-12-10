package queuecli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/storepaths"
)

func TestQueuePortfolioDiscoveryAndAmbiguousPlacement(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "daemon")
	t.Setenv("APLEC_DAEMON_DIR", dir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var snapshots []core.Snapshot
	var paths []string
	for _, product := range []string{"ONE", "TWO"} {
		path := filepath.Join(root, product)
		store, err := core.OpenProduct(path, product)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := store.Snapshot()
		store.Close()
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(storepaths.Registration{Product: product, Store: snapshot.StoreID, Path: path})
		if err := os.WriteFile(filepath.Join(dir, "product-"+product+".json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		snapshots = append(snapshots, snapshot)
		paths = append(paths, path)
	}
	var out bytes.Buffer
	if err := Run([]string{"list", "--format", "json"}, &out); err != nil {
		t.Fatal(err)
	}
	var result struct{ Queues []queueView }
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || len(result.Queues) != 2 {
		t.Fatalf("portfolio output: %s / %v", out.String(), err)
	}
	for i, view := range result.Queues {
		if view.StoreID != snapshots[i].StoreID || view.StorePath != paths[i] {
			t.Fatal("portfolio lost store qualification")
		}
	}
	if err := Run([]string{"add", "ONE-OPER-0001"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "one store") {
		t.Fatalf("ambiguous placement did not fail before writing: %v", err)
	}
	for i, path := range paths {
		after, err := core.ReadSnapshot(path)
		if err != nil || after.AuthorityCommit != snapshots[i].AuthorityCommit {
			t.Fatal("ambiguous placement changed a store")
		}
	}
	out.Reset()
	if err := Run([]string{"list", "--store", paths[0], "--store", paths[1], "--format", "json"}, &out); err != nil {
		t.Fatal(err)
	}
}
