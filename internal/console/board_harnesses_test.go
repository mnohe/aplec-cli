package console

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/aplec/internal/agentharness"
	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
)

func TestSharedHarnessFreshPreferencesDoNotDuplicateExecutables(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(root, "user-config"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "user-config"))
	registryPath := filepath.Join(root, "registry.yaml")
	raw, _ := json.Marshal(agentharness.Registry{DefaultAgentHarness: "codex", AgentHarnesses: map[string]agentharness.Definition{"codex": {Profile: agentharness.Profile{Provider: "codex", Executable: program}}}})
	_ = os.WriteFile(registryPath, raw, 0600)
	t.Setenv("APLEC_CONFIG", registryPath)
	cfg, err := LoadBoardTools("", nil)
	if err != nil || cfg.Registry == nil || len(cfg.Chats) != 1 {
		t.Fatalf("fresh preferences failed: %+v %v", cfg, err)
	}
	userConfig, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	prefsPath := filepath.Join(userConfig, "aplec", "board-tools.yaml")
	prefs, err := os.ReadFile(prefsPath)
	if err != nil || strings.Contains(string(prefs), program) || strings.Contains(string(prefs), "chats:") {
		t.Fatalf("launcher definitions duplicated in preferences: %s %v", prefs, err)
	}
	raw, _ = configfile.Encode(BoardTools{Answer: BoardTool{Model: "operation-model"}})
	_ = os.WriteFile(prefsPath, raw, 0600)
	cfg, err = LoadBoardTools(prefsPath, nil)
	if err != nil || cfg.Registry == nil {
		t.Fatalf("explicit preferences lost registry: %v", err)
	}
	answer, err := cfg.answerTool(core.Snapshot{}, core.Task{})
	if err != nil || answer.Model != "operation-model" || answer.Executable != program {
		t.Fatalf("Answer preferences replaced the shared executable: %+v %v", answer, err)
	}
}

