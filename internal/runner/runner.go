// Package runner dispatches explicitly configured CLI commands after transactional claims.
package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mnohe/aplec/internal/core"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

type Command struct {
	OwnerInstructions []string          `json:"owner_instructions,omitempty"`
	Component         string            `json:"component,omitempty"`
	ContactProbe      *ContactProbe     `json:"contact_probe,omitempty"`
	Name              string            `json:"name"`
	Store             string            `json:"store"`
	Project           string            `json:"project,omitempty"`
	ExecutionKey      string            `json:"-"` // Derived from the configured command name for continuation routing.
	Role              string            `json:"role"`
	Executable        string            `json:"executable"`
	Directory         string            `json:"directory"`
	Args              []string          `json:"args,omitempty"`
	ResumeArgs        []string          `json:"resume_args,omitempty"`
	Env               map[string]string `json:"env,omitempty"`
}
type Config struct {
	ContactTimeoutSeconds float64                                      `json:"contact_timeout_seconds,omitempty"`
	PlannerExecutable     string                                       `json:"planner_executable,omitempty"`
	SessionStarted        func(context.Context, Session) func(Session) `json:"-"`
	Started               func() error                                 `json:"-"`
	StopRequested         func() (stop, now bool)                      `json:"-"`
	ClearQueueOnStop      func() bool                                  `json:"-"`
	Stores                []string                                     `json:"stores"`
	Commands              []Command                                    `json:"commands"`
	MaxWorkers            int                                          `json:"max_workers,omitempty"`
	IntervalSeconds       float64                                      `json:"interval_seconds,omitempty"`
	MaxRecoveries         *int                                         `json:"max_recoveries,omitempty"`
	RecoveryDelaySeconds  float64                                      `json:"recovery_delay_seconds,omitempty"`
	ResourceDirectory     string                                       `json:"resource_directory,omitempty"`
	CoordinatorKey        string                                       `json:"-"` // Internal coordinator routing key.
	ResourceProbes        []ResourceProbe                              `json:"resource_probes,omitempty"`
	Interval              time.Duration                                `json:"-"`
	Output                io.Writer                                    `json:"-"`
	DrainRequested        func() bool                                  `json:"-"`
	ScanCompleted         func() error                                 `json:"-"`
	RegisteredStores      func() ([]string, error)                     `json:"-"`
	stopProcessTree       func(*processTree) error                     // Scoped containment fault injection; never configurable through JSON.
}

type Session struct {
	OwnerInstructions    []string       `json:"owner_instructions,omitempty"`
	LastContactAt        string         `json:"last_contact_at,omitempty"`
	OperationProtocol    int            `json:"operation_protocol,omitempty"`
	ResourceSlots        map[string]int `json:"resource_slots,omitempty"`
	Resources            []string       `json:"resources,omitempty"`
	ResourceDirectory    string         `json:"resource_directory,omitempty"`
	SessionID            string         `json:"session_id"`
	StoreID              string         `json:"store_id"`
	TaskID               string         `json:"task_id"`
	Project              string         `json:"project,omitempty"`
	ExecutionKey         string         `json:"execution_key"`
	Role                 string         `json:"role"`
	CommandName          string         `json:"command_name"`
	Directory            string         `json:"directory"`
	Executable           string         `json:"executable"`
	Args                 []string       `json:"args"`
	ContextPath          string         `json:"context_path"`
	LogPath              string         `json:"log_path"`
	MonitorPID           int            `json:"monitor_pid"`
	PID                  int            `json:"pid,omitempty"`
	ProcessIdentity      string         `json:"process_identity,omitempty"`
	BootID               string         `json:"boot_id,omitempty"`
	Status               string         `json:"status"`
	Attempt              int            `json:"attempt"`
	RecoveryFailures     *int           `json:"recovery_failures,omitempty"`
	FailureAttempt       int            `json:"failure_attempt,omitempty"`
	ClaimRevision        int64          `json:"claim_revision"`
	ClaimOperationID     string         `json:"claim_operation_id,omitempty"`
	DependencyCheckpoint string         `json:"dependency_checkpoint,omitempty"`
	StartedAt            string         `json:"started_at"`
	EndedAt              string         `json:"ended_at,omitempty"`
	ExitCode             *int           `json:"exit_code,omitempty"`
	Detail               string         `json:"detail,omitempty"`
}
type WorkerContext struct {
	OwnerInstructions []string                     `json:"owner_instructions,omitempty"`
	Specifications    map[string]core.SpecRevision `json:"specifications,omitempty"`
	OperationProtocol int                          `json:"operation_protocol,omitempty"`
	Store             string                       `json:"store"`
	StoreID           string                       `json:"store_id"`
	Task              core.Task                    `json:"task"`
	ExecutionKey      string                       `json:"execution_key"`
	SessionID         string                       `json:"session_id"`
	Role              string                       `json:"role"`
	Directory         string                       `json:"directory"`
	ResourceDirectory string                       `json:"resource_directory,omitempty"`
	Policy            core.Policy                  `json:"policy"`
	Instructions      []string                     `json:"instructions"`
}
type storeRun struct {
	path     string
	stateDir string
	store    *core.Store
	lock     *os.File
	sessions map[string]*Session
}
type worker struct {
	contactProbe     *ContactProbe
	contactResult    chan bool
	contactCancel    context.CancelFunc
	nextContact      time.Time
	contactRecovery  bool
	sessionFinished  func(Session)
	store            *storeRun
	session          *Session
	command          *exec.Cmd
	done             chan error
	log              *os.File
	directoryLock    *os.File
	resourceLocks    []*os.File
	tree             *processTree
	context          WorkerContext
	dependencyChange string
}

func LockDaemon(path string) (*os.File, error) { return acquireLock(path) }
func id() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func atomicJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".aplec-write-*")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(append(data, '\n'))
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(temp, path)
}
func save(st *storeRun, s *Session) error {
	return atomicJSON(filepath.Join(st.stateDir, s.SessionID+".session.json"), s)
}
func (c Config) say(format string, args ...any) {
	if c.Output != nil {
		fmt.Fprintf(c.Output, format+"\n", args...)
	}
}
func canonical(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("path is required")
	}
	a, e := filepath.Abs(p)
	return filepath.Clean(a), e
}

