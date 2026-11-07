package agentcli

import (
	"aplec/internal/core"
	"aplec/internal/runner"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProviderHelper(t *testing.T) {
	if os.Getenv("AGENTCLI_FAKE") != "1" {
		return
	}
	args := os.Args
	value := func(flag string) string {
		for i, a := range args {
			if a == flag && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	prompt, e := io.ReadAll(os.Stdin)
	if e != nil {
		t.Fatal(e)
	}
	for _, env := range os.Environ() {
		if strings.HasPrefix(strings.ToUpper(env), "APLEC_") {
			t.Fatal("adapter leaked coordination environment")
		}
	}
	marker := os.Getenv("AGENTCLI_FAKE_MARKER")
	f, e := os.OpenFile(marker, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	if e = json.NewEncoder(f).Encode(map[string]any{"args": args, "prompt": string(prompt)}); e != nil {
		t.Fatal(e)
	}
	f.Close()
	mode := os.Getenv("AGENTCLI_FAKE_MODE")
	provider := os.Getenv("AGENTCLI_FAKE_PROVIDER")
	native := "native-thread-abc"
	if provider == "claude" {
		native = value("--session-id")
		if native == "" {
			native = value("--resume")
		}
	}
	if provider == "codex" {
		fmt.Printf("{\"type\":\"thread.started\",\"thread_id\":%q}\n", native)
	} else {
		fmt.Printf("{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":%q}\n", native)
	}
	if mode == "block" {
		time.Sleep(20 * time.Second)
		return
	}
	if mode == "nonzero" {
		os.Exit(3)
	}
	result := Outcome{Outcome: "submitted", Summary: "implemented and checked", Evidence: []string{"fake isolated check passed"}}
	if mode == "verify-failed" {
		result.Outcome = "failed"
	}
	if mode == "verify" {
		result.Outcome = "passed"
	}
	if mode == "question" {
		result.Outcome = "question"
		result.Summary = "which color?"
		result.Evidence = []string{}
	}
	if mode == "wrong-role" {
		result.Outcome = "passed"
	}
	if mode == "blank" {
		result.Summary = " "
	}
	raw, _ := json.Marshal(result)
	if mode == "malformed" {
		raw = []byte("not JSON")
	}
	if provider == "codex" {
		if e = os.WriteFile(value("--output-last-message"), raw, 0600); e != nil {
			t.Fatal(e)
		}
		if mode != "no-end" {
			fmt.Println(`{"type":"turn.completed","usage":{}}`)
		}
	} else {
		if mode == "malformed" {
			fmt.Println(`{"type":"result","subtype":"success","result":"not JSON"}`)
		} else {
			if e = json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "result", "subtype": "success", "is_error": false, "session_id": native, "structured_output": result}); e != nil {
				t.Fatal(e)
			}
		}
	}
	// Helper must not let Go's test harness append PASS to the protocol stream.
	os.Exit(0)
}
func applyTest(t *testing.T, s *core.Store, r core.Request) core.Result {
	t.Helper()
	r.OperationID = uuid()
	x, e := s.Apply(r)
	if e != nil {
		t.Fatalf("%s: %v", r.Action, e)
	}
	return x
}
func fixture(t *testing.T, provider string) (Config, runner.WorkerContext, string, string) {
	t.Helper()
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.git")
	workspace := filepath.Join(dir, "workspace")
	if e := os.Mkdir(workspace, 0700); e != nil {
		t.Fatal(e)
	}
	s, e := core.Open(storePath)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	applyTest(t, s, core.Request{Action: "actor.register", ActorID: "operator", Actor: &core.Actor{ID: "operator", Kind: "human"}})
	applyTest(t, s, core.Request{Action: "actor.register", ActorID: "operator", Actor: &core.Actor{ID: "worker", Kind: "agent"}})
	applyTest(t, s, core.Request{Action: "project.create", ActorID: "operator", Project: &core.Project{ID: "DEMO", Title: "Disposable"}})
	applyTest(t, s, core.Request{Action: "task.create", ActorID: "operator", Task: &core.Task{ID: "DEMO-0001", ProjectID: "DEMO", Title: "Implement fixture", Scope: "only temporary directory", Steps: []string{"implement tiny fixture"}, AcceptanceCriteria: []string{"tests pass"}}})
	applyTest(t, s, core.Request{Action: "task.ready", ActorID: "operator", TaskID: "DEMO-0001"})
	result := applyTest(t, s, core.Request{Action: "task.claim", ActorID: "worker", TaskID: "DEMO-0001", Role: "implementer", SessionID: "aplec-session"})
	snap, _ := s.Snapshot()
	w := runner.WorkerContext{Store: storePath, StoreID: snap.StoreID, Task: *result.Task, ActorID: "worker", SessionID: "aplec-session", Role: "implementer", Directory: workspace}
	contextPath := filepath.Join(dir, "context.json")
	if e = writeJSON(contextPath, w); e != nil {
		t.Fatal(e)
	}
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	c := Config{Provider: provider, Executable: exe, ExecutableArgs: []string{"-test.run=^TestProviderHelper$", "--"}, TimeoutSeconds: 5, Sandbox: "workspace-write", AllowedTools: []string{"Read", "Write"}}
	marker := filepath.Join(dir, "calls.jsonl")
	t.Setenv("AGENTCLI_FAKE", "1")
	t.Setenv("AGENTCLI_FAKE_PROVIDER", provider)
	t.Setenv("AGENTCLI_FAKE_MARKER", marker)
	t.Setenv("AGENTCLI_FAKE_MODE", "submitted")
	t.Setenv("APLEC_STORE", "must not reach provider")
	return c, w, contextPath, marker
}
func task(t *testing.T, w runner.WorkerContext) core.Task {
	t.Helper()
	snap, e := core.ReadSnapshot(w.Store)
	if e != nil {
		t.Fatal(e)
	}
	return snap.Tasks[w.Task.ID]
}
func calls(t *testing.T, marker string) []map[string]any {
	t.Helper()
	data, e := os.ReadFile(marker)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		t.Fatal(e)
	}
	var all []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var row map[string]any
		if e = json.Unmarshal(line, &row); e != nil {
			t.Fatal(e)
		}
		all = append(all, row)
	}
	return all
}
func statePaths(w runner.WorkerContext) (string, string) {
	dir := filepath.Join(w.Store+".runtime", w.SessionID+".agent")
	return dir, filepath.Join(dir, "native.json")
}
func loadJournal(t *testing.T, w runner.WorkerContext) (nativeState, invocation, string) {
	t.Helper()
	dir, npath := statePaths(w)
	var n nativeState
	data, e := os.ReadFile(npath)
	if e != nil {
		t.Fatal(e)
	}
	if e = strict(data, &n); e != nil {
		t.Fatal(e)
	}
	var inv invocation
	path := filepath.Join(dir, n.Invocation+".json")
	data, e = os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if e = strict(data, &inv); e != nil {
		t.Fatal(e)
	}
	return n, inv, path
}

