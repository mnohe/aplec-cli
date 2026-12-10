// Package diagnostics observes installation readiness and dispatch configuration.
// It never opens a writable store, acquires ownership, recovers work or launches a command.
package diagnostics

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode"
)

type Options struct {
	Stores []string
	Config *runner.Config
	Now    time.Time
}

type Finding struct {
	Severity string `json:"severity"` // info, warning, error
	Code     string `json:"code"`
	Source   string `json:"source,omitempty"`
	Message  string `json:"message"`
}
type Store struct {
	Path          string `json:"path"`
	StoreID       string `json:"store_id,omitempty"`
	Revision      int64  `json:"revision"`
	SchemaVersion int    `json:"schema_version"`
	AuthorityRef  string `json:"authority_ref,omitempty"`
	Commit        string `json:"commit,omitempty"`
}
type Coverage struct {
	StorePath          string   `json:"store_path"`
	StoreID            string   `json:"store_id"`
	Project            string   `json:"project,omitempty"`
	Role               string   `json:"role"`
	Required           bool     `json:"required"`
	ConfiguredCommands []string `json:"configured_commands"`
	Observed           string   `json:"observed"` // Existing sessions cannot prove running monitor scope.
	Reason             string   `json:"reason"`
}
type Session struct {
	StorePath       string `json:"store_path"`
	StoreID         string `json:"store_id"`
	Project         string `json:"project,omitempty"`
	TaskID          string `json:"task_id"`
	Role            string `json:"role"`
	ExecutionKey    string `json:"execution_key"`
	SessionID       string `json:"session_id"`
	Source          string `json:"source"`
	Status          string `json:"status"`
	ClaimMatches    bool   `json:"claim_matches"`
	PID             int    `json:"pid"`
	WorkerLiveness  string `json:"worker_liveness"`
	MonitorPID      int    `json:"monitor_pid"`
	MonitorLiveness string `json:"monitor_liveness"`
	Historical      bool   `json:"historical,omitempty"`
}
type Dispatch struct {
	StorePath    string         `json:"store_path"`
	StoreID      string         `json:"store_id"`
	Project      string         `json:"project,omitempty"`
	TaskID       string         `json:"task_id"`
	State        string         `json:"state"`
	Command      string         `json:"command,omitempty"`
	ExecutionKey string         `json:"execution_key,omitempty"`
	Role         string         `json:"role"`
	Action       string         `json:"action,omitempty"`
	Eligible     bool           `json:"eligible"`
	Reasons      []string       `json:"reasons"`
	ClosureGates []string       `json:"closure_gates,omitempty"`
	RetryAt      string         `json:"retry_at,omitempty"`
	WaitReason   string         `json:"wait_reason,omitempty"`
	WaitGate     *core.WaitGate `json:"wait_gate,omitempty"`
	Capacity     string         `json:"capacity"`
}
type Result struct {
	Kind             string                    `json:"kind"`
	ObservedAt       string                    `json:"observed_at"`
	Platform         string                    `json:"platform"`
	ExitCode         int                       `json:"exit_code"` // 0 ready; 1 missing/unproven coverage; 2 inspection/config error.
	Stores           []Store                   `json:"stores"`
	Findings         []Finding                 `json:"findings"`
	Coverage         []Coverage                `json:"coverage"`
	Sessions         []Session                 `json:"sessions"`
	Dispatch         []Dispatch                `json:"dispatch"`
	ResourceActivity []runner.ResourceActivity `json:"resource_activity,omitempty"`
	Limitations      []string                  `json:"limitations"`
}

type inspected struct {
	path     string
	snap     core.Snapshot
	sessions map[string]runner.Session
	commit   string
	config   *runner.Config
}

