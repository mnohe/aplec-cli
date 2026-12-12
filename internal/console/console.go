// Package console provides a deterministic, qualified aggregate view of local stores.
package console

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
)

type StoreView struct {
	Daemon     *runner.DaemonStatus `json:"daemon,omitempty"`
	QueueFocus bool                 `json:"queue_focus,omitempty"`
	ProductID  string               `json:"product_id,omitempty"`
	Path       string               `json:"path"`
	StoreID    string               `json:"store_id"`
	Revision   int64                `json:"revision"`
	Commit     string               `json:"commit,omitempty"`
}
type Row struct {
	SpecificationState    string          `json:"specification_state,omitempty"`
	ExecutionState        string          `json:"execution_state,omitempty"`
	Outcome               string          `json:"outcome,omitempty"`
	Blockers              []core.Blocker  `json:"blockers,omitempty"`
	QueuePosition         int             `json:"queue_position,omitempty"`
	TaskReference         string          `json:"task_reference,omitempty"`
	StorePath             string          `json:"store_path"`
	StoreID               string          `json:"store_id"`
	Project               string          `json:"project,omitempty"`
	TaskID                string          `json:"task_id"`
	Title                 string          `json:"title"`
	Decision              bool            `json:"decision,omitempty"`
	ManualAction          bool            `json:"manual_action,omitempty"`
	FinishedAt            string          `json:"finished_at,omitempty"`
	Worktree              string          `json:"worktree,omitempty"`
	Location              string          `json:"location,omitempty"`
	State                 string          `json:"state"`
	Status                string          `json:"status"`
	Verification          string          `json:"verification,omitempty"`
	VerificationStale     bool            `json:"verification_stale,omitempty"`
	Review                string          `json:"review,omitempty"`
	DispatchReasons       []string        `json:"dispatch_reasons,omitempty"`
	ExecutionKey          string          `json:"execution_key,omitempty"`
	Role                  string          `json:"role,omitempty"`
	SessionID             string          `json:"session_id,omitempty"`
	WaitReason            string          `json:"wait_reason,omitempty"`
	WaitGate              *core.WaitGate  `json:"wait_gate,omitempty"`
	RetryAt               string          `json:"retry_at,omitempty"`
	Dependencies          []string        `json:"dependencies,omitempty"`
	SatisfiedDependencies map[string]bool `json:"satisfied_dependencies,omitempty"`
}
type View struct {
	Stores []StoreView `json:"stores"`
	Tasks  []Row       `json:"tasks"`
}

// Filters use exact identifiers/statuses: values within each list are OR, lists are AND.
type Filters struct {
	Projects []string
	States   []string
}

func (f Filters) Validate() error {
	for _, p := range f.Projects {
		if strings.TrimSpace(p) == "" {
			return fmt.Errorf("--project requires a nonempty value")
		}
	}
	const states = " planning planned ready blocked ongoing stalled waiting paused done cancelled "
	for _, s := range f.States {
		if s == "" || !strings.Contains(states, " "+s+" ") || strings.ContainsAny(s, " \t\r\n") {
			return fmt.Errorf("unsupported --state %q; use planning, ready, ongoing, waiting, done or cancelled", s)
		}
	}
	return nil
}

func (f Filters) matches(r Row) bool {
	contains := func(values []string, a, b string, stateFilter bool) bool {
		if len(values) == 0 {
			return true
		}
		for _, v := range values {
			if stateFilter && v == "paused" {
				v = "waiting"
			} // Compatibility with old board filters.
			if v == a || v == b {
				return true
			}
		}
		return false
	}
	return contains(f.Projects, r.Project, r.Project, false) && contains(f.States, r.State, r.Status, true)
}

// Snapshot never creates a missing datastore. Source paths remain part of each row,
// including when two independent stores have the same project and task identifiers.
func Snapshot(paths []string) (View, error) {
	return SnapshotFiltered(paths, Filters{})
}

