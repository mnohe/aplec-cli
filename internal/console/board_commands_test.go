package console

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/aplec/internal/agentcli"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/tasktools"
)

func TestBoardCommandPlaceholdersAreLiteralAndShared(t *testing.T) {
	values := boardValues{}
	for _, key := range boardPlaceholders {
		values[key] = "value-" + key
	}
	values["prompt"] = "Quotes ' & $(not-a-shell) {{model}}\nnext line"
	values["provider"], values["model"], values["reasoning"] = "codex", "same-model", "high"
	tool := BoardTool{Name: "test", Executable: "{{agent_executable}}", Args: []string{"{{prompt}}", "{store}", "{{model_args}}", "{{reasoning_args}}"}, ResumeArgs: []string{"resume", "{{native_session_id}}"}, Env: map[string]string{"TASK": "{{task}}"}}
	executable, args, env, err := expandBoardTool(tool, values, false)
	if err != nil || executable != values["agent_executable"] || env["TASK"] != values["task"] {
		t.Fatalf("expansion: %s %v %v %v", executable, args, env, err)
	}
	if !reflect.DeepEqual(args, []string{values["prompt"], values["store"], "--model", "same-model", "-c", "model_reasoning_effort=high"}) {
		t.Fatalf("argv changed: %#v", args)
	}
	_, args, _, err = expandBoardTool(tool, values, true)
	if err != nil || !reflect.DeepEqual(args, []string{"resume", values["native_session_id"]}) {
		t.Fatal(args, err)
	}
	if err = validateBoardTool(BoardTool{Name: "bad", Executable: "tool", Args: []string{"{{moodel}}"}}); err == nil {
		t.Fatal("misspelled placeholder accepted")
	}
	if _, err = expandBoardText("{{unclosed", values); err == nil {
		t.Fatal("unclosed placeholder accepted")
	}
	spec, err := expandBoardTaskTool(tasktools.Spec{Name: "inspect", Command: tasktools.Command{Executable: "{{agent_executable}}", Args: []string{"{{prompt}}", "{{model_args}}"}}, Readiness: &tasktools.Command{Executable: "check", Args: []string{"{{store}}", "{{reasoning_args}}"}}}, values)
	if err != nil || spec.Command.Executable != executable || !reflect.DeepEqual(spec.Command.Args, []string{values["prompt"], "--model", "same-model"}) || !reflect.DeepEqual(spec.Readiness.Args, []string{values["store"], "-c", "model_reasoning_effort=high"}) {
		t.Fatalf("task tool placeholders: %#v %v", spec, err)
	}
}

func TestBoardAnswerPayloadRejectsCancellationAndMalformedResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "answer.json")
	if _, err := readBoardAnswer(path); err == nil {
		t.Fatal("cancellation fabricated an answer")
	}
	for _, text := range []string{`{"answer":""}`, `{"answer":"yes","action":"task.complete"}`, `{"answer":"yes"} {"answer":"no"}`, strings.Repeat("x", 65537)} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readBoardAnswer(path); err == nil {
			t.Fatalf("invalid answer accepted: %.100s", text)
		}
	}
	answer := "  Option B — keep {{model}} literally.\nSecond line.  "
	data, _ := json.Marshal(map[string]string{"answer": answer})
	_ = os.WriteFile(path, data, 0600)
	if got, err := readBoardAnswer(path); err != nil || got != answer {
		t.Fatalf("answer changed: %q %v", got, err)
	}
}

