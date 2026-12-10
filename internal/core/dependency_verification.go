package core

import (
	"fmt"
	"maps"
	"strings"
)

type dependencyAudit struct {
	snapshot       Snapshot
	checked        map[string]string
	checking       map[string]bool
	journal        map[string]Event
	taskEvents     map[string][]Event
	lastHold       map[string]int64
	importRevision int64
}

func newDependencyAudit(s Snapshot) *dependencyAudit {
	return &dependencyAudit{snapshot: s, checked: map[string]string{}, checking: map[string]bool{}}
}

func (a *dependencyAudit) loadJournal() {
	if a.journal != nil {
		return
	}
	a.journal = make(map[string]Event, len(a.snapshot.History))
	var holds []Event
	for _, event := range a.snapshot.History {
		if event.OperationID == "" || event.Revision <= 0 || event.Revision > a.snapshot.Revision {
			continue
		}
		a.journal[event.OperationID] = event
		if event.Action == "task.wait" && event.WaitGate != nil && event.WaitGate.WithholdSubmission && event.WaitGate.ID == event.OperationID {
			holds = append(holds, event)
		}
		if event.Action == "import" && event.TaskID == "" {
			a.importRevision = max(a.importRevision, event.Revision)
		}
	}
	if len(holds) > 0 {
		a.lastHold = map[string]int64{}
		for _, e := range holds {
			id := a.eventTask(e)
			a.lastHold[id] = max(a.lastHold[id], e.Revision)
		}
	}
}

// taskRevision accepts events from the operation journal. Imported histories
// can report source events, but only native operations share this clock.
func (a *dependencyAudit) taskRevision(task Task, actions ...string) int64 {
	return a.actorRevision(task, "", actions...)
}

func (a *dependencyAudit) eventTask(event Event) string {
	id := event.TaskID
	for _, migration := range a.snapshot.IDMigrations {
		stored, ok := a.journal[migration.OperationID]
		if !ok || stored.Action != "ids.migrate" || stored.Revision != migration.Revision || stored.ExecutionKey != migration.ExecutionKey ||
			stored.Reason != migration.Reason || migration.Revision <= event.Revision {
			continue
		}
		if next, mapped := migration.Tasks[id]; mapped {
			id = next
		}
	}
	return id
}

func (a *dependencyAudit) actorRevision(task Task, actor string, actions ...string) int64 {
	return a.actorEvent(task, actor, actions...).Revision
}

func (a *dependencyAudit) indexTaskEvents() {
	a.loadJournal()
	if a.taskEvents == nil {
		a.taskEvents = make(map[string][]Event)
		for _, event := range a.snapshot.History {
			if event.TaskID != "" && event.OperationID != "" && event.Revision > 0 && event.Revision <= a.snapshot.Revision {
				id := a.eventTask(event)
				a.taskEvents[id] = append(a.taskEvents[id], event)
			}
		}
	}
}

func (a *dependencyAudit) latestNative(task Task, actions ...string) Event {
	a.indexTaskEvents()
	var latest Event
	for _, event := range a.taskEvents[task.ID] {
		if event.Revision > latest.Revision && contains(actions, event.Action) {
			latest = event
		}
	}
	return latest
}

func (a *dependencyAudit) actorEvent(task Task, actor string, actions ...string) Event {
	a.loadJournal()
	var latest Event
	for _, event := range task.History {
		if event.Revision <= latest.Revision || !contains(actions, event.Action) || (actor != "" && event.ExecutionKey != actor) {
			continue
		}
		stored, ok := a.journal[event.OperationID]
		if ok && stored.Action == "task.decide.close" && event.Action == "task.cancel" && stored.ExecutionKey == event.ExecutionKey && stored.Revision == event.Revision && event.Reason == decisionCancellationReason(stored) {
			for _, related := range stored.RelatedTasks {
				ref := stored
				ref.TaskID = related
				if a.eventTask(ref) == task.ID && a.eventTask(event) == task.ID {
					latest = event
				}
			}
			continue
		}
		if ok && event.TaskID != "" && stored.TaskID == event.TaskID &&
			stored.Revision == event.Revision && stored.Action == event.Action && stored.ExecutionKey == event.ExecutionKey && a.eventTask(event) == task.ID {
			latest = event
		}
	}
	return latest
}

func (a *dependencyAudit) completionRevision(task Task) int64 {
	if task.State == "cancelled" {
		if revision := a.taskRevision(task, "task.cancel"); revision != 0 {
			return revision
		}
	}
	if revision := a.taskRevision(task, "task.complete"); revision != 0 {
		return revision
	}
	// An imported terminal record arrived with the rest of the same snapshot.
	// A legacy store without a dated import has a revision-zero baseline.
	return a.importRevision
}

