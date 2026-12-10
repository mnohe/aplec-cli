package core

import (
	"fmt"
	"slices"
	"strings"
)

// SpecSchedule queues an explicit subset of one accepted reconciliation.
type SpecSchedule struct {
	ReconciliationOperation string   `json:"reconciliation_operation"`
	TaskIDs                 []string `json:"task_ids"`
}

func applySpecSchedule(s *Snapshot, r Request) error {
	if r.TaskID != "" || r.Task != nil || r.Role != "" || r.SessionID != "" {
		return fmt.Errorf("scheduling accepts a plan selection without execution or task content")
	}
	if r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || r.SpecSchedule == nil || len(r.SpecSchedule.TaskIDs) == 0 {
		return fmt.Errorf("scheduling requires a selection, original revision/commit and a reason")
	}
	plan := r.SpecSchedule
	if plan.ReconciliationOperation == "" {
		return fmt.Errorf("reconciliation operation is required")
	}
	accepted, ok := s.Reconciliations[plan.ReconciliationOperation]
	if !ok || accepted.SpecID != "" && r.SpecID != "" && accepted.SpecID != r.SpecID {
		return fmt.Errorf("unknown accepted reconciliation for this specification")
	}
	queue := slices.Clone(QueueTaskIDs(*s))
	seen := map[string]bool{}
	for _, id := range plan.TaskIDs {
		task, ok := s.Tasks[id]
		if !ok || seen[id] || !queueable(task) {
			return fmt.Errorf("unknown, duplicate or unqueueable selected task %q", id)
		}
		seen[id] = true
		belongs := false
		for _, item := range accepted.Packages {
			if item.TaskID == id {
				belongs = true
			}
		}
		if !belongs {
			return fmt.Errorf("task %q is outside the accepted plan", id)
		}
		matches := r.SpecID == ""
		for _, binding := range task.Specifications {
			if binding.ID == r.SpecID {
				matches = true
			}
		}
		if !matches {
			return fmt.Errorf("task %q does not bind selected specification", id)
		}
		if why := SpecificationProblem(*s, task); why != "" {
			return fmt.Errorf("%s", why)
		}
		if !slices.Contains(queue, id) {
			queue = append(queue, id)
		}
	}
	focus := s.Queue != nil && s.Queue.Focus
	s.Queue = &TaskQueue{Tasks: queue, Focus: focus}
	return validateTaskQueue(*s)
}
