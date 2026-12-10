package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// QueueFocus limits new worker admission to a milestone, its additional roots,
// and their transitive ordinary task dependencies. HistoricalDependencies
// preserves source queue edges omitted from native execution contracts.
type QueueFocus struct {
	ActivationOperationID  string              `json:"activation_operation_id,omitempty"`
	Milestone              string              `json:"milestone"`
	MilestoneCriterion     string              `json:"milestone_criterion,omitempty"`
	AdditionalRoots        []string            `json:"additional_roots,omitempty"`
	HistoricalDependencies map[string][]string `json:"historical_dependencies,omitempty"`
	ReleaseCriteria        []string            `json:"release_criteria"`
	Evidence               []Evidence          `json:"evidence,omitempty"`
}

const queueFocusPrefix = "queue-focus:"

// QueueFocusResource returns the current scheduling wait, or an empty string
// for a task that can be considered under the active focus.
func QueueFocusResource(s Snapshot, t Task) string {
	focus := s.QueueFocus
	if focus == nil {
		return ""
	}
	if s.Queue != nil {
		if QueuePosition(s, t.ID) > 0 {
			return ""
		}
		return queueFocusPrefix + focus.ActivationOperationID
	}
	pending := append([]string{focus.Milestone}, focus.AdditionalRoots...)
	seen := map[string]bool{}
	for len(pending) > 0 {
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if id == t.ID {
			return ""
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		pending = append(pending, s.Tasks[id].Dependencies...)
		pending = append(pending, focus.HistoricalDependencies[id]...)
	}
	return queueFocusPrefix + focus.ActivationOperationID
}

// QueueFocusReason is the admission diagnostic shared by both worker roles.
func QueueFocusReason(s Snapshot, t Task) string {
	if QueueFocusResource(s, t) != "" {
		if s.Queue != nil {
			return "not selected in the execution queue during queue focus for milestone " + s.QueueFocus.Milestone
		}
		return "outside the exclusive queue focus for milestone " + s.QueueFocus.Milestone
	}
	return ""
}

func validateQueueFocus(s Snapshot) error {
	f := s.QueueFocus
	if f == nil {
		return nil
	}
	known := func(ids []string) error {
		seen := map[string]bool{}
		for _, id := range ids {
			if _, ok := s.Tasks[id]; !ok || seen[id] {
				return fmt.Errorf("unknown or duplicate queue focus task %q", id)
			}
			seen[id] = true
		}
		return nil
	}
	if err := known(append([]string{f.Milestone}, f.AdditionalRoots...)); err != nil {
		return err
	}
	for id, deps := range f.HistoricalDependencies {
		t, ok := s.Tasks[id]
		if !ok || len(t.Dependencies) != 0 || len(deps) == 0 || slices.Contains(deps, id) {
			return fmt.Errorf("invalid historical queue dependencies for %q", id)
		}
		if err := known(deps); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, k := range f.ReleaseCriteria {
		if !validID(k) || seen[k] {
			return fmt.Errorf("queue focus needs distinct release criterion keys")
		}
		seen[k] = true
	}
	if len(seen) == 0 || len(f.Evidence) == 0 {
		return fmt.Errorf("queue focus needs release criteria and referenced activation evidence")
	}
	if f.MilestoneCriterion != "" && !seen[f.MilestoneCriterion] {
		return fmt.Errorf("milestone criterion must identify a release criterion")
	}
	for _, e := range f.Evidence {
		if strings.TrimSpace(e.Summary) == "" || strings.TrimSpace(e.Reference) == "" {
			return fmt.Errorf("queue focus evidence needs a summary and reference")
		}
	}
	return nil
}

func activateQueueFocus(s *Snapshot, r Request, f QueueFocus) error {
	if s.QueueFocus != nil || f.ActivationOperationID != "" || r.ExpectedFocusID != "" {
		return fmt.Errorf("queue focus activation requires an inactive store and an unassigned activation ID")
	}
	f.ActivationOperationID = r.OperationID
	if len(f.Evidence) == 0 {
		f.Evidence = slices.Clone(r.Evidence)
	}
	s.QueueFocus = &f
	if s.Queue != nil {
		queue := *s.Queue
		queue.Focus = true
		s.Queue = &queue
	}
	s.SchemaVersion = max(s.SchemaVersion, SchemaVersion)
	return validateQueueFocus(*s)
}

func editQueueFocus(s *Snapshot, r Request) error {
	if r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" {
		return fmt.Errorf("queue focus requires a global Supervisor, observed revision and commit, and reason")
	}
	if r.Action == "queue.focus.set" {
		if r.QueueFocus == nil {
			return fmt.Errorf("queue.focus.set requires queue_focus")
		}
		return activateQueueFocus(s, r, *r.QueueFocus)
	}
	if r.Action == "queue.focus.amend" {
		return amendQueueFocus(s, r)
	}
	f := s.QueueFocus
	if f == nil || f.ActivationOperationID != r.ExpectedFocusID || r.QueueFocus != nil {
		return fmt.Errorf("queue focus release needs the exact current activation ID")
	}
	milestone := s.Tasks[f.Milestone]
	a := newDependencyAudit(*s)
	pass, reason := a.verificationPass(milestone.ID)
	event := a.latestNative(milestone, "task.verify")
	if reason != "" || pass == "" || event.OperationID != pass || event.ExecutionKey == "" {
		return fmt.Errorf("queue focus release requires a current configured milestone check pass")
	}
	for _, key := range f.ReleaseCriteria {
		found := slices.ContainsFunc(r.Evidence, func(e Evidence) bool {
			return e.Kind == key && strings.TrimSpace(e.Summary) != "" && strings.TrimSpace(e.Reference) != ""
		})
		if !found {
			return fmt.Errorf("queue focus release needs referenced Supervisor evidence for %q", key)
		}
	}
	s.QueueFocus = nil
	if s.Queue != nil {
		queue := *s.Queue
		queue.Focus = false
		s.Queue = &queue
	}
	return nil
}

// Amendments record an explicit change to the additional roots without
// replacing the milestone, activation identity or release requirements.
func amendQueueFocus(s *Snapshot, r Request) error {
	f, proposed := s.QueueFocus, r.QueueFocus
	if err := validateFocusAmendmentRequest(r); err != nil {
		return err
	}
	if f == nil || r.ExpectedFocusID != f.ActivationOperationID {
		return fmt.Errorf("queue focus amendment needs the exact current activation")
	}
	if len(r.Evidence) == 0 {
		return fmt.Errorf("queue focus amendment requires referenced Supervisor evidence")
	}
	for _, e := range r.Evidence {
		if strings.TrimSpace(e.Summary) == "" || strings.TrimSpace(e.Reference) == "" {
			return fmt.Errorf("queue focus amendment evidence needs a summary and reference")
		}
	}
	if slices.Equal(f.AdditionalRoots, proposed.AdditionalRoots) {
		return fmt.Errorf("queue focus amendment does not change the additional roots")
	}
	next := *f
	next.AdditionalRoots = slices.Clone(proposed.AdditionalRoots)
	next.Evidence = append(slices.Clone(f.Evidence), r.Evidence...)
	observed := *s
	observed.QueueFocus = &next
	if err := validateQueueFocus(observed); err != nil {
		return err
	}
	s.QueueFocus = &next
	return nil
}

func validateFocusAmendmentRequest(r Request) error {
	proposed := r.QueueFocus
	if proposed == nil || proposed.AdditionalRoots == nil {
		return fmt.Errorf("queue.focus.amend requires an explicit additional_roots list")
	}
	if proposed.ActivationOperationID != "" || proposed.Milestone != "" || proposed.HistoricalDependencies != nil ||
		proposed.ReleaseCriteria != nil || proposed.MilestoneCriterion != "" || proposed.Evidence != nil {
		return fmt.Errorf("queue focus amendment can change only additional_roots")
	}
	return nil
}

func queueFocusReleaseReceipt(s Snapshot, req Request, find func(string) (Result, bool)) error {
	if s.QueueFocus == nil {
		return fmt.Errorf("queue focus is inactive")
	}
	t := s.Tasks[s.QueueFocus.Milestone]
	a := newDependencyAudit(s)
	e := a.latestNative(t, "task.verify")
	r, ok := find(e.OperationID)
	if !ok || !attestedTaskResult(s, e, r) || r.Task.Verification != "passed" || r.Task.VerificationWaived ||
		r.Task.SubmissionOrigin == "" || r.Task.SubmissionOrigin != t.SubmissionOrigin ||
		!latestSubmissionBaseline(s, t, find).fresh || a.receiptProblem(t, find) != "" {
		return fmt.Errorf("missing current milestone check pass and submission receipts")
	}
	if s.QueueFocus.MilestoneCriterion != "" {
		return milestoneDecisionReceipt(s, t, a.taskEvents[t.ID], req.Evidence, find)
	}
	return nil
}

func milestoneDecisionReceipt(s Snapshot, t Task, events []Event, release []Evidence, find func(string) (Result, bool)) error {
	f := s.QueueFocus
	var note Event
	for _, candidate := range events {
		if candidate.MilestoneDecisionFocusID == f.ActivationOperationID && candidate.Revision > note.Revision {
			note = candidate
		}
	}
	result, found := find(note.OperationID)
	if !found || note.Action != "task.note" || !attestedTaskResult(s, note, result) || result.Task.SubmissionOrigin != t.SubmissionOrigin ||
		len(result.Task.History) == 0 || !sameSemantic(result.Task.History[len(result.Task.History)-1], note) {
		return fmt.Errorf("milestone needs a recorded Supervisor decision for the current submission")
	}
	for _, e := range note.Evidence {
		if e.Kind == f.MilestoneCriterion && e.Reference != "" && slices.ContainsFunc(release, func(r Evidence) bool {
			return r.Kind == e.Kind && r.Reference == e.Reference
		}) {
			return nil
		}
	}
	return fmt.Errorf("release must reference the recorded milestone decision")
}

func isFocusDecision(s Snapshot, r Request) bool {
	f := s.QueueFocus
	return f != nil && f.MilestoneCriterion != "" && r.Action == "task.note" && r.TaskID == f.Milestone &&
		slices.ContainsFunc(r.Evidence, func(e Evidence) bool { return e.Kind == f.MilestoneCriterion })
}

// A committed edit to the current metadata cannot drop an active focus, add
// roots, or remove its release criteria without its native operation receipt.
func validateFocusReceipt(s Snapshot, latest Result) error {
	for i := len(s.History) - 1; i >= 0; i-- {
		e := s.History[i]
		if e.QueueFocusID == "" && e.Action != "queue.focus.set" && e.Action != "queue.focus.amend" && e.Action != "queue.focus.release" {
			continue
		}
		if e.QueueFocusID == "" || latest.OperationID != e.OperationID || latest.Revision != e.Revision || latest.Action != e.Action {
			return fmt.Errorf("queue focus history does not match its operation receipt")
		}
		if e.Action == "queue.focus.release" {
			if latest.ReleasedFocusID != e.QueueFocusID || latest.QueueFocus != nil || s.QueueFocus != nil {
				return fmt.Errorf("queue focus release does not match the recorded activation")
			}
		} else if s.QueueFocus == nil || s.QueueFocus.ActivationOperationID != e.QueueFocusID || !sameSemantic(s.QueueFocus, latest.QueueFocus) {
			return fmt.Errorf("queue focus differs from its recorded admission policy")
		}
		return nil
	}
	if s.QueueFocus != nil || latest.OperationID != "" {
		return fmt.Errorf("queue focus needs its native activation history and receipt")
	}
	return nil
}

// An explicit native dependency replacement supersedes the source fallback.
// Copy on write preserves the original activation/import receipt.
func replaceFocusDependencies(s *Snapshot, t Task, old Task, explicit bool) {
	if s.QueueFocus == nil || len(s.QueueFocus.HistoricalDependencies[t.ID]) == 0 || (!explicit && slices.Equal(old.Dependencies, t.Dependencies)) {
		return
	}
	f := *s.QueueFocus
	f.HistoricalDependencies = maps.Clone(f.HistoricalDependencies)
	delete(f.HistoricalDependencies, t.ID)
	s.QueueFocus = &f
}

func migrateQueueFocus(f *QueueFocus, tasks map[string]string) *QueueFocus {
	if f == nil || len(tasks) == 0 {
		return f
	}
	rename := func(id string) string {
		if target, ok := tasks[id]; ok {
			return target
		}
		return id
	}
	renameIDs := func(ids []string) []string {
		result := slices.Clone(ids)
		for i, id := range result {
			result[i] = rename(id)
		}
		return result
	}
	updated := *f
	updated.Milestone = rename(f.Milestone)
	updated.AdditionalRoots = renameIDs(f.AdditionalRoots)
	if len(f.HistoricalDependencies) > 0 {
		updated.HistoricalDependencies = make(map[string][]string, len(f.HistoricalDependencies))
		for id, deps := range f.HistoricalDependencies {
			updated.HistoricalDependencies[rename(id)] = renameIDs(deps)
		}
	}
	return &updated
}
