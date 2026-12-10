package storepaths

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/processutil"
)

func createStore(t *testing.T, path, product string) core.Snapshot {
	t.Helper()
	store, err := core.OpenProduct(path, product)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	snapshot, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestRegisteredPathsDoNotLoadUnrelatedManagedRecords(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store")
	snapshot := createStore(t, store, "REG")
	if err := os.WriteFile(filepath.Join(store, "histories", "store", "events.yaml"), []byte("unrelated invalid history\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "histories/store/events.yaml"}, {"-c", "user.name=Inspection fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "commit", "-qm", "Retain unrelated invalid history fixture"}} {
		command := exec.Command("git", append([]string{"-C", store}, args...)...)
		processutil.HideWindow(command)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("fixture git: %v %s", err, output)
		}
	}
	registry := filepath.Join(root, "registrations")
	if err := os.MkdirAll(registry, 0700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(Registration{Path: store, Store: snapshot.StoreID, Product: snapshot.ProductID})
	if err := os.WriteFile(filepath.Join(registry, "product-REG.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	paths, err := RegisteredPaths(registry)
	if err != nil || len(paths) != 1 || paths[0] != store {
		t.Fatalf("identity discovery loaded unrelated history: %v %v", paths, err)
	}
	if _, err := core.ReadSnapshot(store); err == nil {
		t.Fatal("fixture did not establish the full-loader refusal")
	}
}

func register(t *testing.T, dir, path string, snapshot core.Snapshot) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(Registration{Product: snapshot.ProductID, Store: snapshot.StoreID, Path: path})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "product-"+snapshot.ProductID+".json")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestResolutionPrecedenceAndFailClosedRegistrations(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	dir := filepath.Join(root, "daemon")
	t.Setenv("APLEC_DAEMON_DIR", dir)
	local := createStore(t, "aplec-db", "LOCAL")
	if paths, err := Resolve(nil); err != nil || !reflect.DeepEqual(paths, []string{"aplec-db"}) {
		t.Fatalf("local fallback: %v / %v", paths, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("discovery created a daemon directory")
	}
	first := filepath.Join(root, "registered")
	registered := createStore(t, first, "FIRST")
	file := register(t, dir, first, registered)
	if path, err := One(nil); err != nil || path != first {
		t.Fatalf("registration did not take precedence over local: %s / %v", path, err)
	}
	if err := os.WriteFile(file, []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(nil); err == nil {
		t.Fatal("malformed registration fell back to the local store")
	}
	if path, err := One([]string{"aplec-db"}); err != nil || path != "aplec-db" {
		t.Fatalf("explicit store consulted broken registrations: %s / %v", path, err)
	}
	wrong, err := json.Marshal(Registration{Product: registered.ProductID, Store: local.StoreID, Path: first})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, wrong, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(nil); err == nil || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("identity mismatch fell back: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(nil); err == nil {
		t.Fatal("unreadable registry fell back")
	}
}

func TestMultipleRegistrationsAreNotAWriteTarget(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	dir := filepath.Join(root, "daemon")
	t.Setenv("APLEC_DAEMON_DIR", dir)
	for _, product := range []string{"ONE", "TWO"} {
		path := filepath.Join(root, product)
		register(t, dir, path, createStore(t, path, product))
	}
	paths, err := Resolve(nil)
	if err != nil || len(paths) != 2 {
		t.Fatalf("portfolio discovery: %v / %v", paths, err)
	}
	if _, err := One(nil); err == nil || !strings.Contains(err.Error(), "--store") {
		t.Fatalf("ambiguous write target accepted: %v", err)
	}
	if _, err := Resolve([]string{""}); err == nil {
		t.Fatal("explicit empty store accepted")
	}
}

func TestMissingStoresFailWithoutCreatingAnything(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(root, "missing-registry"))
	if _, err := Resolve(nil); err == nil || !strings.Contains(err.Error(), "./aplec-db") {
		t.Fatalf("missing stores did not explain discovery: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("failed discovery created files")
	}
}
