package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mnohe/aplec/internal/core"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type cancelOnWrite struct{ cancel context.CancelFunc }

const (
	fixtureStartWatchdog = 90 * time.Second
	fixtureStopWatchdog  = 60 * time.Second
	fixtureWorkerHold    = 3 * time.Minute
)

type testProcessIdentity struct {
	PID      int
	Identity string
}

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
	cfg.SessionStarted = func(_ context.Context, session Session) func(Session) {
		// Run invokes this only after physical start, process identity capture,
		// and publication of the running sidecar. Startup is not cleanup time.
		if session.PID <= 0 || session.ProcessIdentity == "" {
			t.Fatal("cleanup fixture did not acquire an identified running process")
		}
		if err := atomicJSON(os.Getenv("APLEC_TEST_CLEANUP_READY"), testProcessIdentity{PID: session.PID, Identity: session.ProcessIdentity}); err != nil {
			t.Fatal(err)
		}
		return nil
	}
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
		if path := os.Getenv("APLEC_TEST_DESCENDANT_IDENTITY"); path != "" {
			pid := os.Getpid()
			if err := atomicJSON(path, testProcessIdentity{PID: pid, Identity: processIdentity(pid)}); err != nil {
				t.Fatal(err)
			}
		}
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
	if task.Claim == nil || task.Claim.SessionID != wc.SessionID || task.Claim.ExecutionKey != wc.ExecutionKey || task.Claim.Role != wc.Role {
		t.Fatal("worker launched without its atomic claim")
	}
	req := core.Request{OperationID: id(), ExecutionKey: wc.ExecutionKey, TaskID: task.ID, ExpectedClaim: wc.Task.Claim.OperationID}
	switch os.Getenv("APLEC_TEST_MODE") {
	case "correction":
		artifact := os.Getenv("APLEC_TEST_ARTIFACT")
		corrected := os.Getenv("APLEC_TEST_CORRECTED")
		if wc.Role == "implementer" {
			content := []byte("S1: unchecked result")
			if _, err := os.Stat(corrected); err == nil {
				content = []byte("S2: checked result")
			}
			if err := os.WriteFile(artifact, content, 0600); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(content)
			req.Action, req.Output = "task.submit", &core.OutputReference{Kind: "sha256", Value: hex.EncodeToString(sum[:])}
			req.Evidence = []core.Evidence{{Summary: string(content), Reference: artifact}}
		} else {
			content, err := os.ReadFile(artifact)
			if err != nil {
				t.Fatal(err)
			}
			req.Action, req.Outcome = "task.verify", "passed"
			if string(content) == "S1: unchecked result" {
				req.Outcome = "failed"
				if err := os.WriteFile(corrected, []byte("correct S1"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			req.Evidence = []core.Evidence{{Summary: "Observed " + string(content), Reference: artifact}}
		}
	case "controlled":
		if err = os.WriteFile(os.Getenv("APLEC_TEST_MARKER"), []byte(wc.SessionID), 0600); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(60 * time.Second)
		for {
			if _, e := os.Stat(os.Getenv("APLEC_TEST_RELEASE")); e == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("controlled worker was not released")
			}
			time.Sleep(10 * time.Millisecond)
		}
		req.Action = "task.submit"
		req.Evidence = []core.Evidence{{Summary: "controlled worker completed"}}
	case "step":
		if task.CurrentStep == 0 {
			step := 1
			req.Action = "task.step"
			req.Step = &step
		} else {
			req.Action = "task.submit"
			req.Evidence = []core.Evidence{{Summary: "resource step completed"}}
		}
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
		deadline := time.Now().Add(fixtureStartWatchdog)
		for {
			if st, e := os.Stat(marker); e == nil && st.Size() > 0 {
				break
			}
			if time.Now().After(deadline) {
				// The helper directly owns this handle. Clean it up if it
				// never reached the point where containment can be tested.
				_ = child.Process.Kill()
				_ = child.Wait()
				t.Fatal("descendant did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if os.Getenv("APLEC_TEST_MODE") == "tree-cancel" {
			time.Sleep(fixtureWorkerHold)
		}
		return
	case "stall":
		return
	case "block", "cancel-hold", "dependency-hold":
		if err = os.WriteFile(os.Getenv("APLEC_TEST_MARKER"), []byte(wc.SessionID), 0600); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("APLEC_TEST_MODE") == "dependency-hold" {
			time.Sleep(15 * time.Minute)
		} else if os.Getenv("APLEC_TEST_MODE") == "cancel-hold" {
			time.Sleep(fixtureWorkerHold)
		} else {
			time.Sleep(30 * time.Second)
		}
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

func answerQuestion(t *testing.T, s *core.Store, taskID string) {
	t.Helper()
	snapshot, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	task := snapshot.Tasks[taskID]
	if task.WaitGate == nil || task.WaitGate.Kind != "question" {
		return
	}
	apply(t, s, core.Request{Action: "task.answer", ExecutionKey: "operator", TaskID: taskID, GateID: task.WaitGate.ID, Reason: "Operator answered the recorded question", ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit})
}
func fixture(t *testing.T, verify bool) (string, Config) { return productFixture(t, verify, "DEMO") }
func productFixture(t *testing.T, verify bool, product string) (string, Config) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "store.git")
	s, err := core.OpenProduct(p, product)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	apply(t, s, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{ID: product + "-000001", Project: "DEMO", Title: "Exercise worker", Scope: "disposable work", Steps: []string{"implement"}, AcceptanceCriteria: []string{"checked"}}})
	apply(t, s, core.Request{Action: "task.planned", ExecutionKey: "operator", TaskID: product + "-000001"})
	if product != "" {
		apply(t, s, core.Request{Action: "queue.add", ExecutionKey: "operator", TaskID: product + "-000001"})
	}
	if verify {
		snap, _ := s.Snapshot()
		apply(t, s, core.Request{Action: "policy.set", ExecutionKey: "operator", ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, Policy: &core.Policy{Verification: core.Bool(true)}, AgentCLIs: []string{"cli-a", "cli-b"}})
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	zero := 0
	cfg := Config{Stores: []string{p}, MaxWorkers: 2, Interval: 10 * time.Millisecond, MaxRecoveries: &zero, Commands: []Command{{Name: "cli-a", Store: p, Project: "DEMO", ExecutionKey: "worker-a", Role: "implementer", Executable: executable, Directory: dir, Args: []string{"-test.run=^TestWorkerHelper$"}, Env: map[string]string{"APLEC_TEST_WORKER": "1", "APLEC_TEST_MODE": "submit"}}}}
	if verify {
		cfg.Commands = append(cfg.Commands, Command{Name: "cli-b", Store: p, Project: "DEMO", ExecutionKey: "worker-b", Role: "verifier", Executable: executable, Directory: dir, Args: []string{"-test.run=^TestWorkerHelper$"}, Env: map[string]string{"APLEC_TEST_WORKER": "1", "APLEC_TEST_MODE": "verify"}})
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
	return snap.Tasks["DEMO-000001"]
}
func runOnce(t *testing.T, c Config) {
	t.Helper()
	// The native implementation and verification fixtures create several Git
	// commits and subprocesses while the other packages run tests in parallel.
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if err := Run(ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("monitor did not drain: %v", err)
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
	if task.State != "waiting" || task.Submitted || task.Claim != nil {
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
	if len(sessions) != 2 || sessions[0].ExecutionKey == sessions[1].ExecutionKey || sessions[0].SessionID == sessions[1].SessionID {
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
	record := filepath.Join("tasks", "DEMO-000001.adoc")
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
			implementation := apply(t, store, core.Request{Action: "task.claim", ExecutionKey: "worker-a", TaskID: "DEMO-000001", Role: "implementer", SessionID: "original-implementation"})
			apply(t, store, core.Request{Action: "task.submit", ExecutionKey: "worker-a", TaskID: "DEMO-000001", ExpectedClaim: implementation.OperationID, Evidence: []core.Evidence{{Summary: "Original scope implemented"}}})
			apply(t, store, core.Request{Action: "task.settle", TaskID: "DEMO-000001", ExpectedClaim: implementation.OperationID, Reason: "Synthetic implementation has no running process"})
			if verification == "passed" {
				verifier := apply(t, store, core.Request{Action: "task.claim", ExecutionKey: "worker-b", TaskID: "DEMO-000001", Role: "verifier", SessionID: "original-verification"})
				apply(t, store, core.Request{Action: "task.verify", ExecutionKey: "worker-b", TaskID: "DEMO-000001", ExpectedClaim: verifier.OperationID, Outcome: "passed", Evidence: []core.Evidence{{Summary: "Original scope independently checked"}}})
				apply(t, store, core.Request{Action: "task.settle", TaskID: "DEMO-000001", ExpectedClaim: verifier.OperationID, Reason: "Synthetic verifier has no running process"})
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
			if observed.Revision != before.Revision || observed.AuthorityCommit == before.AuthorityCommit || len(observed.TaskProblems["DEMO-000001"]) == 0 {
				t.Fatal("human edit fixture did not retain revision and expose stale submission")
			}
			var output bytes.Buffer
			cfg.Output = &output
			if verification == "passed" {
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
				defer cancel()
				scans := 0
				cfg.ScanCompleted = func() error {
					scans++
					if scans == 2 {
						cancel()
					}
					return nil
				}
				if err = Run(ctx, cfg, false); err != nil {
					t.Fatal(err)
				}
				if scans < 2 {
					t.Fatalf("monitor did not complete two stale-scope observations: %d (%v)", scans, ctx.Err())
				}
			} else {
				runOnce(t, cfg)
			}
			after, err := store.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if task := after.Tasks["DEMO-000001"]; task.State != "waiting" || task.WaitGate == nil || task.WaitGate.Kind != "question" || len(after.TaskProblems[task.ID]) == 0 || len(sessionFiles(t, path)) != 0 {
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
	if before.State != "waiting" || before.WaitGate == nil || before.WaitGate.Kind != "question" {
		t.Fatalf("question lost: %+v", before)
	}
	runOnce(t, cfg)
	previous := sessionFiles(t, p)[0]
	if previous.Attempt != 1 {
		t.Fatal("question auto-resumed without answer")
	}
	// A stopped worker may have a runtime sidecar from before the operation
	// protocol was introduced. A fresh exact claim upgrades that session.
	var oldContext WorkerContext
	if err := readOperationJSON(previous.ContextPath, &oldContext); err != nil {
		t.Fatal(err)
	}
	previous.OperationProtocol = 0
	oldContext.OperationProtocol = 0
	if err := save(&storeRun{stateDir: p + ".runtime"}, &previous); err != nil {
		t.Fatal(err)
	}
	if err := atomicJSON(previous.ContextPath, oldContext); err != nil {
		t.Fatal(err)
	}
	s, err := core.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	answerQuestion(t, s, "DEMO-000001")
	apply(t, s, core.Request{Action: "task.resume", ExecutionKey: cfg.Commands[0].Name, TaskID: "DEMO-000001", Reason: "operator chose blue"})
	s.Close()
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "submit"
	cfg.Commands[0].ResumeArgs = []string{"-test.run=^TestWorkerHelper$"}
	runOnce(t, cfg)
	after := taskState(t, p)
	if after.State != "done" || after.SessionID != before.SessionID {
		t.Fatalf("session not resumed: %+v", after)
	}
	sessions := sessionFiles(t, p)
	if len(sessions) != 1 || sessions[0].Attempt != 2 || sessions[0].SessionID != previous.SessionID ||
		sessions[0].ClaimOperationID == previous.ClaimOperationID || sessions[0].OperationProtocol != resourceOperationProtocol {
		t.Fatalf("resume record lost: %+v", sessions)
	}
	var resumedContext WorkerContext
	if err := readOperationJSON(sessions[0].ContextPath, &resumedContext); err != nil {
		t.Fatal(err)
	}
	if resumedContext.OperationProtocol != sessions[0].OperationProtocol || resumedContext.claimOperation() != sessions[0].ClaimOperationID {
		t.Fatal("resumed session and context disagree on the current operation protocol or claim")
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

func TestSameChannelRetainsSessionAndRecoveryBudgetAcrossRestart(t *testing.T) {
	p, cfg := fixture(t, false)
	one := 1
	cfg.MaxRecoveries = &one
	cfg.RecoveryDelaySeconds = 5
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "stall"
	// End the first monitor after actual stopped-process reconciliation. The
	// recorded retry may already be due after Git publication; admission must
	// drain before it can consume the retained recovery in this incarnation.
	var drained atomic.Bool
	cfg.DrainRequested = drained.Load
	cfg.StopRequested = func() (bool, bool) { return drained.Load(), false }
	cfg.SessionStarted = func(context.Context, Session) func(Session) {
		return func(session Session) {
			if session.Status != "exited" || processAlive(session.PID) {
				t.Error("recovery drain preceded confirmed process cleanup")
			}
			drained.Store(true)
		}
	}
	runOnce(t, cfg)
	if !drained.Load() {
		t.Fatal("first monitor never observed stopped-session reconciliation")
	}
	cfg.DrainRequested, cfg.StopRequested, cfg.SessionStarted = nil, nil, nil
	before := taskState(t, p)
	if before.State != "waiting" || before.RetryAt == "" {
		t.Fatalf("process failure did not retain a timed recovery: %+v", before)
	}
	due, err := time.Parse(time.RFC3339Nano, before.RetryAt)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(due) + time.Millisecond)
	runOnce(t, cfg)
	after := taskState(t, p)
	if after.State != "waiting" || after.RetryAt != "" || after.SessionID != before.SessionID {
		t.Fatalf("restart reset session or recovery budget: %+v", after)
	}
	sessions := sessionFiles(t, p)
	if len(sessions) != 1 || sessions[0].Attempt != 2 || sessions[0].CommandName != cfg.Commands[0].Name {
		t.Fatalf("retained attempt not continued after restart: %+v", sessions)
	}
	// A different command name is a different execution channel. It cannot
	// reset the exhausted budget or manufacture a new native conversation.
	cfg.Commands[0].Name = "different-channel"
	runOnce(t, cfg)
	if sessions = sessionFiles(t, p); len(sessions) != 1 || sessions[0].Attempt != 2 || sessions[0].SessionID != before.SessionID {
		t.Fatalf("another channel reset exhausted recovery: %+v", sessions)
	}
}

func TestDifferentChannelCannotAdoptExplicitResume(t *testing.T) {
	p, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "question"
	runOnce(t, cfg)
	before := taskState(t, p)
	s, err := core.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, s, core.Request{Action: "task.note", ExecutionKey: "operator", TaskID: "DEMO-000001", Reason: "Use blue"})
	answerQuestion(t, s, "DEMO-000001")
	apply(t, s, core.Request{Action: "task.resume", ExecutionKey: cfg.Commands[0].Name, TaskID: "DEMO-000001"})
	s.Close()
	resumed := taskState(t, p)
	originalChannel := cfg.Commands[0].Name
	cfg.Commands[0].Name = "different-channel"
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "submit"
	runOnce(t, cfg)
	refused := taskState(t, p)
	if !reflect.DeepEqual(refused.Claim, resumed.Claim) || refused.Submitted || refused.SessionID != before.SessionID {
		t.Fatalf("another channel changed the original resumed claim: %+v", refused)
	}
	if sessions := sessionFiles(t, p); len(sessions) != 1 || sessions[0].Attempt != 1 || sessions[0].SessionID != before.SessionID {
		t.Fatalf("another channel launched or replaced the retained session: %+v", sessions)
	}
	cfg.Commands[0].Name = originalChannel
	runOnce(t, cfg)
	after := taskState(t, p)
	if after.State != "done" || after.SessionID != before.SessionID {
		t.Fatalf("original channel did not adopt the resumed claim: %+v", after)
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
			answerQuestion(t, s, "DEMO-000001")
			apply(t, s, core.Request{Action: "task.resume", ExecutionKey: cfg.Commands[0].Name, TaskID: "DEMO-000001"})
			s.Close()
			before := taskState(t, p)
			cfg.Commands[0].Env["APLEC_TEST_MODE"] = "submit"
			if changed == "directory" {
				cfg.Commands[0].Directory = t.TempDir()
			} else {
				// A valid executable path with a different spelling must not silently
				// replace the retained command's execution authority.
				path := filepath.Join(t.TempDir(), "different-worker.exe")
				copyTestExecutable(t, cfg.Commands[0].Executable, path)
				cfg.Commands[0].Executable = path
			}
			err = Run(context.Background(), cfg, true)
			if err == nil || !strings.Contains(err.Error(), "retained session") {
				t.Fatalf("changed %s did not fail with actionable retained-session error: %v", changed, err)
			}
			after := taskState(t, p)
			if after.State != before.State || after.Claim == nil || !reflect.DeepEqual(after.Claim, before.Claim) {
				t.Fatalf("incompatible command changed the resumed claim: %+v", after)
			}
			if sessions := sessionFiles(t, p); len(sessions) != 1 || sessions[0].Attempt != 1 {
				t.Fatalf("incompatible command launched or replaced retained metadata: %+v", sessions)
			}
		})
	}
}

func copyTestExecutable(t *testing.T, source, target string) {
	t.Helper()
	input, e := os.Open(source)
	if e != nil {
		t.Fatal(e)
	}
	defer input.Close()
	output, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	if e != nil {
		t.Fatal(e)
	}
	_, copyErr := io.Copy(output, input)
	closeErr := output.Close()
	if copyErr != nil {
		t.Fatal(copyErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
}

func TestRetainedSessionMissingOrForeignRecordsFailBeforeLaunch(t *testing.T) {
	for _, changed := range []string{"missing", "store", "task", "actor", "role"} {
		t.Run(changed, func(t *testing.T) {
			p, cfg := fixture(t, false)
			cfg.Commands[0].Env["APLEC_TEST_MODE"] = "question"
			runOnce(t, cfg)
			s, err := core.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			answerQuestion(t, s, "DEMO-000001")
			apply(t, s, core.Request{Action: "task.resume", ExecutionKey: cfg.Commands[0].Name, TaskID: "DEMO-000001"})
			s.Close()
			before := taskState(t, p)
			beforeAuthority, err := core.ReadSnapshot(p)
			if err != nil {
				t.Fatal(err)
			}
			retained := sessionFiles(t, p)[0]
			originalLog, err := os.ReadFile(retained.LogPath)
			if err != nil {
				t.Fatal(err)
			}
			recordPath := filepath.Join(p+".runtime", retained.SessionID+".session.json")
			switch changed {
			case "missing":
				err = os.Remove(recordPath)
			case "task":
				retained.TaskID = "OTHER"
			case "store":
				retained.StoreID = "OTHER"
			case "actor":
				retained.ExecutionKey = "worker-b"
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
			cfg.Commands[0].Env["APLEC_TEST_MODE"] = "submit"
			err = Run(context.Background(), cfg, true)
			if changed == "missing" {
				// Missing host-local custody can belong to another host. A clean
				// scan may leave it unresolved; it must never take it over.
				if err != nil && !strings.Contains(err.Error(), "session") {
					t.Fatalf("missing custody returned an unrelated diagnostic: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "session") {
				t.Fatalf("%s runtime identity did not fail closed: %v", changed, err)
			}
			after := taskState(t, p)
			if after.Claim == nil || !reflect.DeepEqual(after.Claim, before.Claim) || after.Submitted || after.Outcome != before.Outcome || !reflect.DeepEqual(after.Output, before.Output) || !reflect.DeepEqual(after.Evidence, before.Evidence) {
				t.Fatalf("invalid runtime record replaced or completed claim: %+v", after)
			}
			afterAuthority, err := core.ReadSnapshot(p)
			if err != nil || afterAuthority.Revision != beforeAuthority.Revision || afterAuthority.AuthorityCommit != beforeAuthority.AuthorityCommit {
				t.Fatalf("unresolved runtime custody changed coordination authority: %v", err)
			}
			currentLog, err := os.ReadFile(retained.LogPath)
			if err != nil || !bytes.Equal(originalLog, currentLog) {
				t.Fatalf("unresolved runtime custody executed more worker output: %v", err)
			}
			if changed == "missing" {
				if _, err := os.Stat(recordPath); !os.IsNotExist(err) || len(sessionFiles(t, p)) != 0 {
					t.Fatal("missing runtime custody was replaced or recreated")
				}
			}
			logs, err := filepath.Glob(filepath.Join(p+".runtime", "*.log"))
			if err != nil || len(logs) != 1 {
				t.Fatalf("invalid runtime identity launched another attempt: %v %v", logs, err)
			}
		})
	}
}
func TestRetainedSessionRegeneratesStaleGroupingMetadata(t *testing.T) {
	p, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "question"
	runOnce(t, cfg)
	store, err := core.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	answerQuestion(t, store, "DEMO-000001")
	resumed := apply(t, store, core.Request{Action: "task.resume", ExecutionKey: cfg.Commands[0].Name, TaskID: "DEMO-000001"})
	before, err := store.Snapshot()
	store.Close()
	if err != nil {
		t.Fatal(err)
	}
	original := sessionFiles(t, p)[0]
	if original.StoreID != before.StoreID || original.TaskID != resumed.Task.ID || original.SessionID != resumed.Task.Claim.SessionID || original.ExecutionKey != cfg.Commands[0].Name || original.Role != "implementer" {
		t.Fatal("fixture did not retain the exact original continuation")
	}
	stale := original
	stale.Project = "STALE-GROUPING"
	if stale.Project == before.Tasks[original.TaskID].Project {
		t.Fatal("fixture grouping metadata is not stale")
	}
	recordPath := filepath.Join(p+".runtime", original.SessionID+".session.json")
	if err := atomicJSON(recordPath, stale); err != nil {
		t.Fatal(err)
	}
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "submit"
	runOnce(t, cfg)
	after := taskState(t, p)
	sessions := sessionFiles(t, p)
	if after.Outcome != "done" || after.Claim != nil || !after.Submitted || after.Project != before.Tasks[original.TaskID].Project || len(sessions) != 1 {
		t.Fatalf("stale grouping changed authoritative work or completion: task=%+v sessions=%+v", after, sessions)
	}
	current := sessions[0]
	if current.StoreID != before.StoreID || current.TaskID != original.TaskID || current.SessionID != original.SessionID || current.Role != original.Role || current.ExecutionKey != original.ExecutionKey || current.Directory != original.Directory || current.ClaimOperationID != resumed.Task.Claim.OperationID || current.Attempt != original.Attempt+1 || current.Project != after.Project {
		t.Fatal("resumption changed original execution identity or retained stale grouping")
	}
	var dispatched WorkerContext
	if err := readOperationJSON(current.ContextPath, &dispatched); err != nil {
		t.Fatal(err)
	}
	if dispatched.Store != p || dispatched.StoreID != before.StoreID || dispatched.Task.ID != original.TaskID || dispatched.SessionID != original.SessionID || dispatched.Role != original.Role || dispatched.ExecutionKey != original.ExecutionKey || dispatched.Directory != original.Directory || dispatched.Task.Claim == nil || dispatched.Task.Claim.OperationID != resumed.Task.Claim.OperationID || dispatched.Task.Project != after.Project {
		t.Fatal("actual dispatched context changed custody or trusted stale grouping")
	}
}

func TestStoreAndDirectoryLocks(t *testing.T) {
	p, cfg := fixture(t, false)
	lock, err := acquireLock(filepath.Join(cfg.Commands[0].Directory, ".aplec-worker.lock"))
	if err != nil {
		t.Fatal(err)
	}
	runOnce(t, cfg)
	if task := taskState(t, p); task.State != "waiting" || task.WaitGate == nil || task.WaitGate.Kind != "resource" || !strings.HasPrefix(task.WaitGate.Value, "workspace:") {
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
	w, err := launch(context.Background(), cfg, st, snap, snap.Tasks["DEMO-000001"], cfg.Commands[0], "task.claim", dirLock)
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
	if task := taskState(t, p); task.State != "waiting" || task.Claim != nil {
		t.Fatalf("dead adopted worker not recovered: %+v", task)
	}
}
func TestCancellationReleasesClaimWithRecovery(t *testing.T) {
	p, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "cancel-hold"
	marker := filepath.Join(cfg.Commands[0].Directory, "started")
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = marker
	t.Cleanup(func() { cleanupFailedCancellationFixture(t, p, "") })
	if err := cancelFixtureMonitorAtMarker(cfg, marker); err != nil {
		t.Fatal(err)
	}
	if task := taskState(t, p); task.Claim != nil || task.State != "waiting" {
		t.Fatalf("cancellation lost recovery: %+v", task)
	}
}

func cancelFixtureMonitorAtMarker(cfg Config, marker string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, false) }()
	start := time.NewTimer(fixtureStartWatchdog)
	defer start.Stop()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	var startupErr error
waiting:
	for {
		if info, err := os.Stat(marker); err == nil && info.Size() > 0 {
			break
		}
		select {
		case err := <-done:
			return errors.Join(fmt.Errorf("monitor exited before fixture marker %s", filepath.Base(marker)), err)
		case <-start.C:
			startupErr = fmt.Errorf("fixture did not write marker %s", filepath.Base(marker))
			break waiting
		case <-poll.C:
		}
	}
	cancel()
	stop := time.NewTimer(fixtureStopWatchdog)
	defer stop.Stop()
	select {
	case err := <-done:
		return errors.Join(startupErr, err)
	case <-stop.C:
		return errors.Join(startupErr, fmt.Errorf("monitor did not finish process cleanup after cancellation"))
	}
}

func cleanupFailedCancellationFixture(t *testing.T, storePath, descendantPath string) {
	t.Helper()
	if !t.Failed() {
		return
	}
	stop := func(target testProcessIdentity) {
		if target.PID <= 0 || target.Identity == "" || processIdentity(target.PID) != target.Identity {
			return
		}
		process, err := os.FindProcess(target.PID)
		if err != nil {
			return
		}
		defer process.Release()
		if processIdentity(target.PID) == target.Identity && processAlive(target.PID) {
			if err := process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Logf("stop known fixture process %d: %v", target.PID, err)
			}
		}
	}
	// These markers and sessions live only in this test's TempDir. Never
	// signal an unrecorded PID or one whose OS identity has been recycled.
	if descendantPath != "" {
		var descendant testProcessIdentity
		if data, err := os.ReadFile(descendantPath); err == nil && json.Unmarshal(data, &descendant) == nil {
			stop(descendant)
		}
	}
	paths, _ := filepath.Glob(filepath.Join(storePath+".runtime", "*.session.json"))
	for _, path := range paths {
		var session Session
		if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &session) == nil && session.MonitorPID == os.Getpid() {
			stop(testProcessIdentity{PID: session.PID, Identity: session.ProcessIdentity})
		}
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := filepath.Join(cfg.Commands[0].Directory, "cleanup-ready.json")
	monitor := exec.CommandContext(ctx, executable, "-test.run=^TestCleanupFailureMonitorProcess$")
	monitor.Env = environment(map[string]string{"APLEC_TEST_CLEANUP_CONFIG": configPath, "APLEC_TEST_CLEANUP_READY": ready})
	var output bytes.Buffer
	monitor.Stdout, monitor.Stderr = &output, &output
	if err := monitor.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- monitor.Wait() }()
	joined := false
	defer func() {
		// CommandContext owns this exact monitor process handle; its job owns
		// the worker. Never signal an unrecorded or recycled process identity.
		cancel()
		if !joined {
			select {
			case <-done:
			case <-time.After(fixtureStopWatchdog):
				t.Error("cleanup fixture monitor did not stop after cancellation")
			}
		}
	}()
	startup := time.NewTimer(fixtureStartWatchdog)
	defer startup.Stop()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	readReady := func() bool {
		var started testProcessIdentity
		data, err := os.ReadFile(ready)
		return err == nil && json.Unmarshal(data, &started) == nil && started.PID > 0 && started.Identity != ""
	}
	var monitorErr error
	for !readReady() {
		select {
		case monitorErr = <-done:
			joined = true
			// The child may publish readiness and finish between two polls.
			// Recheck its durable marker before classifying an early exit.
			if !readReady() {
				t.Fatalf("cleanup monitor exited before physical-start readiness: %v\n%s", monitorErr, output.String())
			}
		case <-startup.C:
			t.Fatal("cleanup monitor did not reach physical-start readiness")
		case <-poll.C:
		}
	}
	// Keep the original semantic cleanup bound, starting at observed physical
	// launch rather than before Git, monitor and subprocess startup.
	if !joined {
		select {
		case monitorErr = <-done:
			joined = true
		case <-time.After(10 * time.Second):
			t.Fatal("cleanup monitor did not report uncertainty within 10 seconds after readiness")
		}
	}
	if monitorErr != nil {
		t.Fatalf("cleanup failure was not reported by monitor: %v\n%s", monitorErr, output.String())
	}
	before := taskState(t, p)
	sessions := sessionFiles(t, p)
	if before.State != "ongoing" || before.Claim == nil || len(sessions) != 1 || sessions[0].Status != "uncertain" || !strings.Contains(sessions[0].Detail, "injected process accounting failure") {
		t.Fatalf("uncertain cleanup was reconciled as successful: task=%+v sessions=%+v", before, sessions)
	}
	runOnce(t, cfg)
	after := taskState(t, p)
	if after.Claim == nil || !reflect.DeepEqual(after.Claim, before.Claim) || sessionFiles(t, p)[0].Attempt != 1 {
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
			descendantPath := filepath.Join(cfg.Commands[0].Directory, "descendant-identity.json")
			cfg.Commands[0].Env["APLEC_TEST_MODE"] = mode
			cfg.Commands[0].Env["APLEC_TEST_MARKER"] = marker
			cfg.Commands[0].Env["APLEC_TEST_DESCENDANT_IDENTITY"] = descendantPath
			t.Cleanup(func() { cleanupFailedCancellationFixture(t, p, descendantPath) })
			if mode == "tree-exit" {
				runOnce(t, cfg)
			} else {
				if err := cancelFixtureMonitorAtMarker(cfg, marker); err != nil {
					t.Fatal(err)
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

func TestAuditedRecoveryRetainsSessionAndRequiresExplicitResume(t *testing.T) {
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
	if e = Recover(context.Background(), cfg, "missing-session", "inspect stopped worker"); e == nil {
		t.Fatal("unknown retained session was accepted")
	}
	recoveryCfg := cfg
	recoveryCfg.Commands = append([]Command(nil), cfg.Commands...)
	recoveryCfg.Commands[0].Executable = filepath.Join(t.TempDir(), "removed-agent.exe")
	if e = Recover(context.Background(), recoveryCfg, session.SessionID, "confirmed process stopped"); e != nil {
		t.Fatal(e)
	}
	if sessionFiles(t, p)[0].Status != "recovered" {
		t.Fatal("uncertainty not resolved")
	}
	task := taskState(t, p)
	if task.State != "waiting" {
		t.Fatal("recovery launched work")
	}
	found := false
	for _, e := range task.History {
		if strings.Contains(e.Reason, "Resolved retained session") {
			found = true
		}
	}
	if !found {
		t.Fatal("session recovery not audited")
	}
	s, e := core.Open(p)
	if e != nil {
		t.Fatal(e)
	}
	answerQuestion(t, s, "DEMO-000001")
	apply(t, s, core.Request{Action: "task.resume", ExecutionKey: cfg.Commands[0].Name, TaskID: "DEMO-000001"})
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
			if paused.State != "waiting" || !paused.Submitted || paused.Verification != "pending" {
				t.Fatalf("verifier wait not preserved: %+v", paused)
			}
			oldSession := core.RetainedTaskSession(paused, cfg.Commands[1].Name, "verifier")
			if oldSession == "" {
				t.Fatalf("verifier session lost: task=%+v sessions=%+v", paused, sessionFiles(t, p))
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
			apply(t, s, core.Request{Action: "task.note", ExecutionKey: "operator", TaskID: "DEMO-000001", Reason: "answered or cleared blocker"})
			answerQuestion(t, s, "DEMO-000001")
			apply(t, s, core.Request{Action: "task.resume", ExecutionKey: cfg.Commands[1].Name, TaskID: "DEMO-000001", Role: "verifier"})
			s.Close()
			cfg.Commands[1].Env["APLEC_TEST_MODE"] = "verify"
			runOnce(t, cfg)
			finished := taskState(t, p)
			if finished.State != "done" || finished.Verification != "passed" || core.RetainedTaskSession(finished, cfg.Commands[1].Name, "verifier") != oldSession {
				t.Fatalf("same-session verifier did not finish: %+v", finished)
			}
		})
	}
}
