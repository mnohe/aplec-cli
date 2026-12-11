package core

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Blocker is a prerequisite for the next work. Availability does not imply an
// answer or authority, and satisfying one blocker does not remove another.
type Blocker struct {
	Operation          bool   `json:"operation,omitempty"`
	WithholdSubmission bool   `json:"withhold_submission,omitempty"`
	ID                 string `json:"id"`
	Kind               string `json:"kind"`
	Reason             string `json:"reason"`
	NeedsAttention     bool   `json:"needs_attention,omitempty"`
	Resource           string `json:"resource,omitempty"`
}

// SpecificationStatus interprets omitted standalone authoring as planning.
func SpecificationStatus(s Snapshot, t Task) string {
	if t.SpecificationState != "" {
		return t.SpecificationState
	}
	if len(t.Specifications) > 0 {
		return "planned"
	}
	return "planning"
}

// TaskOutcome returns the durable terminal decision, independent of attempts.
func TaskOutcome(s Snapshot, t Task) string {
	if t.Outcome != "" {
		return t.Outcome
	}
	return ""
}

// TaskBlockers collects all reasons for the next work, retaining explicit
// intervention identity. Resource observations reuse the existing configured
// admission checks; no human capacity lease is created.
func TaskBlockers(s Snapshot, t Task) []Blocker {
	var blockers []Blocker
	for _, b := range t.Blockers {
		if b.Kind == "resource" {
			name := b.Resource
			if name == "" {
				name = b.Reason
			}
			if name == "implementer" || name == "verifier" {
				continue
			}
			if dep, ok := strings.CutPrefix(name, "dependency:"); ok && len(DependencyGateReasons(s, t, dep, inputRole(t))) == 0 {
				continue
			}
			if strings.HasPrefix(name, queueFocusPrefix) && QueueFocusReason(s, t) == "" && QueuePosition(s, t.ID) > 0 {
				continue
			}
			if _, known := s.Resources[name]; known && ResourceAvailability(s, name, evaluationTime(s)) == "" && !resourceCapacityFull(s, t, name) {
				continue
			}
		}
		blockers = append(blockers, b)
	}
	add := func(id, kind, reason string, attention bool) {
		if !slices.ContainsFunc(blockers, func(b Blocker) bool { return b.ID == id }) {
			blockers = append(blockers, Blocker{ID: id, Kind: kind, Reason: reason, NeedsAttention: attention})
		}
	}
	if SpecificationStatus(s, t) != "planned" {
		add("specification", "specification", "specification is still planning", true)
	}
	if err := readyContent(t); err != nil {
		add("handoff", "specification", err.Error(), true)
	}
	if why := SpecificationProblem(s, t); why != "" {
		add("specification-input", "specification", why, true)
	}
	for i, reason := range append(slices.Clone(t.Unresolved), s.TaskProblems[t.ID]...) {
		add(fmt.Sprintf("integrity-%d", i), "specification", reason, true)
	}
	for i, reason := range DependencyReasonsForRole(s, t, inputRole(t)) {
		add(fmt.Sprintf("dependency-%d", i), "dependency", reason, false)
	}
	if t.RetryAt != "" {
		retry, err := time.Parse(time.RFC3339Nano, t.RetryAt)
		if err != nil || evaluationTime(s).Before(retry) {
			add("retry", "resource", "execution retry is not due", false)
		}
	}
	for _, name := range TaskResourceChecks(t) {
		if reason := ResourceAvailability(s, name, evaluationTime(s)); reason != "" {
			observation := s.Resources[name].Observation
			attention := false
			if observation != nil && !observation.Available && observation.NeedsAttention {
				observed, e1 := time.Parse(time.RFC3339Nano, observation.At)
				expires, e2 := time.Parse(time.RFC3339Nano, observation.ExpiresAt)
				at := evaluationTime(s)
				attention = e1 == nil && e2 == nil && !observed.After(at) && expires.After(at)
			}
			add("resource-"+name, "resource", reason, attention)
		} else if !isAdmissionResource(t, name) && resourceCapacityFull(s, t, name) {
			add("resource-"+name, "resource", "resource is in use: "+name, false)
		}
	}
	if t.Decision != nil && t.Decision.Selected == "" {
		add("decision", "decision", "decision requires an operator evaluation", true)
	}
	if t.Action != nil && !t.Submitted {
		add("action", "action", "manual action requires operator performance", true)
	}
	return blockers
}

