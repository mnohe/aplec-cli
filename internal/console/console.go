// Package console provides a deterministic, qualified aggregate view of local stores.
package console

import (
	"aplec/internal/core"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
)

type StoreView struct {
	Path     string `json:"path"`
	StoreID  string `json:"store_id"`
	Revision int64  `json:"revision"`
	Commit   string `json:"commit,omitempty"`
}
type Row struct {
	StorePath       string   `json:"store_path"`
	StoreID         string   `json:"store_id"`
	ProjectID       string   `json:"project_id"`
	TaskID          string   `json:"task_id"`
	Title           string   `json:"title"`
	State           string   `json:"state"`
	Status          string   `json:"status"`
	Verification    string   `json:"verification,omitempty"`
	Review          string   `json:"review,omitempty"`
	DispatchReasons []string `json:"dispatch_reasons,omitempty"`
	ActorID         string   `json:"actor_id,omitempty"`
	Role            string   `json:"role,omitempty"`
	SessionID       string   `json:"session_id,omitempty"`
	WaitReason      string   `json:"wait_reason,omitempty"`
	RetryAt         string   `json:"retry_at,omitempty"`
	Dependencies    []string `json:"dependencies,omitempty"`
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
	const states = " planning ready ongoing waiting paused done cancelled eligible blocked question verifying verification review environment pr merge closure "
	for _, s := range f.States {
		if s == "" || !strings.Contains(states, " "+s+" ") || strings.ContainsAny(s, " \t\r\n") {
			return fmt.Errorf("unsupported --state %q; use a persisted state or displayed status", s)
		}
	}
	return nil
}

func (f Filters) matches(r Row) bool {
	contains := func(values []string, a, b string) bool {
		if len(values) == 0 {
			return true
		}
		for _, v := range values {
			if v == a || v == b {
				return true
			}
		}
		return false
	}
	return contains(f.Projects, r.ProjectID, r.ProjectID) && contains(f.States, r.State, r.Status)
}

// Snapshot never creates a missing datastore. Source paths remain part of each row,
// including when two independent stores have the same project and task identifiers.
func Snapshot(paths []string) (View, error) {
	return SnapshotFiltered(paths, Filters{})
}

// SnapshotFiltered validates selections before reading any store and retains all store metadata.
func SnapshotFiltered(paths []string, filters Filters) (View, error) {
	return snapshotFiltered(paths, filters, nil)
}

func snapshotFiltered(paths []string, filters Filters, retain func(string, core.Snapshot)) (View, error) {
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
		snap, err := core.ReadSnapshot(p)
		if err != nil {
			return v, fmt.Errorf("%s: %w", p, err)
		}
		v.Stores = append(v.Stores, StoreView{Path: p, StoreID: snap.StoreID, Revision: snap.Revision, Commit: snap.AuthorityCommit})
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
		if a.ProjectID != b.ProjectID {
			return a.ProjectID < b.ProjectID
		}
		return a.TaskID < b.TaskID
	})
	return v, nil
}

func taskRow(p string, snap core.Snapshot, t core.Task) Row {
	r := Row{StorePath: p, StoreID: snap.StoreID, ProjectID: t.ProjectID, TaskID: t.ID, Title: t.Title, State: t.State, SessionID: t.SessionID, WaitReason: t.WaitReason, RetryAt: t.RetryAt, Dependencies: append([]string(nil), t.Dependencies...)}
	if t.Claim != nil {
		r.ActorID = t.Claim.ActorID
		r.Role = t.Claim.Role
		r.SessionID = t.Claim.SessionID
	}
	r.Verification = t.Verification
	r.Review = t.Review
	r.Status = t.State
	if t.State == "ready" {
		r.DispatchReasons = core.Eligibility(snap, t)
		if len(r.DispatchReasons) == 0 {
			r.Status = "eligible"
		} else {
			r.Status = "blocked"
		}
	}
	if t.State == "paused" && strings.HasPrefix(strings.ToLower(t.WaitReason), "question:") {
		r.Status = "question"
	}
	if t.State == "ongoing" && r.Role == "verifier" {
		r.Status = "verifying"
	}
	if t.State == "waiting" && t.Submitted {
		policy := core.EffectivePolicy(snap, t)
		on := func(v *bool) bool { return v != nil && *v }
		switch {
		case core.VerificationEnabled(snap, t) && t.Verification != "passed" && t.Verification != "skipped":
			r.Status = "verification"
		case on(policy.Review) && t.Review != "passed":
			r.Status = "review"
		case on(policy.Environment) && t.Environment != "passed":
			r.Status = "environment"
		case on(policy.PR) && t.PR != "passed":
			r.Status = "pr"
		case on(policy.Merge) && t.Merge != "passed":
			r.Status = "merge"
		default:
			r.Status = "closure"
		}
	}
	if problems := snap.TaskProblems[t.ID]; len(problems) > 0 {
		r.Status = "blocked"
		r.WaitReason = strings.Join(problems, "; ")
		r.DispatchReasons = append(r.DispatchReasons, problems...)
	}
	sort.Strings(r.Dependencies)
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
	field("Project", t.ProjectID)
	field("Project title", snap.Projects[t.ProjectID].Title)
	field("Task", t.ID)
	field("Title", t.Title)
	field("State", t.State)
	field("Status", r.Status)
	field("Claim actor", r.ActorID)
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
	field("Wait reason", t.WaitReason)
	field("Retry at", t.RetryAt)
	list("Dispatch reasons", r.DispatchReasons)
	list("Dependencies", r.Dependencies)
	field("Scope", t.Scope)
	list("Steps", t.Steps)
	list("Acceptance criteria", t.AcceptanceCriteria)
	list("Unresolved issues", t.Unresolved)
	evidence := func(label string, values []core.Evidence) {
		fmt.Fprintf(&b, "%s:\n", label)
		if len(values) == 0 {
			b.WriteString("  (none)\n")
		}
		for _, e := range values {
			fmt.Fprintf(&b, "  - %s | reference: %s | kind: %s | actor: %s | at: %s\n", clean(e.Summary), clean(e.Reference), clean(e.Kind), clean(e.ActorID), clean(e.At))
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
		owner := clean(r.ActorID)
		if r.Role != "" {
			owner += " / " + clean(r.Role)
		}
		if _, err := fmt.Fprintf(tw, "%s / %s / %s\t%s\t%s\t%s\t%s\n", clean(r.StorePath), clean(r.ProjectID), clean(r.TaskID), clean(r.Status), owner, clean(r.SessionID), detail); err != nil {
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
	if err := filters.Validate(); err != nil {
		return err
	}
	if interval <= 0 {
		interval = 2 * time.Second
	}
	timer := time.NewTicker(interval)
	defer timer.Stop()
	for {
		v, err := SnapshotFiltered(paths, filters)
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