func (a *dependencyAudit) proofRevision(task Task) int64 {
	if task.Verification == "passed" || task.VerificationWaived {
		if revision := a.taskRevision(task, "task.verify", "task.verification.skip"); revision != 0 {
			return revision
		}
		return a.importRevision
	}
	return a.completionRevision(task)
}

func (a *dependencyAudit) usableReason(id string) string {
	if reason, found := a.checked[id]; found {
		return reason
	}
	if a.checking[id] {
		return "dependency cycle at " + id
	}
	a.checking[id] = true
	task, found := a.snapshot.Tasks[id]
	var reason string
	switch {
	case !found:
		reason = "unknown dependency: " + id
	case task.State == "cancelled" && task.Decision == nil:
		// An ordering prerequisite may be explicitly retired. Artifact-bearing
		// early edges are rejected separately and cannot use this shortcut.
	case len(task.Unresolved) > 0:
		reason = "dependency has unresolved issues: " + id
	case task.State != "done":
		reason = "dependency is not complete: " + id
	case a.snapshot.proofProblems[id] != "":
		reason = a.snapshot.proofProblems[id]
	default:
		if len(task.Dependencies) > 0 {
			reason = a.completedReason(task)
			if reason != "" {
				reason = "dependency " + id + " is stale: " + reason
			}
		}
	}
	delete(a.checking, id)
	a.checked[id] = reason
	return reason
}

func (a *dependencyAudit) freshnessReason(task Task, revision int64) string {
	for _, id := range task.Dependencies {
		if parent := a.snapshot.Tasks[id]; parent.Decision != nil {
			if reason := a.decisionEdgeReason(parent, task); reason != "" {
				return reason
			}
			if a.taskRevision(parent, "task.decide", "task.decide.close") > revision {
				return "decision evaluated after the recorded handoff: " + id
			}
			continue
		}
		if task.DependencyMilestones[id] == "submitted" {
			if reason := a.edgeReason(task, id, "verifier"); reason != "" {
				return reason
			}
			if a.changedHandoffSince(id, revision) {
				return "dependency implementation changed after the recorded source handoff: " + id
			}
			continue
		}
		if reason := a.usableReason(id); reason != "" {
			return reason
		}
		if a.completionRevision(a.snapshot.Tasks[id]) > revision {
			return "dependency completed after this task's verification or closure: " + id
		}
	}
	return ""
}

// Historical completions predate per-attempt input witnesses. A later adoption
// refers back to the same source cutoff; a replacement anywhere in its lineage
// cannot be retroactively covered by the old completion.
func (a *dependencyAudit) changedHandoffSince(id string, revision int64) bool {
	seen := map[string]bool{}
	var changed func(string) bool
	changed = func(id string) bool {
		if seen[id] {
			return false
		}
		seen[id] = true
		t := a.snapshot.Tasks[id]
		if a.latestNative(t, "task.submit", "task.reopen", "task.rework", "task.cancel").Revision > revision {
			return true
		}
		for _, parent := range t.Dependencies {
			if changed(parent) {
				return true
			}
		}
		return false
	}
	return changed(id)
}

// DependencyReasons lists incomplete or stale prerequisites in task order.
// Historical completions stay readable even when a prerequisite changes.
func DependencyReasons(s Snapshot, task Task) []string {
	return DependencyReasonsForRole(s, task, inputRole(task))
}

func (a *dependencyAudit) completedReason(task Task) string {
	if task.DependencyInputs != nil {
		return a.boundReason(task, "verifier", task.DependencyInputs)
	}
	return a.freshnessReason(task, a.proofRevision(task))
}

func (a *dependencyAudit) decisionReason(task Task) string {
	if task.ReverificationInputs != nil && !maps.EqualFunc(task.DependencyInputs, task.ReverificationInputs, coversInput) {
		return "changed inputs require independent verification"
	}
	return a.verificationReason(task)
}

func (a *dependencyAudit) verificationReason(task Task) string {
	if problem := a.snapshot.proofProblems[task.ID]; problem != "" {
		return problem
	}
	if task.State == "done" || task.Verification == "passed" || task.VerificationWaived {
		return a.completedReason(task)
	}
	if task.Claim != nil && task.Claim.Role == "verifier" {
		if reason := a.claimProblem(task); reason != "" {
			return "verification requires a new attempt after prerequisites changed: " + reason
		}
	}
	basis := task.DependencyInputs
	if task.ReverificationInputs != nil {
		basis = task.ReverificationInputs
	}
	if basis != nil {
		return a.boundReason(task, "verifier", basis)
	}
	for _, id := range task.Dependencies {
		if reason := a.edgeReason(task, id, "verifier"); reason != "" {
			return reason
		}
	}
	return ""
}