func TestProviderSubmissionAndReceiptReplay(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			c, w, p, marker := fixture(t, provider)
			if e := Run(context.Background(), c, p, io.Discard); e != nil {
				t.Fatal(e)
			}
			after := task(t, w)
			if !after.Submitted || after.State != "waiting" || after.Claim != nil {
				t.Fatalf("outcome not applied: %+v", after)
			}
			n, inv, jpath := loadJournal(t, w)
			if n.NativeSessionID == "" || inv.Receipt == nil {
				t.Fatal("native identity or receipt lost")
			}
			committed, e := core.ReadAuthority(w.Store)
			if e != nil {
				t.Fatal(e)
			}
			// Simulate process death immediately after core commit, before receipt write.
			inv.Receipt = nil
			inv.Status = "pending"
			if e := writeJSON(jpath, inv); e != nil {
				t.Fatal(e)
			}
			if e := Run(context.Background(), c, p, io.Discard); e != nil {
				t.Fatal(e)
			}
			if len(calls(t, marker)) != 1 {
				t.Fatal("committed request called provider twice")
			}
			replayed, e := core.ReadAuthority(w.Store)
			if e != nil {
				t.Fatal(e)
			}
			if replayed.Commit != committed.Commit {
				t.Fatal("receipt recovery published the committed outcome twice")
			}
		})
	}
}
func TestInvalidProviderResultsNeverTransition(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		for _, mode := range []string{"malformed", "nonzero", "wrong-role", "blank", "no-end"} {
			if provider == "claude" && mode == "no-end" {
				continue
			}
			t.Run(provider+"/"+mode, func(t *testing.T) {
				c, w, p, _ := fixture(t, provider)
				t.Setenv("AGENTCLI_FAKE_MODE", mode)
				if e := Run(context.Background(), c, p, io.Discard); e == nil {
					t.Fatal("invalid provider run accepted")
				}
				if after := task(t, w); after.Claim == nil || after.Submitted {
					t.Fatal("invalid output changed task")
				}
			})
		}
	}
}
func TestQuestionResumesNativeConversation(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			c, w, p, marker := fixture(t, provider)
			t.Setenv("AGENTCLI_FAKE_MODE", "question")
			if e := Run(context.Background(), c, p, io.Discard); e != nil {
				t.Fatal(e)
			}
			native, _, _ := loadJournal(t, w)
			s, e := core.Open(w.Store)
			if e != nil {
				t.Fatal(e)
			}
			result := applyTest(t, s, core.Request{Action: "task.resume", ActorID: "worker", TaskID: w.Task.ID, Reason: "operator chose blue"})
			s.Close()
			w.Task = *result.Task
			if e = writeJSON(p, w); e != nil {
				t.Fatal(e)
			}
			t.Setenv("AGENTCLI_FAKE_MODE", "submitted")
			if e = Run(context.Background(), c, p, io.Discard); e != nil {
				t.Fatal(e)
			}
			rows := calls(t, marker)
			if len(rows) != 2 {
				t.Fatal("resume did not call provider once")
			}
			args, _ := json.Marshal(rows[1]["args"])
			if !bytes.Contains(args, []byte(native.NativeSessionID)) || !bytes.Contains(args, []byte("resume")) {
				t.Fatalf("native ID not resumed: %s", args)
			}
		})
	}
}