// SnapshotFiltered validates selections before reading any store and retains all store metadata.
func SnapshotFiltered(paths []string, filters Filters) (View, error) {
	return snapshotFiltered(core.ReadSnapshot, paths, filters, nil)
}

// snapshotFiltered builds the view from each store as read by read, which lets
// a repeatedly refreshed view reuse snapshots of unchanged stores.
func snapshotFiltered(read func(string) (core.Snapshot, error), paths []string, filters Filters, retain func(string, core.Snapshot)) (View, error) {
	v := View{Stores: []StoreView{}, Tasks: []Row{}}
	if err := filters.Validate(); err != nil {
		return v, err
	}
	unique := map[string]bool{}
	canonical := []string{}
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			return v, fmt.Errorf("datastore path is required")
		}
		p, err := filepath.Abs(p)
		if err != nil {
			return v, err
		}
		p = filepath.Clean(p)
		if !unique[p] {
			unique[p] = true
			canonical = append(canonical, p)
		}
	}
	sort.Strings(canonical)
	for _, p := range canonical {
		st, err := os.Stat(p)
		if err != nil {
			return v, fmt.Errorf("%s: %w", p, err)
		}
		if !st.IsDir() {
			return v, fmt.Errorf("%s is not a dedicated datastore repository", p)
		}
		snap, err := read(p)
		if err != nil {
			return v, fmt.Errorf("%s: %w", p, err)
		}
		focus := snap.QueueFocus != nil
		if snap.Queue != nil {
			focus = snap.Queue.Focus
		}
		v.Stores = append(v.Stores, StoreView{Daemon: runner.ObserveDaemon(p, snap.StoreID), QueueFocus: focus, ProductID: snap.ProductID, Path: p, StoreID: snap.StoreID, Revision: snap.Revision, Commit: snap.AuthorityCommit})
		if retain != nil {
			retain(p, snap)
		}
		for _, t := range snap.Tasks {
			r := taskRow(p, snap, t)
			if filters.matches(r) {
				v.Tasks = append(v.Tasks, r)
			}
		}
	}
	sort.Slice(v.Tasks, func(i, j int) bool {
		a, b := v.Tasks[i], v.Tasks[j]
		if a.StorePath != b.StorePath {
			return a.StorePath < b.StorePath
		}
		if a.Project != b.Project {
			return a.Project < b.Project
		}
		return a.TaskID < b.TaskID
	})
	return v, nil
}

