package core

import (
	"fmt"
	"strings"
)

// ActionTask is a manual operation, optionally followed by a named configured
// check. It is never dispatched as an implementation or verifier CLI task.
type ActionTask struct {
	Check       string `json:"check,omitempty"`
	Performed   bool   `json:"performed,omitempty"`
	AttemptID   string `json:"attempt_id,omitempty"`
	CheckStatus string `json:"check_status,omitempty"` // pending, passed, failed, waived
}

func actionDefinition(action *ActionTask) *ActionTask {
	if action == nil {
		return nil
	}
	return &ActionTask{Check: action.Check}
}

func validateActionTask(t Task) error {
	if t.Action == nil {
		return nil
	}
	a := t.Action
	if t.Decision != nil || t.Claim != nil || t.Output != nil {
		return fmt.Errorf("manual action cannot also be a decision, worker claim or code artifact")
	}
	if a.Performed != (a.AttemptID != "") || a.Performed != t.Submitted {
		return fmt.Errorf("manual action performance needs its native handoff")
	}
	if !a.Performed && a.CheckStatus != "" {
		return fmt.Errorf("unperformed action cannot carry a check result")
	}
	if a.Check == "" && a.CheckStatus != "" {
		return fmt.Errorf("manual action names no check")
	}
	if a.Performed && a.Check != "" && !contains([]string{"pending", "passed", "failed", "waived"}, a.CheckStatus) {
		return fmt.Errorf("unknown manual action check status")
	}
	return nil
}

func performAction(s *Snapshot, r Request) error {
	t, ok := s.Tasks[r.TaskID]
	if !ok || t.Action == nil {
		return fmt.Errorf("task is not a manual action")
	}
	if r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || len(r.Evidence) == 0 {
		return fmt.Errorf("manual action decisions need a Supervisor, original observation, reason and evidence")
	}
	if r.Task != nil || r.Role != "" || r.SessionID != "" || t.State == "done" || t.State == "cancelled" || t.Claim != nil {
		return fmt.Errorf("manual action requires open work and no worker claim/content replacement")
	}
	if r.Action == "task.perform" {
		if t.WaitGate != nil {
			return fmt.Errorf("resolve the action's open gate before performing it")
		}
		if reasons := DependencyReasons(*s, t); len(reasons) > 0 {
			return fmt.Errorf("action prerequisites: %s", strings.Join(reasons, "; "))
		}
		if err := readyContent(t); err != nil {
			return err
		}
		clearResults(&t)
		a := *t.Action
		a.Performed, a.AttemptID = true, r.OperationID
		if a.Check != "" {
			a.CheckStatus = "pending"
		}
		t.Action, t.Submitted, t.SubmissionOrigin = &a, true, r.OperationID
		t.DependencyInputs = newDependencyAudit(*s).inputs(t)
		t.Verification, t.State = "unavailable", "ready"
		t.Implementers = appendUnique(t.Implementers, r.ExecutionKey)
		if len(CompletionReasons(*s, t)) == 0 {
			t.State = "done"
		}
	} else {
		if !t.Action.Performed || t.Action.Check == "" {
			return fmt.Errorf("perform an action with a configured check first")
		}
		if t.WaitGate != nil {
			if err := checkCurrentGate(t, r, "question"); err != nil {
				return err
			}
		}
		a := *t.Action
		if r.Action == "task.action.waive" {
			a.CheckStatus = "waived"
		} else {
			if r.CheckName != a.Check || (r.Outcome != "passed" && r.Outcome != "failed") {
				return fmt.Errorf("action check must name the configured check and passed/failed result")
			}
			a.CheckStatus = r.Outcome
		}
		t.Action = &a
	}
	annotate(&t, r, evaluationTime(*s))
	s.Tasks[t.ID] = t
	return nil
}

func (a *dependencyAudit) actionReceiptProblem(t Task, find func(string) (Result, bool)) string {
	if t.Action == nil || !t.Action.Performed {
		return ""
	}
	a.loadJournal()
	event, ok := a.journal[t.Action.AttemptID]
	r, found := find(event.OperationID)
	if !ok || !found || event.Action != "task.perform" || !attestedTaskResult(a.snapshot, event, r) || r.Task.Action == nil || r.Task.Action.AttemptID != t.Action.AttemptID {
		return "manual performance has no native receipt"
	}
	before := rebaseAuthoredTaskIDs(a.snapshot, *r.Task, r.Revision, find)
	if AuthoredTaskDigest(before) != AuthoredTaskDigest(t) || !equalInputs(before.DependencyInputs, t.DependencyInputs) || t.SubmissionOrigin != t.Action.AttemptID {
		return "manual performance differs from its recorded definition or inputs"
	}
	if t.Action.CheckStatus != "" && t.Action.CheckStatus != "pending" {
		event := a.latestNative(t, "task.action.check", "task.action.waive")
		r, found := find(event.OperationID)
		if !found || !attestedTaskResult(a.snapshot, event, r) || r.Task.Action == nil || *r.Task.Action != *t.Action {
			return "manual check differs from its native receipt"
		}
	}
	return ""
}
