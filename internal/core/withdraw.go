package core

import (
	"fmt"
	"strings"
)

// withdrawQuestion records a Supervisor's removal of a question or obsolete dispatch timer.
// It does not record an affirmative answer or a passing review/verification.
func withdrawQuestion(s *Snapshot, r Request) error {
	task, ok := s.Tasks[r.TaskID]
	if !ok || r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || len(r.Evidence) == 0 {
		return fmt.Errorf("question withdrawal requires a Supervisor, original observation tokens, a reason and evidence")
	}
	if !guardedDispatchRetry(task, r, true) {
		if err := checkCurrentGate(task, r, "question"); err != nil {
			return err
		}
	}
	target := r.ResumeState
	if target == "" {
		target = "ready"
	}
	if target != "ready" && target != "planning" {
		return fmt.Errorf("withdraw returns to ready or planning")
	}
	if target == "ready" {
		if err := readyContent(task); err != nil {
			return err
		}
	}
	task.State = target
	task.WaitGate = nil
	task.WaitReason = ""
	task.RetryAt = ""
	annotate(&task, r, evaluationTime(*s))
	s.Tasks[task.ID] = task
	return nil
}