func (r Row) displayID() string {
	if r.TaskReference != "" {
		return r.TaskReference
	}
	return r.TaskID
}
func taskRow(p string, snap core.Snapshot, t core.Task) Row {
	state := t.State
	reason := t.WaitReason
	if state == "paused" {
		state = "waiting"
		reason = "Legacy paused record; no typed wait gate. " + reason
	}
	r := Row{StorePath: p, StoreID: snap.StoreID, Project: t.Project, TaskID: t.ID, Title: t.Title, State: state, Status: state, SessionID: t.SessionID, WaitReason: reason, RetryAt: t.RetryAt, WaitGate: t.WaitGate, Dependencies: append([]string(nil), t.Dependencies...), Verification: t.Verification, Review: t.Review}
	r.Worktree, r.Location = t.Worktree, t.Location
	r.Decision = t.Decision != nil
	r.ManualAction = t.Action != nil
	for _, event := range t.History {
		if event.Action == "task.complete" || event.Action == "task.cancel" || event.Action == "task.decide.close" || event.Action == "task.perform" && t.State == "done" {
			r.FinishedAt = event.At
		}
	}
	if r.FinishedAt == "" && t.Planning != nil {
		r.FinishedAt = t.Planning.CompletedAt
	}
	if len(t.Dependencies) > 0 {
		r.SatisfiedDependencies = map[string]bool{}
		for _, id := range t.Dependencies {
			r.SatisfiedDependencies[id] = core.DependencyReasonForRole(snap, t, id, "verifier") == ""
		}
	}
	r.QueuePosition = core.QueuePosition(snap, t.ID)
	if snap.ProductID != "" {
		r.TaskReference = snap.TaskReference(t)
	}
	if t.Claim != nil {
		r.ExecutionKey, r.Role, r.SessionID = t.Claim.ExecutionKey, t.Claim.Role, t.Claim.SessionID
	}
	if t.WaitGate != nil {
		r.WaitReason = t.WaitGate.Value
	}
	if t.State == "ready" {
		r.DispatchReasons = core.Eligibility(snap, t)
	}
	r.DispatchReasons = append(r.DispatchReasons, snap.TaskProblems[t.ID]...)
	if reason := core.StaleDependencyVerification(snap, t); reason != "" {
		r.VerificationStale = true
		if !slices.Contains(r.DispatchReasons, reason) {
			r.DispatchReasons = append(r.DispatchReasons, reason)
		}
	}
	{
		r.SpecificationState = core.SpecificationStatus(snap, t)
		r.ExecutionState = core.CalculateExecutionStatus(snap, t, t.ExecutionState != "stalled")
		r.Outcome = core.TaskOutcome(snap, t)
		r.Blockers = core.TaskBlockers(snap, t)
		r.State = r.ExecutionState
		if r.State == "" {
			r.State = r.SpecificationState
		}
		if t.Claim != nil && r.ExecutionState == "" {
			r.State = "ongoing" // Unqueued execution can still own unsettled custody.
		} else if r.Outcome != "" {
			r.State = r.Outcome
		} else if t.Claim == nil && r.SpecificationState == "planning" {
			// An incomplete handoff is planning work even if retained queue
			// intent makes its calculated execution status blocked.
			r.State = "planning"
		}
		r.Status = r.State
		if t.Claim != nil && (t.Claim.Retired || r.Outcome == "cancelled") {
			r.Status = "stopping"
		}
		r.DispatchReasons = nil
		for _, b := range r.Blockers {
			r.DispatchReasons = append(r.DispatchReasons, b.Reason)
		}
	}
	if reason := core.QueueFocusReason(snap, t); reason != "" && !slices.Contains(r.DispatchReasons, reason) {
		r.DispatchReasons = append(r.DispatchReasons, reason)
	}
	r.DispatchReasons = append(r.DispatchReasons, t.Unresolved...)
	return r
}

