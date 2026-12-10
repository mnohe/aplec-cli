package core

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// evaluateSelection reuses individual transitions and publishes one revision
// and receipt for the entire selection. The caller discards the snapshot on error.
func evaluateSelection(s *Snapshot, r Request, random io.Reader, receipts []receipt) (Result, error) {
	if r.TaskID != "" && r.TaskSelector == "" && r.TaskIDs == nil && (r.Action == "task.state" || r.Action == "task.tag") {
		r.TaskSelector, r.TaskID = r.TaskID, ""
	}
	if r.TaskSelector == "" && r.TaskIDs == nil {
		if r.Destination != "" || r.Tags != nil || r.Action == "task.state" || r.Action == "task.tag" {
			return Result{}, fmt.Errorf("task state and tag require a selector")
		}
		return evaluate(s, r, random, nil)
	}
	switch r.Action {
	case "task.state", "task.tag", "task.note", "queue.add", "queue.remove":
	default:
		return Result{}, fmt.Errorf("%s requires an exact task ID", r.Action)
	}
	ids, err := selectionTaskIDs(*s, r)
	if err != nil {
		return Result{}, err
	}
	if r.Destination != "" && r.Action != "task.state" || r.Tags != nil && r.Action != "task.tag" {
		return Result{}, fmt.Errorf("destination and tags require their matching task operation")
	}
	if r.Action == "task.tag" {
		if err := validateTagEdit(r.Tags); err != nil {
			return Result{}, err
		}
	}
	if r.Action == "task.state" {
		switch r.Destination {
		case "planning", "planned", "done", "cancelled":
		default:
			return Result{}, fmt.Errorf("unsupported task state %q: use planning, planned, done or cancelled", r.Destination)
		}
	}
	if r.Before != "" || r.After != "" || r.First || r.Last || r.Dependents || r.ExpectedClaim != "" {
		return Result{}, fmt.Errorf("task selection does not accept placement or claim fields")
	}
	timestamp := time.Now().UTC().Format(time.RFC3339Nano)
	revision, history := s.Revision, s.History
	previousQueue := s.Queue
	result := Result{OperationID: r.OperationID, StoreID: s.StoreID, Revision: revision + 1, Action: r.Action, RelatedTasks: map[string]Task{}}
	for _, id := range ids {
		member := r
		member.TaskID, member.TaskSelector, member.TaskIDs, member.Destination = id, "", nil, ""
		if r.Action == "task.state" {
			member.Action = taskStateAction(r.Destination, s.Tasks[id], &member)
		}
		if err := submissionFreshness(*s, receipts, member); err != nil {
			return Result{}, fmt.Errorf("task %s: %w", id, err)
		}
		if _, err := evaluateAt(s, member, random, nil, timestamp); err != nil {
			return Result{}, fmt.Errorf("task %s: %w", id, err)
		}
		s.Revision, s.History = revision, history
	}
	s.Revision = result.Revision
	queueChanged := !sameTaskQueue(previousQueue, s.Queue) || strings.HasPrefix(r.Action, "queue.")
	if queueChanged {
		result.Queue = s.Queue
	}
	event := Event{OperationID: r.OperationID, Action: r.Action, At: timestamp, Reason: r.Reason, Revision: s.Revision, QueueChanged: queueChanged, RelatedTasks: ids, Evidence: r.Evidence}
	if len(ids) == 1 {
		event.TaskID = ids[0]
		task := s.Tasks[ids[0]]
		result.Task = &task
	}
	s.History = append(s.History, event)
	for _, id := range ids {
		result.RelatedTasks[id] = s.Tasks[id]
	}
	return result, nil
}

func taskStateAction(destination string, t Task, r *Request) string {
	switch destination {
	case "planned":
		return "task.planned"
	case "done":
		return "task.complete"
	case "cancelled":
		return "task.cancel"
	default:
		if t.WaitGate != nil && t.WaitGate.Kind == "parked" {
			r.GateID, r.ResumeState = t.WaitGate.ID, "planning"
			return "task.unpark"
		}
		return "task.defer"
	}
}