func validate(c *Config) error {
	if c.ContactTimeoutSeconds == 0 {
		c.ContactTimeoutSeconds = 1800
	}
	if c.ContactTimeoutSeconds < 0 {
		return fmt.Errorf("contact_timeout_seconds must be positive")
	}
	if c.ResourceDirectory != "" && !filepath.IsAbs(c.ResourceDirectory) {
		return fmt.Errorf("resource_directory must be absolute")
	}
	if len(c.Stores) == 0 && c.RegisteredStores == nil {
		return fmt.Errorf("at least one datastore is required")
	}
	if len(c.Commands) == 0 && c.RegisteredStores == nil && c.CoordinatorKey == "" {
		return fmt.Errorf("explicit runner commands are required")
	}
	if c.MaxWorkers == 0 {
		c.MaxWorkers = 1
	}
	if c.MaxWorkers < 1 {
		return fmt.Errorf("max_workers must be positive")
	}
	if c.Interval <= 0 {
		c.Interval = time.Duration(c.IntervalSeconds * float64(time.Second))
	}
	if c.Interval <= 0 {
		c.Interval = 2 * time.Second
	}
	if c.MaxRecoveries == nil {
		n := 2
		c.MaxRecoveries = &n
	}
	if *c.MaxRecoveries < 0 {
		return fmt.Errorf("max_recoveries cannot be negative")
	}
	if c.RecoveryDelaySeconds <= 0 {
		c.RecoveryDelaySeconds = 60
	}
	seen := map[string]bool{}
	var paths []string
	for _, p := range c.Stores {
		a, e := canonical(p)
		if e != nil {
			return e
		}
		if !seen[a] {
			seen[a] = true
			paths = append(paths, a)
		}
	}
	sort.Strings(paths)
	c.Stores = paths
	names := map[string]bool{}
	for i := range c.Commands {
		cmd := &c.Commands[i]
		if err := ValidateOwnerInstructions(cmd.OwnerInstructions); err != nil {
			return fmt.Errorf("command %s: %w", cmd.Name, err)
		}
		if cmd.Component != "*" && !core.ValidComponent(cmd.Component) {
			return fmt.Errorf("command %s has an invalid component selector", cmd.Name)
		}
		if p := cmd.ContactProbe; p != nil && (strings.TrimSpace(p.Executable) == "" || p.TimeoutSeconds < 0 || p.IntervalSeconds < 0) {
			return fmt.Errorf("command %s has an invalid contact probe", cmd.Name)
		}
		if strings.TrimSpace(cmd.Name) == "" || names[cmd.Name] {
			return fmt.Errorf("commands need distinct names")
		}
		names[cmd.Name] = true
		cmd.ExecutionKey = cmd.Name
		if cmd.Store == "" {
			return fmt.Errorf("command %s needs an explicit store", cmd.Name)
		}
		a, e := canonical(cmd.Store)
		if e != nil {
			return e
		}
		cmd.Store = a
		if !seen[a] {
			return fmt.Errorf("command %s datastore is outside configured stores", cmd.Name)
		}
		cmd.Role = strings.ToLower(cmd.Role)
		if cmd.Role == "" {
			cmd.Role = "implementer"
		}
		if cmd.Role != "implementer" && cmd.Role != "verifier" {
			return fmt.Errorf("command %s role must be implementer or verifier", cmd.Name)
		}
		if !filepath.IsAbs(cmd.Executable) || !filepath.IsAbs(cmd.Directory) {
			return fmt.Errorf("command %s executable and directory must be absolute", cmd.Name)
		}
		cmd.Directory = filepath.Clean(cmd.Directory)
		st, e := os.Stat(cmd.Directory)
		if e != nil {
			return e
		}
		if !st.IsDir() {
			return fmt.Errorf("command directory is not a directory")
		}
		st, e = os.Stat(cmd.Executable)
		if e != nil {
			return e
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("command executable is not a file")
		}
		for k, v := range cmd.Env {
			if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
				return fmt.Errorf("invalid environment for command %s", cmd.Name)
			}
		}
	}
	c.CoordinatorKey = "coordinator"
	return validateProbes(c)
}

func openStores(c Config) ([]*storeRun, error) {
	var all []*storeRun
	products := map[string]string{}
	fail := func(err error) ([]*storeRun, error) {
		for _, s := range all {
			s.store.Close()
			s.lock.Close()
		}
		return nil, err
	}
	for _, p := range c.Stores {
		info, err := os.Stat(p)
		if err != nil {
			return fail(err)
		}
		if !info.IsDir() {
			return fail(fmt.Errorf("datastore %s is not a dedicated Git repository", p))
		}
		observed, err := core.ReadSnapshot(p)
		if err != nil {
			return fail(err)
		}
		if prior := products[observed.ProductID]; prior != "" {
			return fail(fmt.Errorf("product %s is already registered at %s; distinct stores cannot share a product identifier", observed.ProductID, prior))
		}
		products[observed.ProductID] = p
		stateDir := p + ".runtime"
		if err = os.MkdirAll(stateDir, 0700); err != nil {
			return fail(err)
		}
		lock, err := acquireLock(filepath.Join(stateDir, "monitor.lock"))
		if err != nil {
			data, _ := os.ReadFile(filepath.Join(stateDir, "daemon-lock.json"))
			var owner struct {
				PID int `json:"pid"`
			}
			_ = json.Unmarshal(data, &owner)
			return fail(fmt.Errorf("store %s already has a daemon (PID %d): %w", p, owner.PID, err))
		}
		if err := atomicJSON(filepath.Join(stateDir, "daemon-lock.json"), map[string]int{"pid": os.Getpid()}); err != nil {
			lock.Close()
			return fail(err)
		}
		store, err := core.Open(p)
		if err != nil {
			lock.Close()
			return fail(err)
		}
		st := &storeRun{path: p, stateDir: stateDir, store: store, lock: lock, sessions: map[string]*Session{}}
		all = append(all, st)
		snap, err := store.Snapshot()
		if err != nil {
			return fail(err)
		}
		files, err := filepath.Glob(filepath.Join(stateDir, "*.session.json"))
		if err != nil {
			return fail(err)
		}
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				return fail(err)
			}
			var session Session
			if err = json.Unmarshal(data, &session); err != nil {
				return fail(fmt.Errorf("invalid session %s: %w", f, err))
			}
			if session.StoreID != snap.StoreID || session.SessionID == "" || filepath.Base(f) != session.SessionID+".session.json" || !filepath.IsAbs(session.Directory) {
				return fail(fmt.Errorf("invalid or foreign recovery session %s", f))
			}
			st.sessions[session.SessionID] = &session
		}
	}
	return all, nil
}

func sessionAlive(s *Session) bool {
	if !processAlive(s.PID) {
		return false
	}
	current := processIdentity(s.PID)
	return s.ProcessIdentity == "" || current == "" || current == s.ProcessIdentity
}
func matching(t core.Task, s *Session) bool {
	return t.Claim != nil && t.Claim.ExecutionKey == s.ExecutionKey && t.Claim.Role == s.Role && t.Claim.SessionID == s.SessionID
}

