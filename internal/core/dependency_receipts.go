package core

import (
	"fmt"
	"maps"
	"slices"
)

func (a *dependencyAudit) checkVerificationWaitReceipt(t Task, find func(string) (Result, bool)) error {
	e := a.latestNative(t, "task.submit", "task.create", "task.update", "task.admit", "task.claim", "task.resume", "task.reverify", "task.release", "task.park", "task.pause", "task.wait", "task.settle")
	if e.OperationID != "" {
		result, ok := find(e.OperationID)
		if !ok || !attestedTaskResult(a.snapshot, e, result) {
			return fmt.Errorf("missing verifier admission baseline")
		}
		prior := rebaseAuthoredTaskIDs(a.snapshot, *result.Task, result.Revision, find).VerificationDependencies
		if !slices.Equal(prior, t.VerificationDependencies) {
			return fmt.Errorf("verification waits differ from the recorded admission baseline")
		}
	} else if t.Submitted {
		if base, imp, ok := a.importedBaseline(t, find); ok && !slices.Equal(rebaseAuthoredTaskIDs(a.snapshot, base, imp.Revision, find).VerificationDependencies, t.VerificationDependencies) {
			return fmt.Errorf("verification waits differ from original import")
		}
	}
	prior := a.priorVerificationPasses(t)
	if prior.Action == "task.claim" || prior.Action == "task.resume" || prior.Action == "task.verify" {
		r, ok := find(prior.OperationID)
		if !ok || !attestedTaskResult(a.snapshot, prior, r) || len(r.Task.History) == 0 {
			return fmt.Errorf("missing prior verifier admission witness")
		}
		saved := r.Task.History[len(r.Task.History)-1]
		if saved.OperationID != prior.OperationID || !maps.Equal(saved.VerificationPasses, prior.VerificationPasses) {
			return fmt.Errorf("the consumed verification witnesses differ from their receipt")
		}
	}
	return nil
}

// Native receipts bind the exposed output and consumed inputs to an actual
// operation. A changed canonical task document alone cannot create a handoff.
func attestedTaskResult(s Snapshot, e Event, r Result) bool {
	return e.OperationID != "" && r.OperationID == e.OperationID && r.StoreID == s.StoreID && r.Revision == e.Revision && r.Action == e.Action && r.Task != nil && r.Task.ID == e.TaskID
}

func dependencyReceiptProblems(snapshot Snapshot, find func(string) (Result, bool)) map[string]string {
	a := newDependencyAudit(snapshot)
	var problems map[string]string
	for id, t := range snapshot.Tasks {
		problem := a.receiptProblem(t, find)
		if problem != "" {
			if problems == nil {
				problems = map[string]string{}
			}
			problems[id] = problem
		}
	}
	return problems
}

