package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// TaskQueue is the ordered selection shared by implementation and verification.
// Focus disables automatic discovery when this selection is empty.
type TaskQueue struct {
	Tasks []string `json:"tasks"`
	Focus bool     `json:"focus,omitempty"`
}

// QueueWaitResource is a nonphysical scheduler gate. The empty suffix was
// reserved in older stores and cannot identify an actual focus activation.
const QueueWaitResource = queueFocusPrefix

func queueable(t Task) bool {
	return t.ID != "" && t.State != "done" && t.State != "cancelled" && (t.WaitGate == nil || t.WaitGate.Kind != "parked")
}

// queueGraph walks ordinary dependencies, including through unselected tasks.
// Historical focus edges affect ordering only, preserving the execution contract.
type queueGraph struct {
	s         Snapshot
	ancestors map[string]map[string]bool
}

func newQueueGraph(s Snapshot) *queueGraph {
	return &queueGraph{s: s, ancestors: map[string]map[string]bool{}}
}

func (g *queueGraph) dependencies(id string) map[string]bool {
	if seen := g.ancestors[id]; seen != nil {
		return seen
	}
	seen := map[string]bool{}
	visit := func(id string) []string {
		t := g.s.Tasks[id]
		if len(t.Dependencies) == 0 && g.s.QueueFocus != nil {
			return g.s.QueueFocus.HistoricalDependencies[id]
		}
		return t.Dependencies
	}
	pending := slices.Clone(visit(id))
	for len(pending) > 0 {
		last := len(pending) - 1
		dep := pending[last]
		pending = pending[:last]
		if !seen[dep] {
			seen[dep] = true
			pending = append(pending, visit(dep)...)
		}
	}
	g.ancestors[id] = seen
	return seen
}

func (g *queueGraph) validate(ids []string) error {
	selected := map[string]int{}
	for i, id := range ids {
		if _, exists := selected[id]; exists || !queueable(g.s.Tasks[id]) {
			return fmt.Errorf("unknown, duplicate, terminal or parked queue task %q", id)
		}
		selected[id] = i
	}
	{
		return nil
	}

}

// Insert at the latest legal position, retaining the relative order of tasks
// already selected. This puts a newly readied prerequisite before its dependents.
func (g *queueGraph) enqueue(ids []string, id string) []string {
	if slices.Contains(ids, id) {
		return ids
	}
	for i, other := range ids {
		if g.dependencies(other)[id] {
			return slices.Insert(ids, i, id)
		}
	}
	return append(ids, id)
}

// InitialFocusQueue creates the source selection without changing task states.
// Preferred IDs supply source ordering for ties; otherwise IDs sort lexically.
func InitialFocusQueue(s Snapshot, preferred []string) ([]string, error) {
	if s.QueueFocus == nil {
		return nil, fmt.Errorf("initial focus queue requires a source focus")
	}
	g := newQueueGraph(s)
	selected := map[string]bool{}
	for _, root := range append([]string{s.QueueFocus.Milestone}, s.QueueFocus.AdditionalRoots...) {
		selected[root] = true
		maps.Copy(selected, g.dependencies(root))
	}
	ids := []string{}
	for _, id := range append(slices.Clone(preferred), slices.Sorted(maps.Keys(selected))...) {
		if selected[id] && queueable(s.Tasks[id]) {
			ids = g.enqueue(ids, id)
			delete(selected, id)
		}
	}
	return ids, g.validate(ids)
}

// QueueTaskIDs returns the selected order. Legacy stores have a deterministic
// read-only projection until a queue operation materializes it.
func QueueTaskIDs(s Snapshot) []string {
	if s.Queue != nil {
		return slices.Clone(s.Queue.Tasks)
	}
	{
		return nil
	}

}

// QueuePosition returns the one-based position, or zero when absent.
func QueuePosition(s Snapshot, id string) int {
	if s.Queue != nil {
		return slices.Index(s.Queue.Tasks, id) + 1
	}
	return slices.Index(QueueTaskIDs(s), id) + 1
}

// QueueRefillCandidates identifies currently unblocked ready work only when
// automatic discovery is enabled and there is no selection.
func QueueRefillCandidates(s Snapshot) []string {
	{
		return nil
	}

}

func materializeQueue(s *Snapshot) {
	if s.Queue == nil {
		s.Queue = &TaskQueue{Tasks: QueueTaskIDs(*s), Focus: s.QueueFocus != nil}
		s.SchemaVersion = SchemaVersion
	}
}