func TestNativeSessionRejectsChangedProfileBeforeProviderLaunch(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		for _, changed := range []string{"provider", "model", "sandbox", "windows-sandbox", "permission-mode", "allowed-tools", "restricted", "ignore-user-config", "inherit-mcp", "workspace"} {
			t.Run(provider+"/"+changed, func(t *testing.T) {
				c, w, contextPath, marker := fixture(t, provider)
				t.Setenv("AGENTCLI_FAKE_MODE", "question")
				if err := Run(context.Background(), c, contextPath, io.Discard); err != nil {
					t.Fatal(err)
				}
				native, _, _ := loadJournal(t, w)
				s, err := core.Open(w.Store)
				if err != nil {
					t.Fatal(err)
				}
				result := applyTest(t, s, core.Request{Action: "task.resume", ActorID: w.ActorID, TaskID: w.Task.ID, Reason: "operator chose blue"})
				s.Close()
				w.Task = *result.Task
				originalContext := w
				candidate := c
				switch changed {
				case "provider":
					candidate.Provider = "claude"
					if provider == "claude" {
						candidate.Provider = "codex"
					}
				case "model":
					candidate.Model = "different-model"
				case "sandbox":
					candidate.Sandbox = "read-only"
				case "windows-sandbox":
					candidate.WindowsSandbox = "elevated"
				case "permission-mode":
					candidate.PermissionMode = "dontAsk"
				case "allowed-tools":
					candidate.AllowedTools = []string{"Read"}
				case "restricted":
					candidate.Restricted = true
				case "ignore-user-config":
					candidate.IgnoreUserConfig = true
				case "inherit-mcp":
					candidate.InheritMCP = true
				case "workspace":
					w.Directory = t.TempDir()
				}
				if err = writeJSON(contextPath, w); err != nil {
					t.Fatal(err)
				}
				_, nativePath := statePaths(w)
				before, err := os.ReadFile(nativePath)
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("AGENTCLI_FAKE_MODE", "submitted")
				err = Run(context.Background(), candidate, contextPath, io.Discard)
				if err == nil || !strings.Contains(err.Error(), "native session binding differs") {
					t.Fatalf("changed %s was not refused by retained binding: %v", changed, err)
				}
				after, err := os.ReadFile(nativePath)
				if err != nil || !bytes.Equal(before, after) || len(calls(t, marker)) != 1 {
					t.Fatal("rejected profile launched provider or changed retained native identity")
				}
				current := task(t, w)
				if current.Claim == nil || *current.Claim != *result.Task.Claim || current.Submitted {
					t.Fatalf("rejected profile changed active claim or submitted work: %+v", current)
				}
				if err = writeJSON(contextPath, originalContext); err != nil {
					t.Fatal(err)
				}
				if err = Run(context.Background(), c, contextPath, io.Discard); err != nil {
					t.Fatalf("restoring bound profile could not resume: %v", err)
				}
				rows := calls(t, marker)
				if len(rows) != 2 {
					t.Fatalf("restored profile did not launch once: %d", len(rows))
				}
				args, _ := json.Marshal(rows[1]["args"])
				if !bytes.Contains(args, []byte(native.NativeSessionID)) || !bytes.Contains(args, []byte("resume")) {
					t.Fatalf("restored profile did not retain native conversation: %s", args)
				}
			})
		}
	}
}
func TestStaleClaimContextRejectedBeforeLaunch(t *testing.T) {
	c, w, p, marker := fixture(t, "codex")
	s, e := core.Open(w.Store)
	if e != nil {
		t.Fatal(e)
	}
	applyTest(t, s, core.Request{Action: "task.pause", ActorID: "worker", TaskID: w.Task.ID, Reason: "question"})
	applyTest(t, s, core.Request{Action: "task.resume", ActorID: "worker", TaskID: w.Task.ID})
	s.Close()
	if e = Run(context.Background(), c, p, io.Discard); e == nil {
		t.Fatal("stale context accepted for same actor/session")
	}
	if len(calls(t, marker)) != 0 {
		t.Fatal("stale context launched provider")
	}
}
func TestCopiedContextCannotDuplicateLiveProvider(t *testing.T) {
	c, w, p, marker := fixture(t, "codex")
	t.Setenv("AGENTCLI_FAKE_MODE", "block")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, c, p, io.Discard) }()
	deadline := time.Now().Add(3 * time.Second)
	for len(calls(t, marker)) == 0 {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("provider did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	copied := filepath.Join(filepath.Dir(p), "copied.json")
	if e := writeJSON(copied, w); e != nil {
		t.Fatal(e)
	}
	if e := Run(context.Background(), c, copied, io.Discard); e == nil {
		t.Fatal("copied context duplicated provider")
	}
	cancel()
	if e := <-done; e == nil {
		t.Fatal("cancellation not reported")
	}
	if len(calls(t, marker)) != 1 {
		t.Fatal("duplicate provider launch")
	}
	if task(t, w).Claim == nil {
		t.Fatal("cancelled adapter fabricated outcome")
	}
}
func TestFinalBeforeRequestRecoveredWithoutProvider(t *testing.T) {
	c, w, p, marker := fixture(t, "codex")
	if e := config(&c); e != nil {
		t.Fatal(e)
	}
	binding := c
	binding.TimeoutSeconds = 0
	binding.MaxOutputBytes = 0
	dir, npath := statePaths(w)
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	inv := invocation{ID: uuid(), ClaimRevision: claimRevision(w.Task), ContentDigest: authored(w.Task), NativeSessionID: "native-saved", Status: "final", Outcome: &Outcome{Outcome: "submitted", Summary: "work finished", Evidence: []string{"checks passed"}}}
	n := nativeState{Version: 1, Provider: c.Provider, ConfigDigest: digest(binding), StoreID: w.StoreID, TaskID: w.Task.ID, ActorID: w.ActorID, Role: w.Role, SessionID: w.SessionID, Directory: w.Directory, NativeSessionID: inv.NativeSessionID, Invocation: inv.ID}
	if e := writeJSON(filepath.Join(dir, inv.ID+".json"), inv); e != nil {
		t.Fatal(e)
	}
	if e := writeJSON(npath, n); e != nil {
		t.Fatal(e)
	}
	if e := Run(context.Background(), c, p, io.Discard); e != nil {
		t.Fatal(e)
	}
	if len(calls(t, marker)) != 0 || !task(t, w).Submitted {
		t.Fatal("durable final invoked provider again or was lost")
	}
}
func TestCASRetryAllowsNotesButRejectsAuthoredChange(t *testing.T) {
	for _, change := range []string{"note", "scope", "tags"} {
		t.Run(change, func(t *testing.T) {
			_, w, _, _ := fixture(t, "codex")
			s, e := core.Open(w.Store)
			if e != nil {
				t.Fatal(e)
			}
			defer s.Close()
			before, _ := s.Snapshot()
			inv := invocation{ID: uuid(), ClaimRevision: claimRevision(w.Task), ContentDigest: authored(w.Task), Outcome: &Outcome{Outcome: "submitted", Summary: "finished", Evidence: []string{"check"}}}
			stateDir, _ := statePaths(w)
			inv.Requests = []core.Request{outcomeRequest(w, &inv, filepath.Join(stateDir, inv.ID+".json"), &before.Revision, before.AuthorityCommit)}
			if change != "note" {
				updated := w.Task
				if change == "scope" {
					updated.Scope = "new scope"
				} else {
					updated.Tags = []string{"human-authored-tag"}
				}
				applyTest(t, s, core.Request{Action: "task.update", ActorID: w.ActorID, Task: &updated, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit})
			} else {
				applyTest(t, s, core.Request{Action: "task.note", ActorID: "operator", TaskID: w.Task.ID, Reason: "unrelated note"})
			}
			dir, _ := statePaths(w)
			os.MkdirAll(dir, 0700)
			e = applyPending(s, w, &inv, dir)
			if change != "note" && e == nil {
				t.Fatal("authored change accepted")
			}
			if change == "note" && (e != nil || inv.Receipt == nil || len(inv.Requests) != 2) {
				t.Fatalf("note rejected: %v %+v", e, inv)
			}
			if change == "note" && inv.Requests[0].ExpectedCommit == inv.Requests[1].ExpectedCommit {
				t.Fatal("CAS retry did not refresh its committed observation")
			}
		})
	}
}

type interleavedOutcomeStore struct {
	*core.Store
	beforeApply func()
}

func (s *interleavedOutcomeStore) Apply(request core.Request) (core.Result, error) {
	if s.beforeApply != nil {
		before := s.beforeApply
		s.beforeApply = nil
		before()
	}
	return s.Store.Apply(request)
}

func commitHumanScope(t *testing.T, store string, task core.Task) {
	t.Helper()
	record := filepath.Join("projects", task.ProjectID, "tasks", task.ID+".adoc")
	path := filepath.Join(store, record)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(raw, []byte(task.Scope), []byte("Human changed the required outcome"), 1)
	if bytes.Equal(raw, changed) {
		t.Fatal("scope fixture was not found in canonical document")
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

func TestHumanCommitCannotPublishStalePendingOutcome(t *testing.T) {
	for _, mode := range []string{"pending", "before-first-apply", "legacy-pending", "committed-replay", "legacy-replay"} {
		t.Run(mode, func(t *testing.T) {
			_, w, _, _ := fixture(t, "codex")
			store, err := core.Open(w.Store)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			before, err := store.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			dir, _ := statePaths(w)
			if err = os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			inv := invocation{ID: uuid(), ClaimRevision: claimRevision(w.Task), ContentDigest: authored(w.Task), Status: "pending", Outcome: &Outcome{Outcome: "submitted", Summary: "Original scope implemented", Evidence: []string{"Original scope checks passed"}}}
			path := filepath.Join(dir, inv.ID+".json")
			commit := before.AuthorityCommit
			if strings.HasPrefix(mode, "legacy-") {
				commit = ""
			}
			if mode != "before-first-apply" {
				inv.Requests = []core.Request{outcomeRequest(w, &inv, path, &before.Revision, commit)}
			}
			replayed := mode == "committed-replay" || mode == "legacy-replay"
			if replayed {
				if _, err = store.Apply(inv.Requests[0]); err != nil {
					t.Fatal(err)
				}
			}
			if err = writeJSON(path, inv); err != nil {
				t.Fatal(err)
			}
			var observed core.Snapshot
			edit := func() {
				prior, err := store.Snapshot()
				if err != nil {
					t.Fatal(err)
				}
				commitHumanScope(t, w.Store, prior.Tasks[w.Task.ID])
				observed, err = store.Snapshot()
				if err != nil {
					t.Fatal(err)
				}
				if observed.Revision != prior.Revision || observed.AuthorityCommit == prior.AuthorityCommit {
					t.Fatal("human fixture must change only the commit and authored scope")
				}
			}
			wrapped := &interleavedOutcomeStore{Store: store}
			if mode == "before-first-apply" {
				wrapped.beforeApply = edit
			} else {
				edit()
			}
			err = applyPending(wrapped, w, &inv, dir)
			if replayed {
				if err != nil || inv.Receipt == nil {
					t.Fatalf("exact committed receipt was not recovered: %v", err)
				}
			} else if !errors.Is(err, errStaleOutcome) || inv.Receipt != nil {
				t.Fatalf("human edit accepted a stale pending outcome: %v", err)
			}
			after, err := store.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if after.AuthorityCommit != observed.AuthorityCommit || after.Revision != observed.Revision || after.Tasks[w.Task.ID].Submitted != replayed {
				t.Fatal("pending recovery published a transition, receipt or stale submission")
			}
			if inv.Outcome == nil || inv.Outcome.Summary != "Original scope implemented" || len(inv.Requests) != 1 {
				t.Fatal("pending evidence was lost or rewritten")
			}
			if mode == "before-first-apply" && inv.Requests[0].ExpectedCommit != before.AuthorityCommit {
				t.Fatal("first request did not bind the original committed observation")
			}
		})
	}
}

func TestVerifierOutcomesUseExactClaim(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		for _, verdict := range []string{"passed", "failed"} {
			t.Run(provider+"/"+verdict, func(t *testing.T) {
				c, w, p, _ := fixture(t, provider)
				s, e := core.Open(w.Store)
				if e != nil {
					t.Fatal(e)
				}
				applyTest(t, s, core.Request{Action: "actor.register", ActorID: "operator", Actor: &core.Actor{ID: "checker", Kind: "agent"}})
				snap, _ := s.Snapshot()
				applyTest(t, s, core.Request{Action: "policy.set", ActorID: "operator", ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, Policy: &core.Policy{}, AgentCLIs: []string{"cli-a", "cli-b"}})
				applyTest(t, s, core.Request{Action: "task.submit", ActorID: "worker", TaskID: w.Task.ID, Evidence: []core.Evidence{{Summary: "implemented"}}})
				result := applyTest(t, s, core.Request{Action: "task.claim", ActorID: "checker", TaskID: w.Task.ID, Role: "verifier", SessionID: "verification-session"})
				s.Close()
				w.Task = *result.Task
				w.Role = "verifier"
				w.ActorID = "checker"
				w.SessionID = "verification-session"
				if e = writeJSON(p, w); e != nil {
					t.Fatal(e)
				}
				if verdict == "passed" {
					t.Setenv("AGENTCLI_FAKE_MODE", "verify")
				} else {
					t.Setenv("AGENTCLI_FAKE_MODE", "verify-failed")
				}
				if e = Run(context.Background(), c, p, io.Discard); e != nil {
					t.Fatal(e)
				}
				after := task(t, w)
				if after.Claim != nil || after.Verification != verdict {
					t.Fatalf("verdict not applied: %+v", after)
				}
				if verdict == "failed" && (after.Submitted || after.State != "paused") {
					t.Fatal("failed verification did not request correction")
				}
			})
		}
	}
}
func TestWrongStoreIdentityAndCorruptedRequestRejected(t *testing.T) {
	c, w, p, marker := fixture(t, "codex")
	wrong := w
	wrong.StoreID = "other-datastore"
	if e := writeJSON(p, wrong); e != nil {
		t.Fatal(e)
	}
	if e := Run(context.Background(), c, p, io.Discard); e == nil {
		t.Fatal("foreign datastore context accepted")
	}
	if len(calls(t, marker)) != 0 {
		t.Fatal("foreign context launched provider")
	}
	if e := writeJSON(p, w); e != nil {
		t.Fatal(e)
	}
	if e := Run(context.Background(), c, p, io.Discard); e != nil {
		t.Fatal(e)
	}
	_, inv, jpath := loadJournal(t, w)
	inv.Receipt = nil
	inv.Requests[0].Action = "task.cancel"
	inv.Requests[0].ActorID = "operator"
	if e := writeJSON(jpath, inv); e != nil {
		t.Fatal(e)
	}
	if e := Run(context.Background(), c, p, io.Discard); e == nil {
		t.Fatal("corrupted saved authority/action accepted")
	}
	if after := task(t, w); after.State != "waiting" {
		t.Fatal("corrupted request changed task")
	}
}
func TestTimeoutPreservesClaimAndNativeIdentity(t *testing.T) {
	c, w, p, _ := fixture(t, "codex")
	c.TimeoutSeconds = 2
	t.Setenv("AGENTCLI_FAKE_MODE", "block")
	if e := Run(context.Background(), c, p, io.Discard); e == nil {
		t.Fatal("timeout accepted")
	}
	if task(t, w).Claim == nil {
		t.Fatal("timeout fabricated outcome")
	}
	native, inv, _ := loadJournal(t, w)
	if native.NativeSessionID == "" || !native.NativeObserved || inv.Status != "error" {
		t.Fatal("timed-out native context not retained")
	}
}

func TestCachedReceiptCannotCrossDatastoreIdentity(t *testing.T) {
	c, w, p, _ := fixture(t, "codex")
	if e := Run(context.Background(), c, p, io.Discard); e != nil {
		t.Fatal(e)
	}
	native, _, _ := loadJournal(t, w)
	native.StoreID = "foreign-datastore"
	w.StoreID = native.StoreID
	_, npath := statePaths(w)
	if e := writeJSON(npath, native); e != nil {
		t.Fatal(e)
	}
	if e := writeJSON(p, w); e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	if e := Run(context.Background(), c, p, &out); e == nil || out.Len() != 0 {
		t.Fatal("cached receipt reported for a different actual datastore")
	}
}

func TestCodexUsesExplicitRootSandboxOnFreshAndResume(t *testing.T) {
	for _, resume := range []bool{false, true} {
		args := providerArgs(Config{Provider: "codex", Sandbox: "workspace-write"}, "/runtime", "turn", resume, "native")
		sandbox, execAt := -1, -1
		for i, arg := range args {
			if arg == "--sandbox" && i+1 < len(args) && args[i+1] == "workspace-write" {
				sandbox = i
			}
			if arg == "exec" {
				execAt = i
			}
			if strings.HasPrefix(arg, "--dangerously") {
				t.Fatal("permission bypass flag generated")
			}
		}
		if sandbox < 0 || execAt < sandbox {
			t.Fatalf("sandbox not explicit before exec: %v", args)
		}
	}
}

func TestExplicitWindowsImplementationAndNoWeakerFallback(t *testing.T) {
	c, _, _, _ := fixture(t, "codex")
	c.WindowsSandbox = "elevated"
	if e := config(&c); e != nil {
		t.Fatal(e)
	}
	for _, resume := range []bool{false, true} {
		args := providerArgs(c, "/runtime", "turn", resume, "native")
		found := false
		execAt := -1
		configAt := -1
		for i, arg := range args {
			if arg == "windows.sandbox=\"elevated\"" {
				found = true
				configAt = i
			}
			if arg == "exec" {
				execAt = i
			}
		}
		if !found || configAt > execAt {
			t.Fatalf("provisioned implementation lost: %v", args)
		}
	}
	c.WindowsSandbox = "unelevated"
	if e := config(&c); e == nil {
		t.Fatal("weaker sandbox fallback accepted")
	}
	c.WindowsSandbox = "disabled"
	if e := config(&c); e == nil {
		t.Fatal("sandbox disabling accepted")
	}
}

func TestNewClaimSupersedesOnlyProvenUncommittedStaleOutcome(t *testing.T) {
	for _, pending := range []bool{false, true} {
		for _, crashAfterSupersede := range []bool{false, true} {
			t.Run(fmt.Sprintf("pending=%v/crash=%v", pending, crashAfterSupersede), func(t *testing.T) {
				c, w, p, marker := fixture(t, "codex")
				if e := config(&c); e != nil {
					t.Fatal(e)
				}
				binding := c
				binding.TimeoutSeconds = 0
				binding.MaxOutputBytes = 0
				dir, npath := statePaths(w)
				if e := os.MkdirAll(dir, 0700); e != nil {
					t.Fatal(e)
				}
				old := invocation{ID: uuid(), ClaimRevision: claimRevision(w.Task), ContentDigest: authored(w.Task), NativeSessionID: "native-thread-abc", Status: "final", Outcome: &Outcome{Outcome: "submitted", Summary: "old scope result", Evidence: []string{"old checks"}}}
				oldPath := filepath.Join(dir, old.ID+".json")
				s, e := core.Open(w.Store)
				if e != nil {
					t.Fatal(e)
				}
				before, _ := s.Snapshot()
				if pending {
					old.Requests = []core.Request{outcomeRequest(w, &old, oldPath, &before.Revision, before.AuthorityCommit)}
					old.Status = "pending"
				}
				native := nativeState{Version: 1, Provider: c.Provider, ConfigDigest: digest(binding), StoreID: w.StoreID, TaskID: w.Task.ID, ActorID: w.ActorID, Role: w.Role, SessionID: w.SessionID, Directory: w.Directory, NativeSessionID: old.NativeSessionID, NativeObserved: true, Invocation: old.ID}
				if e = writeJSON(oldPath, old); e != nil {
					t.Fatal(e)
				}
				if e = writeJSON(npath, native); e != nil {
					t.Fatal(e)
				}
				applyTest(t, s, core.Request{Action: "task.pause", ActorID: w.ActorID, TaskID: w.Task.ID, Reason: "scope correction"})
				snap, _ := s.Snapshot()
				updated := snap.Tasks[w.Task.ID]
				updated.Scope = "new scope with required correction"
				applyTest(t, s, core.Request{Action: "task.update", ActorID: "operator", ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, Task: &updated, Reason: "corrected scope"})
				result := applyTest(t, s, core.Request{Action: "task.resume", ActorID: w.ActorID, TaskID: w.Task.ID})
				w.Task = *result.Task
				if e = writeJSON(p, w); e != nil {
					t.Fatal(e)
				}
				if crashAfterSupersede {
					e = applyPending(s, w, &old, dir)
					if !errors.Is(e, errStaleOutcome) {
						t.Fatalf("no stale proof: %v", e)
					}
					if e = supersedePending(s, w, &old, dir, e); e != nil {
						t.Fatal(e)
					}
				}
				s.Close()
				if e = Run(context.Background(), c, p, io.Discard); e != nil {
					t.Fatal(e)
				}
				if len(calls(t, marker)) != 1 || !task(t, w).Submitted {
					t.Fatal("new authorized scope was not executed exactly once")
				}
				data, e := os.ReadFile(oldPath)
				if e != nil {
					t.Fatal(e)
				}
				var retained invocation
				if e = strict(data, &retained); e != nil {
					t.Fatal(e)
				}
				if retained.Status != "superseded" || retained.SupersededByClaimRevision != claimRevision(w.Task) || retained.Outcome.Summary != "old scope result" {
					t.Fatal("superseded attempt not retained")
				}
				native, _, _ = loadJournal(t, w)
				if native.NativeSessionID != "native-thread-abc" {
					t.Fatal("fresh scope discarded native conversation")
				}
				if e = Run(context.Background(), c, p, io.Discard); e != nil {
					t.Fatal(e)
				}
				if len(calls(t, marker)) != 1 {
					t.Fatal("receipt replay called provider again")
				}
			})
		}
	}
}
func TestSameClaimScopeChangeCannotSupersedePendingFinal(t *testing.T) {
	c, w, p, marker := fixture(t, "codex")
	if e := config(&c); e != nil {
		t.Fatal(e)
	}
	binding := c
	binding.TimeoutSeconds = 0
	binding.MaxOutputBytes = 0
	dir, npath := statePaths(w)
	os.MkdirAll(dir, 0700)
	old := invocation{ID: uuid(), ClaimRevision: claimRevision(w.Task), ContentDigest: authored(w.Task), Status: "final", Outcome: &Outcome{Outcome: "submitted", Summary: "stale result", Evidence: []string{"old check"}}}
	native := nativeState{Version: 1, Provider: c.Provider, ConfigDigest: digest(binding), StoreID: w.StoreID, TaskID: w.Task.ID, ActorID: w.ActorID, Role: w.Role, SessionID: w.SessionID, Directory: w.Directory, NativeSessionID: "native-thread-abc", NativeObserved: true, Invocation: old.ID}
	writeJSON(filepath.Join(dir, old.ID+".json"), old)
	writeJSON(npath, native)
	s, e := core.Open(w.Store)
	if e != nil {
		t.Fatal(e)
	}
	snap, _ := s.Snapshot()
	updated := w.Task
	updated.Scope = "scope changed under same claim"
	result := applyTest(t, s, core.Request{Action: "task.update", ActorID: w.ActorID, Task: &updated, ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit})
	s.Close()
	w.Task = *result.Task
	writeJSON(p, w)
	if e = Run(context.Background(), c, p, io.Discard); e == nil {
		t.Fatal("same claim scope edit superseded a pending outcome")
	}
	if len(calls(t, marker)) != 0 || task(t, w).Submitted {
		t.Fatal("unauthorized new invocation")
	}
}
