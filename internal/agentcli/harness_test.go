package agentcli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/mnohe/aplec/internal/agentharness"
	"github.com/mnohe/aplec/internal/core"
)

func TestSharedHarnessWorkUsesProductSelectionAndFencesRegistryChanges(t *testing.T) {
	c, w, contextPath, marker := fixture(t, "codex")
	c.Model = "registry-fixture"
	r := agentharness.Registry{DefaultAgentHarness: "unused-default", AgentHarnesses: map[string]agentharness.Definition{
		"selected": {Profile: c}, "unused-default": {Profile: c},
	}}
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw, _ := json.Marshal(r)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APLEC_CONFIG", path)
	s, err := core.Open(w.Store)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	name := "selected"
	applyTest(t, s, core.Request{Action: "store.configure", AgentHarness: &name, ExpectedRevision: &observed.Revision, ExpectedCommit: observed.AuthorityCommit})
	s.Close()
	if err := Run(context.Background(), Config{}, contextPath, io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(calls(t, marker)) != 1 || !task(t, w).Submitted {
		t.Fatal("shared registry did not drive the actual protocol fixture")
	}
	profilePath := filepath.Join(w.Store+".runtime", w.SessionID+".agent", "profile.json")
	data, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	var retained SessionProfile
	if err := json.Unmarshal(data, &retained); err != nil || retained.AgentHarness != "selected" || retained.Executable != c.Executable {
		t.Fatalf("resolved profile not retained: %+v %v", retained, err)
	}
	d := r.AgentHarnesses["selected"]
	d.Model = "changed-profile"
	r.AgentHarnesses["selected"] = d
	raw, _ = json.Marshal(r)
	_ = os.WriteFile(path, raw, 0600)
	if err := Run(context.Background(), Config{}, contextPath, io.Discard); err == nil {
		t.Fatal("changed registry profile resumed the retained provider")
	}
	if len(calls(t, marker)) != 1 {
		t.Fatal("changed profile reached provider before refusal")
	}
}