func TestSharedHarnessCodexMetadataPrefix(t *testing.T) {
	if os.Getenv("APLEC_HARNESS_METADATA_HELPER") == "1" {
		if os.Args[len(os.Args)-1] != "app-server" {
			os.Exit(2)
		}
		scanner := bufio.NewScanner(os.Stdin)
		encoder := json.NewEncoder(os.Stdout)
		for scanner.Scan() {
			var request struct {
				ID     *int   `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(scanner.Bytes(), &request) != nil {
				os.Exit(3)
			}
			if request.ID == nil {
				continue
			}
			result := map[string]any{}
			if request.Method == "thread/list" {
				result["data"] = []map[string]string{{"id": "fixture-native", "model": "fixture-model"}}
			}
			if encoder.Encode(map[string]any{"id": *request.ID, "result": result}) != nil {
				os.Exit(4)
			}
		}
		return
	}
	t.Setenv("APLEC_HARNESS_METADATA_HELPER", "1")
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var listing codexSessionList
	err = codexMetadataRequest(context.Background(), program, t.TempDir(), "thread/list", map[string]any{"limit": 1}, &listing, "-test.run=^TestSharedHarnessCodexMetadataPrefix$", "--")
	if err != nil || len(listing.Data) != 1 || listing.Data[0].ID != "fixture-native" {
		t.Fatalf("metadata launcher prefix lost: %+v %v", listing, err)
	}
}

func TestSharedHarnessBoardLaunchAndAnswerUseOneRegistry(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := toolBoardFrame(t, 1)
	for i := range f.view.Tasks {
		f.view.Tasks[i].Worktree = ""
		f.view.Tasks[i].SessionID = ""
	}
	r := f.view.Tasks[0]
	workspace := t.TempDir()
	dir := t.TempDir()
	output := filepath.Join(dir, "observed.json")
	definition := agentharness.Definition{Profile: agentharness.Profile{Provider: "claude", Executable: program, ExecutableArgs: []string{"-test.run=^TestChatRunsInWorktreeWithTaskContextAndRestoresDetails$", "--"}, Model: "shared-model"}, Label: "Shared Claude", InteractiveArgs: []string{"{{model_args}}", "board-chat-helper", output, "{{prompt}}"}, ResumeArgs: []string{"board-chat-helper", output, "{{prompt}}"}}
	codex := definition
	codex.Provider, codex.Label = "codex", "Shared Codex"
	registry := agentharness.Registry{DefaultAgentHarness: "codex", AgentHarnesses: map[string]agentharness.Definition{"claude": definition, "codex": codex}}
	registryPath := filepath.Join(dir, "config.yaml")
	raw, _ := json.Marshal(registry)
	if err := os.WriteFile(registryPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	toolsPath := filepath.Join(dir, "board-tools.yaml")
	raw, _ = json.Marshal(BoardTools{HarnessConfig: registryPath, Workspaces: []BoardWorkspace{{Store: r.StorePath, Project: r.Project, Task: r.TaskID, Directory: workspace}}})
	_ = os.WriteFile(toolsPath, raw, 0600)
	cfg, err := LoadBoardTools(toolsPath, []string{r.StorePath})
	if err != nil || len(cfg.Chats) != 2 || cfg.Chats[0].Harness != "claude" || cfg.Chats[1].Harness != "codex" {
		t.Fatalf("shared menu: %+v %v", cfg.Chats, err)
	}
	profile, err := agentharness.Resolve(agentharness.Profile{AgentHarness: "claude", HarnessConfig: registryPath}, "", "", r.StorePath)
	if err != nil || profile.Executable != cfg.Chats[0].Executable || profile.Model != cfg.Chats[0].Model {
		t.Fatalf("chat and LLM profile differ: %+v %v", profile, err)
	}
	snap := f.snapshots[tuple(r.StorePath, r.StoreID)]
	answer, err := cfg.answerTool(snap, core.Task{AgentHarness: "claude"})
	if err != nil || answer.Harness != "claude" || answer.Executable != profile.Executable || answer.Model != profile.Model {
		t.Fatalf("Answer bypassed registry: %+v %v", answer, err)
	}
	if _, err := cfg.answerTool(snap, core.Task{AgentHarness: "missing"}); err == nil {
		t.Fatal("Answer silently substituted unknown harness")
	}
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	h.b.app.QueueUpdateDraw(func() { h.b.tools = cfg })
	h.key(t, tcell.KeyEnter, 0)
	o := openBoardChatMenu(t, h)
	if !strings.Contains(o.screen, "Shared Claude") || !strings.Contains(o.screen, "Shared Codex") {
		t.Fatal("registered launchers missing from detail menu", o.screen)
	}
	h.rune(t, '1')
	h.next(t, func(o boardObservation) bool { return strings.Contains(o.screen, "Shared Claude chat ended") })
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var observed []string
	if err := json.Unmarshal(data, &observed); err != nil || len(observed) != 2 || !sameLocalPath(observed[0], workspace) || !strings.Contains(observed[1], r.TaskID) {
		t.Fatalf("registered launcher lost task context: %s %v", data, err)
	}
	session, err := readBoardSession(r, snap)
	if err != nil || session.Harness != "claude" || session.HarnessDigest != definition.Digest() {
		t.Fatalf("chat binding missing: %+v %v", session, err)
	}
	definition.Model = "changed-profile"
	registry.AgentHarnesses["claude"] = definition
	raw, _ = json.Marshal(registry)
	_ = os.WriteFile(registryPath, raw, 0600)
	if _, err := prepareBoardLaunch(context.Background(), cfg, cfg.Chats[0], "chat", r, snap, snap.Tasks[r.TaskID], "", ""); err == nil {
		t.Fatal("changed launcher resumed retained interactive chat")
	}
	h.cancel()
	h.finish(t)
}
