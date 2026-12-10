package core

import (
	"maps"
	"slices"
)

// A hold interrupts attempts already using an input, even when it opens and
// closes between scheduler scans. Completed publications continue to name the
// same generation and a newly admitted attempt can reuse its conversation.
func (a *dependencyAudit) interruptedByHold(t Task, claim Claim) string {
	if len(t.Dependencies) == 0 && len(claim.VerificationPasses) == 0 {
		return ""
	}
	a.loadJournal()
	if len(a.lastHold) == 0 {
		return ""
	}
	started := a.journal[claim.OperationID].Revision
	seen := map[string]bool{}
	var interrupted func(string) string
	interrupted = func(id string) string {
		if seen[id] {
			return ""
		}
		seen[id] = true
		if a.lastHold[id] > started {
			return "dependency submission was withheld during this attempt: " + id
		}
		for _, parent := range a.snapshot.Tasks[id].Dependencies {
			if reason := interrupted(parent); reason != "" {
				return reason
			}
		}
		return ""
	}
	for _, id := range t.Dependencies {
		if reason := interrupted(id); reason != "" {
			return reason
		}
	}
	for _, id := range slices.Sorted(maps.Keys(claim.VerificationPasses)) {
		if reason := interrupted(id); reason != "" {
			return reason
		}
	}
	return ""
}

// Verify both the visible hold and the middle of a completed hold interval
// against durable receipts. Removing the marker from an editable task or its
// journal must not silently release old worker results.
func (a *dependencyAudit) holdReceiptProblem(t Task, find func(string) (Result, bool)) string {
	a.indexTaskEvents()
	var held *WaitGate
	for _, e := range a.taskEvents[t.ID] {
		if e.Action == "task.wait" {
			r, ok := find(e.OperationID)
			var saved *WaitGate
			if ok && r.Task != nil {
				saved = r.Task.WaitGate
			}
			if (e.WaitGate == nil || !e.WaitGate.WithholdSubmission) && (saved == nil || !saved.WithholdSubmission) {
				continue
			}
			if !ok || !attestedTaskResult(a.snapshot, e, r) || held != nil || saved == nil || e.WaitGate == nil || *saved != *e.WaitGate ||
				saved.ID != e.OperationID || saved.Kind != "question" || !r.Task.Submitted || r.Task.SubmissionOrigin == "" {
				return "submission hold differs from its opening receipt"
			}
			held = saved
		} else if held != nil && e.WaitGate != nil && e.WaitGate.ID == held.ID {
			r, ok := find(e.OperationID)
			if !ok || !attestedTaskResult(a.snapshot, e, r) || *held != *e.WaitGate || r.Task.WaitGate != nil || len(r.Task.History) == 0 {
				return "submission hold lacks its exact closing receipt"
			}
			saved := r.Task.History[len(r.Task.History)-1]
			if saved.OperationID != e.OperationID || saved.WaitGate == nil || *saved.WaitGate != *held {
				return "submission hold differs from its closing receipt"
			}
			held = nil
		}
	}
	visible := t.WaitGate
	if visible != nil && !visible.WithholdSubmission {
		visible = nil
	}
	if held != visible && (held == nil || visible == nil || *held != *visible) {
		return "submission hold differs from the original question or resolution"
	}
	return ""
}
