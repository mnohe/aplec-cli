package agentcli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mnohe/aplec/internal/agentharness"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"io"
	"os"
	"path/filepath"
	"strconv"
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

// unsafePermissions refuses sandbox, Windows sandbox and permission-mode
// settings that would weaken containment. Empty values are accepted because
// config applies the safe defaults. Run calls it before reading the worker
// context, so an unsafe caller configuration is refused before any context is
// read or provider launched, even when a harness supplies the rest later.
func unsafePermissions(c *Config) error {
	if c.Sandbox != "" && c.Sandbox != "read-only" && c.Sandbox != "workspace-write" {
		return fmt.Errorf("sandbox must be read-only or workspace-write")
	}
	if c.WindowsSandbox != "" && c.WindowsSandbox != "elevated" && c.WindowsSandbox != "mxc" {
		return fmt.Errorf("windows_sandbox must select an already provisioned elevated or mxc implementation")
	}
	switch c.PermissionMode {
	case "", "acceptEdits", "manual", "dontAsk", "plan":
	default:
		return fmt.Errorf("unsupported non-bypass permission_mode")
	}
	return nil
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
	if c.PermissionMode == "" {
		c.PermissionMode = "acceptEdits"
	}
	if e = unsafePermissions(c); e != nil {
		return e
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

const contentDigestVersion = 2

func planDigest(t core.Task) string {
	return digest(struct {
		Steps     []string
		Resources map[string][]string
		Current   int
	}{t.Steps, t.StepResources, t.CurrentStep})
}

func pendingPlanCurrent(task core.Task, inv *invocation) error {
	if inv.Outcome.StepPlan != nil && (inv.PromptPlanDigest == "" || inv.PromptPlanDigest != planDigest(task)) {
		return fmt.Errorf("%w: implementation plan changed after this provider input; retain the current plan and reconcile in the retained conversation", errStaleOutcome)
	}
	return nil
}

// Invocation journals predating advisory plans bound the complete plan too.
// The original dispatch context can prove that a later edit changed only that
// plan. Never reinterpret an old hash against an unrelated or resumed claim.
func contentMatches(w runner.WorkerContext, t core.Task, inv *invocation) bool {
	switch inv.ContentDigestVersion {
	case contentDigestVersion:
		return authored(t) == inv.ContentDigest
	case 0, 1:
		if core.LegacyAuthoredTaskDigest(t) == inv.ContentDigest {
			return true
		}
		return matching(w, w.Task) && claimRevision(w.Task) == inv.ClaimRevision &&
			core.LegacyAuthoredTaskDigest(w.Task) == inv.ContentDigest && authored(w.Task) == authored(t)
	default:
		return false
	}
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
	return t.State == "ongoing" && t.Claim != nil && t.ID == w.Task.ID && t.Project == w.Task.Project && t.Claim.ExecutionKey == w.ExecutionKey && t.Claim.SessionID == w.SessionID && t.Claim.Role == w.Role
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
	if !ok || snap.StoreID != w.StoreID || !matching(w, t) || t.Claim.Retired {
		return snap, t, fmt.Errorf("active task claim does not match worker context")
	}
	if problems := snap.TaskProblems[t.ID]; len(problems) > 0 {
		return snap, t, fmt.Errorf("editable task is invalid: %s", strings.Join(problems, "; "))
	}
	if claimRevision(t) != inv.ClaimRevision {
		return snap, t, fmt.Errorf("task claim was replaced or resumed after this invocation")
	}
	if w.Task.Claim != nil && w.Task.Claim.OperationID != "" && t.Claim.OperationID != w.Task.Claim.OperationID {
		return snap, t, fmt.Errorf("task claim identity differs from its dispatched attempt")
	}
	if inv.ClaimOperationID != "" && inv.ClaimOperationID != t.Claim.OperationID {
		return snap, t, fmt.Errorf("task claim identity differs from its original invocation")
	}
	if problem := core.ClaimDependencyProblem(snap, t); problem != "" {
		return snap, t, fmt.Errorf("dependency handoff changed during invocation: %s", problem)
	}
	if !contentMatches(w, t, inv) {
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
	if e := unsafePermissions(&c); e != nil {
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
	if e = runner.ValidateOwnerInstructions(w.OwnerInstructions); e != nil {
		return fmt.Errorf("worker context: %w", e)
	}
	if !filepath.IsAbs(w.Store) || !filepath.IsAbs(w.Directory) || !validNativeID(w.SessionID) || w.ExecutionKey == "" || (w.Role != "implementer" && w.Role != "verifier") {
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
	c, e = agentharness.Resolve(c, authority.Tasks[w.Task.ID].AgentHarness, authority.AgentHarness, w.Store)
	if e != nil {
		return fmt.Errorf("worker harness: %w", e)
	}
	if e = config(&c); e != nil {
		return fmt.Errorf("worker config: %w", e)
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
	native := nativeState{OwnerInstructions: w.OwnerInstructions, Version: 1, Provider: c.Provider, ConfigDigest: digest(binding), StoreID: w.StoreID, TaskID: w.Task.ID, ExecutionKey: w.ExecutionKey, Role: w.Role, SessionID: w.SessionID, Directory: filepath.Clean(w.Directory)}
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
			return fmt.Errorf("native session binding differs from provider, task, role, directory, owner instructions or config")
		}
		native = saved
	} else if !os.IsNotExist(e) {
		return e
	}
	var previous *invocation
	settings := profile(c)
	settings.StoreID, settings.TaskID, settings.SessionID = w.StoreID, w.Task.ID, w.SessionID
	if e = writeJSON(filepath.Join(stateDir, "profile.json"), settings); e != nil {
		return e
	}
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
	inv := &invocation{ID: uuid(), ClaimRevision: claimRevision(w.Task), ContentDigest: authored(w.Task), ContentDigestVersion: contentDigestVersion, Status: "starting", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	snap, task, e := current(store, w, inv)
	if e != nil {
		return e
	}
	inv.PromptPlanDigest = planDigest(task)
	inv.ClaimOperationID = task.Claim.OperationID
	inv.DependencyInputs = task.Claim.DependencyInputs
	if previous != nil && previous.Receipt == nil && native.NativeSessionID == "" {
		return fmt.Errorf("interrupted invocation has no retained provider session; refusing a fresh conversation")
	}
	if previous != nil && native.NativeSessionID != "" && !native.NativeObserved {
		return fmt.Errorf("provider session was allocated but no native initialization was observed; refusing to resume an unconfirmed conversation; inspect retained logs")
	}
	resume := native.NativeSessionID != ""
	runctx, cancel := context.WithTimeout(ctx, time.Duration(c.TimeoutSeconds*float64(time.Second)))
	defer cancel()
	var stopAttestation func()
	if c.Provider == "codex" && c.WindowsSandbox == "mxc" && w.OperationProtocol == 2 {
		stopAttestation, e = runner.StartOperationAttestation(runctx, contextPath)
		if e != nil {
			return fmt.Errorf("start MXC operation liveness for this worker: %w", e)
		}
		if stopAttestation != nil {
			defer stopAttestation()
		}
	}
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
	type note struct{ Action, Execution, Reason, At string }
	notes := []note{}
	for _, event := range task.History {
		notes = append(notes, note{event.Action, event.ExecutionKey, event.Reason, event.At})
	}
	evidence := append([]core.Evidence{}, task.Evidence...)
	selected := struct {
		ID, Title, Scope                        string
		Steps, AcceptanceCriteria, Dependencies []string
		Evidence                                []core.Evidence
		History                                 []note
		CurrentStep                             int
		StepResources                           map[string][]string
	}{task.ID, task.Title, task.Scope, task.Steps, task.AcceptanceCriteria, task.Dependencies, evidence, notes, task.CurrentStep, task.StepResources}
	promptTask, _ := json.MarshalIndent(selected, "", "  ")
	previousInputs := task.DependencyInputs
	if previous != nil && previous.DependencyInputs != nil {
		previousInputs = previous.DependencyInputs
	}
	type inputHandoff struct {
		Binding  core.DependencyInput `json:"binding"`
		Evidence []core.Evidence      `json:"evidence,omitempty"`
	}
	inputs := make(map[string]inputHandoff, len(inv.DependencyInputs))
	for parent, binding := range inv.DependencyInputs {
		inputs[parent] = inputHandoff{Binding: binding, Evidence: snap.Tasks[parent].Evidence}
	}
	inputContext, _ := json.MarshalIndent(struct {
		Previous map[string]core.DependencyInput `json:"previous"`
		Current  map[string]inputHandoff         `json:"current"`
	}{previousInputs, inputs}, "", "  ")
	policy, _ := json.Marshal(core.EffectivePolicy(snap, task))
	prompt := "Work only inside this explicitly authorized directory: " + w.Directory + ". You are the task " + w.Role + ". Do not modify coordination datastores or run Aplec state-changing commands. Do not claim Supervisor authority. Do not include tracker identifiers in product files, commit messages or pull request text. Imported provenance paths are references, not execution authorization. Complete the requested work and checks; a successful process exit is not success. If progress must stop, return outcome waiting with a typed wait_gate: kind question and value containing only the question, or kind resource and value naming the required resource. Put instructions and checks in the task definition or steps, not inside the question gate. Never request a parked gate or supply a gate ID: only the Supervisor parks work and the core assigns gate identity. Return only the requested JSON object: outcome, nonblank summary, concrete evidence strings, wait_gate (null when not waiting), step_plan (null when unchanged), and output (null without an immutable submitted artifact). Implementers may return submitted or waiting. Verifiers may return passed, failed or waiting. A failed verdict requires direct, reproducible evidence that a recorded requirement or submission claim is false. Use a waiting question for a finding that needs a Supervisor decision and a resource wait for an unavailable requirement. Preserve prior attempts and resume the retained conversation.\nEffective policy: " + string(policy) + "\nTask with current history and evidence:\n" + string(promptTask)
	prompt += "\nWorker context path: " + contextPath + "\nOperation resource directory: " + w.ResourceDirectory
	prompt += "\nUse only resource bindings and configured operation adapters supplied for this exact task attempt, never an imported provenance path. AdmissionResources are availability checks only, not execution leases. If a necessary operation adapter is missing, return a question wait gate and exit so the operator can supply it. A configured adapter may return exit 75 with a typed resource gate; return that gate with operation:true and preserve the conversation. Question gates use operation:false or null. Use adapters only under the existing execution permissions; a resource lease grants no extra authorization. Do not edit operation pool metadata directly. Scope and acceptance criteria define the task. Steps are optional and you may revise them to meet acceptance. An implementer may return a step_plan with submitted or waiting: steps is the complete instruction list; step_resources is null to retain bindings or a complete list of {step, resources} bindings; current_step is null to retain the cursor or its remapped position. Keep the same required resources and current leases. Return step_plan null for no revision; verifiers must return null. The controller applies an admissible plan atomically with the outcome, without changing your claim or conversation."
	prompt += "\nDependency handoffs for this exact attempt:\n" + string(inputContext) + "\nUse the pinned outputs, not a mutable latest branch. If inputs changed, inspect the replacement and reconcile your saved work in this retained conversation before returning a result. Prior work and evidence must be preserved. Parent verification and closure alone do not request new implementation. An implementer may supply output with its submission: kind git_commit names the full immutable commit ID, or kind sha256 names a content-addressed output manifest. Never invent a reference; use output null if no immutable handoff is available. Verifiers return output null. A controller may bind a reviewed published output later."
	prompt += "\nOnly an operation wrapper exit of 75 with its typed catalog resource gate reports contention. Use the exact catalog key as its value. For a worker-binding or containment error, preserve the diagnostic in evidence and return a question asking how to resolve it if progress requires the operation."
	prompt += "\nQuestions identify the exact issue and opening operation, without caller-selected identities or actor grants. Preserve the supplied owner scope; a task or role label cannot manufacture permission."
	prompt += "\nReturn checks null unless reporting actual specification-bound verification observations. A spec-bound verifier supplies one checks entry per selected acceptance unit: a concrete summary, retained evidence reference, and check containing spec_id, revision_id, unit {requirement, variant}, exact submission artifact {kind, value}, named check, environment and observed outcome. Use the supplied immutable bindings and actual output; never infer a pass from task completion, provider identity or process exit. Skipped and unavailable observations cannot satisfy a passed verdict. Implementers return checks null."
	prompt += "\nReturn assessments null when not reporting a completed semantic assessment, especially while waiting. For ordinary specification-bound completion, report assessment drafts for the bound specifications using {spec_id, findings, evidence, limitations}. Findings use the same semantic format as spec diff: id, requirement, variant, verdict (violation|suspected|insufficient_evidence|conformant), confidence (high|medium|low), requires, observed, remediation, evidence (check IDs). Account for every declared obligation, including unassessed gaps as insufficient_evidence. Missing tests alone do not prove a violation. Only actual successful relevant behavioural evidence supports conformant. Evidence entries contain id, component, exact absolute program argv, exit_code, and retained actual output from checks performed in this attempt. Explain specification requires X, product does Y, addressing this requires Z. The controller binds these judgments to this exact task claim, product checkout bytes, governing specifications, provider/model/session, retained event logs and usage, then stores the same durable assessment format as explicit spec diff. This uses the existing invocation and does not request another model assessment. Disclose limits and distinguish reported checks from independent verification."
	prompt = ownerContextPrompt(w.OwnerInstructions, prompt)
	{
		prompt = strings.Replace(prompt, "Do not modify coordination datastores or run Aplec state-changing commands.", "You may edit the task's authored specification and assessments in its task file. Do not edit queue membership, execution ownership, resource custody or operation journals, or run Aplec state-changing commands.", 1)
		_, document, readErr := core.ReadTaskFile(w.Store, snap, task.ID)
		if document != nil {
			prompt += "\nCurrent editable task document (including uncommitted changes):\n" + string(document)
		}
		if readErr != nil {
			prompt += "\nTask document needs attention: " + readErr.Error() + ". Highlight this inconsistency before dependent work."
		}
		prompt += "\nThe task document is editable authoring, distinct from execution ownership. Compare it with the recorded contract and highlight changed scope, criteria, assessments or answers before relying on old evidence. Execution status, queue membership and resource custody remain controller-owned. Git commit IDs are not durable task or session identities."
	}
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
	if stopAttestation != nil {
		stopAttestation()
	}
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
	if e = validateFreshOutcome(result, w.Role); e != nil {
		inv.Status = "error"
		inv.Error = e.Error()
		_ = writeJSON(invocationPath, inv)
		return e
	}
	inv.Outcome = &result
	if e = bindAssessments(ctx, c, w, snap, inv, stateDir); e != nil {
		inv.Status = "error"
		inv.Error = e.Error()
		_ = writeJSON(invocationPath, inv)
		return e
	}
	inv.Status = "final"
	if e = writeJSON(invocationPath, inv); e != nil {
		return e
	}
	if e = applyPending(store, w, inv, stateDir); e != nil {
		return e
	}
	return emit(out, inv.Receipt)
}

func validateFreshOutcome(outcome Outcome, role string) error {
	if outcome.Outcome == "question" || outcome.Outcome == "blocked" {
		return fmt.Errorf("new provider outcomes require typed waiting, not %q", outcome.Outcome)
	}
	return validateOutcome(outcome, role)
}

func validateOutcome(o Outcome, role string) error {
	if strings.TrimSpace(o.Summary) == "" {
		return fmt.Errorf("provider outcome needs nonblank summary")
	}
	// Legacy question/blocked outcomes remain readable for retained invocation
	// replay. New provider schemas and prompts expose only typed waiting.
	allowed := o.Outcome == "waiting" || o.Outcome == "question" || o.Outcome == "blocked" || role == "implementer" && o.Outcome == "submitted" || role == "verifier" && (o.Outcome == "passed" || o.Outcome == "failed")
	if !allowed {
		return fmt.Errorf("provider outcome %q is invalid for %s", o.Outcome, role)
	}
	if o.Output != nil && (role != "implementer" || o.Outcome != "submitted") {
		return fmt.Errorf("only implementation submission can publish an output reference")
	}
	if o.StepPlan != nil {
		if role != "implementer" || (o.Outcome != "submitted" && o.Outcome != "waiting") || o.StepPlan.Steps == nil {
			return fmt.Errorf("only implementation submission or waiting may include an explicit step plan")
		}
		for _, step := range o.StepPlan.Steps {
			if strings.TrimSpace(step) == "" {
				return fmt.Errorf("implementation instructions cannot be blank")
			}
		}
		seen := map[int]bool{}
		for _, binding := range o.StepPlan.StepResources {
			if binding.Step < 0 || binding.Step >= len(o.StepPlan.Steps) || seen[binding.Step] {
				return fmt.Errorf("step resource binding requires one distinct valid plan position")
			}
			seen[binding.Step] = true
		}
	}
	for _, e := range o.Evidence {
		if strings.TrimSpace(e) == "" {
			return fmt.Errorf("provider evidence cannot be blank")
		}
	}
	if len(o.Checks) > 256 || len(o.Checks) > 0 && (role != "verifier" || o.Outcome != "passed" && o.Outcome != "failed") {
		return fmt.Errorf("only verification verdicts may carry up to 256 conformance checks")
	}
	for _, evidence := range o.Checks {
		if strings.TrimSpace(evidence.Summary) == "" || strings.TrimSpace(evidence.Reference) == "" {
			return fmt.Errorf("conformance evidence requires a concrete summary and retained reference")
		}
	}
	if o.Outcome == "waiting" {
		if o.WaitGate == nil || (o.WaitGate.Kind != "question" && o.WaitGate.Kind != "resource") || strings.TrimSpace(o.WaitGate.Value) == "" || o.WaitGate.ID != "" {
			return fmt.Errorf("waiting requires a question or resource gate without a supplied ID")
		}
		if o.WaitGate.Operation && o.WaitGate.Kind != "resource" {
			return fmt.Errorf("only resource waits can request operation scope")
		}
	} else if o.WaitGate != nil {
		return fmt.Errorf("only waiting outcomes may contain a wait gate")
	}
	if o.Outcome != "waiting" && o.Outcome != "question" && o.Outcome != "blocked" && len(o.Evidence) == 0 && len(o.Checks) == 0 {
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
			if err := validateFreshOutcome(*inv.Outcome, w.Role); err != nil {
				return err
			}
			snap, task, e := current(store, w, inv)
			if e != nil {
				return fmt.Errorf("%w: %v", errStaleOutcome, e)
			}
			if e = pendingPlanCurrent(task, inv); e != nil {
				return e
			}
			// A legacy final without a request can bind its original claim after
			// validating the current attempt. Saved requests keep their old shape.
			inv.ClaimOperationID = task.Claim.OperationID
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
		if request.ExpectedCommit == "" || inv.Outcome.Outcome == "question" || inv.Outcome.Outcome == "blocked" {
			result, found, e := store.Replay(request)
			if e != nil {
				return e
			}
			if !found {
				return fmt.Errorf("%w: legacy pending outcome requires its already committed exact receipt", errStaleOutcome)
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
		snap, task, e := current(store, w, inv)
		if e != nil {
			return fmt.Errorf("%w: %v", errStaleOutcome, e)
		}
		if e = pendingPlanCurrent(task, inv); e != nil {
			return e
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
	r := core.Request{OperationID: "worker:" + inv.ID, ExecutionKey: w.ExecutionKey, TaskID: w.Task.ID, ExpectedRevision: revision, ExpectedCommit: commit, ExpectedClaim: inv.ClaimOperationID, Reason: inv.Outcome.Summary}
	r.CompletionAssessments = inv.Assessments
	r.Output = inv.Outcome.Output
	if plan := inv.Outcome.StepPlan; plan != nil {
		r.StepPlan = &core.StepPlan{Steps: plan.Steps, CurrentStep: plan.CurrentStep}
		if plan.StepResources != nil {
			r.StepPlan.StepResources = make(map[string][]string, len(plan.StepResources))
			for _, binding := range plan.StepResources {
				r.StepPlan.StepResources[strconv.Itoa(binding.Step)] = binding.Resources
			}
		}
	}
	switch inv.Outcome.Outcome {
	case "waiting":
		r.Action = "task.wait"
		gate := *inv.Outcome.WaitGate
		r.WaitGate = &gate
	case "submitted":
		r.Action = "task.submit"
	case "passed", "failed":
		r.Action = "task.verify"
		r.Outcome = inv.Outcome.Outcome
	case "question":
		r.Action = "task.wait"
		r.WaitGate = &core.WaitGate{Kind: "question", Value: inv.Outcome.Summary}
	case "blocked":
		// A provider's unstructured statement cannot grant a resource or decide
		// a parked condition. Preserve it as a question for an authorized human.
		r.Action = "task.wait"
		r.WaitGate = &core.WaitGate{Kind: "question", Value: inv.Outcome.Summary}
	}
	for _, summary := range inv.Outcome.Evidence {
		r.Evidence = append(r.Evidence, core.Evidence{Kind: "agent", Summary: summary, Reference: path})
	}
	for _, observed := range inv.Outcome.Checks {
		check := observed.Check
		r.Evidence = append(r.Evidence, core.Evidence{Kind: "check", Summary: observed.Summary, Reference: observed.Reference, Check: &check})
	}
	return r
}

var errStaleOutcome = errors.New("saved outcome no longer matches its claim or authored content")

// Supersession is permitted only after no request existed or receipt-first Apply
// returned ErrStale, and only for an explicitly newer currently matching claim.
func supersedePending(store *core.Store, w runner.WorkerContext, old *invocation, dir string, cause error) error {
	fresh := invocation{ClaimRevision: claimRevision(w.Task), ContentDigest: authored(w.Task), ContentDigestVersion: contentDigestVersion}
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
