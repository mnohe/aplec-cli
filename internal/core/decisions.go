package core

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Decision is an operator-evaluated choice. Outcomes belong to the acceptance
// contract; Selected and SelectionID record its current native evaluation.
type Decision struct {
	Question    string                     `json:"question"`
	Outcomes    []DecisionOutcome          `json:"outcomes"`
	Selected    string                     `json:"selected,omitempty"`
	SelectionID string                     `json:"selection_id,omitempty"`
	Inputs      map[string]DependencyInput `json:"inputs,omitempty"`
}

// DecisionOutcome names an ordered choice and the tasks enabled by that choice.
// A task can belong to more than one outcome.
type DecisionOutcome struct {
	Name  string   `json:"name"`
	Tasks []string `json:"tasks,omitempty"`
}

func decisionDefinition(d *Decision) *Decision {
	if d == nil {
		return nil
	}
	copy := *d
	copy.Selected, copy.SelectionID = "", ""
	copy.Inputs = nil
	copy.Outcomes = slices.Clone(d.Outcomes)
	for i := range copy.Outcomes {
		copy.Outcomes[i].Tasks = slices.Clone(copy.Outcomes[i].Tasks)
	}
	return &copy
}

func remapDecision(d *Decision, rename func(string) string) *Decision {
	copy := decisionDefinition(d)
	if copy == nil {
		return nil
	}
	copy.Selected, copy.SelectionID = d.Selected, d.SelectionID
	copy.Inputs = remapDependencyKeys(d.Inputs, rename)
	for i := range copy.Outcomes {
		for j, id := range copy.Outcomes[i].Tasks {
			copy.Outcomes[i].Tasks[j] = rename(id)
		}
	}
	return copy
}

func validateDecision(s Snapshot, t Task) error {
	d := t.Decision
	if d == nil {
		return nil
	}
	if strings.TrimSpace(d.Question) == "" || len(d.Outcomes) == 0 {
		return fmt.Errorf("decision %s needs a question and outcomes", t.ID)
	}
	if t.Claim != nil || t.Submitted || t.Output != nil {
		return fmt.Errorf("decision %s cannot be worker-claimed or submitted", t.ID)
	}
	names := map[string]bool{}
	for _, outcome := range d.Outcomes {
		if strings.TrimSpace(outcome.Name) != outcome.Name || outcome.Name == "" || names[outcome.Name] {
			return fmt.Errorf("decision %s has an empty or duplicate outcome", t.ID)
		}
		names[outcome.Name] = true
		seen := map[string]bool{}
		for _, id := range outcome.Tasks {
			branch, ok := s.Tasks[id]
			if !ok || seen[id] || id == t.ID || !contains(branch.Dependencies, t.ID) {
				return fmt.Errorf("decision %s: outcome task %s must exist and depend on the decision", t.ID, id)
			}
			if branch.DependencyMilestones[t.ID] != "" && branch.DependencyMilestones[t.ID] != "done" {
				return fmt.Errorf("decision edges do not supply implementation artifacts")
			}
			seen[id] = true
		}
	}
	if (d.Selected == "") != (d.SelectionID == "") || (d.Selected != "" && !names[d.Selected]) {
		return fmt.Errorf("decision %s has an invalid evaluation", t.ID)
	}
	if t.State == "done" && d.Selected == "" {
		return fmt.Errorf("completed decision %s needs an outcome", t.ID)
	}
	return nil
}

func decisionEnables(d *Decision, taskID string) bool {
	for _, outcome := range d.Outcomes {
		if outcome.Name == d.Selected {
			return contains(outcome.Tasks, taskID)
		}
	}
	return false
}