func TestAnswerCommandPersistsHumanWordsWithoutImplementingTask(t *testing.T) {
	if os.Getenv("APLEC_TEST_BOARD_ANSWER_HELPER") == "1" {
		data, err := os.ReadFile(os.Getenv("APLEC_TEST_BOARD_CONTEXT"))
		if err != nil {
			os.Exit(2)
		}
		var c struct {
			Values map[string]string `json:"values"`
		}
		if json.Unmarshal(data, &c) != nil {
			os.Exit(3)
		}
		prompt, err := os.ReadFile(c.Values["prompt_file"])
		if err != nil || !strings.Contains(string(prompt), "choice widget") || !strings.Contains(string(prompt), "Do not solve") {
			os.Exit(4)
		}
		answer, _ := json.Marshal(map[string]string{"answer": "Option B — retain the original behavior."})
		if os.WriteFile(c.Values["answer_file"], answer, 0600) != nil {
			os.Exit(5)
		}
		if os.Getenv("APLEC_TEST_ANSWER_STAYS_OPEN") == "1" {
			time.Sleep(time.Minute)
		}
		return
	}
	path := filepath.Join(t.TempDir(), "store")
	store(t, path, "Question collector test")
	s, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	task := snap.Tasks["DEMO-000001"]
	task.Scope = "Keep the implementation unchanged until the next session."
	task.AcceptanceCriteria = []string{"Human answer recorded"}
	for i, req := range []core.Request{
		{Action: "task.update", TaskID: task.ID, Task: &task, ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit},
		{Action: "task.planned", TaskID: task.ID},
		{Action: "queue.add", TaskID: task.ID},
		{Action: "task.wait", TaskID: task.ID, WaitGate: &core.WaitGate{ID: "question-1", Kind: "question", Value: "Choose A (change behavior) or B (retain behavior)."}},
	} {
		req.ExecutionKey = "operator"
		req.OperationID = "answer-fixture-" + string(rune('a'+i))
		if req.Action == "task.wait" {
			req.WaitGate.ID = req.OperationID
		}
		if _, err = s.Apply(req); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()
	load := func() (boardFrame, error) { return readBoardFrame([]string{path}, Filters{}) }
	f, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if len(f.view.Tasks) != 1 || f.view.Tasks[0].WaitGate == nil || f.view.Tasks[0].WaitGate.Kind != "question" {
		t.Fatalf("question fixture did not retain its exact gate: %+v", f.view.Tasks)
	}
	h := startBoard(t, f, load, time.Hour)
	program, _ := os.Executable()
	h.b.app.QueueUpdateDraw(func() {
		h.b.tools.Answer = BoardTool{Name: "Answer helper", Executable: program, Args: []string{"-test.run=^TestAnswerCommandPersistsHumanWordsWithoutImplementingTask$"}, Env: map[string]string{"APLEC_TEST_BOARD_ANSWER_HELPER": "1", "APLEC_TEST_BOARD_CONTEXT": "{{context_file}}", "APLEC_TEST_ANSWER_STAYS_OPEN": "1"}}
	})
	// Identified questions block explicitly queued work in the pending pane.
	opened := h.key(t, tcell.KeyEnter, 0)
	if opened.mode != "details" || !strings.Contains(opened.screen, "Answer") {
		t.Fatalf("question details did not offer Answer: %+v", opened)
	}
	h.rune(t, 'a')
	// The real collector must stop its contained process and publish a guarded
	// Git operation before the board can acknowledge success.
	o := h.nextWithin(t, time.Minute, func(o boardObservation) bool {
		return strings.Contains(o.screen, "task.answer recorded") || strings.Contains(o.screen, "Could not open") || strings.Contains(o.screen, "Action failed")
	})
	if !strings.Contains(o.screen, "task.answer recorded") {
		t.Fatal(o.screen)
	}
	after, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	answered := after.Tasks[task.ID]
	if answered.State != "ready" || answered.WaitGate != nil || answered.Scope != task.Scope || !strings.Contains(answered.Notes, "Option B — retain the original behavior.") {
		t.Fatalf("wrong answer outcome: %+v", answered)
	}
	file, err := os.ReadFile(filepath.Join(path, filepath.FromSlash(core.TaskRecordPath(answered))))
	if err != nil || !strings.Contains(string(file), "Option B — retain the original behavior.") {
		t.Fatalf("answer absent from task file: %v", err)
	}
	last := answered.History[len(answered.History)-1]
	if last.Action != "task.answer" || last.Reason != "Option B — retain the original behavior." {
		t.Fatalf("answer/history mismatch: %+v", last)
	}
	h.cancel()
	h.finish(t)
}

func TestOpenChatUsesWorkerSettingsAndResumesOnlyInteractiveSessions(t *testing.T) {
	f := toolBoardFrame(t, 1)
	r := f.view.Tasks[0]
	r.SessionID = "worker-one"
	snap := f.snapshots[tuple(r.StorePath, r.StoreID)]
	dir := t.TempDir()
	runtime := r.StorePath + ".runtime"
	worker := boardSession{StoreID: r.StoreID, Project: r.Project, TaskID: r.TaskID, SessionID: r.SessionID, Directory: dir, StartedAt: sessionStarted()}
	if err := writeBoardJSON(filepath.Join(runtime, r.SessionID+".session.json"), worker); err != nil {
		t.Fatal(err)
	}
	native := map[string]string{"store_id": r.StoreID, "task_id": r.TaskID, "session_id": r.SessionID, "provider": "claude", "native_session_id": "unattended-native"}
	if err := writeBoardJSON(filepath.Join(runtime, r.SessionID+".agent", "native.json"), native); err != nil {
		t.Fatal(err)
	}
	p := agentcli.SessionProfile{StoreID: r.StoreID, TaskID: r.TaskID, SessionID: r.SessionID, Provider: "claude", Executable: "claude", Model: "original-model", Reasoning: "high"}
	if err := writeBoardJSON(filepath.Join(runtime, r.SessionID+".agent", "profile.json"), p); err != nil {
		t.Fatal(err)
	}
	tool := BoardTool{Name: "Claude", Provider: "claude", Executable: "claude", Model: "wrong-default", Reasoning: "low", Args: []string{"new", "{{model}}", "{{reasoning}}"}, ResumeArgs: []string{"resume", "{{native_session_id}}"}}
	cfg := BoardTools{Chats: []BoardTool{tool}}
	launch, err := prepareBoardLaunch(context.Background(), cfg, BoardTool{}, "chat", r, snap, snap.Tasks[r.TaskID], "", "")
	if err != nil {
		t.Fatal(err)
	}
	if launch.Resume || launch.Session.NativeSessionID == "unattended-native" || launch.Session.Model != "original-model" || launch.Session.Reasoning != "high" {
		t.Fatalf("worker settings/continuity lost: %+v", launch.Session)
	}
	launch.Session.Interactive = true
	if err = writeBoardJSON(boardSessionPath(r), launch.Session); err != nil {
		t.Fatal(err)
	}
	resumed, err := prepareBoardLaunch(context.Background(), cfg, BoardTool{}, "chat", r, snap, snap.Tasks[r.TaskID], "", "")
	if err != nil || !resumed.Resume || resumed.Session.NativeSessionID != launch.Session.NativeSessionID {
		t.Fatalf("interactive chat not resumed: %+v %v", resumed.Session, err)
	}
	launch.Session.StoreID = "foreign"
	_ = writeBoardJSON(boardSessionPath(r), launch.Session)
	if _, err = readBoardSession(r, snap); err == nil {
		t.Fatal("foreign interactive session accepted")
	}
}

func TestCodexMetadataSmoke(t *testing.T) {
	if os.Getenv("APLEC_CODEX_METADATA_SMOKE") != "1" {
		t.Skip("opt-in local metadata-only integration; no model turn")
	}
	program, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var listing codexSessionList
	if err = codexMetadataRequest(ctx, program, dir, "thread/list", map[string]any{"limit": 1, "sourceKinds": []string{"cli", "vscode", "exec", "appServer", "unknown"}}, &listing); err != nil {
		t.Fatal(err)
	}
	if len(listing.Data) == 0 {
		t.Skip("no recorded sessions to inspect")
	}
	s := listing.Data[0]
	read, err := codexSessionMetadata(ctx, program, dir, s.ID)
	if err != nil || read.NativeSessionID != s.ID || read.Model != s.Model || read.Reasoning != s.Reasoning {
		t.Fatalf("metadata identity/settings changed: %v %v", read, err)
	}
}

func TestOpenChatMenuResumesChosenInteractiveSession(t *testing.T) {
	if os.Getenv("APLEC_TEST_RESUME_HELPER") == "1" {
		data, _ := json.Marshal(os.Args[len(os.Args)-2:])
		if os.WriteFile(os.Getenv("APLEC_TEST_RESUME_OUTPUT"), data, 0600) != nil {
			os.Exit(2)
		}
		return
	}
	f := toolBoardFrame(t, 1)
	r := f.view.Tasks[0]
	r.SessionID = "worker-one"
	f.view.Tasks[0] = r
	dir := t.TempDir()
	output := filepath.Join(dir, "resume.json")
	program, _ := os.Executable()
	s := boardSession{StoreID: r.StoreID, Project: r.Project, TaskID: r.TaskID, WorkerSessionID: r.SessionID, SessionID: "board-interactive", NativeSessionID: "retained-interactive", Interactive: true, Provider: "claude", Executable: program, Directory: dir, Model: "original", Reasoning: "high"}
	if err := writeBoardJSON(boardSessionPath(r), s); err != nil {
		t.Fatal(err)
	}
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	h.b.app.QueueUpdateDraw(func() {
		h.b.tools.Workspaces = []BoardWorkspace{{Store: r.StorePath, Project: r.Project, Directory: dir}}
		h.b.tools.Chats = []BoardTool{{Name: "Resume helper", Provider: "claude", Executable: program, Args: []string{"unused-new"}, ResumeArgs: []string{"-test.run=^TestOpenChatMenuResumesChosenInteractiveSession$", "--", "resume", "{{native_session_id}}"}, Env: map[string]string{"APLEC_TEST_RESUME_HELPER": "1", "APLEC_TEST_RESUME_OUTPUT": output}}}
	})
	h.key(t, tcell.KeyEnter, 0)
	if o := h.rune(t, 'c'); o.mode != "chats" || !strings.Contains(o.screen, "1. Resume helper") {
		t.Fatal("retained chat skipped the configured command menu")
	}
	h.rune(t, '1')
	h.next(t, func(o boardObservation) bool { return strings.Contains(o.screen, "Resume helper chat ended") })
	data, err := os.ReadFile(output)
	if err != nil || string(data) != `["resume","retained-interactive"]` {
		t.Fatalf("current interactive session was not resumed: %s %v", data, err)
	}
	h.cancel()
	h.finish(t)
}

func TestChatWithoutWorktreeUsesDatabaseAndRetainsContinuity(t *testing.T) {
	f := toolBoardFrame(t, 1)
	r := f.view.Tasks[0]
	r.Worktree = ""
	r.SessionID = ""
	snap := f.snapshots[tuple(r.StorePath, r.StoreID)]
	cfg := DefaultBoardTools()
	tool := cfg.Chats[1]
	launch, err := prepareBoardLaunch(context.Background(), cfg, tool, "chat", r, snap, snap.Tasks[r.TaskID], "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !sameLocalPath(launch.Directory, r.StorePath) || launch.Resume {
		t.Fatalf("database chat: %+v", launch)
	}
	prompt, err := os.ReadFile(launch.Values["prompt_file"])
	if err != nil || !strings.Contains(string(prompt), r.TaskID) || !strings.Contains(string(prompt), r.StorePath) {
		t.Fatalf("missing database/task context: %s %v", prompt, err)
	}
	launch.Session.Interactive = true
	if err := writeBoardJSON(boardSessionPath(r), launch.Session); err != nil {
		t.Fatal(err)
	}
	resumed, err := prepareBoardLaunch(context.Background(), cfg, tool, "chat", r, snap, snap.Tasks[r.TaskID], "", "")
	if err != nil || !resumed.Resume || resumed.Session.NativeSessionID != launch.Session.NativeSessionID {
		t.Fatalf("database chat continuity: %+v %v", resumed, err)
	}
	if _, err := cfg.directory(r); err == nil {
		t.Fatal("viewer accepted absent worktree")
	}
}

func TestChatDirectoryFallbackAndConfigurationErrors(t *testing.T) {
	root := t.TempDir()
	r := Row{StorePath: root, StoreID: "store", Project: "demo", TaskID: "DEMO-000001"}
	cfg := DefaultBoardTools()
	r.Worktree = filepath.Join(root, "removed-checkout")
	if got, err := cfg.chatDirectory(r); err != nil || got != root {
		t.Fatalf("removed checkout: %q %v", got, err)
	}
	r.Worktree = t.TempDir()
	if got, err := cfg.chatDirectory(r); err != nil || got != r.Worktree {
		t.Fatalf("available checkout: %q %v", got, err)
	}
	cfg.Workspaces = []BoardWorkspace{{Store: root, Project: r.Project, Directory: filepath.Join(root, "bad-binding")}}
	if _, err := cfg.chatDirectory(r); err == nil {
		t.Fatal("invalid explicit binding hidden")
	}
	cfg.Workspaces[0].Directory = root
	cfg.Workspaces = append(cfg.Workspaces, cfg.Workspaces[0])
	if _, err := cfg.chatDirectory(r); err == nil {
		t.Fatal("ambiguous binding hidden")
	}
}