// RenderTask renders the task from the same snapshot used for its derived status.
// Every user-authored value passes through clean before reaching the terminal.
func RenderTask(out io.Writer, path string, snap core.Snapshot, t core.Task) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	r := taskRow(filepath.Clean(abs), snap, t)
	var b strings.Builder
	field := func(label, value string) {
		if value == "" {
			value = "(none)"
		}
		fmt.Fprintf(&b, "%s: %s\n", label, clean(value))
	}
	list := func(label string, values []string) {
		fmt.Fprintf(&b, "%s:\n", label)
		if len(values) == 0 {
			b.WriteString("  (none)\n")
		}
		for _, value := range values {
			fmt.Fprintf(&b, "  - %s\n", clean(value))
		}
	}
	field("Store path", r.StorePath)
	field("Store ID", r.StoreID)
	field("Store revision", fmt.Sprint(snap.Revision))
	if snap.AuthorityCommit != "" {
		field("Authority commit", snap.AuthorityCommit)
	}
	field("Project", t.Project)
	field("Task", t.ID)
	field("Title", t.Title)
	field("State", r.State)
	if r.QueuePosition > 0 {
		field("Queue position", fmt.Sprint(r.QueuePosition))
	}
	field("Status", r.Status)
	if t.Decision != nil {
		field("Decision", t.Decision.Question)
		field("Selected outcome", t.Decision.Selected)
		for _, outcome := range t.Decision.Outcomes {
			list("Outcome "+outcome.Name, outcome.Tasks)
		}
	}
	if t.Action != nil {
		field("Manual action performed", fmt.Sprint(t.Action.Performed))
		field("Named check", t.Action.Check)
		field("Check outcome", t.Action.CheckStatus)
	}
	if t.Status != "" {
		field("Progress", t.Status)
	}
	if t.Notes != "" {
		field("Notes", t.Notes)
	}
	if t.Branch != "" {
		field("Branch", t.Branch)
	}
	if t.Worktree != "" {
		field("Worktree", t.Worktree)
	}
	if t.Location != "" {
		field("Location", t.Location)
	}
	if r.FinishedAt != "" {
		field("Finished", r.FinishedAt)
	}
	field("Execution channel", r.ExecutionKey)
	field("Claim role", r.Role)
	field("Session", r.SessionID)
	field("Submitted", fmt.Sprint(t.Submitted))
	field("Verification", t.Verification)
	field("Verification waived", fmt.Sprint(t.VerificationWaived))
	field("Verification available", fmt.Sprint(core.VerificationEnabled(snap, t)))
	p := core.EffectivePolicy(snap, t)
	on := func(v *bool) string { return fmt.Sprint(v != nil && *v) }
	field("Gates enabled", fmt.Sprintf("verification=%s review=%s environment=%s pr=%s merge=%s", on(p.Verification), on(p.Review), on(p.Environment), on(p.PR), on(p.Merge)))
	field("Review", t.Review)
	field("Environment", t.Environment)
	field("PR", t.PR)
	field("Merge", t.Merge)
	field("Stage", t.StageID)
	field("Wait reason", r.WaitReason)
	if t.WaitGate != nil {
		field("Wait gate ID", t.WaitGate.ID)
		field("Wait gate kind", t.WaitGate.Kind)
		field("Wait gate value", t.WaitGate.Value)
	}
	field("Current step", fmt.Sprint(t.CurrentStep))
	list("Required resources", t.RequiredResources)
	list("Implementation resources", t.RoleResources["implementer"])
	list("Verification resources", t.RoleResources["verifier"])
	list("Current-step resources", t.StepResources[fmt.Sprint(t.CurrentStep)])
	field("Retry at", t.RetryAt)
	list("Dispatch reasons", r.DispatchReasons)
	list("Dependencies", r.Dependencies)
	if len(t.Specifications) > 0 {
		field("Specifications", taskSpecificationText(snap, t))
	}
	if len(t.Specifications) == 0 || t.Scope != "" {
		field("Scope", t.Scope)
	}
	list("Steps", t.Steps)
	if len(t.Specifications) == 0 || len(t.AcceptanceCriteria) > 0 {
		list("Acceptance criteria", t.AcceptanceCriteria)
	}
	if len(t.CheckedCriteria) > 0 {
		var checked []string
		for i, criterion := range t.AcceptanceCriteria {
			if t.CheckedCriteria[fmt.Sprint(i)] {
				checked = append(checked, criterion)
			}
		}
		list("Checked criteria", checked)
	}
	list("Unresolved issues", t.Unresolved)
	evidence := func(label string, values []core.Evidence) {
		fmt.Fprintf(&b, "%s:\n", label)
		if len(values) == 0 {
			b.WriteString("  (none)\n")
		}
		for _, e := range values {
			fmt.Fprintf(&b, "  - %s | reference: %s | kind: %s | execution: %s | at: %s\n", clean(e.Summary), clean(e.Reference), clean(e.Kind), clean(e.ExecutionKey), clean(e.At))
		}
	}
	evidence("Evidence", t.Evidence)
	for _, event := range t.History {
		if len(event.Evidence) > 0 {
			evidence("History evidence ("+clean(event.Action)+")", event.Evidence)
		}
	}
	if stage, ok := snap.Stages[t.StageID]; ok {
		evidence("Stage evidence", stage.Evidence)
	}
	_, err = io.WriteString(out, b.String())
	return err
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, s)
}