func decisionRuledOut(t Task, choice string) []string {
	if t.Decision == nil {
		return nil
	}
	selected := *t.Decision
	selected.Selected = choice
	set := map[string]bool{}
	for _, outcome := range selected.Outcomes {
		for _, id := range outcome.Tasks {
			if !decisionEnables(&selected, id) {
				set[id] = true
			}
		}
	}
	var ids []string
	for id := range set {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func evaluateDecision(s *Snapshot, r Request) error {
	if r.Task != nil || r.WaitGate != nil || r.GateID != "" || r.Role != "" || r.SessionID != "" || r.ResumeState != "" {
		return fmt.Errorf("decision evaluation accepts an outcome, observation and reason, without worker or gate fields")
	}
	t, ok := s.Tasks[r.TaskID]
	if !ok || t.Decision == nil {
		return fmt.Errorf("task is not a decision")
	}
	if r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" {
		return fmt.Errorf("decision evaluation needs a Supervisor, original revision/commit and a reason")
	}
	if t.State == "done" || t.State == "cancelled" || t.Claim != nil || t.WaitGate != nil {
		return fmt.Errorf("evaluate an open, ungated decision")
	}
	choice := r.Outcome
	if choice == "" {
		choice = t.Decision.Selected
	}
	known := false
	for _, outcome := range t.Decision.Outcomes {
		if outcome.Name == choice {
			known = true
		}
	}
	if !known {
		return fmt.Errorf("unknown decision outcome %q", choice)
	}
	if reasons := DependencyReasonsForRole(*s, t, "verifier"); len(reasons) > 0 {
		return fmt.Errorf("decision prerequisites: %s", strings.Join(reasons, "; "))
	}
	if r.Action == "task.decide.close" && t.Decision.Selected != "" &&
		(s.proofProblems[t.ID] != "" || !equalInputs(t.Decision.Inputs, newDependencyAudit(*s).inputs(t))) {
		return fmt.Errorf("decision definition or inputs changed; record a fresh evaluation before finalisation")
	}
	if t.Decision.Selected != "" && choice != t.Decision.Selected {
		next := *t.Decision
		next.Selected = choice
		for _, outcome := range t.Decision.Outcomes {
			for _, id := range outcome.Tasks {
				if decisionEnables(t.Decision, id) == decisionEnables(&next, id) {
					continue
				}
				branch := s.Tasks[id]
				if branch.Claim != nil || branch.Submitted || branch.State == "done" {
					return fmt.Errorf("decision change requires stopped, unsubmitted branches: %s", id)
				}
			}
		}
	}
	if r.Action == "task.decide.close" {
		// Check the complete cascade before changing any task.
		for _, id := range decisionRuledOut(t, choice) {
			branch := s.Tasks[id]
			if branch.State == "done" || branch.State == "cancelled" {
				continue
			}
			if branch.Claim != nil {
				return fmt.Errorf("cannot cancel active or unauthorized decision branch %s", id)
			}
		}
		for _, id := range decisionRuledOut(t, choice) {
			branch := s.Tasks[id]
			if branch.State == "done" || branch.State == "cancelled" {
				continue
			}
			clearResults(&branch)
			branch.State, branch.WaitGate, branch.WaitReason, branch.RetryAt = "cancelled", nil, "", ""
			s.Tasks[id] = branch
		}
		t.State = "done"
	}
	d := *t.Decision
	inputs := newDependencyAudit(*s).inputs(t)
	if d.Selected != choice || d.SelectionID == "" || !equalInputs(d.Inputs, inputs) || s.proofProblems[t.ID] != "" {
		d.Selected, d.SelectionID, d.Inputs = choice, r.OperationID, inputs
	}
	t.Decision = &d
	s.Tasks[t.ID] = t
	return nil
}

func (a *dependencyAudit) decisionEdgeReason(parent, child Task) string {
	d := parent.Decision
	if parent.State == "planning" || d.Selected == "" {
		return "decision awaits an outcome: " + parent.ID
	}
	if parent.State != "done" && !decisionEnables(d, child.ID) {
		return "decision does not enable this outcome: " + parent.ID
	}
	if reason := a.boundReason(parent, "verifier", d.Inputs); reason != "" {
		return "decision inputs changed: " + reason
	}
	a.loadJournal()
	event, ok := a.journal[d.SelectionID]
	if !ok || (event.Action != "task.decide" && event.Action != "task.decide.close") || a.eventTask(event) != parent.ID || event.DecisionOutcome != d.Selected {
		return "decision evaluation has no native observation: " + parent.ID
	}
	return ""
}

func decisionCancellationReason(event Event) string {
	return fmt.Sprintf("Decision %s finalized outcome %s", event.TaskID, event.DecisionOutcome)
}