// A fresh, explicit semantic resume authorizes another process for the same session.
func approvedResume(t core.Task, s *Session) bool {
	if !matching(t, s) || (s.Status != "exited" && s.Status != "recovered") {
		return false
	}
	for i := len(t.History) - 1; i >= 0; i-- {
		e := t.History[i]
		if e.Action == "task.claim" || e.Action == "task.resume" {
			return e.Revision > s.ClaimRevision && e.ExecutionKey == s.ExecutionKey
		}
	}
	return false
}
func retainedSession(st *storeRun, snap core.Snapshot, t core.Task, cmd Command) (*Session, error) {
	// The task's retained identity is authoritative. Command names are mutable
	// labels and timestamps cannot select the conversation a claim resumed.
	sessionID := core.RetainedTaskSession(t, cmd.ExecutionKey, cmd.Role)
	if t.Claim != nil {
		if t.Claim.ExecutionKey != cmd.ExecutionKey || t.Claim.Role != cmd.Role {
			return nil, nil
		}
		sessionID = t.Claim.SessionID
	}
	if sessionID == "" {
		return nil, nil
	}
	s := st.sessions[sessionID]
	if s == nil {
		if t.Claim == nil {
			// An unclaimed continuation can be taken with a fresh session when its
			// previous runtime no longer exists. Claimed/uncertain launches never
			// use this fallback: their ownership must be reconciled first.
			return nil, nil
		}
		return nil, fmt.Errorf("command %s requires missing retained session %s; resolve its active ownership before resuming", cmd.Name, sessionID)
	}
	if s.StoreID != snap.StoreID || s.TaskID != t.ID || s.ExecutionKey != cmd.ExecutionKey {
		return nil, fmt.Errorf("command %s does not match retained session %s identity", cmd.Name, sessionID)
	}
	if s.Role != cmd.Role {
		if t.Claim != nil {
			return nil, fmt.Errorf("command %s does not match retained session %s role", cmd.Name, sessionID)
		}
		// A distinct phase under the same waived actor needs its own session.
		return nil, nil
	}
	return s, nil
}
func environment(extra map[string]string) []string {
	values := map[string]string{}
	for _, v := range os.Environ() {
		k, value, ok := strings.Cut(v, "=")
		// Daemon export settings and ingestion credentials are process-scoped.
		// Inheriting them could activate a provider's raw log exporter. A trusted
		// command binding may still explicitly supply its own OTEL_* settings.
		if ok && !strings.HasPrefix(strings.ToUpper(k), "OTEL_") {
			values[k] = value
		}
	}
	for k, v := range extra {
		values[k] = v
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+values[k])
	}
	return out
}
func arguments(cmd Command, s *Session, resume bool) []string {
	template := cmd.Args
	if resume && cmd.ResumeArgs != nil {
		template = cmd.ResumeArgs
	}
	replacer := strings.NewReplacer("{store}", cmd.Store, "{task_id}", s.TaskID, "{project}", s.Project, "{session_id}", s.SessionID, "{role}", s.Role, "{context_path}", s.ContextPath)
	out := make([]string, len(template))
	for i, a := range template {
		out[i] = replacer.Replace(a)
	}
	return out
}

// reconcile records a stopped process without fabricating a submission or verdict.
// Only a still-matching claim is released; a worker's semantic transition wins.
func reconcile(c Config, st *storeRun, s *Session, detail string, uncertain bool) error {
	snap, err := st.store.Snapshot()
	if err != nil {
		return err
	}
	return reconcileObserved(c, st, s, detail, uncertain, snap)
}
func reconcileObserved(c Config, st *storeRun, s *Session, detail string, uncertain bool, snap core.Snapshot) error {
	t, ok := snap.Tasks[s.TaskID]
	if !ok || !matching(t, s) || runningAttemptReplaced(t, s) {
		return nil
	}
	if c.StopRequested != nil {
		if stop, now := c.StopRequested(); stop && now && !uncertain {
			action := "task.release"
			{
				action = "task.settle"
			}
			_, err := st.store.Apply(core.Request{Action: action, ExecutionKey: s.ExecutionKey, TaskID: t.ID, OperationID: id(), ExpectedClaim: t.Claim.OperationID, Reason: "Explicit immediate daemon shutdown after execution cleanup"})
			return err
		}
	}
	if (t.Outcome != "" || t.Claim.Retired || t.Claim.Yielded) && !uncertain {
		_, err := st.store.Apply(core.Request{Action: "task.settle", ExecutionKey: s.ExecutionKey, TaskID: t.ID, OperationID: id(), ExpectedClaim: t.Claim.OperationID, Reason: "Execution stopped and ownership reconciled: " + detail})
		return err
	}
	if !uncertain && (s.DependencyCheckpoint != "" || core.ClaimDependencyProblem(snap, t) != "") {
		return reconcileDependencyCheckpoint(c, st, s, detail, snap)
	}
	if s.RecoveryFailures == nil {
		// Legacy sidecars counted launches. Preserve their conservative budget.
		n := max(0, s.Attempt-1)
		s.RecoveryFailures = &n
	}
	if s.FailureAttempt != s.Attempt {
		*s.RecoveryFailures++
		s.FailureAttempt = s.Attempt
		if err := save(st, s); err != nil {
			return err
		}
	}
	retry := ""
	if !uncertain && *s.RecoveryFailures <= *c.MaxRecoveries {
		retry = time.Now().Add(time.Duration(c.RecoveryDelaySeconds * float64(time.Second))).UTC().Format(time.RFC3339Nano)
	}
	request := core.Request{OperationID: id(), ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, ExpectedClaim: t.Claim.OperationID, Action: "task.release", ExecutionKey: s.ExecutionKey, TaskID: s.TaskID, Reason: detail, RetryAt: retry, Role: s.Role, Evidence: []core.Evidence{{Kind: "process", Summary: detail, Reference: s.LogPath}}}
	if uncertain || retry == "" {
		request.Action = "task.wait"
		request.WaitGate = &core.WaitGate{Kind: "question", Value: "Inspect the stopped worker and decide whether to resume: " + detail}
	}
	result, err := st.store.Apply(request)
	if errors.Is(err, core.ErrStale) {
		return nil
	}
	if err == nil && !uncertain && result.Task != nil && result.Task.Claim != nil && result.Task.Claim.OperationID == s.ClaimOperationID {
		// The wait/release records what happened, but cannot itself establish
		// process disposition. This path is reached only after observed cleanup.
		_, err = st.store.Apply(core.Request{Action: "task.settle", TaskID: s.TaskID, ExpectedClaim: s.ClaimOperationID, OperationID: id(), Reason: "Stopped worker and process-tree cleanup confirmed after recording its outcome"})
	}
	return err
}
func phaseExitDetail(s *Session, snap core.Snapshot, code int) string {
	t, exists := snap.Tasks[s.TaskID]
	if exists && snap.StoreID == s.StoreID {
		if t.State == "cancelled" {
			return fmt.Sprintf("worker exited %d after recorded cancellation; task remains cancelled", code)
		}
		if t.Claim != nil && !matching(t, s) {
			return fmt.Sprintf("worker exited %d after execution ownership moved to another claim", code)
		}
		for _, event := range t.History {
			if event.Revision <= s.ClaimRevision {
				continue
			}
			// Later claims belong to another invocation, including a continuation
			// under the same actor/session. Do not attribute its result to this exit.
			if event.Action == "task.claim" || event.Action == "task.resume" {
				break
			}
			if event.ExecutionKey == s.ExecutionKey && (event.Action == "task.wait" || event.Action == "task.pause" || event.Action == "task.step" || (s.Role == "implementer" && event.Action == "task.submit") || (s.Role == "verifier" && event.Action == "task.verify")) {
				return fmt.Sprintf("worker exited %d after recorded %s at revision %d; observed task state %s", code, event.Action, event.Revision, t.State)
			}
		}
		if matching(t, s) {
			return fmt.Sprintf("worker exited %d without completing its claimed phase; inspect log and retained session", code)
		}
	}
	return fmt.Sprintf("worker exited %d; claimed phase outcome is unconfirmed; inspect authoritative task history and retained session", code)
}
func finish(c Config, w *worker, processErr error) (finishErr error) {
	if w.contactCancel != nil {
		w.contactCancel()
	}
	s := w.session
	if w.sessionFinished != nil {
		defer func() {
			observation := *s
			if finishErr != nil {
				observation.Status = "uncertain"
			}
			w.sessionFinished(observation)
		}()
	}
	s.EndedAt = time.Now().UTC().Format(time.RFC3339Nano)
	s.Status = "exited"
	code := w.command.ProcessState.ExitCode()
	s.ExitCode = &code
	stop := (*processTree).stop
	if c.stopProcessTree != nil {
		stop = c.stopProcessTree
	}
	if err := stop(w.tree); err != nil {
		s.Status = "uncertain"
		s.Detail = "process tree cleanup failed: " + err.Error()
		return errors.Join(fmt.Errorf("process tree cleanup failed for session %s: %w", s.SessionID, err), save(w.store, s))
	}
	w.log.Close()
	w.directoryLock.Close()
	closeResourceLocks(w.resourceLocks)
	snap, err := w.store.store.Snapshot()
	if err != nil {
		s.Detail = fmt.Sprintf("worker exited %d; authoritative phase outcome unavailable: %v", code, err)
		return errors.Join(err, save(w.store, s))
	}
	if task, exists := snap.Tasks[s.TaskID]; exists && matching(task, s) && !approvedResume(task, s) {
		if problem := core.ClaimDependencyProblem(snap, task); problem != "" {
			if err := saveDependencyCheckpoint(w, snap, problem); err != nil {
				return err
			}
		}
	}
	s.Detail = phaseExitDetail(s, snap, code)
	if w.dependencyChange != "" {
		s.Detail = "retained input checkpoint: " + w.dependencyChange
	}
	if processErr != nil {
		s.Detail += " (" + processErr.Error() + ")"
	}
	if err := save(w.store, s); err != nil {
		return err
	}
	c.say("%s / %s / %s: process exited %d; session %s", w.store.path, s.Project, s.TaskID, code, s.SessionID)
	return reconcileObserved(c, w.store, s, s.Detail, false, snap)
}

