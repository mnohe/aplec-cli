package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
)

func (b *cardBoard) openChat() {
	if b.tools.Chat != nil {
		b.startBoardCommand(*b.tools.Chat, "chat", "", "")
		return
	}
	b.chatMenu()
}

var errChooseBoardChat = errors.New("choose an initial chat provider")

func (b *cardBoard) answerQuestion() {
	key := b.detailKey
	r, snap, task, err := b.frame.selectedTask(key)
	if err != nil || task.WaitGate == nil || task.WaitGate.Kind != "question" {
		return
	}
	answerTool, err := b.tools.answerTool(snap, task)
	if err != nil {
		b.actionNotice = "Could not open Answer: " + err.Error()
		b.updateStatus()
		return
	}
	b.chooseOperator(key, snap, func(actor string) {
		b.closeOverlay()
		b.showDetailsFor(rowKey(r))
		b.startBoardCommand(answerTool, "answer", actor, "")
	})
}

type boardLaunch struct {
	Tool          BoardTool
	Values        boardValues
	Directory     string
	Session       boardSession
	Resume        bool
	AnswerRequest *core.Request
}

func prepareBoardLaunch(ctx context.Context, cfg BoardTools, tool BoardTool, purpose string, r Row, snap core.Snapshot, task core.Task, actor, resumeState string) (boardLaunch, error) {
	var launch boardLaunch
	store, err := filepath.Abs(r.StorePath)
	if err != nil {
		return launch, err
	}
	r.StorePath = filepath.Clean(store)
	var session boardSession
	if purpose == "chat" || purpose == "tool" {
		session, err = readBoardSession(r, snap)
		if err != nil {
			return launch, err
		}
		if !session.Interactive {
			session, err = workerBoardSession(r, snap)
			if err != nil {
				return launch, err
			}
		}
		if tool.Executable == "" {
			if session.Provider == "" {
				return launch, errChooseBoardChat
			}
			for _, candidate := range cfg.Chats {
				if boardProvider(candidate) == session.Provider {
					tool = candidate
					break
				}
			}
			if tool.Executable == "" {
				return launch, fmt.Errorf("no chat command configured for provider %q", session.Provider)
			}
		}
		tool, err = cfg.refreshHarnessTool(tool, purpose, r.StorePath)
		if err != nil {
			return launch, err
		}
		if tool.Harness != "" && !session.Interactive {
			session = boardSession{Provider: boardProvider(tool), Executable: tool.Executable, ExecutableArgs: append([]string{}, tool.ExecutableArgs...), Model: tool.Model, Reasoning: tool.Reasoning}
		}
		if session.Interactive {
			if session.Harness != "" && session.Harness != tool.Harness {
				return launch, fmt.Errorf("retained chat is bound to agent harness %q", session.Harness)
			}
			if session.HarnessDigest != "" && session.HarnessDigest != tool.HarnessDigest {
				return launch, fmt.Errorf("agent harness definition changed; refusing incompatible chat continuation")
			}
			if tool.Harness != "" && session.Executable != "" && !sameLocalPath(session.Executable, tool.Executable) {
				return launch, fmt.Errorf("retained chat executable differs from registered harness")
			}
		}
		session.Harness, session.HarnessDigest = tool.Harness, tool.HarnessDigest
		provider := boardProvider(tool)
		if session.Provider != "" && provider != "" && provider != session.Provider {
			return launch, fmt.Errorf("configured chat provider %s differs from task provider %s", provider, session.Provider)
		}
		if session.Provider == "" {
			session.Provider = provider
		}
		if session.SessionID == "" {
			if session.Model == "" {
				session.Model = tool.Model
			}
			if session.Reasoning == "" {
				session.Reasoning = tool.Reasoning
			}
		}
		if session.Executable == "" {
			session.Executable = tool.Executable
			session.ExecutableArgs = append([]string{}, tool.ExecutableArgs...)
		}
	} else {
		tool, err = cfg.refreshHarnessTool(tool, purpose, r.StorePath)
		if err != nil {
			return launch, err
		}
		session.Provider, session.Model, session.Reasoning, session.Executable = boardProvider(tool), tool.Model, tool.Reasoning, tool.Executable
		session.Harness, session.HarnessDigest = tool.Harness, tool.HarnessDigest
		session.ExecutableArgs = append([]string{}, tool.ExecutableArgs...)
	}
	if tool.Executable == "" {
		return launch, fmt.Errorf("no %s command configured", purpose)
	}
	id, err := boardUUID()
	if err != nil {
		return launch, err
	}
	runDir := filepath.Join(r.StorePath+".runtime", "board-runs", id)
	if err = os.MkdirAll(runDir, 0700); err != nil {
		return launch, err
	}
	var directory string
	var dirErr error
	switch purpose {
	case "answer":
		directory = runDir
	case "chat":
		directory, dirErr = cfg.chatDirectory(r)
	default:
		directory, dirErr = cfg.directory(r)
	}
	if dirErr != nil {
		return launch, dirErr
	}
	launch.Directory = directory
	launch.Resume = purpose == "chat" && session.Interactive && session.NativeSessionID != "" && len(tool.ResumeArgs) > 0 && sameLocalPath(session.Directory, directory)
	if purpose == "chat" && session.Provider == "codex" {
		if session.NativeSessionID != "" {
			metadata, readErr := codexSessionMetadata(ctx, session.Executable, directory, session.NativeSessionID, session.ExecutableArgs...)
			if readErr != nil && (launch.Resume || session.Model == "" || session.Reasoning == "") {
				return launch, readErr
			}
			if readErr == nil {
				session.Model, session.Reasoning = metadata.Model, metadata.Reasoning
			}
		}
		if !launch.Resume {
			session.NativeSessionID = ""
		}
	} else if (purpose == "chat" || purpose == "answer") && session.Provider == "claude" && !launch.Resume {
		session.NativeSessionID = id
	}
	session.StoreID, session.Project, session.TaskID = r.StoreID, r.Project, r.TaskID
	session.WorkerSessionID = r.SessionID
	session.Directory = directory
	if !launch.Resume {
		session.SessionID, session.StartedAt = id, sessionStarted()
	}
	aplec, err := os.Executable()
	if err != nil {
		return launch, err
	}
	values := boardValues{}
	for _, key := range boardPlaceholders {
		values[key] = ""
	}
	for key, value := range map[string]string{
		"worktree": directory, "store": r.StorePath, "store_id": r.StoreID, "project": r.Project, "task": r.TaskID,
		"task_file": filepath.Join(r.StorePath, filepath.FromSlash(core.TaskRecordPath(task))),
		"actor":     actor, "revision": strconv.FormatInt(snap.Revision, 10), "commit": snap.AuthorityCommit,
		"provider": session.Provider, "agent": session.Provider, "agent_executable": session.Executable,
		"model": session.Model, "reasoning": session.Reasoning, "session_id": session.SessionID, "native_session_id": session.NativeSessionID,
		"aplec": aplec, "prompt_file": filepath.Join(runDir, "prompt.txt"), "context_file": filepath.Join(runDir, "context.json"),
		"answer_file": filepath.Join(runDir, "answer.json"), "session_file": boardSessionPath(r),
	} {
		values[key] = value
	}
	if task.WaitGate != nil {
		values["gate_id"], values["question"] = task.WaitGate.ID, task.WaitGate.Value
	}
	var rendered bytes.Buffer
	if err = RenderTask(&rendered, r.StorePath, snap, task); err != nil {
		return launch, err
	}
	prompt := "[Aplec " + session.SessionID + "]\nDatabase: " + r.StorePath + "\nDiscuss this Aplec task with the user, including any review feedback. Do not implement changes or change task state unless the user asks.\n\n" + rendered.String()
	if purpose == "answer" {
		if task.WaitGate == nil || task.WaitGate.Kind != "question" {
			return launch, fmt.Errorf("task has no current question")
		}
		launch.AnswerRequest = &core.Request{Action: "task.answer", ExecutionKey: actor, TaskID: task.ID, GateID: task.WaitGate.ID, ResumeState: resumeState, ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit}
		prompt = fmt.Sprintf("Your only job is to collect a human answer. Do not solve, implement, replan, or tidy this task.\nShow the following question verbatim using your interactive question/choice widget. Preserve any supplied alternatives and allow a free-text answer. Never choose for the user. If the widget is unavailable, report that and stop without writing an answer.\n\nTask: %s — %s\nQuestion:\n%s\n\nAfter the user answers, write only JSON {\"answer\":\"the user's answer\"} to %s, then end the session. Preserve the user's words. Do not edit the task file or call task transitions; Aplec will commit the answer to that task and let the next worker session handle any cleanup. Cancellation must not write an answer.\n", task.ID, task.Title, task.WaitGate.Value, values["answer_file"])
	}
	values["prompt"] = prompt
	if err = os.WriteFile(values["prompt_file"], []byte(prompt), 0600); err != nil {
		return launch, err
	}
	contextData := struct {
		Purpose string       `json:"purpose"`
		Values  boardValues  `json:"values"`
		Task    core.Task    `json:"task"`
		Session boardSession `json:"session"`
	}{purpose, values, task, session}
	if err = writeBoardJSON(values["context_file"], contextData); err != nil {
		return launch, err
	}
	launch.Tool, launch.Values, launch.Session = tool, values, session
	return launch, nil
}

