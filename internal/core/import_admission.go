package core

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"
)

// TaskAdmission records which import issues the Supervisor has resolved and
// the native workflow state to enter. An omitted state keeps the task inert.
type TaskAdmission struct {
	Handoff        *ImportedHandoff `json:"handoff,omitempty"`
	ResolvedIssues []string         `json:"resolved_issues,omitempty"`
	State          string           `json:"state,omitempty"`
}

// ImportedHandoff identifies the original tracker record, not a product artifact.
// Task IDs inside this source reference never change during native ID migration.
type ImportedHandoff struct {
	StoreID  string `json:"store_id"`
	TaskID   string `json:"task_id"`
	Revision string `json:"revision"`
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
}

func sourceHandoffMatches(t Task, h ImportedHandoff) bool {
	if strings.TrimSpace(h.StoreID) == "" || h.TaskID == "" || h.Path == "." || h.Path == "" || h.Path != path.Clean(h.Path) ||
		strings.HasPrefix(h.Path, "/") || strings.HasPrefix(h.Path, "../") || h.Path == ".." || strings.ContainsAny(h.Path, "\\:") ||
		!validOutput(&OutputReference{Kind: "git_commit", Value: h.Revision}) || !validOutput(&OutputReference{Kind: "sha256", Value: h.SHA256}) {
		return false
	}
	var source struct {
		StoreID string `json:"store_id"`
		Records []struct{ Path, SHA256, Content string }
	}
	if json.Unmarshal(t.Provenance, &source) != nil || source.StoreID != h.StoreID {
		return false
	}
	for _, record := range source.Records {
		if record.Content != "" && record.Path == h.Path && record.SHA256 == h.SHA256 && fmt.Sprintf("%x", sha256.Sum256([]byte(record.Content))) == h.SHA256 {
			return true
		}
	}
	return false
}

func prepareImportedSubmission(t *Task) {
	if !t.Submitted || t.State == "done" || t.State == "cancelled" {
		return
	}
	t.Verification = ""
	t.VerificationWaived = false
	t.Review = ""
	t.Environment = ""
	t.PR = ""
	t.Merge = ""
	if t.WaitGate == nil {
		t.State = "planning"
	}
}

func recordImportedSubmissions(s *Snapshot, event Event) map[string]Task {
	var baselines map[string]Task
	for id, task := range s.Tasks {
		if (!task.Submitted && task.State != "done") || task.State == "cancelled" {
			continue
		}
		if baselines == nil {
			baselines = map[string]Task{}
		}
		event.TaskID = id
		task.History = append(append([]Event(nil), task.History...), event)
		s.Tasks[id] = task
		baseline := authoredTaskProjection(task)
		baseline.ImportedHandoff = task.ImportedHandoff
		baseline.VerificationDependencies = task.VerificationDependencies
		if task.State == "done" {
			baseline.State, baseline.Verification = task.State, task.Verification
		}
		baselines[id] = baseline
	}
	return baselines
}

// Find the original task at the authenticated import boundary, including the
// original ID retained in its journal entry after a canonical ID migration.
func (a *dependencyAudit) importedBaseline(t Task, find func(string) (Result, bool)) (Task, Event, bool) {
	s := a.snapshot
	a.loadJournal()
	for i := len(t.History) - 1; i >= 0; i-- {
		e := t.History[i]
		if e.Action != "import" || e.Revision != a.importRevision {
			continue
		}
		entry := a.journal[e.OperationID]
		r, ok := find(e.OperationID)
		if !ok || entry.Action != "import" || entry.TaskID != "" || entry.Revision != e.Revision || r.Action != "import" || r.StoreID != s.StoreID || r.Revision != e.Revision {
			return Task{}, Event{}, false
		}
		base, ok := r.ImportedSubmissionBaselines[e.TaskID]
		if !ok || base.ID != e.TaskID || rebaseAuthoredTaskIDs(s, base, r.Revision, find).ID != t.ID {
			return Task{}, Event{}, false
		}
		return base, e, true
	}
	return Task{}, Event{}, false
}