// CalculateExecutionStatus requires explicit queue membership. Contactability
// comes from the execution adapter, not output volume or an LLM assessment.
func CalculateExecutionStatus(s Snapshot, t Task, contactable bool) string {
	if TaskOutcome(s, t) != "" || QueuePosition(s, t.ID) == 0 {
		return ""
	}
	if t.Claim != nil {
		if !contactable {
			return "stalled"
		}
		return "ongoing"
	}
	if len(TaskBlockers(s, t)) > 0 {
		return "blocked"
	}
	return "ready"
}

// prepareWorkflowTasks derives the transition view from authored prerequisites
// and execution facts. Calculated execution states are not writable destinations.
func prepareWorkflowTasks(s *Snapshot) {

	for id, t := range s.Tasks {
		if len(t.Specifications) > 0 && t.SpecificationState == "" {
			t.SpecificationState = "planned"
		}
		t.WaitGate = nil
		for _, b := range t.Blockers {
			if b.Kind == "question" || b.Kind == "resource" || b.Kind == "parked" {
				t.WaitGate = blockerGate(b)
				break
			}
		}
		switch {
		case t.Claim != nil:
			t.State = "ongoing"
		case t.Outcome != "":
			t.State = t.Outcome
		case t.WaitGate != nil:
			t.State = "waiting"
		case t.SpecificationState == "planned":
			t.State = "ready"
		default:
			t.State = "planning"
		}
		s.Tasks[id] = t
	}
}

func blockerGate(b Blocker) *WaitGate {
	value := b.Reason
	if b.Kind == "resource" && b.Resource != "" {
		value = b.Resource
	}
	return &WaitGate{ID: b.ID, Kind: b.Kind, Value: value, Operation: b.Operation, WithholdSubmission: b.WithholdSubmission}
}

func retainWorkflowGate(s *Snapshot, req Request, previous *WaitGate) {

	t, ok := s.Tasks[req.TaskID]
	if !ok {
		return
	}
	if previous != nil && (t.WaitGate == nil || t.WaitGate.ID != previous.ID) {
		t.Blockers = slices.DeleteFunc(slices.Clone(t.Blockers), func(b Blocker) bool { return b.ID == previous.ID })
	}
	if gate := t.WaitGate; gate != nil && !slices.ContainsFunc(t.Blockers, func(b Blocker) bool { return b.ID == gate.ID }) {
		b := Blocker{ID: gate.ID, Kind: gate.Kind, Reason: gate.Value, NeedsAttention: gate.Kind != "resource", Operation: gate.Operation, WithholdSubmission: gate.WithholdSubmission}
		if gate.Kind == "resource" {
			b.Resource = gate.Value
		}
		t.Blockers = append(slices.Clone(t.Blockers), b)
	}
	s.Tasks[t.ID] = t
}

func finishWorkflowTasks(s *Snapshot) {

	for id, t := range s.Tasks {
		if t.State == "done" || t.State == "cancelled" {
			t.Outcome = t.State
		}
		contactable := t.ExecutionState != "stalled"
		t.ExecutionState = CalculateExecutionStatus(*s, t, contactable)
		s.Tasks[id] = t
	}
	prepareWorkflowTasks(s)
}

