package agentcli

import (
	"aplec/internal/core"
	"aplec/internal/runner"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func uuid() string {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		panic(e)
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
func digest(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func strict(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return e
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return fmt.Errorf("expected exactly one JSON value")
	}
	return nil
}
func writeJSON(path string, v any) error {
	data, e := json.MarshalIndent(v, "", "  ")
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".agent-write-*")
	if e != nil {
		return e
	}
	temporary := f.Name()
	defer os.Remove(temporary)
	if e = f.Chmod(0600); e == nil {
		_, e = f.Write(append(data, '\n'))
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	return os.Rename(temporary, path)
}
func validNativeID(id string) bool {
	if len(id) < 1 || len(id) > 200 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
func config(c *Config) error {
	if c.Provider != "codex" && c.Provider != "claude" {
		return fmt.Errorf("provider must be codex or claude")
	}
	if !filepath.IsAbs(c.Executable) {
		return fmt.Errorf("provider executable must be absolute")
	}
	st, e := os.Stat(c.Executable)
	if e != nil {
		return e
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("provider executable is not a file")
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = 1800
	}
	if c.TimeoutSeconds < 0 || c.TimeoutSeconds > 86400 {
		return fmt.Errorf("timeout_seconds must be positive and <=86400")
	}
	if c.MaxOutputBytes == 0 {
		c.MaxOutputBytes = 16 << 20
	}
	if c.MaxOutputBytes < 1024 || c.MaxOutputBytes > 128<<20 {
		return fmt.Errorf("max_output_bytes must be between 1024 and 134217728")
	}
	if c.Sandbox == "" {
		c.Sandbox = "read-only"
	}
	if c.Sandbox != "read-only" && c.Sandbox != "workspace-write" {
		return fmt.Errorf("sandbox must be read-only or workspace-write")
	}
	if c.WindowsSandbox != "" && c.WindowsSandbox != "elevated" && c.WindowsSandbox != "mxc" {
		return fmt.Errorf("windows_sandbox must select an already provisioned elevated or mxc implementation")
	}
	if c.PermissionMode == "" {
		c.PermissionMode = "acceptEdits"
	}
	if c.PermissionMode != "acceptEdits" && c.PermissionMode != "manual" && c.PermissionMode != "dontAsk" && c.PermissionMode != "plan" {
		return fmt.Errorf("unsupported non-bypass permission_mode")
	}
	if len(c.AllowedTools) == 0 {
		c.AllowedTools = []string{"Read", "Glob", "Grep"}
	}
	for _, arg := range append(append([]string{}, c.ExecutableArgs...), c.AllowedTools...) {
		if strings.ContainsAny(arg, "\x00\r\n") {
			return fmt.Errorf("invalid executable argument or allowed tool")
		}
	}
	return nil
}
func authored(t core.Task) string {
	return core.AuthoredTaskDigest(t)
}
func claimRevision(t core.Task) int64 {
	for i := len(t.History) - 1; i >= 0; i-- {
		e := t.History[i]
		if e.Action == "task.claim" || e.Action == "task.resume" {
			return e.Revision
		}
	}
	return 0
}
func matching(w runner.WorkerContext, t core.Task) bool {
	return t.State == "ongoing" && t.Claim != nil && t.ID == w.Task.ID && t.ProjectID == w.Task.ProjectID && t.Claim.ActorID == w.ActorID && t.Claim.SessionID == w.SessionID && t.Claim.Role == w.Role
}

type snapshotStore interface {
	Snapshot() (core.Snapshot, error)
}
type outcomeStore interface {
	snapshotStore
	Apply(core.Request) (core.Result, error)
	Replay(core.Request) (core.Result, bool, error)
}

func current(s snapshotStore, w runner.WorkerContext, inv *invocation) (core.Snapshot, core.Task, error) {
	snap, e := s.Snapshot()
	if e != nil {
		return snap, core.Task{}, e
	}
	t, ok := snap.Tasks[w.Task.ID]
	if !ok || snap.StoreID != w.StoreID || !matching(w, t) {
		return snap, t, fmt.Errorf("active task claim does not match worker context")
	}
	if claimRevision(t) != inv.ClaimRevision {
		return snap, t, fmt.Errorf("task claim was replaced or resumed after this invocation")
	}
	if authored(t) != inv.ContentDigest {
		return snap, t, fmt.Errorf("authored task content changed during invocation")
	}
	return snap, t, nil
}
func emit(out io.Writer, v any) error {
	if out == nil {
		return nil
	}
	return json.NewEncoder(out).Encode(v)
}

// Run starts or resumes a provider conversation for one exact core claim. Provider
// output can express outcomes only; this adapter owns all coordination transitions.
func Run(ctx context.Context, c Config, contextPath string, out io.Writer) error {
	if e := config(&c); e != nil {
		return fmt.Errorf("worker config: %w", e)
	}
	if !filepath.IsAbs(contextPath) {
		return fmt.Errorf("worker context path must be absolute")
	}
	data, e := os.ReadFile(contextPath)
	if e != nil {
		return e
	}
	var w runner.WorkerContext
	if e = strict(data, &w); e != nil {
		return fmt.Errorf("worker context: %w", e)
	}
	if !filepath.IsAbs(w.Store) || !filepath.IsAbs(w.Directory) || !validNativeID(w.SessionID) || w.ActorID == "" || (w.Role != "implementer" && w.Role != "verifier") {
		return fmt.Errorf("context requires explicit absolute store/directory and valid claim identity")
	}
	st, e := os.Stat(w.Directory)
	if e != nil {
		return e
	}
	if !st.IsDir() {
		return fmt.Errorf("worker directory is not a directory")
	}
	authority, e := core.ReadSnapshot(w.Store)
	if e != nil {
		return fmt.Errorf("read coordination store: %w", e)
	}
	if authority.StoreID != w.StoreID {
		return fmt.Errorf("worker context belongs to a different datastore identity")
	}
	realStore := filepath.Clean(w.Store)
	stateDir := filepath.Join(realStore+".runtime", w.SessionID+".agent")
	if e = os.MkdirAll(stateDir, 0700); e != nil {
		return e
	}
	lock, e := sessionLock(filepath.Join(stateDir, "session.lock"))
	if e != nil {
		return e
	}
	defer lock.Close()
	store, e := core.Open(w.Store)
	if e != nil {
		return fmt.Errorf("open coordination store: %w", e)
	}
	defer store.Close()
	opened, e := store.Snapshot()
	if e != nil {
		return e
	}
	if opened.StoreID != w.StoreID {
		return fmt.Errorf("opened datastore identity differs from worker context")
	}
	binding := c
	binding.TimeoutSeconds = 0
	binding.MaxOutputBytes = 0
	statePath := filepath.Join(stateDir, "native.json")
	native := nativeState{Version: 1, Provider: c.Provider, ConfigDigest: digest(binding), StoreID: w.StoreID, TaskID: w.Task.ID, ActorID: w.ActorID, Role: w.Role, SessionID: w.SessionID, Directory: filepath.Clean(w.Directory)}
	data, e = os.ReadFile(statePath)
	existing := e == nil
	if existing {
		var saved nativeState
		if e = strict(data, &saved); e != nil {
			return e
		}
		expected := native
		expected.NativeSessionID = saved.NativeSessionID
		expected.NativeObserved = saved.NativeObserved
		expected.Invocation = saved.Invocation
		if digest(expected) != digest(saved) {
			return fmt.Errorf("native session binding differs from provider, task, actor, role, directory or config")
		}
		native = saved
	} else if !os.IsNotExist(e) {
		return e
	}
	var previous *invocation
	if native.Invocation != "" {
		if !validNativeID(native.Invocation) {
			return fmt.Errorf("invalid invocation identifier")
		}
		data, e = os.ReadFile(filepath.Join(stateDir, native.Invocation+".json"))
		if e != nil {
			return e
		}
		previous = &invocation{}
		if e = strict(data, previous); e != nil {
			return e
		}
		if previous.ID != native.Invocation {
			return fmt.Errorf("invocation identity mismatch")
		}
		// A durable exact request must be replayed before checking the released claim.
		if previous.Status == "superseded" {
			if previous.SupersededByClaimRevision <= previous.ClaimRevision || claimRevision(w.Task) < previous.SupersededByClaimRevision {
				return fmt.Errorf("superseded invocation has no valid newer authorized claim")
			}
		} else if previous.Receipt == nil && previous.Outcome != nil {
			if e = applyPending(store, w, previous, stateDir); e != nil {
				if !errors.Is(e, errStaleOutcome) {
					return e
				}
				if e = supersedePending(store, w, previous, stateDir, e); e != nil {
					return e
				}
			}
		}
		snap, e := store.Snapshot()
		if e != nil {
			return e
		}
		t := snap.Tasks[w.Task.ID]
		if previous.Receipt != nil && (!matching(w, t) || claimRevision(t) == previous.ClaimRevision) {
			return emit(out, previous.Receipt)
		}
	}
	inv := &invocation{ID: uuid(), ClaimRevision: claimRevision(w.Task), ContentDigest: authored(w.Task), Status: "starting", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	snap, task, e := current(store, w, inv)
	if e != nil {
		return e
	}
	if previous != nil && previous.Receipt == nil && native.NativeSessionID == "" {
		return fmt.Errorf("interrupted invocation has no retained provider session; refusing a fresh conversation")
	}
	if previous != nil && native.NativeSessionID != "" && !native.NativeObserved {
		return fmt.Errorf("provider session was allocated but no native initialization was observed; refusing to resume an unconfirmed conversation; inspect retained logs")
	}
	resume := native.NativeSessionID != ""
	if c.Provider == "claude" && !resume {
		native.NativeSessionID = uuid()
	}
	inv.NativeSessionID = native.NativeSessionID
	inv.Status = "running"
	native.Invocation = inv.ID
	invocationPath := filepath.Join(stateDir, inv.ID+".json")
	if e = writeJSON(invocationPath, inv); e != nil {
		return e
	}
	if e = writeJSON(statePath, native); e != nil {
		return e
	}
	type note struct{ Action, Actor, Reason, At string }
	notes := []note{}
	for _, event := range task.History {
		notes = append(notes, note{event.Action, event.ActorID, event.Reason, event.At})
	}
	evidence := append([]core.Evidence{}, task.Evidence...)
	selected := struct {
		ID, Title, Scope                        string
		Steps, AcceptanceCriteria, Dependencies []string
		Evidence                                []core.Evidence
		History                                 []note
	}{task.ID, task.Title, task.Scope, task.Steps, task.AcceptanceCriteria, task.Dependencies, evidence, notes}
	promptTask, _ := json.MarshalIndent(selected, "", "  ")
	policy, _ := json.Marshal(core.EffectivePolicy(snap, task))
	prompt := "Work only inside this explicitly authorized directory: " + w.Directory + ". You are the task " + w.Role + ". Do not modify coordination datastores or run Aplec state-changing commands. Do not claim Supervisor authority. Do not include tracker identifiers in product files, commit messages or pull request text. Imported provenance paths are references, not execution authorization. Complete the requested work and checks; a successful process exit is not success. If a human answer is needed choose question; if blocked choose blocked. Return only the requested JSON object: outcome, nonblank summary, and concrete evidence strings. Implementers may return submitted, question or blocked. Verifiers may return passed, failed, question or blocked. Preserve prior attempts and resume the retained conversation.\nEffective policy: " + string(policy) + "\nTask with current history and evidence:\n" + string(promptTask)
	runctx, cancel := context.WithTimeout(ctx, time.Duration(c.TimeoutSeconds*float64(time.Second)))
	defer cancel()
	result, e := invoke(runctx, c, w, stateDir, inv.ID, resume, native.NativeSessionID, prompt, func(id string) error {
		if !validNativeID(id) {
			return fmt.Errorf("provider emitted invalid session identifier")
		}
		if native.NativeSessionID != "" && native.NativeSessionID != id {
			return fmt.Errorf("provider session identifier changed unexpectedly")
		}
		native.NativeSessionID = id
		native.NativeObserved = true
		inv.NativeSessionID = id
		if e := writeJSON(statePath, native); e != nil {
			return e
		}
		return writeJSON(invocationPath, inv)
	})
	if e != nil {
		inv.Status = "error"
		inv.Error = e.Error()
		_ = writeJSON(invocationPath, inv)
		return e
	}
	if native.NativeSessionID == "" {
		inv.Status = "error"
		inv.Error = "provider returned no native session identity"
		_ = writeJSON(invocationPath, inv)
		return errors.New(inv.Error)
	}
	if e = validateOutcome(result, w.Role); e != nil {
		inv.Status = "error"
		inv.Error = e.Error()
		_ = writeJSON(invocationPath, inv)
		return e
	}
	inv.Outcome = &result
	inv.Status = "final"
	if e = writeJSON(invocationPath, inv); e != nil {
		return e
	}
	if e = applyPending(store, w, inv, stateDir); e != nil {
		return e
	}
	return emit(out, inv.Receipt)
}
func validateOutcome(o Outcome, role string) error {
	if strings.TrimSpace(o.Summary) == "" {
		return fmt.Errorf("provider outcome needs nonblank summary")
	}
	allowed := o.Outcome == "question" || o.Outcome == "blocked" || role == "implementer" && o.Outcome == "submitted" || role == "verifier" && (o.Outcome == "passed" || o.Outcome == "failed")
	if !allowed {
		return fmt.Errorf("provider outcome %q is invalid for %s", o.Outcome, role)
	}
	for _, e := range o.Evidence {
		if strings.TrimSpace(e) == "" {
			return fmt.Errorf("provider evidence cannot be blank")
		}
	}
	if o.Outcome != "question" && o.Outcome != "blocked" && len(o.Evidence) == 0 {
		return fmt.Errorf("submission/verdict requires concrete evidence")
	}
	return nil
}
func applyPending(store outcomeStore, w runner.WorkerContext, inv *invocation, dir string) error {
	if inv.Outcome == nil {
		return fmt.Errorf("pending invocation has no validated outcome")
	}
	if e := validateOutcome(*inv.Outcome, w.Role); e != nil {
		return e
	}
	path := filepath.Join(dir, inv.ID+".json")
	authority, e := store.Snapshot()
	if e != nil {
		return e
	}
	if authority.StoreID != w.StoreID {
		return fmt.Errorf("pending invocation belongs to a different datastore identity")
	}
	for _, saved := range inv.Requests {
		if saved.ExpectedRevision == nil || *saved.ExpectedRevision < 0 {
			return fmt.Errorf("pending request has invalid CAS revision")
		}
		expected := outcomeRequest(w, inv, path, saved.ExpectedRevision, saved.ExpectedCommit)
		if digest(saved) != digest(expected) {
			return fmt.Errorf("pending request differs from its bound task, actor, invocation or outcome")
		}
	}
	for attempt := 0; attempt < 8; attempt++ {
		if len(inv.Requests) == 0 {
			snap, _, e := current(store, w, inv)
			if e != nil {
				return fmt.Errorf("%w: %v", errStaleOutcome, e)
			}
			r := outcomeRequest(w, inv, path, &snap.Revision, snap.AuthorityCommit)
			inv.Requests = append(inv.Requests, r)
			inv.Status = "pending"
			if e = writeJSON(path, inv); e != nil {
				return e
			}
		}
		request := inv.Requests[len(inv.Requests)-1]
		// Legacy pending requests have no committed observation. Only an exact
		// existing receipt can authorize replay; a miss must never publish them.
		if request.ExpectedCommit == "" {
			result, found, e := store.Replay(request)
			if e != nil {
				return e
			}
			if !found {
				return fmt.Errorf("%w: pending request has no committed observation", errStaleOutcome)
			}
			inv.Receipt = &result
			inv.Status = "applied"
			return writeJSON(path, inv)
		}
		result, e := store.Apply(request)
		if e == nil {
			inv.Receipt = &result
			inv.Status = "applied"
			return writeJSON(path, inv)
		}
		if !errors.Is(e, core.ErrStale) {
			return e
		}
		// ErrStale proves this operation has no committed receipt. Refresh both
		// observations only after the original claim/content are checked again.
		snap, _, e := current(store, w, inv)
		if e != nil {
			return fmt.Errorf("%w: %v", errStaleOutcome, e)
		}
		r := inv.Requests[len(inv.Requests)-1]
		r.ExpectedRevision = &snap.Revision
		r.ExpectedCommit = snap.AuthorityCommit
		inv.Requests = append(inv.Requests, r)
		if e = writeJSON(path, inv); e != nil {
			return e
		}
	}
	return fmt.Errorf("coordination store kept changing during bounded outcome commit")
}

func outcomeRequest(w runner.WorkerContext, inv *invocation, path string, revision *int64, commit string) core.Request {
	r := core.Request{OperationID: "worker:" + inv.ID, ActorID: w.ActorID, TaskID: w.Task.ID, ExpectedRevision: revision, ExpectedCommit: commit, Reason: inv.Outcome.Summary}
	switch inv.Outcome.Outcome {
	case "submitted":
		r.Action = "task.submit"
	case "passed", "failed":
		r.Action = "task.verify"
		r.Outcome = inv.Outcome.Outcome
	case "question":
		r.Action = "task.pause"
		r.Reason = "Question: " + inv.Outcome.Summary
	case "blocked":
		r.Action = "task.pause"
		r.Reason = "Blocked: " + inv.Outcome.Summary
	}
	for _, summary := range inv.Outcome.Evidence {
		r.Evidence = append(r.Evidence, core.Evidence{Kind: "agent", Summary: summary, Reference: path})
	}
	return r
}

var errStaleOutcome = errors.New("saved outcome no longer matches its claim or authored content")

// Supersession is permitted only after no request existed or receipt-first Apply
// returned ErrStale, and only for an explicitly newer currently matching claim.
func supersedePending(store *core.Store, w runner.WorkerContext, old *invocation, dir string, cause error) error {
	fresh := invocation{ClaimRevision: claimRevision(w.Task), ContentDigest: authored(w.Task)}
	if fresh.ClaimRevision <= old.ClaimRevision {
		return cause
	}
	if _, _, e := current(store, w, &fresh); e != nil {
		return fmt.Errorf("cannot supersede with stale replacement context: %w", e)
	}
	old.Status = "superseded"
	old.SupersededByClaimRevision = fresh.ClaimRevision
	old.Error = fmt.Sprintf("uncommitted outcome superseded by authorized claim revision %d: %v", fresh.ClaimRevision, cause)
	return writeJSON(filepath.Join(dir, old.ID+".json"), old)
}
