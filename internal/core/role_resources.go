package core

import (
	"fmt"
	"slices"
	"strings"
)

// editTaskRoleResources changes scheduling requirements without changing the
// submitted implementation or its verdict. Implementation requirements become
// part of the authored submission and need a normal task.update after submit.
func editTaskRoleResources(s *Snapshot, r Request) error {
	if r.ExpectedRevision == nil || r.ExpectedCommit == "" || (r.RoleResources == nil && r.AdmissionResources == nil) || strings.TrimSpace(r.Reason) == "" {
		return fmt.Errorf("task.resources requires observed revision and commit, explicit role_resources or admission_resources, and a reason")
	}
	task, ok := s.Tasks[r.TaskID]
	if !ok {
		return fmt.Errorf("unknown task %q", r.TaskID)
	}

	if task.Submitted && r.RoleResources != nil && !slices.Equal(task.RoleResources["implementer"], r.RoleResources["implementer"]) {
		return fmt.Errorf("change submitted implementation requirements with task.update so its results are invalidated explicitly")
	}
	previous := TaskResources(task)
	if r.RoleResources != nil {
		task.RoleResources = make(map[string][]string, len(r.RoleResources))
		for role, names := range r.RoleResources {
			task.RoleResources[role] = slices.Clone(names)
		}
	}
	if r.AdmissionResources != nil {
		task.AdmissionResources = make(map[string][]string, len(r.AdmissionResources))
		for role, names := range r.AdmissionResources {
			task.AdmissionResources[role] = slices.Clone(names)
		}
	}
	if err := validateTaskResources(task); err != nil {
		return err
	}
	current := TaskResources(task)
	if task.Claim != nil && !slices.Equal(previous, current) {
		return fmt.Errorf("release the active claim before editing its resource requirements")
	}
	if err := preserveResourceGate(task.WaitGate, previous, current); err != nil {
		return err
	}
	s.Tasks[task.ID] = task
	return nil
}

func preserveResourceGate(gate *WaitGate, previous, current []string) error {
	if gate != nil && gate.Kind == "resource" && contains(previous, gate.Value) && !contains(current, gate.Value) {
		return fmt.Errorf("resolve resource gate %q before removing its required resource %q", gate.ID, gate.Value)
	}
	return nil
}
