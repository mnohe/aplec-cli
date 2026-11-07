package runner

import (
	"aplec/internal/core"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type cancelOnWrite struct{ cancel context.CancelFunc }

func (w cancelOnWrite) Write(p []byte) (int, error) {
	w.cancel()
	return len(p), nil
}

// Run this monitor in a subprocess so intentionally retained uncertainty locks
// last until process exit, just as they do in the actual CLI.
func TestCleanupFailureMonitorProcess(t *testing.T) {
	configPath := os.Getenv("APLEC_TEST_CLEANUP_CONFIG")
	if configPath == "" {
		return
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err = json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cleanupFailure := errors.New("injected process accounting failure")
	cfg.stopProcessTree = func(tree *processTree) error {
		if err := tree.stop(); err != nil {
			return err
		}
		return cleanupFailure
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg.Output = cancelOnWrite{cancel: cancel}
	if err = Run(ctx, cfg, false); !errors.Is(err, cleanupFailure) {
		t.Fatalf("cancellation discarded process cleanup failure: %v", err)
	}
}

// The only launched executable is this test binary; all stores and execution
// directories are disposable. No installed user agent or source repo is invoked.
func TestWorkerHelper(t *testing.T) {
	if os.Getenv("APLEC_TEST_DESCENDANT") == "1" {
		marker := os.Getenv("APLEC_TEST_MARKER")
		for {
			f, e := os.OpenFile(marker, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if e != nil {
				return
			}
			_, _ = f.Write([]byte("tick\n"))
			_ = f.Close()
			time.Sleep(10 * time.Millisecond)
		}
	}
	if os.Getenv("APLEC_TEST_WORKER") != "1" {
		return
	}
	raw, err := os.ReadFile(os.Getenv("APLEC_CONTEXT_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	var wc WorkerContext
	if err = json.Unmarshal(raw, &wc); err != nil {
		t.Fatal(err)
	}
	store, err := core.Open(wc.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	snap, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	task := snap.Tasks[wc.Task.ID]
	if task.Claim == nil || task.Claim.SessionID != wc.SessionID || task.Claim.ActorID != wc.ActorID || task.Claim.Role != wc.Role {
		t.Fatal("worker launched without its atomic claim")
	}
	req := core.Request{OperationID: id(), ActorID: wc.ActorID, TaskID: task.ID}
	switch os.Getenv("APLEC_TEST_MODE") {
	case "tree-exit", "tree-cancel":
		executable, e := os.Executable()
		if e != nil {
			t.Fatal(e)
		}
		child := exec.Command(executable, "-test.run=^TestWorkerHelper$")
		child.Env = environment(map[string]string{"APLEC_TEST_DESCENDANT": "1"})
		if e = child.Start(); e != nil {
			t.Fatal(e)
		}
		marker := os.Getenv("APLEC_TEST_MARKER")
		deadline := time.Now().Add(3 * time.Second)
		for {
			if st, e := os.Stat(marker); e == nil && st.Size() > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("descendant did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if os.Getenv("APLEC_TEST_MODE") == "tree-cancel" {
			time.Sleep(30 * time.Second)
		}
		return
	case "stall":
		return
	case "block":
		if err = os.WriteFile(os.Getenv("APLEC_TEST_MARKER"), []byte(wc.SessionID), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
		return
	case "blocked":
		req.Action = "task.pause"
		req.Reason = "Blocked: review dependency"
	case "question":
		req.Action = "task.pause"
		req.Reason = "Question: which color?"
	case "retry":
		marker := os.Getenv("APLEC_TEST_MARKER")
		if _, err = os.Stat(marker); os.IsNotExist(err) {
			if err = os.WriteFile(marker, []byte("first"), 0600); err != nil {
				t.Fatal(err)
			}
			req.Action = "task.pause"
			req.Reason = "transient dependency"
			req.RetryAt = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
		} else {
			req.Action = "task.submit"
			req.Evidence = []core.Evidence{{Summary: "implementation checked"}}
		}
	case "verify":
		req.Action = "task.verify"
		req.Outcome = "passed"
		req.Evidence = []core.Evidence{{Summary: "independent checks passed"}}
	default:
		req.Action = "task.submit"
		req.Evidence = []core.Evidence{{Summary: "implementation checked"}}
	}
	if _, err = store.Apply(req); err != nil {
		t.Fatal(err)
	}
}

func apply(t *testing.T, s *core.Store, r core.Request) core.Result {
	t.Helper()
	r.OperationID = id()
	result, err := s.Apply(r)
	if err != nil {
		t.Fatalf("%s: %v", r.Action, err)
	}
	return result
}
func fixture(t *testing.T, verify bool) (string, Config) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "store.git")
	s, err := core.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	apply(t, s, core.Request{Action: "actor.register", ActorID: "operator", Actor: &core.Actor{ID: "operator", Kind: "human"}})
	for _, a := range []string{"worker-a", "worker-b"} {
		apply(t, s, core.Request{Action: "actor.register", ActorID: "operator", Actor: &core.Actor{ID: a, Kind: "agent"}})
	}
	apply(t, s, core.Request{Action: "project.create", ActorID: "operator", Project: &core.Project{ID: "DEMO", Title: "Disposable demo"}})
	apply(t, s, core.Request{Action: "task.create", ActorID: "operator", Task: &core.Task{ID: "DEMO-0001", ProjectID: "DEMO", Title: "Exercise worker", Scope: "disposable work", Steps: []string{"implement"}, AcceptanceCriteria: []string{"checked"}}})
	apply(t, s, core.Request{Action: "task.ready", ActorID: "operator", TaskID: "DEMO-0001"})
	if verify {
		snap, _ := s.Snapshot()
		apply(t, s, core.Request{Action: "policy.set", ActorID: "operator", ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, Policy: &core.Policy{Verification: core.Bool(true)}, AgentCLIs: []string{"cli-a", "cli-b"}})
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	zero := 0
	cfg := Config{Stores: []string{p}, MaxWorkers: 2, Interval: 10 * time.Millisecond, MaxRecoveries: &zero, Commands: []Command{{Name: "cli-a", Store: p, ProjectID: "DEMO", ActorID: "worker-a", Role: "implementer", Executable: executable, Directory: dir, Args: []string{"-test.run=^TestWorkerHelper$"}, Env: map[string]string{"APLEC_TEST_WORKER": "1", "APLEC_TEST_MODE": "submit"}}}}
	if verify {
		cfg.Commands = append(cfg.Commands, Command{Name: "cli-b", Store: p, ProjectID: "DEMO", ActorID: "worker-b", Role: "verifier", Executable: executable, Directory: dir, Args: []string{"-test.run=^TestWorkerHelper$"}, Env: map[string]string{"APLEC_TEST_WORKER": "1", "APLEC_TEST_MODE": "verify"}})
	}
	return p, cfg
}
func taskState(t *testing.T, p string) core.Task {
	t.Helper()
	s, err := core.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	snap, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return snap.Tasks["DEMO-0001"]
}
func runOnce(t *testing.T, c Config) {
	t.Helper()
	// A complete implementation/verification cycle includes several committed
	// Git operations and real subprocesses, including under package parallelism.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := Run(ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("monitor did not drain")
	}
}
func sessionFiles(t *testing.T, p string) []Session {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(p+".runtime", "*.session.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sessions []Session
	for _, f := range paths {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var s Session
		if err = json.Unmarshal(data, &s); err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, s)
	}
	return sessions
}

func TestExitNeverMeansCompletion(t *testing.T) {
	p, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "stall"
	runOnce(t, cfg)
	task := taskState(t, p)
	if task.State != "paused" || task.Submitted || task.Claim != nil {
		t.Fatalf("false success or retained claim: %+v", task)
	}
	sessions := sessionFiles(t, p)
	if len(sessions) != 1 || sessions[0].PID <= 0 || sessions[0].ExitCode == nil || *sessions[0].ExitCode != 0 {
		t.Fatalf("missing recovery record: %+v", sessions)
	}
	if !strings.Contains(sessions[0].Detail, "without completing its claimed phase") {
		t.Fatalf("exit-only worker was described as a recorded outcome: %s", sessions[0].Detail)
	}
	data, err := os.ReadFile(sessions[0].ContextPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), sessions[0].SessionID) {
		t.Fatal("session context lost")
	}
	runOnce(t, cfg)
	if got := sessionFiles(t, p); len(got) != 1 || got[0].Attempt != 1 {
		t.Fatal("paused work was redispatched")
	}
}
func TestSemanticSubmissionVerificationAndCompletion(t *testing.T) {
	p, cfg := fixture(t, true)
	runOnce(t, cfg)
	task := taskState(t, p)
	if task.State != "done" || task.Verification != "passed" || len(task.Evidence) < 2 {
		t.Fatalf("workflow not completed: %+v", task)
	}
	sessions := sessionFiles(t, p)
	if len(sessions) != 2 || sessions[0].ActorID == sessions[1].ActorID || sessions[0].SessionID == sessions[1].SessionID {
		t.Fatalf("verification not independent: %+v", sessions)
	}
	for _, session := range sessions {
		action := "task.submit"
		if session.Role == "verifier" {
			action = "task.verify"
		}
		if !strings.Contains(session.Detail, "after recorded "+action) || strings.Contains(session.Detail, "without completing") {
			t.Fatalf("recorded phase was reported as incomplete: %+v", session)
		}
	}
}

func commitHumanScope(t *testing.T, store string) {
	t.Helper()
	record := filepath.Join("projects", "DEMO", "tasks", "DEMO-0001.adoc")
	path := filepath.Join(store, record)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(raw, []byte("disposable work"), []byte("New human-authored scope"), 1)
	if bytes.Equal(raw, changed) {
		t.Fatal("canonical scope fixture was not found")
	}
	if err = os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	hooks := t.TempDir()
	for _, args := range [][]string{{"add", "--", record}, {"commit", "-q", "-m", "docs: clarify the task scope"}} {
		base := []string{"--no-replace-objects", "-C", store, "-c", "core.hooksPath=" + hooks, "-c", "commit.gpgSign=false", "-c", "user.name=Human test editor", "-c", "user.email=human@example.invalid"}
		command := exec.Command("git", append(base, args...)...)
		for _, entry := range os.Environ() {
			key, _, _ := strings.Cut(entry, "=")
			if !strings.HasPrefix(strings.ToUpper(key), "GIT_") {
				command.Env = append(command.Env, entry)
			}
		}
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("human Git edit: %v: %s", err, output)
		}
	}
}

func TestHumanScopeEditVisiblyBlocksMonitorForwardProgress(t *testing.T) {
	for _, verification := range []string{"pending", "passed"} {
		t.Run(verification, func(t *testing.T) {
			path, cfg := fixture(t, true)
			store, err := core.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			apply(t, store, core.Request{Action: "task.claim", ActorID: "worker-a", TaskID: "DEMO-0001", Role: "implementer", SessionID: "original-implementation"})
			apply(t, store, core.Request{Action: "task.submit", ActorID: "worker-a", TaskID: "DEMO-0001", Evidence: []core.Evidence{{Summary: "Original scope implemented"}}})
			if verification == "passed" {
				apply(t, store, core.Request{Action: "task.claim", ActorID: "worker-b", TaskID: "DEMO-0001", Role: "verifier", SessionID: "original-verification"})
				apply(t, store, core.Request{Action: "task.verify", ActorID: "worker-b", TaskID: "DEMO-0001", Outcome: "passed", Evidence: []core.Evidence{{Summary: "Original scope independently checked"}}})
			}
			before, err := store.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			commitHumanScope(t, path)
			observed, err := store.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if observed.Revision != before.Revision || observed.AuthorityCommit == before.AuthorityCommit || len(observed.TaskProblems["DEMO-0001"]) == 0 {
				t.Fatal("human edit fixture did not retain revision and expose stale submission")
			}
			var output bytes.Buffer
			cfg.Output = &output
			if verification == "passed" {
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				defer cancel()
				if err = Run(ctx, cfg, false); err != nil {
					t.Fatal(err)
				}
			} else {
				runOnce(t, cfg)
			}
			after, err := store.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if after.AuthorityCommit != observed.AuthorityCommit || after.Tasks["DEMO-0001"].State != "waiting" || len(sessionFiles(t, path)) != 0 {
				t.Fatal("monitor dispatched or completed stale human-edited content")
			}
			if strings.Count(output.String(), ": blocked:") != 1 || !strings.Contains(output.String(), "content changed after submission") || strings.Contains(output.String(), ": complete") {
				t.Fatalf("monitor lost, repeated or contradicted the blocked diagnostic: %s", output.String())
			}
		})
	}
}
func TestQuestionRequiresAnswerAndResumesSameSession(t *testing.T) {
	p, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "question"
	runOnce(t, cfg)
	before := taskState(t, p)
	if before.State != "paused" || !strings.HasPrefix(before.WaitReason, "Question:") {
		t.Fatalf("question lost: %+v", before)
	}
	runOnce(t, cfg)
	if sessionFiles(t, p)[0].Attempt != 1 {
		t.Fatal("question auto-resumed without answer")
	}
	s, err := core.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, s, core.Request{Action: "task.resume", ActorID: "worker-a", TaskID: "DEMO-0001", Reason: "operator chose blue"})
	s.Close()
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "submit"
	cfg.Commands[0].ResumeArgs = []string{"-test.run=^TestWorkerHelper$"}
	runOnce(t, cfg)
	after := taskState(t, p)
	if after.State != "done" || after.SessionID != before.SessionID {
		t.Fatalf("session not resumed: %+v", after)
	}
	sessions := sessionFiles(t, p)
	if len(sessions) != 1 || sessions[0].Attempt != 2 {
		t.Fatalf("resume record lost: %+v", sessions)
	}
}
func TestTimedWaitAutomaticallyResumes(t *testing.T) {
	p, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "retry"
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = filepath.Join(cfg.Commands[0].Directory, "retry-marker")
	runOnce(t, cfg)
	if task := taskState(t, p); task.State != "done" {
		t.Fatalf("timed wait did not resume: %+v", task)
	}
	if sessionFiles(t, p)[0].Attempt != 2 {
		t.Fatal("resume attempt not persisted")
	}
}

func TestRenamedCommandRetainsSessionAndRecoveryBudgetAcrossRestart(t *testing.T) {
	p, cfg := fixture(t, false)
	one := 1
	cfg.MaxRecoveries = &one
	// The retry must remain in the future through committed Git publication and
	// the first monitor's final scheduling pass, so restart owns the retry.
	cfg.RecoveryDelaySeconds = 5
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "stall"
	runOnce(t, cfg)
	before := taskState(t, p)
	if before.State != "waiting" || before.RetryAt == "" {
		t.Fatalf("process failure did not retain a timed recovery: %+v", before)
	}
	due, err := time.Parse(time.RFC3339Nano, before.RetryAt)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(due) + time.Millisecond)
	cfg.Commands[0].Name = "renamed-worker"
	runOnce(t, cfg)
	after := taskState(t, p)
	if after.State != "paused" || after.RetryAt != "" || after.SessionID != before.SessionID {
		t.Fatalf("rename reset session or recovery budget: %+v", after)
	}
	sessions := sessionFiles(t, p)
	if len(sessions) != 1 || sessions[0].Attempt != 2 || sessions[0].CommandName != "renamed-worker" {
		t.Fatalf("retained attempt not continued after rename: %+v", sessions)
	}
	runOnce(t, cfg)
	if sessions = sessionFiles(t, p); len(sessions) != 1 || sessions[0].Attempt != 2 {
		t.Fatalf("exhausted recovery was redispatched: %+v", sessions)
	}
}

func TestRenamedCommandExplicitResumeRetainsQuestionSession(t *testing.T) {
	p, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "question"
	runOnce(t, cfg)
	before := taskState(t, p)
	s, err := core.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, s, core.Request{Action: "task.note", ActorID: "operator", TaskID: "DEMO-0001", Reason: "Use blue"})
	apply(t, s, core.Request{Action: "task.resume", ActorID: "worker-a", TaskID: "DEMO-0001"})
	s.Close()
	cfg.Commands[0].Name = "renamed-worker"
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "submit"
	runOnce(t, cfg)
	after := taskState(t, p)
	if after.State != "done" || after.SessionID != before.SessionID {
		t.Fatalf("renamed command did not adopt the resumed claim: %+v", after)
	}
	if sessions := sessionFiles(t, p); len(sessions) != 1 || sessions[0].Attempt != 2 {
		t.Fatalf("question continuation replaced the retained session: %+v", sessions)
	}
}

func TestRetainedSessionRejectsChangedCommandExecutionPaths(t *testing.T) {
	for _, changed := range []string{"directory", "executable"} {
		t.Run(changed, func(t *testing.T) {
			p, cfg := fixture(t, false)
			cfg.Commands[0].Env["APLEC_TEST_MODE"] = "question"
			runOnce(t, cfg)
			s, err := core.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			apply(t, s, core.Request{Action: "task.resume", ActorID: "worker-a", TaskID: "DEMO-0001"})
			s.Close()
			before := taskState(t, p)
			cfg.Commands[0].Name = "renamed-worker"
			cfg.Commands[0].Env["APLEC_TEST_MODE"] = "submit"
			if changed == "directory" {
				cfg.Commands[0].Directory = t.TempDir()
			} else {
				// A valid executable path with a different spelling must not silently
				// replace the retained command's execution authority.
				path := filepath.Join(t.TempDir(), "different-worker.exe")
				if err = os.Link(cfg.Commands[0].Executable, path); err != nil {
					t.Fatal(err)
				}
				cfg.Commands[0].Executable = path
			}
			err = Run(context.Background(), cfg, true)
			if err == nil || !strings.Contains(err.Error(), "retained session") {
				t.Fatalf("changed %s did not fail with actionable retained-session error: %v", changed, err)
			}
			after := taskState(t, p)
			if after.State != before.State || after.Claim == nil || *after.Claim != *before.Claim {
				t.Fatalf("incompatible command changed the resumed claim: %+v", after)
			}
			if sessions := sessionFiles(t, p); len(sessions) != 1 || sessions[0].Attempt != 1 {
				t.Fatalf("incompatible command launched or replaced retained metadata: %+v", sessions)
			}
		})
	}
}

func TestRetainedSessionMissingOrForeignRecordsFailBeforeLaunch(t *testing.T) {
	for _, changed := range []string{"missing", "task", "project", "actor", "role"} {
		t.Run(changed, func(t *testing.T) {
			p, cfg := fixture(t, false)
			cfg.Commands[0].Env["APLEC_TEST_MODE"] = "question"
			runOnce(t, cfg)
			s, err := core.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			apply(t, s, core.Request{Action: "task.resume", ActorID: "worker-a", TaskID: "DEMO-0001"})
			s.Close()
			before := taskState(t, p)
			retained := sessionFiles(t, p)[0]
			recordPath := filepath.Join(p+".runtime", retained.SessionID+".session.json")
			switch changed {
			case "missing":
				err = os.Remove(recordPath)
			case "task":
				retained.TaskID = "OTHER"
			case "project":
				retained.ProjectID = "OTHER"
			case "actor":
				retained.ActorID = "worker-b"
			case "role":
				retained.Role = "verifier"
			}
			if err != nil {
				t.Fatal(err)
			}
			if changed != "missing" {
				if err = atomicJSON(recordPath, retained); err != nil {
					t.Fatal(err)
				}
			}
			cfg.Commands[0].Name = "renamed-worker"
			cfg.Commands[0].Env["APLEC_TEST_MODE"] = "submit"
			err = Run(context.Background(), cfg, true)
			if err == nil || !strings.Contains(err.Error(), "retained session") {
				t.Fatalf("%s runtime identity did not fail closed: %v", changed, err)
			}
			after := taskState(t, p)
			if after.Claim == nil || *after.Claim != *before.Claim || after.Submitted {
				t.Fatalf("invalid runtime record replaced or completed claim: %+v", after)
			}
			logs, err := filepath.Glob(filepath.Join(p+".runtime", "*.log"))
			if err != nil || len(logs) != 1 {
				t.Fatalf("invalid runtime identity launched another attempt: %v %v", logs, err)
			}
		})
	}
}
func TestStoreAndDirectoryLocks(t *testing.T) {
	p, cfg := fixture(t, false)
	lock, err := acquireLock(filepath.Join(cfg.Commands[0].Directory, ".aplec-worker.lock"))
	if err != nil {
		t.Fatal(err)
	}
	runOnce(t, cfg)
	if taskState(t, p).State != "ready" {
		t.Fatal("directory lock was ignored")
	}
	lock.Close()
	if err = os.MkdirAll(p+".runtime", 0700); err != nil {
		t.Fatal(err)
	}
	lock, err = acquireLock(filepath.Join(p+".runtime", "monitor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = Run(context.Background(), cfg, true); err == nil {
		t.Fatal("second monitor acquired same store")
	}
}
func TestKnownLiveWorkerAdoptedWithoutDuplicate(t *testing.T) {
	p, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "block"
	marker := filepath.Join(cfg.Commands[0].Directory, "started")
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = marker
	if err := validate(&cfg); err != nil {
		t.Fatal(err)
	}
	stores, err := openStores(cfg)
	if err != nil {
		t.Fatal(err)
	}
	st := stores[0]
	snap, _ := st.store.Snapshot()
	dirLock, err := acquireLock(filepath.Join(cfg.Commands[0].Directory, ".aplec-worker.lock"))
	if err != nil {
		t.Fatal(err)
	}
	// Start a real subprocess, then relinquish only the monitor handles to model a crash.
	w, err := launch(context.Background(), cfg, st, snap, snap.Tasks["DEMO-0001"], cfg.Commands[0], "task.claim", dirLock)
	if err != nil || w == nil {
		t.Fatalf("launch: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, e := os.Stat(marker); e == nil {
			break
		}
		if time.Now().After(deadline) {
			w.command.Process.Kill()
			<-w.done
			t.Fatal("worker did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	w.directoryLock.Close()
	st.lock.Close()
	st.store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err = Run(ctx, cfg, true); err != nil {
		t.Fatal(err)
	}
	if taskState(t, p).Claim == nil || sessionFiles(t, p)[0].PID != w.command.Process.Pid {
		t.Fatal("live worker duplicated or displaced")
	}
	w.command.Process.Kill()
	<-w.done
	_ = w.tree.stop()
	w.log.Close()
	runOnce(t, cfg)
	if task := taskState(t, p); task.State != "paused" || task.Claim != nil {
		t.Fatalf("dead adopted worker not recovered: %+v", task)
	}
}
func TestCancellationReleasesClaimWithRecovery(t *testing.T) {
	p, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "block"
	marker := filepath.Join(cfg.Commands[0].Directory, "started")
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = marker
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, false) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("worker did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation stranded worker")
	}
	if task := taskState(t, p); task.Claim != nil || task.State != "paused" {
		t.Fatalf("cancellation lost recovery: %+v", task)
	}
}

func TestCancellationReportsCleanupFailureAndRetainsUncertainty(t *testing.T) {
	p, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "block"
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = filepath.Join(cfg.Commands[0].Directory, "started")
	configPath := filepath.Join(cfg.Commands[0].Directory, "cleanup-config.json")
	if err := atomicJSON(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	monitor := exec.CommandContext(ctx, executable, "-test.run=^TestCleanupFailureMonitorProcess$")
	monitor.Env = environment(map[string]string{"APLEC_TEST_CLEANUP_CONFIG": configPath})
	output, err := monitor.CombinedOutput()
	if err != nil {
		t.Fatalf("cleanup failure was not reported by monitor: %v\n%s", err, output)
	}
	before := taskState(t, p)
	sessions := sessionFiles(t, p)
	if before.State != "ongoing" || before.Claim == nil || len(sessions) != 1 || sessions[0].Status != "uncertain" || !strings.Contains(sessions[0].Detail, "injected process accounting failure") {
		t.Fatalf("uncertain cleanup was reconciled as successful: task=%+v sessions=%+v", before, sessions)
	}
	runOnce(t, cfg)
	after := taskState(t, p)
	if after.Claim == nil || *after.Claim != *before.Claim || sessionFiles(t, p)[0].Attempt != 1 {
		t.Fatalf("uncertain work was released or redispatched: %+v", after)
	}
}
func TestExplicitPathsRequired(t *testing.T) {
	_, cfg := fixture(t, false)
	cfg.Commands[0].Directory = "from-imported-provenance"
	if err := Run(context.Background(), cfg, true); err == nil {
		t.Fatal("relative execution directory accepted")
	}
}

func TestDescendantsCannotOutliveWorker(t *testing.T) {
	for _, mode := range []string{"tree-exit", "tree-cancel"} {
		t.Run(mode, func(t *testing.T) {
			p, cfg := fixture(t, false)
			marker := filepath.Join(cfg.Commands[0].Directory, "descendant-writes")
			cfg.Commands[0].Env["APLEC_TEST_MODE"] = mode
			cfg.Commands[0].Env["APLEC_TEST_MARKER"] = marker
			if mode == "tree-exit" {
				runOnce(t, cfg)
			} else {
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() { done <- Run(ctx, cfg, false) }()
				deadline := time.Now().Add(5 * time.Second)
				for {
					if st, e := os.Stat(marker); e == nil && st.Size() > 0 {
						break
					}
					if time.Now().After(deadline) {
						cancel()
						<-done
						t.Fatal("descendant did not start")
					}
					time.Sleep(10 * time.Millisecond)
				}
				cancel()
				if e := <-done; e != nil {
					t.Fatal(e)
				}
			}
			st, e := os.Stat(marker)
			if e != nil {
				t.Fatal(e)
			}
			size := st.Size()
			time.Sleep(150 * time.Millisecond)
			st, e = os.Stat(marker)
			if e != nil {
				t.Fatal(e)
			}
			if st.Size() != size {
				t.Fatal("descendant continued writing after directory lock release")
			}
			if taskState(t, p).Claim != nil {
				t.Fatal("claim stranded after process tree stopped")
			}
		})
	}
}

func TestAuditedRecoveryRequiresSupervisorAndExplicitResume(t *testing.T) {
	p, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "stall"
	runOnce(t, cfg)
	sessions := sessionFiles(t, p)
	session := sessions[0]
	session.Status = "uncertain"
	raw, e := json.Marshal(session)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(p+".runtime", session.SessionID+".session.json"), raw, 0600); e != nil {
		t.Fatal(e)
	}
	if e = Recover(context.Background(), cfg, session.SessionID, "worker-a", "inspect stopped worker"); e == nil {
		t.Fatal("agent self-granted recovery authority")
	}
	recoveryCfg := cfg
	recoveryCfg.Commands = append([]Command(nil), cfg.Commands...)
	recoveryCfg.Commands[0].Executable = filepath.Join(t.TempDir(), "removed-agent.exe")
	if e = Recover(context.Background(), recoveryCfg, session.SessionID, "operator", "confirmed process stopped"); e != nil {
		t.Fatal(e)
	}
	if sessionFiles(t, p)[0].Status != "recovered" {
		t.Fatal("uncertainty not resolved")
	}
	task := taskState(t, p)
	if task.State != "paused" {
		t.Fatal("recovery launched work")
	}
	found := false
	for _, e := range task.History {
		if e.ActorID == "operator" && strings.Contains(e.Reason, "resolved retained session") {
			found = true
		}
	}
	if !found {
		t.Fatal("Supervisor recovery not audited")
	}
	s, e := core.Open(p)
	if e != nil {
		t.Fatal(e)
	}
	apply(t, s, core.Request{Action: "task.resume", ActorID: "worker-a", TaskID: "DEMO-0001"})
	s.Close()
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "submit"
	runOnce(t, cfg)
	if taskState(t, p).State != "done" {
		t.Fatal("recovered session could not resume")
	}
}

func TestVerifierPauseAndExplicitResumeLaunchesSameSession(t *testing.T) {
	for _, reasonMode := range []string{"question", "blocked"} {
		t.Run(reasonMode, func(t *testing.T) {
			p, cfg := fixture(t, true)
			cfg.Commands[1].Env["APLEC_TEST_MODE"] = reasonMode
			runOnce(t, cfg)
			paused := taskState(t, p)
			if paused.State != "paused" || !paused.Submitted || paused.Verification != "pending" {
				t.Fatalf("verifier wait not preserved: %+v", paused)
			}
			oldSession := paused.Sessions["worker-b"]
			if oldSession == "" {
				t.Fatal("verifier session lost")
			}
			runOnce(t, cfg)
			for _, session := range sessionFiles(t, p) {
				if session.Role == "verifier" && session.Attempt != 1 {
					t.Fatal("verifier wait auto-resumed without answer")
				}
			}
			s, err := core.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			apply(t, s, core.Request{Action: "task.note", ActorID: "operator", TaskID: "DEMO-0001", Reason: "answered or cleared blocker"})
			apply(t, s, core.Request{Action: "task.resume", ActorID: "worker-b", TaskID: "DEMO-0001", Role: "verifier"})
			s.Close()
			cfg.Commands[1].Env["APLEC_TEST_MODE"] = "verify"
			runOnce(t, cfg)
			finished := taskState(t, p)
			if finished.State != "done" || finished.Verification != "passed" || finished.Sessions["worker-b"] != oldSession {
				t.Fatalf("same-session verifier did not finish: %+v", finished)
			}
		})
	}
}
