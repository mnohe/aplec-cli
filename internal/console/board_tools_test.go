package console

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/aplec/internal/core"
)

func toolBoardFrame(t *testing.T, n int) boardFrame {
	t.Helper()
	f := syntheticBoard(n)
	root := t.TempDir()
	remap := map[string]string{"/first": filepath.Join(root, "first"), "/copy": filepath.Join(root, "copy")}
	snapshots := map[string]core.Snapshot{}
	for i := range f.view.Stores {
		s := &f.view.Stores[i]
		old := s.Path
		s.Path = remap[old]
		if err := os.MkdirAll(s.Path, 0700); err != nil {
			t.Fatal(err)
		}
		snapshots[tuple(s.Path, s.StoreID)] = f.snapshots[tuple(old, s.StoreID)]
	}
	f.snapshots = snapshots
	for i := range f.view.Tasks {
		f.view.Tasks[i].StorePath = remap[f.view.Tasks[i].StorePath]
	}
	f.projects = nil
	for _, s := range f.view.Stores {
		f.projects = append(f.projects, boardProject{key: tuple(s.Path, s.StoreID, "DEMO"), label: s.Path})
	}
	return f
}

func openBoardChatMenu(t *testing.T, h *boardHarness) boardObservation {
	t.Helper()
	o := h.rune(t, 'c')
	if o.mode != "chats" {
		o = h.next(t, func(o boardObservation) bool { return o.mode == "chats" })
	}
	return o
}