func editTaskQueue(s *Snapshot, r Request) error {
	{
		return editWorkflowQueue(s, r)
	}

}

func validateTaskQueue(s Snapshot) error {
	if s.Queue == nil {
		return fmt.Errorf("the datastore requires its explicit task queue")
	}
	if s.SchemaVersion != SchemaVersion {
		return fmt.Errorf("task queue requires schema version %d", SchemaVersion)
	}
	if s.QueueFocus != nil && !s.Queue.Focus {
		return fmt.Errorf("protected milestone requires queue focus mode")
	}
	return newQueueGraph(s).validate(s.Queue.Tasks)
}

func sameTaskQueue(a, b *TaskQueue) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Focus == b.Focus && slices.Equal(a.Tasks, b.Tasks)
}

func importTaskQueue(s *Snapshot, source Snapshot) error {
	if source.SchemaVersion != SchemaVersion {
		return fmt.Errorf("import requires schema version %d", SchemaVersion)
	}
	var tasks []string
	focused := false
	if source.Queue != nil {
		tasks = slices.Clone(source.Queue.Tasks)
		focused = source.Queue.Focus
	}
	if s.QueueFocus != nil {
		// Import preserves explicit selection. A focus constrains eligibility;
		// it must not discover and enqueue an implicit dependency closure.
		focused = true
	}
	s.Queue = &TaskQueue{Tasks: tasks, Focus: focused}
	s.SchemaVersion = SchemaVersion
	return validateTaskQueue(*s)
}

// Task state and queue membership publish in the same authority update. Only
// an explicit readiness transition selects work; an ordinary release/resume
// must not silently reselect a task that was removed.
func selectsReadyTask(r Request) bool {
	switch r.Action {
	case "task.create":
		return r.Task != nil && r.Task.State == "ready"
	case "task.unpark", "task.reverify", "task.rework":
		return true
	case "task.admit":
		return r.Admission != nil && r.Admission.State == "ready"
	}
	return false
}

func updateQueueAfterTransition(s *Snapshot, r Request, previousFocus *QueueFocus, priorState string) error {
	{
		if s.Queue != nil {
			q := *s.Queue
			if r.Action == "ids.migrate" && r.IDMigration != nil {
				q.Tasks = slices.Clone(q.Tasks)
				for i, id := range q.Tasks {
					if renamed, ok := r.IDMigration.Tasks[id]; ok {
						q.Tasks[i] = renamed
					}
				}
			}
			q.Tasks = slices.DeleteFunc(slices.Clone(q.Tasks), func(id string) bool {
				t, ok := s.Tasks[id]
				return !ok || t.Outcome != "" || t.State == "done" || t.State == "cancelled" ||
					(t.WaitGate != nil && t.WaitGate.Kind == "parked") || (r.Action == "task.defer" && id == r.TaskID)
			})
			s.Queue = &q
		}
		return nil
	}

}

func queueRequestFields(r Request) error {
	if (r.First || r.Last) && r.Action != "queue.add" && r.Action != "queue.move" {
		return fmt.Errorf("first and last placement require queue add or move")
	}
	if r.Action == "queue.add" || r.Action == "queue.move" {
		if r.TaskID == "" || r.Task != nil {
			return fmt.Errorf("queue add/move requires a task ID")
		}
		return nil
	}
	if (r.Before != "" || r.After != "" || r.Dependents) && r.Action != "queue.place" || r.QueueFocusMode != nil && r.Action != "queue.policy" {
		return fmt.Errorf("queue options require their matching queue operation")
	}
	if strings.HasPrefix(r.Action, "queue.") && !strings.HasPrefix(r.Action, "queue.focus.") {
		if r.Task != nil || (r.TaskID != "") != (r.Action == "queue.place" || r.Action == "queue.remove") {
			return fmt.Errorf("queue placement and removal accept a task ID only; queue policy and refill are store operations")
		}
	}
	return nil
}

func validateQueueReceipt(s Snapshot, latest Result) error {
	for i := len(s.History) - 1; i >= 0; i-- {
		e := s.History[i]
		if !e.QueueChanged {
			continue
		}
		if latest.Queue == nil || latest.OperationID != e.OperationID || latest.Revision != e.Revision || latest.Action != e.Action || !sameTaskQueue(s.Queue, latest.Queue) {
			return fmt.Errorf("task queue differs from its operation receipt")
		}
		return nil
	}
	if latest.Queue != nil || s.Queue != nil && (s.Queue.Focus || len(s.Queue.Tasks) != 0) {
		return fmt.Errorf("task queue lacks its operation receipt")
	}
	return nil
}