func checkImportHandoff(s Snapshot, t Task, h ImportedHandoff, find func(string) (Result, bool)) error {
	a := newDependencyAudit(s)
	base, event, ok := a.importedBaseline(t, find)
	if !ok || !t.Submitted || t.SubmissionOrigin != "" || base.ImportedHandoff == nil || *base.ImportedHandoff != h || h.TaskID != base.ID || t.ImportedHandoff == nil || *t.ImportedHandoff != h || !sourceHandoffMatches(t, h) {
		return fmt.Errorf("adoption requires the original immutable import handoff receipt")
	}
	base = rebaseAuthoredTaskIDs(s, base, event.Revision, find)
	// Earlier admitted issue resolutions are proved by latestSubmissionBaseline.
	base.Unresolved = t.Unresolved
	if AuthoredTaskDigest(base) != AuthoredTaskDigest(t) || !latestSubmissionBaseline(s, t, find).fresh {
		return fmt.Errorf("imported submission contract changed")
	}
	if e := a.latestNative(t, "task.submit", "task.reopen", "task.rework", "task.verify", "task.reverify", "task.cancel"); e.Revision > event.Revision {
		return fmt.Errorf("historical submission already superseded")
	}
	for _, e := range a.taskEvents[t.ID] {
		if e.Revision <= event.Revision || (e.Action != "task.review" && e.Action != "task.update" && e.Action != "task.admit") {
			continue
		}
		r, ok := find(e.OperationID)
		if !ok || !attestedTaskResult(s, e, r) || !r.Task.Submitted || (r.Admission != nil && r.Admission.Handoff != nil) {
			return fmt.Errorf("historical submission was already withdrawn or adopted")
		}
	}
	// An adoption observes only generations present in that same imported
	// cut. A later native submit cannot retroactively be the source input.
	for _, parentID := range t.Dependencies {
		p := s.Tasks[parentID]
		pbase, pe, ok := a.importedBaseline(p, find)
		if !ok || pe.OperationID != event.OperationID || s.proofProblems[parentID] != "" {
			return fmt.Errorf("dependency %s lacks the original imported generation", parentID)
		}
		if a.changedHandoffSince(parentID, event.Revision) {
			return fmt.Errorf("dependency %s implementation lineage changed since import", parentID)
		}
		if p.SubmissionOrigin != "" {
			origin := a.originEvent(p)
			r, ok := find(origin.OperationID)
			if origin.Action != "task.admit" || !ok || !attestedTaskResult(s, origin, r) || r.Admission == nil || r.Admission.Handoff == nil || pbase.ImportedHandoff == nil || *r.Admission.Handoff != *pbase.ImportedHandoff || pbase.ImportedHandoff.Revision != h.Revision || pbase.ImportedHandoff.StoreID != h.StoreID {
				return fmt.Errorf("dependency %s implementation changed since import", parentID)
			}
			saved := rebaseAuthoredTaskIDs(s, *r.Task, r.Revision, find)
			if !equalInputs(saved.DependencyInputs, p.DependencyInputs) {
				return fmt.Errorf("dependency %s source lineage changed since import", parentID)
			}
		} else if p.State != "done" || pbase.State != "done" {
			return fmt.Errorf("dependency %s must first adopt its original imported handoff", parentID)
		}
	}
	return nil
}

func admitImportedTask(s Snapshot, t *Task, r Request, isSupervisor bool) error {

	if r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || len(r.Evidence) == 0 || r.Admission == nil {
		return fmt.Errorf("task admission requires expected_revision, expected_commit, reason, evidence and admission")
	}
	if r.Task != nil || r.Outcome != "" || r.SessionID != "" || r.Role != "" {
		return fmt.Errorf("task admission accepts issue resolutions and an optional workflow state or gate")
	}
	// A submitted import keeps its import attestation after a canonical ID
	// migration changes its current ID profile.
	if t.IDProfile != "imported-v1" && !t.Submitted {
		return fmt.Errorf("task admission requires imported work")
	}
	if t.Claim != nil || t.SessionID != "" || len(t.Sessions) > 0 || len(t.RoleSessions) > 0 ||
		(t.State != "planning" && t.State != "paused" && t.State != "waiting" && !(t.Submitted && t.State == "ready")) {
		return fmt.Errorf("task admission requires inert imported work without claims or retained sessions")
	}
	resolved := make(map[string]bool, len(r.Admission.ResolvedIssues))
	for _, issue := range r.Admission.ResolvedIssues {
		if strings.TrimSpace(issue) == "" || resolved[issue] || !contains(t.Unresolved, issue) {
			return fmt.Errorf("resolved issue must identify one distinct recorded import issue: %q", issue)
		}
		resolved[issue] = true
	}
	var remaining []string
	for _, issue := range t.Unresolved {
		if !resolved[issue] {
			remaining = append(remaining, issue)
		}
	}
	t.Unresolved = remaining
	if h := r.Admission.Handoff; h != nil {
		if !t.Submitted || t.SubmissionOrigin != "" || t.ImportedHandoff == nil || *t.ImportedHandoff != *h ||
			(r.Admission.State != "ready" && r.Admission.State != "waiting") || !sourceHandoffMatches(*t, *h) {
			return fmt.Errorf("handoff adoption requires the original sealed, unclaimed imported submission and an admitted state")
		}
		if err := readyContent(*t); err != nil {
			return err
		}
		if reasons := DependencyReasonsForRole(s, *t, "implementer"); len(reasons) > 0 {
			return fmt.Errorf("imported handoff inputs: %s", strings.Join(reasons, "; "))
		}
		t.SubmissionOrigin = r.OperationID
		t.DependencyInputs = newDependencyAudit(s).inputs(*t)
	}
	switch r.Admission.State {
	case "":
		if len(resolved) == 0 || r.WaitGate != nil || r.GateID != "" || r.RetryAt != "" {
			return fmt.Errorf("admission without a target state requires issue resolutions alone")
		}
		if t.WaitGate == nil {
			t.State = "planning"
		}
	case "ready":
		if t.WaitGate != nil || r.WaitGate != nil || r.GateID != "" || r.RetryAt != "" {
			return fmt.Errorf("resolve the current wait gate separately before ready admission")
		}
		if err := readyContent(*t); err != nil {
			return err
		}
		t.State = "ready"
		t.SpecificationState = "planned"
		t.WaitReason, t.RetryAt = "", ""
	case "waiting":
		if len(remaining) == 0 {
			if err := readyContent(*t); err != nil {
				return err
			}
		}
		if t.WaitGate != nil {
			if r.GateID != t.WaitGate.ID || r.WaitGate != nil || r.RetryAt != "" {
				return fmt.Errorf("waiting admission must identify and preserve the current gate")
			}
			if t.RetryAt != "" {
				if _, err := time.Parse(time.RFC3339Nano, t.RetryAt); err != nil {
					return fmt.Errorf("current wait gate retry_at must be RFC3339")
				}
			}
			return nil
		}
		r.Action = "task.wait"
		t.State = "ready"
		return requestWait(s, t, r, false, true)
	default:
		return fmt.Errorf("task admission state must be ready or waiting")
	}
	return nil
}