// Inspect always returns the available findings, including when a source cannot be read.
func Inspect(kind string, opts Options) Result {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	r := Result{Kind: kind, ObservedAt: now.UTC().Format(time.RFC3339Nano), Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Stores: []Store{}, Findings: []Finding{}, Coverage: []Coverage{}, Sessions: []Session{}, Dispatch: []Dispatch{},
		Limitations: []string{"Authentication and provider readiness are untested; no provider or authentication command was launched.", "Canonical state belongs to the recorded immutable Git commit; runtime evidence is observed separately and the checkout projection is not authority.", "Retained worker metadata has no qualified monitor process identity or complete project scope; observed monitor coverage is unknown.", "Eligibility is an observation, not a reservation: capacity, workspace locks and monitor ownership were not acquired or tested; dispatch rechecks current state transactionally."}}
	paths := opts.Stores
	if len(paths) == 0 && opts.Config != nil {
		paths = opts.Config.Stores
	}
	if len(paths) == 0 && opts.Config == nil {
		r.add("error", "stores_missing", "", "Select an explicit --store directory or --config with stores; diagnostics never choose a product checkout or hidden default store.")
	}
	seen := map[string]bool{}
	var all []inspected
	for _, path := range paths {
		p, err := canonical(path)
		if err != nil {
			r.add("error", "store_path", path, "Select a nonempty datastore path.")
			continue
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		all = append(all, inspected{path: p, config: opts.Config})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].path < all[j].path })
	for i := range all {
		st := &all[i]
		info, err := os.Stat(st.path)
		if err != nil || !info.IsDir() {
			r.add("error", "store_unreadable", st.path, "Datastore must be an existing readable Git directory; select the intended Aplec store explicitly. Files from earlier storage implementations are left untouched.")
			r.Stores = append(r.Stores, Store{Path: st.path})
			continue
		}
		authority, err := core.ReadAuthority(st.path)
		if err != nil {
			r.add("error", "store_invalid", st.path, storeFailure(err))
			r.Stores = append(r.Stores, Store{Path: st.path})
			continue
		}
		snap := authority.Snapshot
		st.snap = snap
		st.commit = authority.Commit
		inspectTaskProblems(&r, *st)
		r.Stores = append(r.Stores, Store{Path: st.path, StoreID: snap.StoreID, Revision: snap.Revision, SchemaVersion: snap.SchemaVersion, AuthorityRef: authority.Ref, Commit: authority.Commit})
		r.add("info", "store_checked", st.path, fmt.Sprintf("Canonical marker, format and immutable Git authority %s checked at revision %d.", authority.Ref, snap.Revision))
		if authority.CheckoutWarning != "" {
			r.add("warning", "checkout_projection", st.path, authority.CheckoutWarning)
		}
		if snap.SchemaVersion < core.SchemaVersion {
			r.add("warning", "legacy_schema", st.path, "An older logical schema is readable; diagnostic inspection did not migrate it.")
		}
		st.sessions = inspectSessions(&r, *st)
		inspectResourceActivity(&r, *st, now)
		inspectNative(&r, *st)
		after, err := core.ReadAuthority(st.path)
		if err != nil || after.Snapshot.StoreID != snap.StoreID {
			r.add("error", "authority_replaced", st.path, "Store became unreadable or changed identity during runtime inspection; these observations cannot establish current dispatch readiness.")
		} else if after.Commit != authority.Commit {
			r.add("warning", "authority_advanced", st.path, "Authority advanced during runtime inspection; displayed state belongs to the recorded commit and dispatch must recheck current state.")
		}
	}
	for i := range all {
		for j := 0; j < i; j++ {
			if all[i].snap.StoreID != "" && all[i].snap.StoreID == all[j].snap.StoreID {
				r.add("warning", "duplicate_store_id", all[i].path, "StoreID also appears at "+all[j].path+"; paths remain separate authorities and observations are not merged.")
			}
		}
	}
	if opts.Config == nil {
		r.add("warning", "config_unchecked", "", "No monitor configuration supplied; pass --config FILE to check commands and project/role coverage.")
	} else {
		config := *opts.Config
		if len(opts.Stores) > 0 {
			config.Stores = opts.Stores
		}
		checkConfig(&r, config, all)
	}
	for _, st := range all {
		if st.snap.StoreID == "" {
			continue
		}
		inspectCoverage(&r, st, opts.Config)
		inspectDispatch(&r, st, opts.Config, now)
	}
	if kind == "report" {
		if len(r.Coverage) == 0 {
			r.add("warning", "coverage_empty", "", "No project scope is available to establish monitored coverage.")
			if r.ExitCode < 1 {
				r.ExitCode = 1
			}
		}
		for _, c := range r.Coverage {
			if c.Required && (len(c.ConfiguredCommands) == 0 || c.Observed != "alive") {
				if r.ExitCode < 1 {
					r.ExitCode = 1
				}
			}
		}
	}
	return r
}

func inspectResourceActivity(r *Result, st inspected, now time.Time) {
	directory := ""
	if st.config != nil {
		directory = st.config.ResourceDirectory
		if directory == "" {
			directory = filepath.Join(st.path+".runtime", "resources")
		}
	}
	for _, activity := range runner.InspectResourceActivity(st.path, directory, st.snap, st.sessions, now) {
		r.ResourceActivity = append(r.ResourceActivity, activity)
		if activity.Reason != "" {
			r.add("warning", "resource_occupancy_unconfirmed", st.path, activity.Resource+" "+activity.Reason)
		}
		for _, holder := range activity.Holders {
			if holder.ActivityContradiction {
				r.add("warning", "resource_activity_contradiction", st.path, fmt.Sprintf("%s slot %d remains occupied by %s / %s. The current probe observed the remote resource idle after its startup grace.", activity.Resource, holder.Slot, holder.TaskID, holder.SessionID))
			} else if holder.Reason != "" {
				r.add("warning", "resource_holder_unconfirmed", st.path, fmt.Sprintf("%s slot %d. %s", activity.Resource, holder.Slot, holder.Reason))
			}
		}
	}
}

