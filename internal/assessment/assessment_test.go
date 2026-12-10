package assessment

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/agentcli"
)

// TestProviderProtocolHelper is a protocol fixture, never real provider evidence.
func TestProviderProtocolHelper(t *testing.T) {
	mode := os.Getenv("APLEC_ASSESSMENT_PROTOCOL_FIXTURE")
	if mode == "" {
		return
	}
	result := ""
	for i, arg := range os.Args {
		if arg == "--output-last-message" && i+1 < len(os.Args) {
			result = os.Args[i+1]
		}
	}
	if result == "" {
		os.Exit(2)
	}
	body := `{"findings":[],"limitations":["protocol fixture only"]}`
	if mode == "unknown-field" {
		body = `{"findings":[],"limitations":[],"invented":true}`
	}
	if err := os.WriteFile(result, []byte(body), 0600); err != nil {
		os.Exit(3)
	}
	if mode != "missing-session" {
		fmt.Println(`{"type":"thread.started","thread_id":"fixture-native-session"}`)
	}
	if mode == "failed" {
		fmt.Println(`{"type":"turn.failed","error":{"message":"fixture failure"}}`)
	} else {
		fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":8,"output_tokens":3}}`)
	}
	os.Exit(0)
}

func TestAssessmentProviderProtocolRetainsIdentityUsageAndRejectsUnsupportedCompletion(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"success", "missing-session", "failed", "unknown-field"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("APLEC_ASSESSMENT_PROTOCOL_FIXTURE", mode)
			dir := t.TempDir()
			c := agentcli.Config{Provider: "codex", Executable: executable, ExecutableArgs: []string{"-test.run=TestProviderProtocolHelper", "--"}, Model: "fixture-model", TimeoutSeconds: 30, MaxOutputBytes: 1 << 20}
			r, session, usage, identity, err := invoke(context.Background(), c, dir, "protocol fixture prompt")
			if mode != "success" {
				if err == nil {
					t.Fatal("accepted incomplete or unsupported provider result", mode)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if session != "fixture-native-session" || usage["input_tokens"] != float64(8) || len(identity) != 64 || len(r.Limitations) != 1 {
				t.Fatal("lost provider provenance", session, usage, identity, r)
			}
			if _, err := os.Stat(filepath.Join(dir, "provider.stdout.jsonl")); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestAssessmentConfigurationRejectsUnsafeRoutesAndRetainsOwnerContext(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	config := Config{OwnerInstructions: []string{"Existing owner authorization: subscription only; no new charges."}, Provider: agentcli.Config{Provider: "codex", Executable: executable, Model: "fixture-model"}, Repositories: map[string]string{"fixture": root}, Checks: []Check{{ID: "visible-check", Component: "fixture", Selectors: []string{"FEATURE*"}, Argv: []string{executable}, TimeoutSeconds: 30}}}
	path := filepath.Join(root, "assessment.yaml")
	raw, _ := json.Marshal(config)
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || len(got.OwnerInstructions) != 1 {
		t.Fatal(got, err)
	}
	config.Checks[0].ID = "../escaped"
	raw, _ = json.Marshal(config)
	_ = os.WriteFile(path, raw, 0600)
	if _, err = Load(path); err == nil {
		t.Fatal("unsafe check path accepted")
	}
	config.Checks[0].ID = "check"
	config.OwnerInstructions = []string{" "}
	raw, _ = json.Marshal(config)
	_ = os.WriteFile(path, raw, 0600)
	if _, err = Load(path); err == nil || !strings.Contains(err.Error(), "owner_instructions") {
		t.Fatal("invalid original owner context accepted", err)
	}
}
