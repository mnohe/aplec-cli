// Package runner dispatches explicitly configured CLI commands after transactional claims.
package runner

import (
	"aplec/internal/core"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type Command struct {
	Name       string            `json:"name"`
	Store      string            `json:"store"`
	ProjectID  string            `json:"project_id"`
	ActorID    string            `json:"actor_id"`
	Role       string            `json:"role"`
	Executable string            `json:"executable"`
	Directory  string            `json:"directory"`
	Args       []string          `json:"args,omitempty"`
	ResumeArgs []string          `json:"resume_args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
}
type Config struct {
	Stores               []string                 `json:"stores"`
	Commands             []Command                `json:"commands"`
	MaxWorkers           int                      `json:"max_workers,omitempty"`
	IntervalSeconds      float64                  `json:"interval_seconds,omitempty"`
	MaxRecoveries        *int                     `json:"max_recoveries,omitempty"`
	RecoveryDelaySeconds float64                  `json:"recovery_delay_seconds,omitempty"`
	Interval             time.Duration            `json:"-"`
	Output               io.Writer                `json:"-"`
	stopProcessTree      func(*processTree) error // Scoped containment fault injection; never configurable through JSON.
}

type Session struct {
	SessionID       string   `json:"session_id"`
	StoreID         string   `json:"store_id"`
	TaskID          string   `json:"task_id"`
	ProjectID       string   `json:"project_id"`
	ActorID         string   `json:"actor_id"`
	Role            string   `json:"role"`
	CommandName     string   `json:"command_name"`
	Directory       string   `json:"directory"`
	Executable      string   `json:"executable"`
	Args            []string `json:"args"`
	ContextPath     string   `json:"context_path"`
	LogPath         string   `json:"log_path"`
	MonitorPID      int      `json:"monitor_pid"`
	PID             int      `json:"pid,omitempty"`
	ProcessIdentity string   `json:"process_identity,omitempty"`
	BootID          string   `json:"boot_id,omitempty"`
	Status          string   `json:"status"`
	Attempt         int      `json:"attempt"`
	ClaimRevision   int64    `json:"claim_revision"`
	StartedAt       string   `json:"started_at"`
	EndedAt         string   `json:"ended_at,omitempty"`
	ExitCode        *int     `json:"exit_code,omitempty"`
	Detail          string   `json:"detail,omitempty"`
}
type WorkerContext struct {
	Store        string      `json:"store"`
	StoreID      string      `json:"store_id"`
	Task         core.Task   `json:"task"`
	ActorID      string      `json:"actor_id"`
	SessionID    string      `json:"session_id"`
	Role         string      `json:"role"`
	Directory    string      `json:"directory"`
	Policy       core.Policy `json:"policy"`
	Instructions []string    `json:"instructions"`
}
type storeRun struct {
	path     string
	stateDir string
	store    *core.Store
	lock     *os.File
	sessions map[string]*Session
}
type worker struct {
	store         *storeRun
	session       *Session
	command       *exec.Cmd
	done          chan error
	log           *os.File
	directoryLock *os.File
	tree          *processTree
}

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
	if len(c.Stores) == 0 {
		return fmt.Errorf("at least one datastore is required")
	}
	if len(c.Commands) == 0 {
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
		if strings.TrimSpace(cmd.Name) == "" || names[cmd.Name] {
			return fmt.Errorf("commands need distinct names")
		}
		names[cmd.Name] = true
		if cmd.Store == "" || cmd.ProjectID == "" || cmd.ActorID == "" {
			return fmt.Errorf("command %s needs explicit store, project_id and actor_id", cmd.Name)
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
	return nil
}

func openStores(c Config) ([]*storeRun, error) {
	var all []*storeRun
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
		if _, err := core.ReadSnapshot(p); err != nil {
			return fail(err)
		}
		stateDir := p + ".runtime"
		if err = os.MkdirAll(stateDir, 0700); err != nil {
			return fail(err)
		}
		lock, err := acquireLock(filepath.Join(stateDir, "monitor.lock"))
		if err != nil {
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
		for _, cmd := range c.Commands {
			if cmd.Store != p {
				continue
			}
			if _, ok := snap.Projects[cmd.ProjectID]; !ok {
				return fail(fmt.Errorf("command %s has unknown project", cmd.Name))
			}
			if _, ok := snap.Actors[cmd.ActorID]; !ok {
				return fail(fmt.Errorf("command %s actor is not registered", cmd.Name))
			}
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
	return t.Claim != nil && t.Claim.ActorID == s.ActorID && t.Claim.Role == s.Role && t.Claim.SessionID == s.SessionID
}

// A fresh, explicit semantic resume authorizes another process for the same session.
func approvedResume(t core.Task, s *Session) bool {
	if !matching(t, s) || (s.Status != "exited" && s.Status != "recovered") {
		return false
	}
	for i := len(t.History) - 1; i >= 0; i-- {
		e := t.History[i]
		if e.Action == "task.claim" || e.Action == "task.resume" {
			return e.Revision > s.ClaimRevision && e.ActorID == s.ActorID
		}
	}
	return false
}
func retainedSession(st *storeRun, snap core.Snapshot, t core.Task, cmd Command) (*Session, error) {
	// The task's retained identity is authoritative. Command names are mutable
	// labels and timestamps cannot select the conversation a claim resumed.
	sessionID := t.Sessions[cmd.ActorID]
	if t.Claim != nil {
		if t.Claim.ActorID != cmd.ActorID || t.Claim.Role != cmd.Role {
			return nil, nil
		}
		sessionID = t.Claim.SessionID
	}
	if sessionID == "" {
		return nil, nil
	}
	s := st.sessions[sessionID]
	if s == nil {
		return nil, fmt.Errorf("command %s requires missing retained session %s; restore its runtime records before resuming", cmd.Name, sessionID)
	}
	if s.StoreID != snap.StoreID || s.TaskID != t.ID || s.ProjectID != t.ProjectID || s.ActorID != cmd.ActorID {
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
		if ok {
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
	replacer := strings.NewReplacer("{store}", cmd.Store, "{task_id}", s.TaskID, "{project_id}", s.ProjectID, "{session_id}", s.SessionID, "{role}", s.Role, "{context_path}", s.ContextPath)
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
	if !ok || !matching(t, s) || approvedResume(t, s) {
		return nil
	}
	retry := ""
	if !uncertain && s.Attempt <= *c.MaxRecoveries {
		retry = time.Now().Add(time.Duration(c.RecoveryDelaySeconds * float64(time.Second))).UTC().Format(time.RFC3339Nano)
	}
	_, err := st.store.Apply(core.Request{OperationID: id(), ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, Action: "task.pause", ActorID: s.ActorID, TaskID: s.TaskID, Reason: detail, RetryAt: retry, Evidence: []core.Evidence{{Kind: "process", Summary: detail, Reference: s.LogPath}}})
	if errors.Is(err, core.ErrStale) {
		return nil
	}
	return err
}
func phaseExitDetail(s *Session, snap core.Snapshot, code int) string {
	t, exists := snap.Tasks[s.TaskID]
	if exists && snap.StoreID == s.StoreID {
		for _, event := range t.History {
			if event.Revision <= s.ClaimRevision {
				continue
			}
			// Later claims belong to another invocation, including a continuation
			// under the same actor/session. Do not attribute its result to this exit.
			if event.Action == "task.claim" || event.Action == "task.resume" {
				break
			}
			if event.ActorID == s.ActorID && (event.Action == "task.pause" || (s.Role == "implementer" && event.Action == "task.submit") || (s.Role == "verifier" && event.Action == "task.verify")) {
				return fmt.Sprintf("worker exited %d after recorded %s at revision %d; observed task state %s", code, event.Action, event.Revision, t.State)
			}
		}
		if matching(t, s) {
			return fmt.Sprintf("worker exited %d without completing its claimed phase; inspect log and retained session", code)
		}
	}
	return fmt.Sprintf("worker exited %d; claimed phase outcome is unconfirmed; inspect authoritative task history and retained session", code)
}
func finish(c Config, w *worker, processErr error) error {
	s := w.session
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
	snap, err := w.store.store.Snapshot()
	if err != nil {
		s.Detail = fmt.Sprintf("worker exited %d; authoritative phase outcome unavailable: %v", code, err)
		return errors.Join(err, save(w.store, s))
	}
	s.Detail = phaseExitDetail(s, snap, code)
	if processErr != nil {
		s.Detail += " (" + processErr.Error() + ")"
	}
	if err := save(w.store, s); err != nil {
		return err
	}
	c.say("%s / %s / %s: process exited %d; session %s", w.store.path, s.ProjectID, s.TaskID, code, s.SessionID)
	return reconcileObserved(c, w.store, s, s.Detail, false, snap)
}

func launch(ctx context.Context, c Config, st *storeRun, snap core.Snapshot, t core.Task, cmd Command, action string, dirLock *os.File) (*worker, error) {
	previous, err := retainedSession(st, snap, t, cmd)
	if err != nil {
		dirLock.Close()
		return nil, err
	}
	session := id()
	attempt := 1
	resume := false
	if previous != nil {
		if filepath.Clean(previous.Directory) != filepath.Clean(cmd.Directory) || filepath.Clean(previous.Executable) != filepath.Clean(cmd.Executable) {
			dirLock.Close()
			return nil, fmt.Errorf("command %s changes executable or directory for retained session %s; restore its bound execution paths before resuming", cmd.Name, previous.SessionID)
		}
		session = previous.SessionID
		attempt = previous.Attempt + 1
		resume = true
	}
	s := &Session{SessionID: session, StoreID: snap.StoreID, TaskID: t.ID, ProjectID: t.ProjectID, ActorID: cmd.ActorID, Role: cmd.Role, CommandName: cmd.Name, Directory: cmd.Directory, Executable: cmd.Executable, MonitorPID: os.Getpid(), Status: "starting", Attempt: attempt, StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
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
		claimed, err = st.store.Apply(core.Request{OperationID: id(), ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, Action: action, ActorID: cmd.ActorID, TaskID: t.ID, SessionID: session, Role: cmd.Role})
	}
	s.ClaimRevision = claimed.Revision
	if err != nil {
		dirLock.Close()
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
	context := WorkerContext{Store: st.path, StoreID: snap.StoreID, Task: *claimed.Task, ActorID: cmd.ActorID, SessionID: session, Role: cmd.Role, Directory: cmd.Directory, Policy: core.EffectivePolicy(snap, t), Instructions: []string{
		"The monitor has already claimed this task under the supplied identity and session. Read the task and retained evidence before changing work.",
		"Use the configured Aplec CLI and explicit store/actor/task to record progress, evidence, submission or verification. A process exit is never task completion.",
		"If blocked or awaiting a human answer, record task.pause with a specific reason and optional retry_at, then exit. Never invent Supervisor authority.",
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
	for k, v := range map[string]string{"APLEC_STORE": st.path, "APLEC_STORE_ID": snap.StoreID, "APLEC_TASK_ID": t.ID, "APLEC_PROJECT_ID": t.ProjectID, "APLEC_ACTOR_ID": cmd.ActorID, "APLEC_SESSION_ID": session, "APLEC_ROLE": cmd.Role, "APLEC_CONTEXT_PATH": s.ContextPath} {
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
	if err = save(st, s); err != nil {
		process.Process.Kill()
		_ = tree.stop()
		process.Wait()
		log.Close()
		return fail(err)
	}
	w := &worker{store: st, session: s, command: process, done: make(chan error, 1), log: log, directoryLock: dirLock, tree: tree}
	go func() { w.done <- process.Wait() }()
	c.say("%s / %s / %s: %s pid %d; session %s; log %s", st.path, t.ProjectID, t.ID, cmd.Role, s.PID, session, s.LogPath)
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
	running := map[string]*worker{}
	reportedProblems := map[string]bool{}
	reportProblems := func(st *storeRun, snap core.Snapshot, task core.Task) bool {
		reasons := snap.TaskProblems[task.ID]
		if len(reasons) == 0 {
			return false
		}
		key := st.path + "\x00" + task.ID + "\x00" + snap.AuthorityCommit
		if !reportedProblems[key] {
			c.say("%s / %s / %s: blocked: %s", st.path, task.ProjectID, task.ID, strings.Join(reasons, "; "))
			reportedProblems[key] = true
		}
		return true
	}
	recoveredLocks := map[string]*os.File{}
	defer func() {
		for _, lock := range recoveredLocks {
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
		for key, w := range running {
			select {
			case e := <-w.done:
				delete(running, key)
				if err = finish(c, w, e); err != nil {
					return err
				}
			default:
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
				case "running":
					if sessionAlive(s) {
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
		launched := false
		for _, st := range stores {
			snap, err := st.store.Snapshot()
			if err != nil {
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
				for _, cmd := range c.Commands {
					if cmd.Store != st.path || cmd.ProjectID != t.ProjectID || cmd.Role != "implementer" {
						continue
					}
					_, e := st.store.Apply(core.Request{OperationID: id(), ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, Action: "task.complete", ActorID: cmd.ActorID, TaskID: t.ID, Reason: "recorded submission and configured closure gates satisfied"})
					if e == nil {
						c.say("%s / %s / %s: complete", st.path, t.ProjectID, t.ID)
						break
					}
					if !errors.Is(e, core.ErrInvalid) && !errors.Is(e, core.ErrStale) {
						return e
					}
				}
			}
			for _, taskID := range ids {
				if count >= c.MaxWorkers {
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
				for _, cmd := range c.Commands {
					// Project membership is immutable. Avoid decoding the whole store
					// for commands that cannot act on this task; refresh actual candidates
					// below and retain transactional revision checks at launch.
					if cmd.Store != st.path || cmd.ProjectID != candidate.ProjectID || occupied[cmd.Directory] {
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
					if reportProblems(st, snap, t) && cmd.Role == "verifier" {
						continue
					}
					if t.ProjectID != cmd.ProjectID || occupied[cmd.Directory] {
						continue
					}
					action := ""
					if t.Claim != nil {
						previous, err := retainedSession(st, snap, t, cmd)
						if err != nil {
							return err
						}
						if previous != nil && approvedResume(t, previous) {
							action = "adopt"
						} else {
							continue
						}
					} else if cmd.Role == "verifier" {
						due := true
						if t.RetryAt != "" {
							when, e := time.Parse(time.RFC3339Nano, t.RetryAt)
							due = e == nil && !time.Now().Before(when)
						}
						if t.Submitted && t.Verification == "pending" && t.State == "waiting" && due && core.VerificationEnabled(snap, t) {
							action = "task.claim"
						}
					} else if len(core.Eligibility(snap, t)) == 0 {
						action = "task.claim"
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
		}
		if once && count == 0 && !launched {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}