func inspectTaskProblems(r *Result, st inspected) {
	ids := make([]string, 0, len(st.snap.TaskProblems))
	for id := range st.snap.TaskProblems {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if problems := st.snap.TaskProblems[id]; len(problems) > 0 {
			if reason := core.StaleDependencyVerification(st.snap, st.snap.Tasks[id]); reason != "" {
				r.add("error", "task_verification_stale", st.path, "Task "+id+": "+reason+". When prerequisites are complete, a Supervisor can request fresh verification with task.reverify.")
				continue
			}
			r.add("error", "task_content_changed", st.path, "Task "+id+": "+strings.Join(problems, "; ")+". Historical outcomes remain evidence; current forward progress requires correction and resubmission.")
		}
	}
}

func storeFailure(err error) string {
	message := err.Error()
	for _, known := range []struct{ fragment, explanation string }{
		{"missing Aplec authority ref", "The designated refs/heads/aplec authority is missing or unreadable; select the intended store and preserve its refs before recovery."},
		{"missing canonical store.yaml", "The designated commit has no canonical store.yaml declaration; this repository is not a declared Aplec store."},
		{"unsupported canonical format", "The designated commit declares an unsupported canonical storage format."},
		{"dedicated", "The store must own its Git repository at the selected directory; parent repositories and linked worktrees cannot supply authority."},
	} {
		if strings.Contains(message, known.fragment) {
			return known.explanation
		}
	}
	return "Read-only canonical Git authority validation failed; inspect its format marker, schema, record registry and history. Source document values are not echoed."
}

// ConfigurationFailure preserves structured diagnostic output when configuration
// parsing fails, without falling back to an unrelated default datastore.
func ConfigurationFailure(kind, source string) Result {
	return Result{Kind: kind, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), Platform: runtime.GOOS + "/" + runtime.GOARCH, ExitCode: 2,
		Stores: []Store{}, Coverage: []Coverage{}, Sessions: []Session{}, Dispatch: []Dispatch{},
		Findings:    []Finding{{Severity: "error", Code: "configuration_unreadable", Source: source, Message: "Monitor configuration is missing, unreadable, oversized or does not match its YAML/JSON schema; configuration values are redacted."}},
		Limitations: []string{"No store or provider was opened after configuration failed; correct --config and rerun inspection."}}
}

func (r *Result) add(severity, code, source, message string) {
	r.Findings = append(r.Findings, Finding{severity, code, source, message})
	if severity == "error" {
		r.ExitCode = 2
	}
}
func canonical(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("path is required")
	}
	p, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.Clean(p), nil
}

