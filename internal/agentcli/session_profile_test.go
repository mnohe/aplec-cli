package agentcli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRetainedProviderProfilePreservesSettingsAndRejectsChangedConfig(t *testing.T) {
	program, _ := os.Executable()
	c := Config{Provider: "codex", Executable: program, Model: "original-model", Reasoning: "high"}
	if err := config(&c); err != nil {
		t.Fatal(err)
	}
	binding := c
	binding.TimeoutSeconds = 0
	binding.MaxOutputBytes = 0
	expected := digest(binding)
	path := filepath.Join(t.TempDir(), "worker.json")
	data, _ := json.Marshal(c)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	p, err := ReadBoundProfile(path, expected)
	if err != nil || p.Model != c.Model || p.Reasoning != c.Reasoning || p.Provider != c.Provider {
		t.Fatal(p, err)
	}
	c.Model = "changed-model"
	data, _ = json.Marshal(c)
	_ = os.WriteFile(path, data, 0600)
	if _, err = ReadBoundProfile(path, expected); err == nil {
		t.Fatal("changed worker profile was silently inherited")
	}
}

func TestReasoningSettingsReachBothProvidersAndLegacyArguments(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		c := Config{Provider: provider, Reasoning: "high"}
		want := []string{"--effort", "high"}
		if provider == "codex" {
			want = []string{"-c", `model_reasoning_effort="high"`}
		}
		if got := reasoningArgs(c); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %v", provider, got)
		}
	}
	c := Config{Provider: "codex", ExecutableArgs: []string{"--model=original", "-c", `model_reasoning_effort="xhigh"`}}
	p := profile(c)
	if p.Model != "original" || p.Reasoning != "xhigh" {
		t.Fatal(p)
	}
	c.Reasoning = "low"
	if profile(c).Reasoning != "low" {
		t.Fatal("explicit reasoning did not override legacy arguments")
	}
}
