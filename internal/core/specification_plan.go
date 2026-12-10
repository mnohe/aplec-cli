package core

import (
	"crypto/rand"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// SpecReconciliationPlan selects execution packages independently of product intent.
type SpecReconciliationPlan struct {
	Packages []SpecWorkPackage `json:"packages"`
}

// SpecWorkPackage either creates work or adopts an explicitly reviewed task.
// A nil Project inherits the run default; an empty value requests no grouping.
type SpecWorkPackage struct {
	SpecID string `json:"spec_id,omitempty"`
	Ref    string `json:"ref,omitempty"`
	ExecutionPlan
	Units              []AcceptanceUnit `json:"units"`
	TaskID             string           `json:"task_id,omitempty"`
	ExpectedTaskDigest string           `json:"expected_task_digest,omitempty"`
	Title              string           `json:"title,omitempty"`
	Project            *string          `json:"project,omitempty"`
}

// PackageDependency names exactly one package in this plan or an existing task.
type PackageDependency struct {
	Package string `json:"package,omitempty"`
	TaskID  string `json:"task_id,omitempty"`
}

// ExecutionPlan describes execution without duplicating product acceptance.
type ExecutionPlan struct {
	Component          string              `json:"component,omitempty"`
	Steps              []string            `json:"steps,omitempty"`
	DependsOn          []PackageDependency `json:"depends_on,omitempty"`
	RequiredResources  []string            `json:"required_resources,omitempty"`
	RoleResources      map[string][]string `json:"role_resources,omitempty"`
	StepResources      map[string][]string `json:"step_resources,omitempty"`
	AdmissionResources map[string][]string `json:"admission_resources,omitempty"`
}

func (p ExecutionPlan) task() Task {
	return Task{Component: p.Component, Steps: slices.Clone(p.Steps), RequiredResources: slices.Clone(p.RequiredResources), RoleResources: p.RoleResources, StepResources: p.StepResources, AdmissionResources: p.AdmissionResources}
}

// PlannedSpecWork is the concrete, read-only proposal used again at application.
type PlannedSpecWork struct {
	Ref string `json:"ref,omitempty"`
	ExecutionPlan
	WorkKey  string           `json:"work_key"`
	SpecID   string           `json:"spec_id"`
	Baseline string           `json:"revision_id"`
	Units    []AcceptanceUnit `json:"units"`
	TaskID   string           `json:"task_id,omitempty"`
	Title    string           `json:"title"`
	Project  string           `json:"project,omitempty"`
}

// AppliedSpecReconciliation retains the accepted graph and allocated IDs.
// Subsequent task edits do not rewrite this historical proposal.
type AppliedSpecReconciliation struct {
	OperationID string            `json:"operation_id"`
	SpecID      string            `json:"spec_id"`
	Baseline    string            `json:"revision_id"`
	Revision    int64             `json:"revision"`
	Packages    []PlannedSpecWork `json:"packages"`
}

// ProposedSpecReconciliation validates the entire selected plan without mutation.
func ProposedSpecReconciliation(s Snapshot, id string, plan *SpecReconciliationPlan, project string) ([]PlannedSpecWork, error) {
	var gaps []SpecWork
	if id != "" {
		var err error
		gaps, err = ProposedSpecWork(s, id)
		if err != nil {
			return nil, err
		}
	} else {
		ids := make([]string, 0, len(s.Specifications))
		for key, spec := range s.Specifications {
			if spec.Current != "" {
				ids = append(ids, key)
			}
		}
		sort.Strings(ids)
		for _, key := range ids {
			items, err := ProposedSpecWork(s, key)
			if err != nil {
				return nil, err
			}
			gaps = append(gaps, items...)
		}
	}
	if !validGrouping(project) {
		return nil, fmt.Errorf("invalid task grouping")
	}
	type selection struct {
		SpecID string
		Unit   AcceptanceUnit
	}
	available := map[selection]SpecWork{}
	for _, gap := range gaps {
		available[selection{gap.SpecID, gap.Unit}] = gap
	}
	if plan == nil {
		plan = &SpecReconciliationPlan{}
		for _, gap := range gaps {
			plan.Packages = append(plan.Packages, SpecWorkPackage{SpecID: gap.SpecID, Units: []AcceptanceUnit{gap.Unit}, Title: gap.Title})
		}
	}
	if len(plan.Packages) > 4096 {
		return nil, fmt.Errorf("reconciliation plan exceeds 4096 packages")
	}
	result := []PlannedSpecWork{}
	selected := map[selection]bool{}
	targets := map[string]bool{}
	for _, item := range plan.Packages {
		specID := item.SpecID
		if specID == "" {
			specID = id
		}
		if specID == "" || id != "" && specID != id {
			return nil, fmt.Errorf("package requires its selected specification ID")
		}
		if len(item.Units) == 0 {
			return nil, fmt.Errorf("a work package needs acceptance units")
		}
		units := slices.Clone(item.Units)
		sort.Slice(units, func(i, j int) bool {
			if units[i].Requirement != units[j].Requirement {
				return units[i].Requirement < units[j].Requirement
			}
			return units[i].Variant < units[j].Variant
		})
		for _, unit := range units {
			key := selection{specID, unit}
			if _, ok := available[key]; !ok || selected[key] {
				return nil, fmt.Errorf("acceptance selection is unknown, represented or repeated: %s/%s", unit.Requirement, unit.Variant)
			}
			selected[key] = true
		}
		group := project
		if item.Project != nil {
			group = *item.Project
		}
		if !validGrouping(group) {
			return nil, fmt.Errorf("invalid task grouping")
		}
		title := strings.TrimSpace(item.Title)
		if title == "" {
			title = available[selection{specID, units[0]}].Title
		}
		taskID := ""
		if item.TaskID != "" {
			taskID = s.ResolveTaskID(item.TaskID)
			task, ok := s.Tasks[taskID]
			if !ok || targets[taskID] {
				return nil, fmt.Errorf("adoption target is unknown or repeated")
			}
			targets[taskID] = true
			if TaskOutcome(s, task) != "" || task.Submitted || task.Claim != nil || task.SessionID != "" || len(task.Sessions) > 0 || len(task.RoleSessions) > 0 {
				return nil, fmt.Errorf("adoption requires unfinished, unsubmitted work without execution bindings")
			}
			if item.ExpectedTaskDigest == "" || item.ExpectedTaskDigest != AuthoredTaskDigest(task) {
				return nil, fmt.Errorf("adoption requires the original task contract digest")
			}
			if task.Scope != "" || len(task.AcceptanceCriteria) > 0 || task.Action != nil || task.Decision != nil {
				return nil, fmt.Errorf("review and reconcile authored scope and criteria before adoption")
			}
			if item.Project != nil || item.Title != "" {
				return nil, fmt.Errorf("adoption preserves existing title and grouping")
			}
			if item.Component != "" || len(item.Steps) > 0 || len(item.DependsOn) > 0 || len(item.RequiredResources) > 0 || item.RoleResources != nil || item.StepResources != nil || item.AdmissionResources != nil {
				return nil, fmt.Errorf("adoption preserves existing execution details")
			}
			group, title = task.Project, task.Title
			item.Component = task.Component
		}
		key := digestTaskProjection(struct {
			ID, Baseline string
			Units        []AcceptanceUnit
		}{specID, SpecDigest(s.Specifications[specID].Revisions[s.Specifications[specID].Current]), units})
		result = append(result, PlannedSpecWork{Ref: item.Ref, ExecutionPlan: item.ExecutionPlan, WorkKey: key, SpecID: specID, Baseline: s.Specifications[specID].Current, Units: units, TaskID: taskID, Title: title, Project: group})
	}
	if err := validateReconciliationGraph(s, result); err != nil {
		return nil, err
	}
	return result, nil
}

func validateReconciliationGraph(s Snapshot, items []PlannedSpecWork) error {
	refs := map[string]string{}
	keys := make([]string, len(items))
	graph := map[string][]string{}
	for id, task := range s.Tasks {
		graph[id] = slices.Clone(task.Dependencies)
	}
	for i, item := range items {
		key := item.TaskID
		if key == "" {
			key = fmt.Sprintf("package:%d", i)
		}
		keys[i] = key
		if item.Ref != "" {
			if !validID(item.Ref) || refs[item.Ref] != "" {
				return fmt.Errorf("invalid or duplicate package reference %q", item.Ref)
			}
			refs[item.Ref] = key
		}
		if item.TaskID != "" {
			continue
		}
		task := item.ExecutionPlan.task()
		if !ValidComponent(task.Component) {
			return fmt.Errorf("invalid execution component")
		}
		if err := validateTaskResources(task); err != nil {
			return err
		}
		for _, step := range task.Steps {
			if strings.TrimSpace(step) == "" {
				return fmt.Errorf("implementation steps cannot be blank")
			}
		}
		names := slices.Clone(task.RequiredResources)
		for _, bindings := range []map[string][]string{task.RoleResources, task.AdmissionResources, task.StepResources} {
			for _, resources := range bindings {
				names = append(names, resources...)
			}
		}
		for _, name := range names {
			if _, ok := s.Resources[name]; !ok {
				return fmt.Errorf("unknown plan resource %q", name)
			}
		}
		graph[key] = nil
	}
	for i, item := range items {
		seen := map[string]bool{}
		for _, dependency := range item.DependsOn {
			if (dependency.Package == "") == (dependency.TaskID == "") {
				return fmt.Errorf("dependency needs exactly one package or task_id")
			}
			target := refs[dependency.Package]
			if dependency.TaskID != "" {
				target = s.ResolveTaskID(dependency.TaskID)
				if _, ok := s.Tasks[target]; !ok {
					return fmt.Errorf("unknown dependency task %q", dependency.TaskID)
				}
			}
			if target == "" || target == keys[i] || seen[target] {
				return fmt.Errorf("unknown, repeated or self dependency")
			}
			seen[target] = true
			graph[keys[i]] = append(graph[keys[i]], target)
		}
	}
	state := map[string]int{}
	var visit func(string) error
	visit = func(key string) error {
		if state[key] == 1 {
			return fmt.Errorf("cyclic reconciliation dependencies")
		}
		if state[key] == 2 {
			return nil
		}
		state[key] = 1
		for _, target := range graph[key] {
			if err := visit(target); err != nil {
				return err
			}
		}
		state[key] = 2
		return nil
	}
	for _, key := range keys {
		if err := visit(key); err != nil {
			return err
		}
	}
	return nil
}

func applySpecReconciliation(s *Snapshot, r Request) error {
	if r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" {
		return fmt.Errorf("reconciliation requires the original revision/commit and a reason")
	}
	items, err := ProposedSpecReconciliation(*s, r.SpecID, r.Reconciliation, r.Project)
	if err != nil {
		return err
	}
	allocated := *s
	allocated.IssuedTaskIDs = map[string]bool{}
	for id, issued := range s.IssuedTaskIDs {
		allocated.IssuedTaskIDs[id] = issued
	}
	refs := map[string]string{}
	for i := range items {
		if items[i].TaskID == "" {
			items[i].TaskID, err = allocateTaskID(allocated, rand.Reader)
			if err != nil {
				return err
			}
			allocated.IssuedTaskIDs[items[i].TaskID] = true
		}
		if items[i].Ref != "" {
			refs[items[i].Ref] = items[i].TaskID
		}
	}
	for _, item := range items {
		spec := s.Specifications[item.SpecID]
		id := item.TaskID
		if _, exists := s.Tasks[id]; !exists {
			task := item.ExecutionPlan.task()
			task.ID, task.Project, task.Title = id, item.Project, item.Title
			task.Specifications = []SpecBinding{{ID: spec.ID, Baseline: spec.Current, Units: item.Units}}
			task.WorkKey = item.WorkKey
			if err := transition(s, Request{Action: "task.create", ExecutionKey: r.ExecutionKey, Task: &task}); err != nil {
				return err
			}
			task = s.Tasks[id]
			task.SpecificationState = "planned"
			s.Tasks[id] = task
		} else {
			task := s.Tasks[id]
			hold := SpecificationStatus(*s, task) == "planning"
			var retained []SpecBinding
			for _, binding := range task.Specifications {
				if binding.ID == spec.ID {
					binding.Units = slices.DeleteFunc(slices.Clone(binding.Units), func(u AcceptanceUnit) bool { return slices.Contains(item.Units, u) })
					if len(binding.Units) == 0 {
						continue
					}
				}
				retained = append(retained, binding)
			}
			task.Specifications = append(retained, SpecBinding{ID: spec.ID, Baseline: spec.Current, Units: item.Units})
			task.WorkKey = item.WorkKey
			if hold {
				task.SpecificationState = "planning"
			}
			s.Tasks[id] = task
		}
		task := s.Tasks[id]
		task.History = append(task.History, Event{Action: "spec.reconcile", OperationID: r.OperationID, ExecutionKey: r.ExecutionKey, TaskID: id, Reason: r.Reason, Revision: s.Revision + 1, At: s.evaluationAt.Format("2006-01-02T15:04:05.999999999Z07:00")})
		s.Tasks[id] = task
		reserveIDs(s)
	}
	for _, item := range items {
		if len(item.DependsOn) == 0 {
			continue
		}
		task := s.Tasks[item.TaskID]
		for _, dependency := range item.DependsOn {
			id := refs[dependency.Package]
			if dependency.TaskID != "" {
				id = s.ResolveTaskID(dependency.TaskID)
			}
			task.Dependencies = append(task.Dependencies, id)
		}
		s.Tasks[item.TaskID] = task
	}
	if len(items) == 0 {
		return nil
	}
	if s.Reconciliations == nil {
		s.Reconciliations = map[string]AppliedSpecReconciliation{}
	}
	s.Reconciliations[r.OperationID] = AppliedSpecReconciliation{OperationID: r.OperationID, SpecID: r.SpecID, Baseline: s.specificationRevision, Revision: s.Revision + 1, Packages: items}
	return nil
}