// Render emits stable JSON or a plain table, with no terminal escape sequences.
func Render(out io.Writer, v View, jsonOutput bool) error {
	return render(out, v, jsonOutput, false)
}

// RenderFiltered includes the source-store inventory even when no rows match.
func RenderFiltered(out io.Writer, v View, jsonOutput bool) error {
	return render(out, v, jsonOutput, true)
}

func render(out io.Writer, v View, jsonOutput, showStores bool) error {
	if jsonOutput {
		e := json.NewEncoder(out)
		e.SetIndent("", "  ")
		return e.Encode(v)
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, store := range v.Stores {
		if daemon := store.Daemon; daemon != nil {
			state := "stopped"
			if daemon.Running == nil {
				state = "unknown"
			}
			if daemon.Running != nil && *daemon.Running {
				state = "running"
			}
			if daemon.Running != nil && *daemon.Running && daemon.Draining {
				state = "draining"
			}
			if _, err := fmt.Fprintf(tw, "Daemon %d: %s (%s) %s\n", daemon.PID, state, clean(store.Path), clean(daemon.Problem)); err != nil {
				return err
			}
		}
	}
	if showStores {
		for _, s := range v.Stores {
			if _, err := fmt.Fprintf(tw, "Store: %s (ID: %s, revision: %d)\n", clean(s.Path), clean(s.StoreID), s.Revision); err != nil {
				return err
			}
		}
	}
	if _, err := fmt.Fprintln(tw, "STORE / PROJECT / TASK	STATE	ACTOR / ROLE	SESSION	TITLE / WAIT"); err != nil {
		return err
	}
	for _, r := range v.Tasks {
		detail := clean(r.Title)
		if r.WaitReason != "" {
			detail += " | " + clean(r.WaitReason)
		}
		if len(r.DispatchReasons) > 0 {
			detail += " | " + clean(strings.Join(r.DispatchReasons, "; "))
		}
		if r.RetryAt != "" {
			detail += " (retry " + clean(r.RetryAt) + ")"
		}
		owner := clean(r.ExecutionKey)
		if r.Role != "" {
			owner += " / " + clean(r.Role)
		}
		if _, err := fmt.Fprintf(tw, "%s / %s / %s\t%s\t%s\t%s\t%s\n", clean(r.StorePath), clean(r.Project), clean(r.displayID()), clean(r.Status), owner, clean(r.SessionID), detail); err != nil {
			return err
		}
	}
	if len(v.Tasks) == 0 {
		if _, err := fmt.Fprintln(tw, "No tasks."); err != nil {
			return err
		}
	}
	return tw.Flush()
}

// Watch is a small read-only terminal view. The caller owns cancellation (usually
// Ctrl-C). Action commands still require an explicit datastore and actor.
func Watch(ctx context.Context, paths []string, interval time.Duration, out io.Writer) error {
	return WatchFiltered(ctx, paths, interval, out, Filters{})
}

func WatchFiltered(ctx context.Context, paths []string, interval time.Duration, out io.Writer, filters Filters) error {
	return WatchSources(ctx, func() ([]string, error) { return paths, nil }, interval, out, filters)
}
func WatchSources(ctx context.Context, sources func() ([]string, error), interval time.Duration, out io.Writer, filters Filters) error {
	if err := filters.Validate(); err != nil {
		return err
	}
	if interval <= 0 {
		interval = 2 * time.Second
	}
	timer := time.NewTicker(interval)
	defer timer.Stop()
	cache := &snapshotCache{}
	for {
		paths, e := sources()
		if e != nil {
			return e
		}
		v, err := snapshotFiltered(cache.read, paths, filters, nil)
		if err != nil {
			return err
		}
		if _, err = io.WriteString(out, "\x1b[H\x1b[2J"); err != nil {
			return err
		}
		if err = render(out, v, false, len(filters.Projects)+len(filters.States) > 0); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
	}
}
