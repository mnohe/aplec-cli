package core

import (
	"fmt"
	"math"
	"strings"
)

func incrementCorrectionCount(task *Task) {
	if task.VerificationFailures < math.MaxInt {
		task.VerificationFailures++
	}
}

// authorizeRework records a Supervisor's confirmation that a disputed
// submission needs correction and releases the exact question holding it.
func authorizeRework(s *Snapshot, r Request) error {
	task, ok := s.Tasks[r.TaskID]
	if !ok ||
		r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || len(r.Evidence) == 0 {
		return fmt.Errorf("rework requires a Supervisor, original observation tokens, a reason and evidence")
	}
	if !task.Submitted || task.Claim != nil || task.Verification != "pending" {
		return fmt.Errorf("rework requires an unclaimed submission with pending independent verification")
	}
	if err := checkCurrentGate(task, r, "question"); err != nil {
		return err
	}
	if r.Task != nil || r.Outcome != "" || r.Role != "" || r.SessionID != "" || r.WaitGate != nil ||
		r.ResumeState != "" || r.Step != nil || r.RetryAt != "" {
		return fmt.Errorf("rework accepts a reason and evidence without task content, claims, new gates or verdicts")
	}
	if err := readyContent(task); err != nil {
		return err
	}
	task.WaitGate = nil
	clearResults(&task)
	incrementCorrectionCount(&task)
	task.CurrentStep = 0
	task.RequestedResources = nil
	task.State = "ready"
	annotate(&task, r, evaluationTime(*s))
	s.Tasks[task.ID] = task
	return nil
}
