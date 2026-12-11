package agentharness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func registryFixture(t *testing.T) (string, Registry) {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := Registry{DefaultAgentHarness: "machine", AgentHarnesses: map[string]Definition{}}
	for _, name := range []string{"machine", "product", "task", "operation"} {
		r.AgentHarnesses[name] = Definition{Profile: Profile{Provider: "codex", Executable: program, Model: name, Sandbox: "read-only"}}
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw, _ := json.Marshal(r)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APLEC_CONFIG", path)
	return path, r
}

func TestSharedHarnessSelectionPrecedenceAndExplicitLegacyOverride(t *testing.T) {
	_, _ = registryFixture(t)
	for _, tc := range []struct{ operation, task, product, want string }{
		{"operation", "task", "product", "operation"}, {"", "task", "product", "task"}, {"", "", "product", "product"}, {"", "", "", "machine"},
	} {
		c, err := Resolve(Profile{AgentHarness: tc.operation}, tc.task, tc.product)
		if err != nil || c.AgentHarness != tc.want || c.Model != tc.want {
			t.Fatalf("%+v: %+v %v", tc, c, err)
		}
	}
	inline := Profile{Provider: "claude", Executable: "unchanged-inline", PermissionMode: "plan"}
	got, err := Resolve(inline, "task", "product")
	if err != nil || !reflect.DeepEqual(got, inline) {
		t.Fatalf("legacy operation override changed: %+v %v", got, err)
	}
}

func TestSharedHarnessRefusesUnknownUnavailableAndMixedProfiles(t *testing.T) {
	path, r := registryFixture(t)
	if _, err := Resolve(Profile{AgentHarness: "missing"}, "task", "product"); err == nil {
		t.Fatal("unknown selection silently fell back")
	}
	if _, err := Resolve(Profile{AgentHarness: "operation", Sandbox: "workspace-write"}, "", ""); err == nil {
		t.Fatal("mixed containment profile accepted")
	}
	d := r.AgentHarnesses["operation"]
	d.Executable = filepath.Join(t.TempDir(), "missing.exe")
	r.AgentHarnesses["operation"] = d
	raw, _ := json.Marshal(r)
	_ = os.WriteFile(path, raw, 0600)
	if _, err := Resolve(Profile{AgentHarness: "operation"}, "", ""); err == nil {
		t.Fatal("unavailable executable accepted")
	}
	_ = os.WriteFile(path, []byte("agent_harnesses: {}\nagent_harnesses: {}\n"), 0600)
	if _, err := LoadOptional(""); err == nil {
		t.Fatal("malformed registry treated as absent")
	}
}

func TestSharedHarnessConfigurationCannotComeFromTaskAuthority(t *testing.T) {
	_, r := registryFixture(t)
	store := t.TempDir()
	path := filepath.Join(store, "config.yaml")
	raw, _ := json.Marshal(r)
	_ = os.WriteFile(path, raw, 0600)
	if _, err := Resolve(Profile{HarnessConfig: path}, "", "", store); err == nil || !strings.Contains(err.Error(), "outside datastore") {
		t.Fatalf("task-owned executable registry accepted: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(outside, raw, 0600)
	if _, err := Resolve(Profile{HarnessConfig: outside}, "", "", store); err != nil {
		t.Fatalf("absent runtime prevented valid registry: %v", err)
	}
}

func TestInteractiveContractSharesExecutablePrefixAndBindsProfile(t *testing.T) {
	_, r := registryFixture(t)
	d := r.AgentHarnesses["machine"]
	d.ExecutableArgs = []string{"trusted-prefix"}
	args, resume := d.Interactive()
	if args[0] != "trusted-prefix" || resume[0] != "trusted-prefix" || args[1] != "--sandbox" || resume[1] != "--sandbox" || !strings.Contains(strings.Join(resume, " "), "read-only resume") {
		t.Fatalf("prefix or containment lost: %v %v", args, resume)
	}
	before := d.Digest()
	d.Label = "another label"
	if d.Digest() != before {
		t.Fatal("presentation label changed execution binding")
	}
	d.Model = "another-model"
	if d.Digest() == before {
		t.Fatal("profile change did not change binding")
	}
}