// StaleDependencyVerification reports why a retained verdict or completion
// no longer covers the current prerequisites.
func StaleDependencyVerification(s Snapshot, task Task) string {
	if len(task.Dependencies) == 0 || task.State == "cancelled" || (task.State != "done" && task.Verification != "passed" && !task.VerificationWaived) {
		return ""
	}
	return newDependencyAudit(s).decisionReason(task)
}

func guardDependencyDecision(s Snapshot, r Request) error {
	if r.Action == "task.submit" && r.Recovery != nil {
		// The receipt guard compares the original implementation claim's inputs.
		return nil
	}
	switch r.Action {
	case "task.claim", "task.resume":
		if r.Role != "verifier" {
			return nil
		}
	case "task.review", "stage.review":
		if r.Outcome != "passed" {
			return nil
		}
	case "task.submit", "task.output", "task.verify", "task.verification.skip", "task.environment", "task.pr", "task.merge", "stage.environment":
	default:
		return nil
	}
	a := newDependencyAudit(s)
	if r.Action == "stage.review" || r.Action == "stage.environment" {
		if _, exists := s.Stages[r.StageID]; !exists {
			return nil
		}
		for _, task := range s.Tasks {
			if task.StageID == r.StageID && task.State != "done" && task.State != "cancelled" {
				if reason := a.decisionReason(task); reason != "" {
					return fmt.Errorf("task %s: %s", task.ID, reason)
				}
			}
		}
		return nil
	}
	task := s.Tasks[r.TaskID]
	if r.Action == "task.output" {
		if task.DependencyInputs != nil {
			if reason := a.boundReason(task, "implementer", task.DependencyInputs); reason != "" {
				return fmt.Errorf("%s", reason)
			}
		} else if len(task.Dependencies) > 0 {
			if reason := a.freshnessReason(task, a.taskRevision(task, "task.submit")); reason != "" {
				return fmt.Errorf("legacy submission prerequisites: %s", reason)
			}
		}
		return nil
	}
	if (r.Action == "task.submit" || r.Action == "task.verify") && task.Claim != nil {
		if r.ExpectedClaim != "" && r.ExpectedClaim != task.Claim.OperationID ||
			r.ExpectedClaim == "" && task.Claim.OperationID != "" && (hasEarlyEdge(task) || len(task.Claim.VerificationPasses) > 0) {
			return fmt.Errorf("outcome requires the original expected_claim")
		}
		if reason := a.claimProblem(task); reason != "" {
			return fmt.Errorf("requires a new attempt: %s", reason)
		}
		if r.Action == "task.submit" {
			return nil
		}
	}
	if r.Action == "task.claim" || r.Action == "task.resume" || r.Action == "task.verify" {
		if reason := a.verificationReason(task); reason != "" {
			return fmt.Errorf("%s", reason)
		}
		return nil
	}
	if reason := a.decisionReason(task); reason != "" {
		return fmt.Errorf("%s", reason)
	}
	return nil
}

func reverify(s Snapshot, t *Task, r Request, isSupervisor bool) error {
	if r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || len(r.Evidence) == 0 {
		return fmt.Errorf("reverification requires Supervisor authority, original observation tokens, a reason and evidence")
	}
	if (!t.Submitted && t.State != "done") || t.Claim != nil || t.WaitGate != nil || (t.State != "done" && t.State != "ready") {
		return fmt.Errorf("reverification requires unclaimed submitted or attested completed work without an open gate")
	}
	if r.Task != nil || r.Outcome != "" || r.SessionID != "" || r.Role != "" || r.GateID != "" || r.WaitGate != nil {
		return fmt.Errorf("reverification accepts a reason and evidence without task content, claims, gates or verdicts")
	}
	if !VerificationEnabled(s, *t) {
		return fmt.Errorf("reverification requires independent verification to be available")
	}
	if reason := s.proofProblems[t.ID]; reason != "" {
		return fmt.Errorf("retained submission: %s", reason)
	}
	if err := readyContent(*t); err != nil {
		return err
	}
	if reasons := DependencyReasonsForRole(s, *t, "verifier"); len(reasons) > 0 {
		return fmt.Errorf("reverification prerequisites: %s", strings.Join(reasons, "; "))
	}
	t.ReverificationInputs = newDependencyAudit(s).inputs(*t)
	t.VerificationWaived = false
	t.Review, t.Environment, t.PR, t.Merge = "", "", "", ""
	t.Submitted = true
	t.Outcome = ""
	t.SpecificationState = "planned"
	t.State = "ready"
	t.Verification = "pending"
	t.RequestedResources = nil
	return nil
}
