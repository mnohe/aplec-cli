package planner

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/storepaths"
)

func TestPlannerUsesRegisteredPortfolioWithoutDaemon(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "daemon")
	t.Setenv("APLEC_DAEMON_DIR", dir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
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
		paths = append(paths, path)
	}
	args := []string{"--as-of", "2026-12-06T12:00:00Z"}
	var discovered, explicit bytes.Buffer
	if err := Run(args, nil, &discovered, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		args = append(args, "--store", path)
	}
	if err := Run(args, nil, &explicit, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(discovered.Bytes(), explicit.Bytes()) {
		t.Fatal("discovered portfolio differs from the same explicit stores")
	}
}
