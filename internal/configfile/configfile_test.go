package configfile

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestYAMLAndJSONKeepOwnerTextAndLiteralArguments(t *testing.T) {
	type configuration struct {
		Owner []string          `json:"owner_instructions"`
		Args  []string          `json:"args"`
		Env   map[string]string `json:"env"`
	}
	want := configuration{Owner: []string{"Use configured providers within €25 total", "First line\nSecond line: exact scope\n", "worker0 is currently unused, use at will.", "Windows\\path\\literal\r\nUnicode: catal\u00e0 \u20ac\r\n"}, Args: []string{"a b", "${literal}", "{{context_path}}", "--literal=\"quoted\""}, Env: map[string]string{"SCOPE": "no\nexpansion"}}
	yaml, err := Encode(want)
	if err != nil || bytes.HasPrefix(bytes.TrimSpace(yaml), []byte("{")) {
		t.Fatalf("YAML encoding: %v", err)
	}
	legacy, _ := json.Marshal(want)
	for _, raw := range [][]byte{yaml, legacy} {
		var got configuration
		if err := Decode(raw, &got, true); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("configuration changed owner text, argv or environment: %v", err)
		}
	}
	for _, raw := range []string{"unknown: true\n", "args: []\n---\nargs: []\n", `{} {}`} {
		if err := Decode([]byte(raw), &configuration{}, true); err == nil {
			t.Fatal("accepted unknown fields or more than one document")
		}
	}
}

func TestMissingPreferencesDoNotImportSiblingFiles(t *testing.T) {
	dir := t.TempDir()
	sibling, selected := filepath.Join(dir, "board.json"), filepath.Join(dir, "board.yaml")
	original := []byte("{\"selected\":true}")
	if err := os.WriteFile(sibling, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(selected); !os.IsNotExist(err) {
		t.Fatalf("missing selected file: %v", err)
	}
	if _, err := os.Stat(sibling + ".bak"); !os.IsNotExist(err) {
		t.Fatal("unexpected migration side effect")
	}
	got, err := os.ReadFile(sibling)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatal("unselected configuration changed")
	}
}