// ReadConfig reads bounded YAML or compatible JSON into the same typed configuration.
// It never echoes document contents or secret values.
func ReadConfig(path string, dest any) error {
	return readDocument(path, dest, true)
}
func readMetadata(path string, dest any) error { return readDocument(path, dest, false) }
func readDocument(path string, dest any, allowYAML bool) error {
	entry, err := os.Lstat(path)
	if err != nil || !entry.Mode().IsRegular() || entry.Size() > 1<<20 {
		return fmt.Errorf("configuration must be an unlinked regular file no larger than 1 MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("cannot open configuration")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return fmt.Errorf("configuration must be a regular file no larger than 1 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return fmt.Errorf("cannot read bounded configuration")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return fmt.Errorf("configuration is empty")
	}
	if allowYAML {
		if err := configfile.Decode(data, dest, true); err != nil {
			return fmt.Errorf("configuration must match the documented YAML or JSON schema")
		}
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err = d.Decode(dest); err != nil {
		return fmt.Errorf("configuration must match the documented JSON schema")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return fmt.Errorf("configuration must contain exactly one JSON value")
	}
	return nil
}

func inspectSessions(r *Result, st inspected) map[string]runner.Session {
	sessions := map[string]runner.Session{}
	dir := st.path + ".runtime"
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		entries = nil
	} else if err != nil {
		r.add("error", "runtime_unreadable", dir, "Cannot inspect retained runtime metadata.")
		return sessions
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".session.json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		var s runner.Session
		if err = readMetadata(path, &s); err != nil {
			r.add("error", "session_malformed", path, "Retained session is unreadable, oversized or malformed; inspect its source before recovery.")
			continue
		}
		t, taskExists := st.snap.Tasks[s.TaskID]
		if s.StoreID == st.snap.StoreID && filepath.Base(path) == s.SessionID+".session.json" && retiredBinding(st.snap, s.TaskID, s.ExecutionKey, s.SessionID) {
			r.add("info", "session_retired", path, "Explicitly retired runtime evidence is historical and inert; it does not establish current ownership or authorize continuation.")
			r.Sessions = append(r.Sessions, Session{StorePath: st.path, StoreID: st.snap.StoreID, Project: s.Project, TaskID: s.TaskID, Role: s.Role, ExecutionKey: s.ExecutionKey, SessionID: s.SessionID, Source: path, Status: s.Status, WorkerLiveness: "unknown", MonitorLiveness: "unknown", Historical: true})
			continue
		}
		if s.StoreID != st.snap.StoreID || s.SessionID == "" || filepath.Base(path) != s.SessionID+".session.json" || !taskExists || s.ExecutionKey == "" || (s.Role != "implementer" && s.Role != "verifier") || !filepath.IsAbs(s.Directory) || s.Attempt < 1 || s.ClaimRevision < 0 || s.ClaimRevision > st.snap.Revision {
			r.add("error", "session_foreign", path, "Retained session does not match this store, task, actor, role, revision or runtime filename; it cannot establish ownership.")
			continue
		}
		if !oneOf(s.Status, "starting", "running", "uncertain", "exited", "unclaimed", "recovered") {
			r.add("error", "session_status", path, "Unknown retained session status.")
			continue
		}
		sessions[s.SessionID] = s
		matches := t.Claim != nil && t.Claim.SessionID == s.SessionID && t.Claim.ExecutionKey == s.ExecutionKey && t.Claim.Role == s.Role
		live := observeProcess(s.PID, s.ProcessIdentity, s.BootID)
		r.Sessions = append(r.Sessions, Session{StorePath: st.path, StoreID: st.snap.StoreID, Project: s.Project, TaskID: s.TaskID, Role: s.Role, ExecutionKey: s.ExecutionKey, SessionID: s.SessionID, Source: path, Status: s.Status, ClaimMatches: matches, PID: s.PID, WorkerLiveness: live, MonitorPID: s.MonitorPID, MonitorLiveness: "unknown"})
		if s.Status == "uncertain" || s.Status == "starting" {
			r.add("error", "session_uncertain", path, "Launch/ownership is uncertain; inspect evidence and use explicit Supervisor recovery before resuming.")
		}
		if s.Status == "running" && live == "dead" {
			r.add("error", "session_stale", path, "Recorded worker is absent or its process identity changed; diagnostics did not reconcile the claim.")
		}
		if s.Status == "running" && live == "unknown" {
			r.add("warning", "worker_liveness_unknown", path, "Worker process identity is unavailable; a PID alone does not prove liveness or ownership.")
		}
		if s.Status == "running" && !matches {
			r.add("warning", "session_claim_mismatch", path, "Recorded running worker no longer matches the authoritative claim; process presence cannot establish task ownership.")
		}
	}
	var taskIDs []string
	for id := range st.snap.Tasks {
		taskIDs = append(taskIDs, id)
	}
	sort.Strings(taskIDs)
	for _, taskID := range taskIDs {
		t := st.snap.Tasks[taskID]
		ids := map[string]bool{}
		for _, sid := range t.Sessions {
			if sid != "" {
				ids[sid] = true
			}
		}
		if t.Claim != nil {
			ids[t.Claim.SessionID] = true
		}
		var sessionIDs []string
		for sid := range ids {
			sessionIDs = append(sessionIDs, sid)
		}
		sort.Strings(sessionIDs)
		for _, sid := range sessionIDs {
			if _, ok := sessions[sid]; !ok {
				actor, role := sessionActor(t, sid)
				if intendedMonitoredContinuation(st, t, actor, role, sid) {
					r.add("error", "session_missing", st.path, "Configured monitored continuation for task "+t.ID+" has retained native/context evidence but no valid runner session "+sid+"; inspect matching runtime records before monitor resumption.")
				} else {
					r.add("info", "session_monitoring_unknown", st.path, "Task "+t.ID+" session "+sid+" has no runner observation; manual claims are valid and monitored ownership/continuation is unknown.")
				}
				r.Sessions = append(r.Sessions, Session{StorePath: st.path, StoreID: st.snap.StoreID, Project: t.Project, TaskID: t.ID, Role: role, ExecutionKey: actor, SessionID: sid, Source: st.path, Status: "unobserved", WorkerLiveness: "unknown", MonitorLiveness: "unknown"})
			}
		}
		var actors []string
		for actor := range t.Sessions {
			actors = append(actors, actor)
		}
		sort.Strings(actors)
		for _, actor := range actors {
			sid := t.Sessions[actor]
			if s, ok := sessions[sid]; ok && (s.TaskID != t.ID || s.ExecutionKey != actor) {
				r.add("error", "session_reference_binding", st.path, "Task "+t.ID+" references a retained session belonging to a different task, project or actor.")
			}
		}
		if t.Claim != nil {
			if s, ok := sessions[t.Claim.SessionID]; ok && (s.TaskID != t.ID || s.ExecutionKey != t.Claim.ExecutionKey || s.Role != t.Claim.Role) {
				r.add("error", "session_reference_binding", st.path, "Task "+t.ID+" claim and retained session identity disagree.")
			}
		}
	}
	return sessions
}
func oneOf(v string, values ...string) bool {
	for _, x := range values {
		if x == v {
			return true
		}
	}
	return false
}

// Render produces plain, control-sanitized text or JSON suitable for automation.
func Render(out io.Writer, r Result, format string) error {
	if format == "json" {
		e := json.NewEncoder(out)
		e.SetIndent("", "  ")
		return e.Encode(r)
	}
	if format != "" && format != "text" {
		return fmt.Errorf("diagnostics format must be text or json")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s (%s), exit %d\n", r.Kind, r.ObservedAt, r.Platform, r.ExitCode)
	for _, f := range r.Findings {
		fmt.Fprintf(&b, "%s %s", strings.ToUpper(f.Severity), f.Code)
		if f.Source != "" {
			fmt.Fprintf(&b, " [%s]", clean(f.Source))
		}
		fmt.Fprintf(&b, ": %s\n", clean(f.Message))
	}
	for _, c := range r.Coverage {
		fmt.Fprintf(&b, "COVERAGE %s [%s] / %s / %s: required=%t configured=%s observed=%s; %s\n", clean(c.StorePath), clean(c.StoreID), clean(c.Project), c.Role, c.Required, clean(strings.Join(c.ConfiguredCommands, ",")), c.Observed, c.Reason)
	}
	for _, a := range r.ResourceActivity {
		fmt.Fprintf(&b, "RESOURCE %s [%s] %s state=%s physical_free_slots=%d/%d\n", clean(a.StorePath), clean(a.StoreID), clean(a.Resource), a.State, a.FreeSlots, a.Capacity)
		for _, h := range a.Holders {
			fmt.Fprintf(&b, "  slot=%d kind=%s task=%s session=%s acquired_at=%s activity_contradiction=%t\n", h.Slot, h.Kind, clean(h.TaskID), clean(h.SessionID), clean(h.AcquiredAt), h.ActivityContradiction)
		}
	}
	for _, s := range r.Sessions {
		fmt.Fprintf(&b, "SESSION %s [%s] / %s / %s / %s: %s historical=%t worker=%s pid=%d claim_matches=%t monitor=unknown pid=%d\n", clean(s.StorePath), clean(s.StoreID), clean(s.TaskID), clean(s.Role), clean(s.SessionID), s.Status, s.Historical, s.WorkerLiveness, s.PID, s.ClaimMatches, s.MonitorPID)
	}
	if r.Kind == "report" {
		for _, d := range r.Dispatch {
			fmt.Fprintf(&b, "TASK %s [%s] / %s / %s: state=%s role=%s command=%s actor=%s eligible=%t action=%s; %s", clean(d.StorePath), clean(d.StoreID), clean(d.Project), clean(d.TaskID), clean(d.State), clean(d.Role), clean(d.Command), clean(d.ExecutionKey), d.Eligible, clean(d.Action), clean(strings.Join(d.Reasons, "; ")))
			if len(d.ClosureGates) > 0 {
				fmt.Fprintf(&b, "; closure: %s", clean(strings.Join(d.ClosureGates, "; ")))
			}
			if d.WaitReason != "" {
				fmt.Fprintf(&b, "; wait: %s", clean(d.WaitReason))
			}
			if d.RetryAt != "" {
				fmt.Fprintf(&b, "; retry_at: %s", clean(d.RetryAt))
			}
			fmt.Fprintln(&b)
		}
	}
	for _, v := range r.Limitations {
		fmt.Fprintln(&b, "LIMIT: "+v)
	}
	_, err := io.WriteString(out, b.String())
	return err
}
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
}
