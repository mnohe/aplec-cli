package core

import (
	"fmt"
	"strings"
)

// SubmissionRecovery binds a retained closeout to the native attempt which
// produced it. Artifact identifies the closeout itself.
type SubmissionRecovery struct {
	ClaimID      string          `json:"claim_id"`
	ExecutionKey string          `json:"execution_key"`
	SessionID    string          `json:"session_id"`
	Artifact     OutputReference `json:"artifact"`
}

func validateRecovery(s Snapshot, t Task, r Request) error {
	p := r.Recovery
	if p == nil || r.Action != "task.submit" || p.ClaimID == "" || p.ExecutionKey == "" || p.SessionID == "" || !validOutput(&p.Artifact) ||
		r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || len(r.Evidence) == 0 ||
		r.ExpectedClaim != "" || r.Output != nil || r.Outcome != "" || r.StepPlan != nil || r.Task != nil || r.Step != nil || r.Role != "" || r.SessionID != "" || r.RetryAt != "" || r.WaitGate != nil {
		return fmt.Errorf("submission recovery requires an original claim, actor, session, immutable closeout, observed revision and commit, reason and evidence")
	}
	if t.Claim != nil || t.Submitted || !contains(t.Implementers, p.ExecutionKey) ||
		RetainedTaskSession(t, p.ExecutionKey, "implementer") != p.SessionID {
		return fmt.Errorf("submission recovery requires Supervisor authority over an unclaimed task with its original retained implementer session")
	}
	if err := readyContent(t); err != nil {
		return err
	}
	if t.WaitGate == nil {
		if t.State != "ready" || r.GateID != "" || t.RetryAt != "" {
			return fmt.Errorf("submission recovery requires the exact stopped handoff")
		}
	} else if t.State != "waiting" || t.WaitGate.Kind != "resource" || t.WaitGate.Value != "implementer" || t.WaitGate.Operation ||
		t.WaitGate.ID != r.GateID || t.RetryAt == "" {
		return fmt.Errorf("submission recovery may consume only the exact timed implementer retry")
	}
	return nil
}

func recoveryClaimMatches(s Snapshot, e Event, result Result, p SubmissionRecovery) bool {
	if !attestedTaskResult(s, e, result) || e.OperationID != p.ClaimID || e.ExecutionKey != p.ExecutionKey || (e.Action != "task.claim" && e.Action != "task.resume") || result.Task.Claim == nil {
		return false
	}
	c := result.Task.Claim
	return c.OperationID == p.ClaimID && c.ExecutionKey == p.ExecutionKey && c.Role == "implementer" && c.SessionID == p.SessionID && c.ContractDigest != "" && c.ContractDigest == AuthoredTaskDigest(*result.Task)
}

func checkRecoveryReceipts(s Snapshot, t Task, r Request, find func(string) (Result, bool)) error {
	if err := validateRecovery(s, t, r); err != nil {
		return err
	}
	a := newDependencyAudit(s)
	e := a.latestNative(t, "task.claim", "task.resume")
	result, ok := find(e.OperationID)
	if !ok || !recoveryClaimMatches(s, e, result, *r.Recovery) {
		return fmt.Errorf("submission recovery requires the original, latest accepted implementation claim receipt")
	}
	claim := result.Task.Claim
	if claim.ContractDigest != AuthoredTaskDigest(t) || s.proofProblems[t.ID] != "" {
		return fmt.Errorf("recovered implementation contract changed since its claim")
	}
	if reason := a.boundReason(t, "implementer", claim.DependencyInputs); reason != "" {
		return fmt.Errorf("recovered implementation inputs: %s", reason)
	}
	if reason := a.interruptedByHold(t, *claim); reason != "" {
		return fmt.Errorf("recovered implementation inputs: %s", reason)
	}
	stopped, err := a.stoppedRecoveryReceipt(t, e.Revision, s.Revision, *claim, find)
	if err != nil {
		return err
	}
	if stopped.State != t.State || !sameSemantic(stopped.WaitGate, t.WaitGate) || stopped.RetryAt != t.RetryAt {
		return fmt.Errorf("submission recovery differs from the original stopped claim handoff receipt")
	}
	return nil
}

func (a *dependencyAudit) stoppedRecoveryReceipt(t Task, claimRevision, until int64, claim Claim, find func(string) (Result, bool)) (*Task, error) {
	var stopped *Task
	for _, later := range a.taskEvents[t.ID] {
		if later.Revision <= claimRevision || later.Revision > until {
			continue
		}
		switch later.Action {
		case "task.note":
			continue
		case "task.update", "task.resources", "task.steps", "task.step", "task.plan", "task.release", "task.pause", "task.wait", "task.settle":
		default:
			return nil, fmt.Errorf("original implementation attempt superseded by %s", later.Action)
		}
		fact, ok := find(later.OperationID)
		if !ok || !attestedTaskResult(a.snapshot, later, fact) || AuthoredTaskDigest(*fact.Task) != claim.ContractDigest {
			return nil, fmt.Errorf("implementation changed or lacks its original intervening receipt")
		}
		if later.Action == "task.settle" {
			if stopped == nil || stopped.Claim == nil || stopped.Claim.OperationID != claim.OperationID ||
				fact.Task.Claim != nil || !sameSemantic(stopped.WaitGate, fact.Task.WaitGate) || stopped.RetryAt != fact.Task.RetryAt {
				return nil, fmt.Errorf("settlement does not preserve the original yielded implementation handoff")
			}
			stopped = fact.Task
			continue
		}
		if later.Action == "task.release" || later.Action == "task.pause" || later.Action == "task.wait" {
			if stopped != nil && (stopped.WaitGate != nil || stopped.State != "ready" || later.Action != "task.wait") {
				return nil, fmt.Errorf("the original stopped handoff was replaced")
			}
			stopped = fact.Task
		}
	}
	if stopped == nil || stopped.Claim != nil || RetainedTaskSession(*stopped, claim.ExecutionKey, "implementer") != claim.SessionID {
		return nil, fmt.Errorf("submission recovery lacks the original stopped claim handoff receipt")
	}
	return stopped, nil
}
