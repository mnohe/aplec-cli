package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/agentcli"
	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/diagnostics"
	"github.com/mnohe/aplec/internal/runner"
)

func TestDaemonYAMLConfigurationKeepsOriginalOwnerInstructions(t *testing.T) {
	want := runner.Config{Stores: []string{"D:/example/aplec-db"}, Commands: []runner.Command{{Name: "implementation", Store: "D:/example/aplec-db", Role: "implementer", Executable: "D:/tools/aplec.exe", Directory: "D:/example/product", OwnerInstructions: []string{"Use configured providers within €25 total", "Exact first line\nExact second line\n"}, Args: []string{"work", "--context", "{{context_path}}"}, Env: map[string]string{"EXACT": "literal ${value}"}}}}
	yaml, err := configfile.Encode(want)
	if err != nil {
		t.Fatal(err)
	}
	legacy, _ := json.Marshal(want)
	literal := []byte("stores: ['D:/example/aplec-db']\ncommands:\n  - name: implementation\n    store: D:/example/aplec-db\n    role: implementer\n    executable: D:/tools/aplec.exe\n    directory: D:/example/product\n    owner_instructions:\n      - Use configured providers within €25 total\n      - |\n        Exact first line\n        Exact second line\n    args: [work, --context, '{{context_path}}']\n    env:\n      EXACT: 'literal ${value}'\n")
	for extension, raw := range map[string][]byte{"yaml": yaml, "json": legacy, "literal.yaml": literal} {
		path := filepath.Join(t.TempDir(), "daemon."+extension)
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		var got runner.Config
		if err := diagnostics.ReadConfig(path, &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s changed original owner context: %v", extension, err)
		}
		var public runner.Config
		if err := readJSON(path, strings.NewReader(""), &public); err != nil || !reflect.DeepEqual(public, want) {
			t.Fatalf("public %s configuration changed: %v", extension, err)
		}
	}
}

func TestHumanYAMLRequestsAndPricingKeepLiteralValues(t *testing.T) {
	var task core.Task
	if err := readJSON("-", strings.NewReader("title: >-\n  A folded\n  task title\nscope: |\n  First exact line\n  Second exact line\n"), &task); err != nil || task.Title != "A folded task title" || task.Scope != "First exact line\nSecond exact line\n" {
		t.Fatalf("human request changed authored text: %v", err)
	}
	var pricing agentcli.Pricing
	if err := readJSON("-", strings.NewReader("currency: EUR\nmodels:\n  codex/example:\n    input: 1.5\n"), &pricing); err != nil || pricing.Currency != "EUR" || pricing.Models["codex/example"].Input == nil || *pricing.Models["codex/example"].Input != 1.5 {
		t.Fatalf("human pricing configuration changed: %v", err)
	}
}