func launch(ctx context.Context, c Config, st *storeRun, snap core.Snapshot, t core.Task, cmd Command, action string, dirLock *os.File) (*worker, error) {
	previous, err := retainedSession(st, snap, t, cmd)
	if err != nil {
		dirLock.Close()
		return nil, err
	}
	resourceLocks, resourceSlots, unavailable, err := acquireTaskLeases(c, st, t)
	if err != nil {
		dirLock.Close()
		return nil, err
	}
	if unavailable != "" {
		dirLock.Close()
		if t.State == "ready" {
			return nil, waitForResource(st, snap, t, cmd, unavailable)
		}
		return nil, nil
	}
	keepResources := false
	defer func() {
		if !keepResources {
			closeResourceLocks(resourceLocks)
		}
	}()
	session := id()
	attempt := 1
	resume := false
	if previous != nil {
		if !slices.Equal(previous.OwnerInstructions, cmd.OwnerInstructions) {
			dirLock.Close()
			return nil, fmt.Errorf("command %s changes owner instructions for retained session %s; restore the original scoped instruction before resuming", cmd.Name, previous.SessionID)
		}
		if filepath.Clean(previous.Directory) != filepath.Clean(cmd.Directory) || filepath.Clean(previous.Executable) != filepath.Clean(cmd.Executable) {
			dirLock.Close()
			return nil, fmt.Errorf("command %s changes executable or directory for retained session %s; restore its bound execution paths before resuming", cmd.Name, previous.SessionID)
		}
		session = previous.SessionID
		attempt = previous.Attempt + 1
		resume = true
		if previous.Status == "pending-push" {
			attempt = previous.Attempt
			resume = attempt > 1
		}
	}
	s := &Session{OperationProtocol: resourceOperationProtocol, SessionID: session, StoreID: snap.StoreID, TaskID: t.ID, Project: t.Project, ExecutionKey: cmd.ExecutionKey, Role: cmd.Role, CommandName: cmd.Name, Directory: cmd.Directory, Executable: cmd.Executable, MonitorPID: os.Getpid(), Status: "starting", Attempt: attempt, StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	s.OwnerInstructions = slices.Clone(cmd.OwnerInstructions)
	failures := 0
	if previous != nil {
		if previous.RecoveryFailures != nil {
			failures = *previous.RecoveryFailures
		} else {
			failures = max(0, previous.Attempt-1)
		}
	}
	s.RecoveryFailures = &failures
	s.ResourceDirectory = filepath.Dir(resourceLockPath(c, st, "resource-directory"))
	s.Resources = core.TaskResources(t)
	s.ResourceSlots = resourceSlots
	if len(s.Resources) > 0 {
		s.ResourceDirectory = filepath.Dir(resourceLockPath(c, st, s.Resources[0]))
	}
	s.ContextPath = filepath.Join(st.stateDir, session+".context.json")
	s.LogPath = filepath.Join(st.stateDir, session+fmt.Sprintf(".%d.log", attempt))
	s.Args = arguments(cmd, s, resume)
	s.BootID = hostBootID()
	if err := save(st, s); err != nil {
		dirLock.Close()
		return nil, err
	}
	claimed := core.Result{Task: &t, Revision: snap.Revision}
	if action != "adopt" {
		request := core.Request{OperationID: id(), ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, ExpectedTaskDigest: core.AuthoredTaskDigest(t), Action: action, ExecutionKey: cmd.ExecutionKey, TaskID: t.ID, SessionID: session, Role: cmd.Role}
		if t.WaitGate != nil {
			request.GateID = t.WaitGate.ID
		}
		claimed, err = st.store.Apply(request)
		if claimed.OperationID != "" && errors.Is(err, core.ErrStale) {
			// Sync can return the locally committed result after following a
			// competing upstream. Only the current authority can confirm it.
			receipt, found, readErr := st.store.Replay(request)
			if readErr != nil {
				dirLock.Close()
				return nil, fmt.Errorf("read dispatch receipt after competing publication: %w", readErr)
			}
			if found {
				claimed, err = receipt, nil
			} else {
				claimed = core.Result{}
			}
		}
	}
	s.ClaimRevision = claimed.Revision
	if err != nil {
		dirLock.Close()
		if previous != nil && claimed.OperationID == "" && (errors.Is(err, core.ErrStale) || errors.Is(err, core.ErrInvalid)) {
			// The attempted claim never became authoritative. Preserve the
			// original stopped session and its eligibility for an exact resume.
			st.sessions[previous.SessionID] = previous
			return nil, save(st, previous)
		}
		s.Status = "unclaimed"
		s.Detail = err.Error()
		if saveErr := save(st, s); saveErr != nil {
			return nil, saveErr
		}
		if errors.Is(err, core.ErrStale) || errors.Is(err, core.ErrInvalid) {
			return nil, nil
		}
		return nil, err
	}
	st.sessions[session] = s
	if claimed.Task != nil && claimed.Task.Claim != nil {
		s.ClaimOperationID = claimed.Task.Claim.OperationID
		if action == "adopt" {
			for i := len(claimed.Task.History) - 1; i >= 0; i-- {
				e := claimed.Task.History[i]
				if e.Action == "task.claim" || e.Action == "task.resume" {
					s.ClaimRevision = e.Revision
					break
				}
			}
		}
	}
	if claimed.PushPending {
		dirLock.Close()
		s.Status = "pending-push"
		s.Detail = "waiting for remote claim confirmation"
		return nil, save(st, s)
	}
	{
		current, e := st.store.Snapshot()
		if e != nil {
			dirLock.Close()
			return nil, e
		}
		active := current.Tasks[t.ID]
		if core.QueueFocusReason(current, active) != "" || (current.Queue != nil && core.QueuePosition(current, active.ID) == 0) {
			dirLock.Close()
			return nil, deferUnstartedFocusClaim(st, current, action, s, previous)
		}
		if !matching(active, s) || runningAttemptReplaced(active, s) {
			s.Status = "unclaimed"
			s.Detail = "claim changed before dispatch"
			dirLock.Close()
			return nil, save(st, s)
		}
		if problem := core.ClaimDependencyProblem(current, active); problem != "" {
			dirLock.Close()
			s.Status = "exited"
			s.Detail = "inputs changed before dispatch: " + problem
			if err := save(st, s); err != nil {
				return nil, err
			}
			return nil, reconcileDependencyCheckpoint(c, st, s, s.Detail, current)
		}
	}
	context := WorkerContext{OwnerInstructions: slices.Clone(s.OwnerInstructions), Specifications: core.SpecificationInputs(snap, *claimed.Task), OperationProtocol: s.OperationProtocol, Store: st.path, StoreID: snap.StoreID, Task: *claimed.Task, ExecutionKey: cmd.ExecutionKey, SessionID: session, Role: cmd.Role, Directory: cmd.Directory, ResourceDirectory: s.ResourceDirectory, Policy: core.EffectivePolicy(snap, t), Instructions: []string{
		"The monitor has already claimed this task under the supplied identity and session. Read the task and retained evidence before changing work.",
		"Use the configured Aplec CLI and explicit store/task/claim to record progress, evidence, submission or verification. A process exit is never task completion.",
		"If awaiting a human answer, request task.wait with a question wait gate containing the question only, then exit. Instructions and checks belong in the task steps. Never invent Supervisor authority.",
		"Use task.step to advance the current step. When that step needs a new constrained resource, stop using prior resources before publishing the handoff and exit if the task becomes waiting. The monitor will reacquire resources and resume this session.",
		"AdmissionResources check availability at phase admission; they are not execution leases. Use the resource bindings and configured operation adapters supplied for this exact task attempt. If a required adapter is missing, request a question wait gate and exit so the operator can supply it. A configured adapter may return exit 75 with a typed resource gate and operation:true: yield that gate and exit so the monitor can resume this conversation. Do not edit the resource pool directly or treat resource availability as authorization to execute outside the task scope.",
		"Only the configured directory authorizes repository execution. Imported provenance is reference material and does not authorize another execution path.",
	}}
	fail := func(err error) (*worker, error) {
		dirLock.Close()
		s.Status = "exited"
		s.Detail = "worker could not launch: " + err.Error()
		s.EndedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if e := save(st, s); e != nil {
			return nil, e
		}
		if e := reconcile(c, st, s, s.Detail, false); e != nil {
			return nil, e
		}
		c.say("%s: %s", t.ID, s.Detail)
		return nil, nil
	}
	if err = atomicJSON(s.ContextPath, context); err != nil {
		return fail(err)
	}
	log, err := os.OpenFile(s.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return fail(err)
	}
	process := exec.CommandContext(ctx, cmd.Executable, s.Args...)
	process.Dir = cmd.Directory
	process.Stdout = log
	process.Stderr = log
	process.Stdin = nil
	env := map[string]string{}
	for k, v := range cmd.Env {
		env[k] = v
	}
	for k, v := range map[string]string{"APLEC_STORE": st.path, "APLEC_STORE_ID": snap.StoreID, "APLEC_TASK_ID": t.ID, "APLEC_PROJECT_ID": t.Project, "APLEC_ACTOR_ID": cmd.ExecutionKey, "APLEC_SESSION_ID": session, "APLEC_ROLE": cmd.Role, "APLEC_CONTEXT_PATH": s.ContextPath} {
		env[k] = v
	}
	process.Env = environment(env)
	tree, err := prepareProcess(process)
	if err != nil {
		log.Close()
		return fail(err)
	}
	if err = process.Start(); err != nil {
		_ = tree.stop()
		log.Close()
		return fail(err)
	}
	if err = tree.started(process); err != nil {
		process.Process.Kill()
		_ = tree.stop()
		process.Wait()
		log.Close()
		return fail(fmt.Errorf("process containment: %w", err))
	}
	s.PID = process.Process.Pid
	s.ProcessIdentity = processIdentity(s.PID)
	s.Status = "running"
	s.LastContactAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err = save(st, s); err != nil {
		process.Process.Kill()
		_ = tree.stop()
		process.Wait()
		log.Close()
		return fail(err)
	}
	w := &worker{store: st, session: s, command: process, done: make(chan error, 1), log: log, directoryLock: dirLock, resourceLocks: resourceLocks, tree: tree, context: context, contactProbe: cmd.ContactProbe}
	if c.SessionStarted != nil {
		w.sessionFinished = c.SessionStarted(ctx, *s)
	}
	keepResources = true
	go func() { w.done <- process.Wait() }()
	c.say("%s / %s / %s: %s pid %d; session %s; log %s", st.path, t.Project, t.ID, cmd.Role, s.PID, session, s.LogPath)
	return w, nil
}

// Run drains currently eligible work when once is true, including a verification phase
// following a recorded submission. Watch mode polls until cancellation. Pauses without
// retry_at require a deliberate ready/resume operation; future timed waits are not awaited
// in once mode. Startup adopts known live PIDs and never redispatches their task/directory.
func Run(ctx context.Context, c Config, once bool) (runErr error) {
	if err := validate(&c); err != nil {
		return err
	}
	stores, err := openStores(c)
	if err != nil {
		return err
	}
	defer func() {
		for _, s := range stores {
			s.store.Close()
			s.lock.Close()
		}
	}()
	if c.Started != nil {
		if err := c.Started(); err != nil {
			return err
		}
	}
	var probes *resourceProbes
	var probeResults <-chan resourceProbeResult
	if len(c.ResourceProbes) > 0 {
		probes = &resourceProbes{active: map[resourceProbeKey]context.CancelFunc{}, results: make(chan resourceProbeResult, maxResourceProbes)}
		if once {
			probes.attempted = map[resourceProbeKey]bool{}
		}
		probeResults = probes.results
		defer probes.close()
	}
	running := map[string]*worker{}
	retainedContacts := map[string]*worker{}
	defer func() {
		for _, w := range retainedContacts {
			if w.contactCancel != nil {
				w.contactCancel()
			}
		}
	}()
	defer func() {
		if c.ClearQueueOnStop == nil || !c.ClearQueueOnStop() || runErr != nil {
			return
		}
		for _, st := range stores {
			_, err := st.store.Apply(core.Request{Action: "queue.clear", ExecutionKey: c.CoordinatorKey, OperationID: id(), Reason: "Explicit immediate daemon stop"})
			runErr = errors.Join(runErr, err)
		}
	}()
	reportedProblems := map[string]bool{}
	reportProblems := func(st *storeRun, snap core.Snapshot, task core.Task) bool {
		reasons := snap.TaskProblems[task.ID]
		if len(reasons) == 0 {
			return false
		}
		key := st.path + "\x00" + task.ID + "\x00" + core.AuthoredTaskDigest(task) + "\x00" + strings.Join(reasons, "\x00")
		if !reportedProblems[key] {
			c.say("%s / %s / %s: blocked: %s", st.path, task.Project, task.ID, strings.Join(reasons, "; "))
			reportedProblems[key] = true
		}
		return true
	}
	recoveredLocks := map[string]*os.File{}
	recoveredResourceLocks := map[string]*os.File{}
	defer func() {
		for _, lock := range recoveredLocks {
			lock.Close()
		}
		for _, lock := range recoveredResourceLocks {
			lock.Close()
		}
	}()
	defer func() {
		for _, w := range running {
			w.command.Process.Kill()
			e := <-w.done
			runErr = errors.Join(runErr, finish(c, w, e))
		}
	}()
	tick := time.NewTicker(c.Interval)
	defer tick.Stop()
	for {
		if ctx.Err() != nil {
			return nil
		}
		if c.StopRequested != nil {
			if stop, now := c.StopRequested(); stop && now {
				for _, st := range stores {
					for _, session := range st.sessions {
						key := st.path + "\x00" + session.TaskID
						if running[key] != nil {
							snapshot, err := st.store.Snapshot()
							if err != nil {
								return err
							}
							if task := snapshot.Tasks[session.TaskID]; matching(task, session) && !runningAttemptReplaced(task, session) && !task.Claim.Retired {
								if _, err := st.store.Apply(core.Request{Action: "task.retire", TaskID: task.ID, ExpectedClaim: task.Claim.OperationID, OperationID: id(), Reason: "Immediate shutdown retires outcome authority before stopping execution"}); err != nil {
									return err
								}
							}
							continue
						}
						if running[key] == nil && (session.Status == "running" || session.Status == "stalled" || session.Status == "starting" || session.Status == "uncertain") {
							if sessionAlive(session) {
								return fmt.Errorf("retained session %s still owns execution; reconcile its process before immediate shutdown", session.SessionID)
							}
							if session.PID == 0 {
								if err := unknownRecoverySafe(session); err != nil {
									return err
								}
							}
							if err := cleanupRecovered(session); err != nil {
								return err
							}
							snap, err := st.store.Snapshot()
							if err != nil {
								return err
							}
							if err := reconcileObserved(c, st, session, "retained execution settled for immediate shutdown", false, snap); err != nil {
								return err
							}
							session.Status = "recovered"
							if err := save(st, session); err != nil {
								return err
							}
						}
					}
				}
				return nil
			}
		}
		if probeDraining(c) {
			probes.cancel()
		}
		// New stores may carry a live or uncertain lease in the shared
		// resource directory. Reconcile those sessions before dispatching.
		stores, err = refreshRegisteredStores(c, stores)
		if err != nil {
			return err
		}
		for key, w := range running {
			select {
			case e := <-w.done:
				delete(running, key)
				if err = finish(c, w, e); err != nil {
					return err
				}
			default:
				if err := checkContact(ctx, c, w, time.Now().UTC()); err != nil {
					return err
				}
				snapshot, e := w.store.store.Snapshot()
				if e != nil {
					return e
				}
				task, exists := snapshot.Tasks[w.session.TaskID]
				problem := ""
				if exists && matching(task, w.session) {
					problem = core.ClaimDependencyProblem(snapshot, task)
					if len(snapshot.TaskProblems[task.ID]) > 0 {
						problem = strings.Join(snapshot.TaskProblems[task.ID], "; ")
					}
				}
				if problem != "" {
					if err := saveDependencyCheckpoint(w, snapshot, problem); err != nil {
						return err
					}
				}
				if !exists || executionRevoked(task, w.session) || runningAttemptReplaced(task, w.session) || problem != "" || w.contactRecovery {
					if exists && matching(task, w.session) && !runningAttemptReplaced(task, w.session) && !task.Claim.Retired {
						if _, e := w.store.store.Apply(core.Request{Action: "task.retire", ExecutionKey: w.session.ExecutionKey, TaskID: task.ID, ExpectedClaim: task.Claim.OperationID, OperationID: id(), Reason: "Retiring authority before stopping owned execution"}); e != nil {
							return e
						}
					}
					// Cancellation or replaced ownership revokes this exact worker's
					// authority. Keep execution/resource locks until its tree stops.
					_ = w.command.Process.Kill()
					e := <-w.done
					delete(running, key)
					if err = finish(c, w, e); err != nil {
						return err
					}
				}
			}
		}
		occupied := map[string]bool{}
		busy := map[string]bool{}
		count := len(running)
		for key, w := range running {
			busy[key] = true
			occupied[w.session.Directory] = true
		}
		// Known children of earlier monitors remain authoritative until confirmed dead.
		for _, st := range stores {
			sessions := make([]string, 0, len(st.sessions))
			for id := range st.sessions {
				sessions = append(sessions, id)
			}
			sort.Strings(sessions)
			for _, id := range sessions {
				s := st.sessions[id]
				key := st.path + "\x00" + s.TaskID
				if busy[key] {
					continue
				}
				switch s.Status {
				case "running", "stalled":
					if sessionAlive(s) {
						stopped, e := checkRetainedContact(ctx, c, st, s, retainedContacts)
						if e != nil {
							return e
						}
						if stopped {
							continue
						}
						busy[key] = true
						occupied[s.Directory] = true
						count++
						continue
					}
					if err = cleanupRecovered(s); err != nil {
						s.Status = "uncertain"
						s.Detail = err.Error()
						_ = save(st, s)
						return err
					}
					s.Status = "exited"
					s.EndedAt = time.Now().UTC().Format(time.RFC3339Nano)
					s.Detail = "known worker process is no longer alive; retained session is recoverable"
					if err = save(st, s); err != nil {
						return err
					}
					if err = reconcile(c, st, s, s.Detail, false); err != nil {
						return err
					}
				case "starting":
					// Launch and PID persistence cannot be one transaction with process creation.
					s.Status = "uncertain"
					s.Detail = "interrupted launch before PID was persisted; inspect processes and session before clearing uncertainty"
					if err = save(st, s); err != nil {
						return err
					}
					if err = reconcile(c, st, s, s.Detail, true); err != nil {
						return err
					}
					occupied[s.Directory] = true
					busy[key] = true
				case "uncertain":
					occupied[s.Directory] = true
					busy[key] = true
				case "exited":
					if err = reconcile(c, st, s, s.Detail, false); err != nil {
						return err
					}
				}
			}
		}
		// After a monitor crash, hold directory locks for adopted live/uncertain workers.
		for directory, lock := range recoveredLocks {
			if !occupied[directory] {
				lock.Close()
				delete(recoveredLocks, directory)
			}
		}
		for directory := range occupied {
			owned := false
			for _, w := range running {
				if w.session.Directory == directory {
					owned = true
					break
				}
			}
			if !owned && recoveredLocks[directory] == nil {
				lock, e := acquireLock(filepath.Join(directory, ".aplec-worker.lock"))
				if e == nil {
					recoveredLocks[directory] = lock
				}
			}
		}
		if err = retainRecoveredResources(c, stores, running, recoveredResourceLocks); err != nil {
			return err
		}
		launched := false
		rescanQueue := false
		for _, st := range stores {
			storeRescan := false
			snap, err := st.store.Snapshot()
			if err == nil && st.store.RequiresPublication() {
				if syncErr := st.store.Sync(ctx); syncErr != nil {
					c.say("%s: synchronization pending: %v", st.path, syncErr)
					continue
				}
				snap, err = st.store.Snapshot()
			}
			if err != nil {
				return err
			}
			if err := probes.scan(ctx, c, st, snap); err != nil {
				return err
			}
			ids := make([]string, 0, len(snap.Tasks))
			for id := range snap.Tasks {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, taskID := range ids {
				reportProblems(st, snap, snap.Tasks[taskID])
			}
			// Completion follows recorded outcomes and the core's enabled policy gates.
			for _, taskID := range ids {
				if busy[st.path+"\x00"+taskID] {
					continue
				}
				candidate := snap.Tasks[taskID]
				if !completionCandidate(candidate) {
					continue
				}
				if len(core.CompletionReasons(snap, candidate)) > 0 {
					continue
				}
				snap, err = st.store.Snapshot()
				if err != nil {
					return err
				}
				t := snap.Tasks[taskID]
				reportProblems(st, snap, t)
				if len(core.CompletionReasons(snap, t)) > 0 {
					continue
				}
				for _, cmd := range retainedCommands(c.Commands, candidate) {
					if cmd.Store != st.path || !cmd.MatchesComponent(t.Component) || cmd.Project != "" && cmd.Project != t.Project || cmd.Role != "implementer" {
						continue
					}
					_, e := st.store.Apply(core.Request{OperationID: id(), ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, Action: "task.complete", ExecutionKey: cmd.ExecutionKey, TaskID: t.ID, Reason: "recorded submission and configured closure gates satisfied"})
					if e == nil {
						c.say("%s / %s / %s: complete", st.path, t.Project, t.ID)
						break
					}
					if !errors.Is(e, core.ErrInvalid) && !errors.Is(e, core.ErrStale) {
						return e
					}
				}
			}
			// Completion can release a dependency or resource for a task later in
			// this scan. Refresh once before the cheap inert/wait prefilter so
			// once-mode does not return on a superseded prerequisite observation.
			snap, err = st.store.Snapshot()
			if err != nil {
				return err
			}
			if changed, pending, e := refillQueue(c, st, snap); e != nil {
				return e
			} else if pending {
				c.say("%s: queue refill is waiting for upstream publication", st.path)
				continue
			} else if changed {
				snap, err = st.store.Snapshot()
				if err != nil {
					return err
				}
			}
			// Imported or explicitly removed ready records must explain why the
			// scheduler cannot take them. The board remains a read-only view.
			for _, taskID := range ids {
				candidate := snap.Tasks[taskID]
				if snap.Queue == nil || candidate.State != "ready" || candidate.Claim != nil || core.QueuePosition(snap, taskID) > 0 {
					continue
				}
				snap, err = st.store.Snapshot()
				if err != nil {
					return err
				}
				if err := waitOutsideQueue(c, st, snap, snap.Tasks[taskID]); err != nil {
					return err
				}
			}
			snap, err = st.store.Snapshot()
			if err != nil {
				return err
			}
			dispatchIDs := core.QueueTaskIDs(snap)
			dispatchCommit := snap.AuthorityCommit
			for _, taskID := range dispatchIDs {
				if storeRescan {
					break
				}
				if probeDraining(c) {
					break
				}
				key := st.path + "\x00" + taskID
				if busy[key] {
					continue
				}
				candidate := snap.Tasks[taskID]
				if candidate.State != "ready" && candidate.State != "waiting" && candidate.State != "ongoing" {
					continue
				}
				if candidate.State == "waiting" && candidate.WaitGate != nil {
					cmd := commandForTask(c, st, candidate, roleForTask(snap, candidate))
					if cmd == nil || !dispatchableWait(snap, candidate, *cmd) {
						continue
					}
				}
				// Earlier tasks in this scan may have claimed, completed or entered
				// a resource wait. Gate writes must use a current observation too.
				snap, err = st.store.Snapshot()
				if err != nil {
					return err
				}
				if dispatchQueueChanged(snap, dispatchCommit, dispatchIDs) {
					storeRescan = true
					break
				}
				candidate = snap.Tasks[taskID]
				if candidate.State != "ready" && candidate.State != "waiting" && candidate.State != "ongoing" {
					continue
				}
				if candidate.State == "ready" {
					cmd, resource, configured := readyWaitReason(c, st, snap, candidate, occupied, count)
					if !configured {
						return schedulerDiagnostic(st, candidate)
					}
					if question := readyQuestion(snap, candidate); question != "" {
						if err = waitForQuestion(st, snap, candidate, cmd, question); err != nil {
							return err
						}
						storeRescan = true
						break
					}
					if resource != "" {
						if err = waitForResource(st, snap, candidate, cmd, resource); err != nil {
							return err
						}
						storeRescan = true
						break
					}
				}
				// Focus limits new execution, including adoption of an old session.
				// An already running worker retains its original claim so it can
				// publish its handoff; focus alone never transfers process custody.
				if core.QueueFocusReason(snap, candidate) != "" {
					continue
				}
				if core.StaleDependencyVerification(snap, candidate) != "" {
					reportProblems(st, snap, candidate)
					continue
				}
				if count >= c.MaxWorkers {
					continue
				}
				for _, cmd := range retainedCommands(c.Commands, candidate) {
					// Project membership is immutable. Avoid decoding the whole store
					// for commands that cannot act on this task; refresh actual candidates
					// below and retain transactional revision checks at launch.
					if cmd.Store != st.path || !cmd.MatchesComponent(candidate.Component) || cmd.Project != "" && cmd.Project != candidate.Project || cmd.Role != roleForTask(snap, candidate) || occupied[cmd.Directory] {
						continue
					}
					if cmd.Role == "verifier" && len(snap.TaskProblems[taskID]) > 0 {
						continue
					}
					snap, err = st.store.Snapshot()
					if err != nil {
						return err
					}
					t := snap.Tasks[taskID]
					if dispatchQueueChanged(snap, dispatchCommit, dispatchIDs) {
						storeRescan = true
						break
					}
					if snap.Queue != nil && core.QueuePosition(snap, t.ID) == 0 {
						continue
					}
					if core.QueueFocusReason(snap, t) != "" {
						continue
					}
					if reportProblems(st, snap, t) && cmd.Role == "verifier" {
						continue
					}
					if !cmd.MatchesComponent(t.Component) || cmd.Project != "" && t.Project != cmd.Project || occupied[cmd.Directory] {
						continue
					}
					action := ""
					if t.Claim != nil {
						if snap.ProductID != "" && st.sessions[t.Claim.SessionID] == nil {
							continue
						}
						previous, err := retainedSession(st, snap, t, cmd)
						if err != nil {
							return err
						}
						if previous != nil && previous.Status == "pending-push" && matching(t, previous) {
							action = "adopt"
						} else if previous != nil && approvedResume(t, previous) {
							action = "adopt"
						} else {
							continue
						}
					} else if t.WaitGate != nil {
						if dispatchableWait(snap, t, cmd) {
							action = "task.claim"
							previous, retainedErr := retainedSession(st, snap, t, cmd)
							if retainedErr != nil {
								return retainedErr
							}
							if previous != nil {
								action = "task.resume"
							}
						}
					} else if cmd.Role == "verifier" {
						due := true
						if t.RetryAt != "" {
							when, e := time.Parse(time.RFC3339Nano, t.RetryAt)
							due = e == nil && !time.Now().Before(when)
						}
						if t.Submitted && t.Verification == "pending" && (t.State == "ready" || t.State == "waiting") && due && core.VerificationEnabled(snap, t) {
							action = "task.claim"
						}
					} else if len(core.Eligibility(snap, t)) == 0 {
						action = "task.claim"
						previous, retainedErr := retainedSession(st, snap, t, cmd)
						if retainedErr != nil {
							return retainedErr
						}
						if previous != nil {
							action = "task.resume"
						}
					} else if !t.Submitted && t.State == "waiting" && t.RetryAt != "" {
						due, e := time.Parse(time.RFC3339Nano, t.RetryAt)
						if e == nil && !time.Now().Before(due) {
							action = "task.resume"
						}
					}
					if action == "" {
						continue
					}
					dirLock, err := acquireLock(filepath.Join(cmd.Directory, ".aplec-worker.lock"))
					if err != nil {
						if t.State == "ready" {
							if e := waitForResource(st, snap, t, cmd, "workspace:"+cmd.Directory); e != nil {
								return e
							}
						}
						continue
					}
					w, err := launch(ctx, c, st, snap, t, cmd, action, dirLock)
					if err != nil {
						return err
					}
					if w == nil {
						continue
					}
					running[key] = w
					busy[key] = true
					occupied[cmd.Directory] = true
					count++
					launched = true
					break
				}
			}
			// An answer or publication can make a skipped earlier task runnable
			// without changing the queue IDs. Reobserve once-mode too.
			final, e := st.store.Snapshot()
			if e != nil {
				return e
			}
			rescanQueue = rescanQueue || storeRescan || dispatchQueueChanged(final, dispatchCommit, dispatchIDs)
		}
		if rescanQueue {
			continue
		}
		if c.ScanCompleted != nil {
			if e := c.ScanCompleted(); e != nil {
				return e
			}
		}
		if once && count == 0 && !launched && (probes == nil || len(probes.active) == 0) {
			return nil
		}
		if c.StopRequested != nil {
			if stop, _ := c.StopRequested(); stop && count == 0 && (probes == nil || len(probes.active) == 0) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case result := <-probeResults:
			if ctx.Err() == nil {
				if err := probes.finish(c, result); err != nil {
					return err
				}
			} else {
				delete(probes.active, result.key)
			}
		case <-tick.C:
		}
	}
}

// completionCandidate applies the structural completion gate before the more
// expensive dependency and policy audit. CompletionReasons reports this same
// gate, so skipping impossible candidates preserves the result while keeping a
// large imported store's scheduler loop responsive.
func completionCandidate(task core.Task) bool {
	return task.Submitted && task.Claim == nil && task.WaitGate == nil &&
		(task.State == "ready" || task.State == "waiting")
}