func validateWorkflowTask(t Task) error {
	if !ValidAgentHarnessName(t.AgentHarness) {
		return fmt.Errorf("invalid agent_harness for %s", t.ID)
	}
	if t.SpecificationState != "" && t.SpecificationState != "planning" && t.SpecificationState != "planned" {
		return fmt.Errorf("invalid specification state for %s", t.ID)
	}
	if t.Outcome != "" && t.Outcome != "done" && t.Outcome != "cancelled" {
		return fmt.Errorf("invalid outcome for %s", t.ID)
	}
	if t.ExecutionState != "" && !slices.Contains([]string{"ready", "blocked", "ongoing", "stalled"}, t.ExecutionState) {
		return fmt.Errorf("invalid execution state for %s", t.ID)
	}
	seen := map[string]bool{}
	for _, b := range t.Blockers {
		if strings.TrimSpace(b.ID) == "" || strings.TrimSpace(b.Kind) == "" || strings.TrimSpace(b.Reason) == "" || seen[b.ID] {
			return fmt.Errorf("invalid or duplicate blocker on %s", t.ID)
		}
		seen[b.ID] = true
	}
	return nil
}

func planSpecification(s *Snapshot, r Request) error {
	t, ok := s.Tasks[r.TaskID]
	if !ok {
		return fmt.Errorf("unknown task %s", r.TaskID)
	}
	if t.Outcome != "" {
		return fmt.Errorf("planning a specification requires Supervisor authority and unfinished work")
	}
	if err := readyContent(t); err != nil {
		return err
	}
	t.SpecificationState = "planned"
	if t.Claim == nil && t.WaitGate == nil {
		t.State = "ready"
	}
	s.Tasks[t.ID] = t
	return nil
}

func editWorkflowQueue(s *Snapshot, r Request) error {

	q := *s.Queue
	q.Tasks = slices.Clone(q.Tasks)
	t, ok := s.Tasks[r.TaskID]
	i := slices.Index(q.Tasks, r.TaskID)
	switch r.Action {
	case "queue.clear":
		for _, task := range s.Tasks {
			if task.Claim != nil {
				return fmt.Errorf("settle active execution before clearing the queue")
			}
		}
		q.Tasks = []string{}
	case "queue.remove":
		if i < 0 {
			return fmt.Errorf("task %s is not queued", r.TaskID)
		}
		q.Tasks = slices.Delete(q.Tasks, i, i+1)
		if t.Claim != nil {
			claim := *t.Claim
			claim.Retired = true
			t.Claim = &claim
			s.Tasks[t.ID] = t
		}
	case "queue.add", "queue.place", "queue.move":
		// Imports may retain explicit queue intent while specification or
		// admission issues keep them inert. Permit that exact intent to be
		// restored after a queue clear; execution guards still prevent dispatch.
		importedPlanning := t.IDProfile == "imported-v1" && t.SpecificationState == "planning"
		if !ok || t.SpecificationState != "planned" && !importedPlanning || t.Outcome != "" {
			return fmt.Errorf("only planned unfinished tasks may enter the queue")
		}
		if r.Dependents {
			return fmt.Errorf("queue membership is explicit; add each task deliberately")
		}
		placements := 0
		for _, v := range []bool{r.First, r.Last, r.Before != "", r.After != ""} {
			if v {
				placements++
			}
		}
		if placements > 1 || r.Action == "queue.move" && (i < 0 || placements != 1) {
			return fmt.Errorf("move requires a queued task and exactly one placement")
		}
		if i >= 0 && placements == 0 {
			return nil
		}
		if i >= 0 {
			q.Tasks = slices.Delete(q.Tasks, i, i+1)
		}
		pos := len(q.Tasks)
		switch {
		case r.First:
			pos = 0
		case r.Before != "" || r.After != "":
			anchor := r.Before
			if anchor == "" {
				anchor = r.After
			}
			pos = slices.Index(q.Tasks, anchor)
			if pos < 0 {
				return fmt.Errorf("placement anchor must be a different queued task")
			}
			if r.After != "" {
				pos++
			}
		}
		q.Tasks = slices.Insert(q.Tasks, pos, r.TaskID)
	default:
		return fmt.Errorf("automatic refill and queue policies are retired; membership is explicit")
	}
	s.Queue = &q
	return nil
}
