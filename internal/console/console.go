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
)

type StoreView struct {
	Path     string `json:"path"`
	StoreID  string `json:"store_id"`
	Revision int64  `json:"revision"`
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

// Snapshot never creates a missing datastore. Source paths remain part of each row,
// including when two independent stores have the same project and task identifiers.
func Snapshot(paths []string) (View, error) {
	v := View{Stores: []StoreView{}, Tasks: []Row{}}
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
		if !st.Mode().IsRegular() {
			return v, fmt.Errorf("%s is not a datastore file", p)
		}
		snap, err := core.ReadSnapshot(p)
		if err != nil {
			return v, fmt.Errorf("%s: %w", p, err)
		}
		v.Stores = append(v.Stores, StoreView{Path: p, StoreID: snap.StoreID, Revision: snap.Revision})
		for _, t := range snap.Tasks {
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
			sort.Strings(r.Dependencies)
			v.Tasks = append(v.Tasks, r)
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

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, s)
}

// Render emits stable JSON or a plain table, with no terminal escape sequences.
func Render(out io.Writer, v View, jsonOutput bool) error {
	if jsonOutput {
		e := json.NewEncoder(out)
		e.SetIndent("", "  ")
		return e.Encode(v)
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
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
	if interval <= 0 {
		interval = 2 * time.Second
	}
	timer := time.NewTicker(interval)
	defer timer.Stop()
	for {
		v, err := Snapshot(paths)
		if err != nil {
			return err
		}
		if _, err = io.WriteString(out, "\x1b[H\x1b[2J"); err != nil {
			return err
		}
		if err = Render(out, v, false); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
	}
}