func (a *dependencyAudit) receiptProblem(t Task, find func(string) (Result, bool)) string {
	if t.Action != nil {
		return a.actionReceiptProblem(t, find)
	}
	if t.Decision != nil && t.Decision.Selected != "" {
		a.loadJournal()
		event, ok := a.journal[t.Decision.SelectionID]
		if !ok || (event.Action != "task.decide" && event.Action != "task.decide.close") || a.eventTask(event) != t.ID || event.DecisionOutcome != t.Decision.Selected {
			return "decision evaluation has no native receipt"
		}
		r, ok := find(event.OperationID)
		if !ok || !attestedTaskResult(a.snapshot, event, r) || r.Task.Decision == nil {
			return "decision evaluation has no native receipt"
		}
		original := rebaseAuthoredTaskIDs(a.snapshot, *r.Task, r.Revision, find)
		if original.Decision.SelectionID != t.Decision.SelectionID || original.Decision.Selected != t.Decision.Selected || !equalInputs(original.Decision.Inputs, t.Decision.Inputs) || AuthoredTaskDigest(original) != AuthoredTaskDigest(t) {
			return "decision evaluation differs from its recorded definition or inputs"
		}
	}
	if reason := a.holdReceiptProblem(t, find); reason != "" {
		return reason
	}
	if t.Claim != nil {
		event := a.latestNative(t, "task.claim", "task.resume")
		{
			event = a.latestNative(t, "task.claim", "task.resume", "task.retire", "task.submit", "task.verify", "task.wait", "task.pause", "task.step", "task.defer", "queue.remove")
		}
		r, ok := find(event.OperationID)
		if t.Claim.OperationID != "" || ok && r.Task != nil && r.Task.Claim != nil && r.Task.Claim.OperationID != "" {
			if !ok || !attestedTaskResult(a.snapshot, event, r) || r.Task.Claim == nil || !sameSemantic(*t.Claim, *r.Task.Claim) {
				return "claim input proof does not match the recorded claim receipt"
			}
		}
	}
	if t.State == "cancelled" {
		return ""
	}
	if !t.Submitted {
		if t.SubmissionOrigin != "" || t.Output != nil || t.DependencyInputs != nil || t.ReverificationInputs != nil {
			return "unsubmitted task carries a native handoff"
		}
		return ""
	}
	event := a.latestNative(t, "task.submit", "task.admit", "task.output", "task.reverify", "task.verify")
	r, ok := find(event.OperationID)
	if t.SubmissionOrigin == "" && t.DependencyInputs == nil && t.ReverificationInputs == nil && t.Output == nil &&
		(!ok || r.Task == nil || (r.Task.SubmissionOrigin == "" && r.Task.DependencyInputs == nil && r.Task.ReverificationInputs == nil)) {
		return ""
	}
	if !ok || !attestedTaskResult(a.snapshot, event, r) || !r.Task.Submitted {
		return "submitted input or output proof has no matching receipt"
	}
	edit := a.latestNative(t, "task.reopen", "task.rework", "task.review", "task.update", "task.cancel")
	if edit.Revision > event.Revision {
		edited, ok := find(edit.OperationID)
		if !ok || !attestedTaskResult(a.snapshot, edit, edited) || !edited.Task.Submitted || edited.Task.State == "cancelled" {
			return "retained submission was withdrawn after its proof"
		}
	}
	saved := rebaseAuthoredTaskIDs(a.snapshot, *r.Task, r.Revision, find)
	if saved.SubmissionOrigin != t.SubmissionOrigin || !sameOutput(saved.Output, t.Output) ||
		!equalInputs(saved.DependencyInputs, t.DependencyInputs) || !equalInputs(saved.ReverificationInputs, t.ReverificationInputs) {
		return "submitted input or output proof differs from its receipt"
	}
	if t.SubmissionOrigin != "" {
		origin := a.originEvent(t)
		r, ok = find(origin.OperationID)
		if !ok || origin.OperationID != t.SubmissionOrigin || !attestedTaskResult(a.snapshot, origin, r) || !r.Task.Submitted ||
			AuthoredTaskDigest(rebaseAuthoredTaskIDs(a.snapshot, *r.Task, r.Revision, find)) != AuthoredTaskDigest(t) {
			return missingSubmissionBaseline
		}
		if origin.Action == "task.admit" {
			base, _, present := a.importedBaseline(t, find)
			if !present || base.ImportedHandoff == nil || r.Admission == nil || r.Admission.Handoff == nil || t.ImportedHandoff == nil ||
				*base.ImportedHandoff != *t.ImportedHandoff || *r.Admission.Handoff != *t.ImportedHandoff || !sourceHandoffMatches(t, *t.ImportedHandoff) {
				return "adopted source handoff differs from its import or admission receipt"
			}
		}
		if origin.Recovery != nil || r.Recovery != nil {
			p := r.Recovery
			if p == nil || origin.Recovery == nil || *p != *origin.Recovery || !validOutput(&p.Artifact) {
				return "retained submission differs from its recovery receipt"
			}
			original, found := find(p.ClaimID)
			e := a.journal[p.ClaimID]
			if !found || a.eventTask(e) != t.ID || !recoveryClaimMatches(a.snapshot, e, original, *p) {
				return "retained submission lacks its original claim receipt"
			}
			if original.Task.Claim.ContractDigest != AuthoredTaskDigest(*r.Task) ||
				!maps.EqualFunc(original.Task.Claim.DependencyInputs, r.Task.DependencyInputs, coversInput) {
				return "retained submission differs from the original implementation inputs"
			}
			stopped, err := a.stoppedRecoveryReceipt(t, e.Revision, origin.Revision-1, *original.Task.Claim, find)
			if err != nil || !sameSemantic(stopped.WaitGate, origin.WaitGate) {
				return "retained submission lacks its original stopped handoff receipt"
			}
		}
	}
	return ""
}

// Admission receipts without an explicit historical handoff are never origins.
func (a *dependencyAudit) originEvent(t Task) Event {
	if t.SubmissionOrigin == "" {
		return a.latestNative(t, "task.submit", "task.perform")
	}
	a.loadJournal()
	e := a.journal[t.SubmissionOrigin]
	if a.eventTask(e) == t.ID && (e.Action == "task.submit" || e.Action == "task.admit" || e.Action == "task.perform") {
		return e
	}
	return Event{}
}
