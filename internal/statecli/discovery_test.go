package statecli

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

func TestStateUsesRegisteredStoreForInspectionAndMutation(t *testing.T) {
	path := fixtureProduct(t, "STATE")
	dir := t.TempDir()
	t.Setenv("APLEC_DAEMON_DIR", dir)
	before, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(storepaths.Registration{Product: before.ProductID, Store: before.StoreID, Path: path})
	file := filepath.Join(dir, "product-STATE.json")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run([]string{"STATE-000001"}, strings.NewReader(""), &out); err != nil || !strings.Contains(out.String(), before.StoreID) {
		t.Fatalf("registered inspection: %v / %s", err, out.String())
	}
	out.Reset()
	if err := Run([]string{"STATE-000001", "note", "--reason", "Synthetic discovery check"}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	after, err := core.ReadSnapshot(path)
	if err != nil || after.Revision != before.Revision+1 {
		t.Fatal("state mutation did not reach the resolved store")
	}
}
