package main

import (
	"bytes"
	"encoding/json"
	"github.com/mnohe/aplec/internal/core"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublicStoreAdministrationRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store")
	invoke(t, "", "store", "init", "--store", path, "--product", "QA")
	var record map[string]any
	if err := json.Unmarshal([]byte(invoke(t, "", "store", "inspect", "--store", path)), &record); err != nil {
		t.Fatal(err)
	}
	if record["schema_version"] != float64(core.SchemaVersion) || record["store_format"] != core.CanonicalFormat {
		t.Fatal(record)
	}
	invoke(t, "", "store", "validate", "--store", path)
	for _, op := range []string{"export", "backup", "restore", "skill"} {
		if err := run([]string{"store", op, "--store", path}, strings.NewReader(""), &bytes.Buffer{}); err == nil {
			t.Fatal(op)
		}
	}
}
