package core

import (
	"fmt"
	"slices"
	"strings"
)

// StepPlan replaces optional implementation instructions. A nil resource map
// preserves the current map. An explicit current step remaps the cursor.
type StepPlan struct {
	Steps         []string            `json:"steps"`
	StepResources map[string][]string `json:"step_resources"`
	CurrentStep   *int                `json:"current_step,omitempty"`
}

func stepRequirements(bindings map[string][]string) []string {
	var names []string
	for _, step := range bindings {
		for _, resource := range step {
			names = appendUnique(names, resource)
		}
	}
	slices.Sort(names)
	return names
}

func requireStepResourceRemap(before Task, steps []string, hasRemap bool) error {
	if !slices.Equal(before.Steps, steps) && len(before.StepResources) > 0 && !hasRemap {
		return fmt.Errorf("remap the existing step resources with the steps, or change the resource requirements in a separate authored update")
	}
	return nil
}

func preserveStepLeases(before, after Task) error {
	previous, next := TaskResources(before), TaskResources(after)
	if before.Claim != nil {
		slices.Sort(previous)
		slices.Sort(next)
		if !slices.Equal(previous, next) {
			return fmt.Errorf("release the active claim before editing its resource requirements")
		}
	}
	return preserveResourceGate(before.WaitGate, previous, next)
}

func editTaskSteps(s *Snapshot, r Request) error {
	if r.Role != "" || r.SessionID != "" || r.Step != nil ||
		r.WaitGate != nil || r.GateID != "" || r.ResumeState != "" || r.Outcome != "" {
		return fmt.Errorf("task.steps accepts a step plan without other task content, claims, gates or verdicts")
	}
	task, ok := s.Tasks[r.TaskID]
	if !ok {
		return fmt.Errorf("unknown task %q", r.TaskID)
	}

	if task.State == "cancelled" {
		return fmt.Errorf("cancelled tasks must be reopened before editing their steps")
	}
	updated, err := replaceStepPlan(task, r)
	if err != nil {
		return err
	}
	annotate(&updated, r, evaluationTime(*s))
	s.Tasks[updated.ID] = updated
	return nil
}

func replaceStepPlan(task Task, r Request) (Task, error) {
	plan := r.StepPlan
	if plan == nil || plan.Steps == nil || r.ExpectedRevision == nil || r.ExpectedCommit == "" {
		return Task{}, fmt.Errorf("a step plan requires explicit steps and the original revision and commit")
	}
	if err := requireStepResourceRemap(task, plan.Steps, plan.StepResources != nil); err != nil {
		return Task{}, err
	}
	for _, step := range plan.Steps {
		if strings.TrimSpace(step) == "" {
			return Task{}, fmt.Errorf("a supplied implementation instruction cannot be blank")
		}
	}
	updated := task
	updated.Steps = slices.Clone(plan.Steps)
	if plan.StepResources != nil {
		updated.StepResources = make(map[string][]string, len(plan.StepResources))
		for index, resources := range plan.StepResources {
			updated.StepResources[index] = slices.Clone(resources)
		}
	}
	if plan.CurrentStep != nil {
		updated.CurrentStep = *plan.CurrentStep
	}
	if err := validateTaskResources(updated); err != nil {
		return Task{}, err
	}
	if !slices.Equal(stepRequirements(task.StepResources), stepRequirements(updated.StepResources)) {
		return Task{}, fmt.Errorf("changing step resource requirements requires an authored task.update")
	}
	if err := preserveStepLeases(task, updated); err != nil {
		return Task{}, err
	}
	return updated, nil
}
