package assessment

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mnohe/aplec/internal/agentharness"
	"github.com/mnohe/aplec/internal/core"
)

func TestSharedHarnessAssessmentUsesProductSelection(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	r := agentharness.Registry{DefaultAgentHarness: "machine", AgentHarnesses: map[string]agentharness.Definition{}}
	for _, name := range []string{"machine", "product"} {
		r.AgentHarnesses[name] = agentharness.Definition{Profile: agentharness.Profile{Provider: "codex", Executable: program, ExecutableArgs: []string{"-test.run=^TestProviderProtocolHelper$", "--"}, Model: name, TimeoutSeconds: 30}}
	}
	registryPath := filepath.Join(root, "config.yaml")
	raw, _ := json.Marshal(r)
	_ = os.WriteFile(registryPath, raw, 0600)
	t.Setenv("APLEC_CONFIG", registryPath)
	path := filepath.Join(root, "assessment.yaml")
	raw, _ = json.Marshal(Config{Repositories: map[string]string{"fixture": root}})
	_ = os.WriteFile(path, raw, 0600)
	c, err := LoadForStore(path, "", core.Snapshot{AgentHarness: "product"})
	if err != nil || c.Provider.AgentHarness != "product" || c.Provider.Model != "product" {
		t.Fatalf("product selection lost: %+v %v", c.Provider, err)
	}
	t.Setenv("APLEC_ASSESSMENT_PROTOCOL_FIXTURE", "success")
	result, session, _, identity, err := invoke(context.Background(), c.Provider, t.TempDir(), "registry protocol fixture")
	if err != nil || session != "fixture-native-session" || len(identity) != 64 || len(result.Limitations) != 1 {
		t.Fatalf("shared profile invocation: %s %v", session, err)
	}
}