func TestBoardWorkspaceUsesQualifiedIdentityAndCurrentSession(t *testing.T) {
	root := t.TempDir()
	store, dir := filepath.Join(root, "store"), filepath.Join(root, "work tree")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(store+".runtime", 0700); err != nil {
		t.Fatal(err)
	}
	r := Row{StorePath: store, StoreID: "selected-store", Project: "DEMO", TaskID: "DEMO-000001", SessionID: "current"}
	session := func(id, storeID, directory, at string) {
		t.Helper()
		data, _ := json.Marshal(map[string]string{"session_id": id, "store_id": storeID, "project_id": r.Project, "task_id": r.TaskID, "directory": directory, "started_at": at})
		if err := os.WriteFile(filepath.Join(store+".runtime", id+".session.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	session("current", r.StoreID, dir, "2026-12-01T10:00:00Z")
	session("newer", r.StoreID, filepath.Join(root, "absent"), "2026-12-02T10:00:00Z")
	session("foreign", "other-store", filepath.Join(root, "foreign"), "2026-12-03T10:00:00Z")
	cfg := DefaultBoardTools()
	if got, err := cfg.directory(r); err != nil || got != dir {
		t.Fatalf("current session: %q, %v", got, err)
	}
	r.SessionID = ""
	if _, err := cfg.directory(r); err == nil {
		t.Fatal("silently fell back from a missing latest worktree")
	}
	cfg.Workspaces = []BoardWorkspace{
		{Store: store, Project: r.Project, Directory: root},
		{Store: store, Project: r.Project, Task: r.TaskID, Directory: dir},
		{Store: filepath.Join(root, "other-store"), Project: r.Project, Task: r.TaskID, Directory: root},
	}
	if got, err := cfg.directory(r); err != nil || got != dir {
		t.Fatalf("task binding: %q, %v", got, err)
	}
	cfg.Workspaces = append(cfg.Workspaces, cfg.Workspaces[1])
	if _, err := cfg.directory(r); err == nil {
		t.Fatal("ambiguous binding accepted")
	}
}

func TestBoardToolConfigurationAndLiteralArguments(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tools.json")
	cfg := DefaultBoardTools()
	cfg.Chats = append(cfg.Chats, BoardTool{Name: "Custom", Executable: "custom", Args: []string{"--task", "{task}", "{prompt}", "{worktree}"}})
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadBoardTools(path, []string{filepath.Join(dir, "store")})
	if err != nil || !reflect.DeepEqual(cfg, loaded) {
		t.Fatalf("load: %+v, %v", loaded, err)
	}
	read, _ := os.ReadFile(path)
	if !reflect.DeepEqual(read, data) {
		t.Fatal("configuration overwritten")
	}
	prompt := "Task with 'quotes' & $(literal); `text`\nnext line {task}"
	args := toolArgs(loaded.Chats[2], Row{TaskID: "DEMO-000001"}, "C:/work tree", prompt)
	if !reflect.DeepEqual(args, []string{"--task", "DEMO-000001", prompt, "C:/work tree"}) {
		t.Fatalf("argv changed: %#v", args)
	}
	if _, err := LoadBoardTools(filepath.Join(dir, "absent.json"), nil); err == nil {
		t.Fatal("missing explicit config accepted")
	}
	if _, err := LoadBoardTools(path, []string{dir}); err == nil {
		t.Fatal("executable configuration inside datastore accepted")
	}
	if err := os.WriteFile(path, []byte(`{"worktree":{"name":"Code","executable":"code"},"chatz":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBoardTools(path, nil); err == nil {
		t.Fatal("misspelled key silently ignored")
	}
}

func TestDefaultBoardToolsConfigurationIsCreatedOnce(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skip("user config directory override is platform-specific")
	}
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	cfg, err := LoadBoardTools("", nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "aplec", "board-tools.yaml")
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	wantViewer := "xdg-open"
	if runtime.GOOS == "windows" {
		wantViewer = "explorer.exe"
	}
	if cfg.Worktree.Name != "File explorer" || cfg.Worktree.Executable != wantViewer || len(cfg.Chats) != 2 {
		t.Fatalf("defaults: %+v", cfg)
	}
	if err := os.WriteFile(path, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	missing, err := LoadBoardTools(path, nil)
	if err != nil || missing.Worktree.Executable != wantViewer {
		t.Fatalf("missing viewer did not use system explorer: %+v, %v", missing, err)
	}
	cfg.Worktree.Name = "VS Code"
	cfg.Worktree.Executable = "custom-code"
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	again, err := LoadBoardTools("", nil)
	if err != nil || again.Worktree.Executable != "custom-code" {
		t.Fatalf("user config was replaced: %+v, %v", again, err)
	}
}

func TestBoardDetailsOfferNumberedChatMenuAndReturnToSameTask(t *testing.T) {
	f := toolBoardFrame(t, 5)
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	o := h.key(t, tcell.KeyEnter, 0)
	if !strings.Contains(o.screen, "Open worktree") || !strings.Contains(o.screen, "Open chat") {
		t.Fatal("missing detail actions")
	}
	o = openBoardChatMenu(t, h)
	if o.mode != "chats" || !strings.Contains(o.screen, "1. Codex CLI") || !strings.Contains(o.screen, "2. Claude") {
		t.Fatalf("chat menu: %s", o.screen)
	}
	key := make(chan string, 1)
	h.b.app.QueueUpdateDraw(func() { key <- h.b.detailKey })
	before := <-key
	h.key(t, tcell.KeyEscape, 0)
	h.b.app.QueueUpdateDraw(func() { key <- h.b.detailKey })
	if after := <-key; after != before {
		t.Fatal("menu cancellation changed task")
	}
	// An absent configured executable must report failure without closing details.
	h.b.app.QueueUpdateDraw(func() {
		h.b.tools.Chats[1] = BoardTool{Name: "Second command", Executable: filepath.Join(t.TempDir(), "absent-tool")}
		r, _, _, err := h.b.frame.selectedTask(h.b.detailKey)
		if err != nil {
			panic(err)
		}
		store, _ := filepath.Abs(r.StorePath)
		h.b.tools.Workspaces = []BoardWorkspace{{Store: store, Project: r.Project, Directory: t.TempDir()}}
		h.b.tools.Chats = append(h.b.tools.Chats, BoardTool{Name: "Third command", Executable: "third"})
	})
	openBoardChatMenu(t, h)
	o = h.rune(t, '2')
	if o.mode != "details" {
		t.Fatalf("numbered selection lost details: %s", o.mode)
	}
	h.next(t, func(o boardObservation) bool { return strings.Contains(o.screen, "Could not open Second command") })
	openBoardChatMenu(t, h)
	h.b.app.QueueUpdateDraw(func() {
		next := f
		next.view.Tasks = nil
		h.b.apply(boardResult{frame: next})
	})
	h.next(t, func(o boardObservation) bool { return o.mode == "" })
	h.cancel()
	h.finish(t)
}

func TestOpenWorktreeStartsExecutableInTaskDirectory(t *testing.T) {
	if len(os.Args) >= 4 && os.Args[len(os.Args)-3] == "board-tool-helper" {
		dir, _ := os.Getwd()
		data, _ := json.Marshal([]string{dir, os.Args[len(os.Args)-1]})
		if err := os.WriteFile(os.Args[len(os.Args)-2], data, 0600); err != nil {
			os.Exit(2)
		}
		return
	}
	f := toolBoardFrame(t, 1)
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	dir := t.TempDir()
	output := filepath.Join(dir, "observed.json")
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h.b.app.QueueUpdateDraw(func() {
		r := f.view.Tasks[0]
		store, _ := filepath.Abs(r.StorePath)
		h.b.tools.Workspaces = []BoardWorkspace{{Store: store, Project: r.Project, Directory: dir}}
		h.b.tools.Worktree = BoardTool{Name: "Test editor", Executable: program, Args: []string{"-test.run=^TestOpenWorktreeStartsExecutableInTaskDirectory$", "--", "board-tool-helper", output, "{task}"}}
	})
	h.key(t, tcell.KeyEnter, 0)
	h.rune(t, 'o')
	h.next(t, func(o boardObservation) bool { return strings.Contains(o.screen, "Test editor opened") })
	deadline := time.After(5 * time.Second)
	for {
		data, err := os.ReadFile(output)
		if err == nil {
			var observed []string
			if json.Unmarshal(data, &observed) != nil || !reflect.DeepEqual(observed, []string{dir, f.view.Tasks[0].TaskID}) {
				t.Fatalf("child cwd/argv: %s", data)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("editor helper did not run")
		case <-time.After(10 * time.Millisecond):
		}
	}
	h.key(t, tcell.KeyEscape, 0)
	h.cancel()
	h.finish(t)
}

func TestChatRunsInWorktreeWithTaskContextAndRestoresDetails(t *testing.T) {
	if len(os.Args) >= 4 && os.Args[len(os.Args)-3] == "board-chat-helper" {
		dir, _ := os.Getwd()
		data, _ := json.Marshal([]string{dir, os.Args[len(os.Args)-1]})
		if err := os.WriteFile(os.Args[len(os.Args)-2], data, 0600); err != nil {
			os.Exit(2)
		}
		return
	}
	f := toolBoardFrame(t, 1)
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	dir := t.TempDir()
	output := filepath.Join(dir, "chat.json")
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h.b.app.QueueUpdateDraw(func() {
		r := f.view.Tasks[0]
		store, _ := filepath.Abs(r.StorePath)
		h.b.tools.Workspaces = []BoardWorkspace{{Store: store, Project: r.Project, Directory: dir}}
		h.b.tools.Chats = []BoardTool{{Name: "Test chat", Executable: program, Args: []string{"-test.run=^TestChatRunsInWorktreeWithTaskContextAndRestoresDetails$", "--", "board-chat-helper", output, "{prompt}"}}}
	})
	h.key(t, tcell.KeyEnter, 0)
	openBoardChatMenu(t, h)
	h.rune(t, '1')
	o := h.next(t, func(o boardObservation) bool { return strings.Contains(o.screen, "Test chat chat ended") })
	if o.mode != "details" {
		t.Fatalf("chat did not restore details: %s", o.mode)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var observed []string
	if err := json.Unmarshal(data, &observed); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 2 || observed[0] != dir || !strings.Contains(observed[1], f.view.Tasks[0].TaskID) || !strings.Contains(observed[1], f.view.Tasks[0].Title) {
		t.Fatalf("chat cwd/context: %s", data)
	}
	h.key(t, tcell.KeyEscape, 0)
	h.cancel()
	h.finish(t)
}

func TestChatRunsWithoutWorktreeAndRestoresDetails(t *testing.T) {
	f := toolBoardFrame(t, 1)
	for i := range f.view.Tasks {
		f.view.Tasks[i].Worktree = ""
		f.view.Tasks[i].SessionID = ""
	}
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	output := filepath.Join(t.TempDir(), "chat.json")
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h.b.app.QueueUpdateDraw(func() {
		h.b.tools.Workspaces = nil
		h.b.tools.Chats = []BoardTool{{Name: "Database chat", Executable: program, Args: []string{"-test.run=^TestChatRunsInWorktreeWithTaskContextAndRestoresDetails$", "--", "board-chat-helper", output, "{prompt}"}}}
	})
	h.key(t, tcell.KeyEnter, 0)
	openBoardChatMenu(t, h)
	h.rune(t, '1')
	o := h.next(t, func(o boardObservation) bool { return strings.Contains(o.screen, "Database chat chat ended") })
	if o.mode != "details" {
		t.Fatalf("chat did not restore details: %s", o.mode)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var observed []string
	if err := json.Unmarshal(data, &observed); err != nil {
		t.Fatal(err)
	}
	r := f.view.Tasks[0]
	if len(observed) != 2 || !sameLocalPath(observed[0], r.StorePath) || !strings.Contains(observed[1], r.TaskID) || !strings.Contains(observed[1], r.StorePath) {
		t.Fatalf("database chat cwd/context: %s", data)
	}
	h.cancel()
	h.finish(t)
}