func boardProvider(tool BoardTool) string {
	if tool.Provider != "" {
		return tool.Provider
	}
	name := strings.ToLower(filepath.Base(tool.Executable))
	if strings.HasPrefix(name, "codex") {
		return "codex"
	}
	if strings.HasPrefix(name, "claude") {
		return "claude"
	}
	return ""
}

func readBoardAnswer(path string) (string, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return "", fmt.Errorf("answer session ended without recording an answer; task unchanged")
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return "", err
	}
	if len(data) > 65536 {
		return "", fmt.Errorf("answer exceeds 64 KiB")
	}
	var result struct {
		Answer string `json:"answer"`
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err = d.Decode(&result); err != nil {
		return "", fmt.Errorf("invalid answer: %w", err)
	}
	if d.Decode(new(any)) != io.EOF {
		return "", fmt.Errorf("answer must contain one JSON object")
	}
	if strings.TrimSpace(result.Answer) == "" {
		return "", fmt.Errorf("answer is empty; task unchanged")
	}
	return result.Answer, nil
}

func (b *cardBoard) startBoardCommand(tool BoardTool, purpose, actor, resumeState string) {
	if b.actionBusy {
		return
	}
	key := b.detailKey
	r, snap, task, err := b.frame.selectedTask(key)
	if err != nil {
		return
	}
	cfg := b.tools
	b.actionBusy = true
	b.actionNotice = "Opening " + purpose + " for " + r.TaskID
	b.updateStatus()
	go func() {
		result := toolResult{complete: true, row: r, key: key}
		label := tool.Name
		if label == "" {
			label = purpose
		}
		report := func(err error) {
			result.notice = "Could not open " + label + ": " + err.Error()
			b.reportTool(result)
		}
		// A per-task OS lock is released even after a crash. It prevents two
		// boards from concurrently collecting answers or attaching the chat.
		var lock *os.File
		if purpose != "viewer" {
			path := boardSessionPath(r) + ".lock"
			if err = os.MkdirAll(filepath.Dir(path), 0700); err == nil {
				lock, err = runner.LockDaemon(path)
			}
			if err != nil {
				report(fmt.Errorf("another task conversation is active: %w", err))
				return
			}
			defer lock.Close()
		}
		launch, err := prepareBoardLaunch(b.actionContext, cfg, tool, purpose, r, snap, task, actor, resumeState)
		if errors.Is(err, errChooseBoardChat) {
			b.reportTool(toolResult{complete: true, chooseChat: true, key: key})
			return
		}
		if err != nil {
			report(err)
			return
		}
		label = launch.Tool.Name
		executable, args, extra, err := expandBoardTool(launch.Tool, launch.Values, launch.Resume)
		if err != nil {
			report(err)
			return
		}
		executable, err = exec.LookPath(executable)
		if err != nil {
			report(err)
			return
		}
		cmd := exec.CommandContext(b.actionContext, executable, args...)
		cmd.Dir = launch.Directory
		cmd.Env = os.Environ()
		for key, value := range extra {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
		if purpose == "viewer" {
			env := cmd.Env
			cmd = exec.Command(executable, args...)
			cmd.Dir = launch.Directory
			cmd.Env = env
			if err = cmd.Start(); err != nil {
				report(err)
				return
			}
			b.reportTool(toolResult{notice: launch.Tool.Name + " opened for " + r.TaskID, complete: true})
			if err = cmd.Wait(); err != nil {
				b.reportTool(toolResult{notice: launch.Tool.Name + " exited: " + err.Error()})
			}
			return
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if !b.app.Suspend(func() {
			if purpose == "answer" {
				err = runAnswerCollector(b.actionContext, cmd, launch.Values["answer_file"])
			} else {
				err = cmd.Run()
			}
		}) {
			err = fmt.Errorf("could not suspend board for %s", purpose)
		}
		if err != nil {
			report(err)
			return
		}
		if purpose == "answer" {
			answer, err := readBoardAnswer(launch.Values["answer_file"])
			if err != nil {
				report(err)
				return
			}
			launch.AnswerRequest.Reason = answer
			launch.AnswerRequest.Evidence = []core.Evidence{{Kind: "operator", Summary: answer}}
			result.request = launch.AnswerRequest
			result.notice = "Answer collected for " + r.TaskID
		} else {
			if launch.Session.Provider != "" {
				provided, readErr := readBoardSession(r, snap)
				if readErr != nil {
					report(readErr)
					return
				}
				providedCurrent := provided.Interactive && provided.SessionID == launch.Session.SessionID && validBoardSessionID(provided.NativeSessionID)
				if providedCurrent {
					launch.Session = provided
				}
				if launch.Session.Provider == "codex" && !launch.Resume && !providedCurrent {
					found, err := findCodexBoardSession(b.actionContext, launch.Session.Executable, launch.Directory, launch.Session.SessionID, launch.Session.ExecutableArgs...)
					if err != nil {
						result.notice = launch.Tool.Name + " chat ended; could not retain continuity: " + err.Error()
						b.reportTool(result)
						return
					}
					launch.Session.NativeSessionID, launch.Session.Model, launch.Session.Reasoning = found.NativeSessionID, found.Model, found.Reasoning
				}
				launch.Session.Interactive = true
				if err = writeBoardJSON(boardSessionPath(r), launch.Session); err != nil {
					report(err)
					return
				}
			}
			result.notice = launch.Tool.Name + " chat ended for " + r.TaskID
		}
		b.reportTool(result)
	}()
}

// Interactive CLIs normally remain at a prompt after their model finishes.
// Once the collector has written a valid answer, close its contained process
// tree and return directly to the board rather than requiring another keystroke.
func runAnswerCollector(ctx context.Context, cmd *exec.Cmd, path string) error {
	runctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runner.RunLocalCommand(runctx, cmd) }()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			cancel()
			<-done
			return ctx.Err()
		case <-ticker.C:
			if _, err := readBoardAnswer(path); err == nil {
				cancel()
				err := <-done
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if errors.Is(err, context.Canceled) {
					return nil
				}
				return err
			}
		}
	}
}
