package storepaths

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func saveConfig(t *testing.T, path string, stores []string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"stores": stores})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func remember(t *testing.T, config, path string, snapshot core.Snapshot) {
	t.Helper()
	if err := RememberDaemonConfig(config, []Registration{{Path: path, Product: snapshot.ProductID, Store: snapshot.StoreID}}); err != nil {
		t.Fatal(err)
	}
}

func TestDaemonConfigurationPrecedesBothLocalStores(t *testing.T) {
	root := t.TempDir()
	createStore(t, root, "CURRENT")
	createStore(t, filepath.Join(root, "aplec-db"), "CHILD")
	t.Chdir(root)
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(t.TempDir(), "saved"))
	store := filepath.Join(t.TempDir(), "configured")
	snapshot := createStore(t, store, "CONFIGURED")
	config := filepath.Join(t.TempDir(), "daemon.json")
	saveConfig(t, config, []string{store})
	remember(t, config, store, snapshot)
	if got, err := One(nil); err != nil || got != store {
		t.Fatalf("configuration did not win: %s / %v", got, err)
	}
	if got, err := One([]string{"."}); err != nil || got != "." {
		t.Fatalf("explicit selection did not win: %s / %v", got, err)
	}
	if err := os.WriteFile(config, []byte("stores: [broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := One(nil); err == nil || !strings.Contains(err.Error(), "configuration") {
		t.Fatalf("broken configuration fell back: %v", err)
	}
	if got, err := One([]string{"aplec-db"}); err != nil || got != "aplec-db" {
		t.Fatalf("explicit selection consulted broken configuration: %s / %v", got, err)
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if _, err := One(nil); err == nil {
		t.Fatal("missing saved configuration fell back")
	}
}

func TestConfigurationPathsAreRelativeToFileAndReread(t *testing.T) {
	for _, format := range []string{"json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			root := t.TempDir()
			first := filepath.Join(root, "first")
			second := filepath.Join(root, "second")
			snapshot := createStore(t, first, "FIRST")
			createStore(t, second, "SECOND")
			config := filepath.Join(root, "daemon."+format)
			if format == "json" {
				saveConfig(t, config, []string{"first"})
			} else if err := os.WriteFile(config, []byte("stores:\n  - first\n"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("APLEC_DAEMON_DIR", filepath.Join(t.TempDir(), "saved"))
			remember(t, config, first, snapshot)
			t.Chdir(t.TempDir())
			if got, err := One(nil); err != nil || got != first {
				t.Fatalf("relative store moved with caller: %s / %v", got, err)
			}
			if format == "json" {
				saveConfig(t, config, []string{"second"})
			} else if err := os.WriteFile(config, []byte("stores:\n  - second\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if got, err := One(nil); err != nil || got != second {
				t.Fatalf("configuration edit ignored: %s / %v", got, err)
			}
		})
	}
}

func TestMultipleDaemonConfigurationsRequireSelection(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(t.TempDir(), "saved"))
	var expected []string
	for _, product := range []string{"FIRST", "SECOND"} {
		root := t.TempDir()
		store := filepath.Join(root, product)
		snapshot := createStore(t, store, product)
		config := filepath.Join(root, "daemon.json")
		saveConfig(t, config, []string{store})
		remember(t, config, store, snapshot)
		expected = append(expected, store)
		// A second reference to the same physical store is not another target.
		second := filepath.Join(root, "other.json")
		saveConfig(t, second, []string{store})
		remember(t, second, store, snapshot)
	}
	paths, err := Resolve(nil)
	if err != nil || len(paths) != 2 {
		t.Fatalf("configuration aggregation: %v / %v", paths, err)
	}
	if _, err := One(nil); err == nil || !strings.Contains(err.Error(), "--store") {
		t.Fatalf("ambiguous selection accepted: %v", err)
	}
	if got, err := One([]string{expected[0]}); err != nil || got != expected[0] {
		t.Fatalf("explicit selection: %s / %v", got, err)
	}
}

func TestCurrentFolderBeforeChildAndNoFallbackFromInvalidStore(t *testing.T) {
	root := t.TempDir()
	createStore(t, root, "CURRENT")
	createStore(t, filepath.Join(root, "aplec-db"), "CHILD")
	t.Chdir(root)
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(t.TempDir(), "absent"))
	if got, err := Resolve(nil); err != nil || !reflect.DeepEqual(got, []string{"."}) {
		t.Fatalf("current folder did not win: %v / %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(root, "store.yaml"), []byte("unfinished edit\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(nil); err == nil {
		t.Fatal("invalid current datastore fell back to its child")
	}
}

func TestDaemonConfigurationDetectsReplacedIdentity(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(t.TempDir(), "saved"))
	store := filepath.Join(root, "store")
	snapshot := createStore(t, store, "FIRST")
	config := filepath.Join(root, "daemon.json")
	saveConfig(t, config, []string{store})
	if err := RememberDaemonConfig(config, []Registration{{Path: store, Product: snapshot.ProductID, Store: "replaced-store"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := One(nil); err == nil || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("changed identity accepted: %v", err)
	}
}
