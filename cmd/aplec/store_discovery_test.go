package main

import (
	"bytes"

	"path/filepath"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestCommandsUseRegisteredStoreWithoutRunningDaemon(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(root, "daemon"))
	path := filepath.Join(root, "registered")
	store, err := core.OpenProduct(path, "ONE")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Snapshot()
	store.Close()
	if err != nil {
		t.Fatal(err)
	}
	invoke(t, "", "store", "register", path)
	local, err := core.OpenProduct("aplec-db", "LOCAL")
	if err != nil {
		t.Fatal(err)
	}
	local.Close()
	for _, command := range []string{"inspect"} {
		args := []string{"store", command}
		if command == "board" {
			args = append(args, "--format", "json")
		}
		if got := invoke(t, "", args...); !strings.Contains(got, snapshot.StoreID) {
			t.Fatalf("%s did not use registered store: %s", command, got)
		}
	}
	second := filepath.Join(root, "second")
	other, err := core.OpenProduct(second, "TWO")
	if err != nil {
		t.Fatal(err)
	}
	other.Close()
	invoke(t, "", "store", "register", second)
	for _, args := range [][]string{{"store", "inspect"}, {"task", "ONE-OPER-0001", "note", "test"}} {
		if err := run(args, strings.NewReader(""), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "one store") {
			t.Fatalf("ambiguous %v accepted: %v", args, err)
		}
	}
}

func TestCreationDestinationDoesNotUseRegisteredStore(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(root, "daemon"))
	path := filepath.Join(root, "registered")
	store, err := core.OpenProduct(path, "EXISTING")
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.Snapshot()
	store.Close()
	if err != nil {
		t.Fatal(err)
	}
	invoke(t, "", "store", "register", path)
	var out bytes.Buffer
	if err := run([]string{"store", "init", "--product", "NEW"}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	after, err := core.ReadSnapshot(path)
	if err != nil || after.AuthorityCommit != before.AuthorityCommit {
		t.Fatal("init modified the registered store")
	}
	created, err := core.ReadSnapshot("aplec-db")
	if err != nil || created.ProductID != "NEW" {
		t.Fatal("init did not use its local destination")
	}
}
