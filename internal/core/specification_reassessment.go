package core

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
)

// ReassessmentSelection identifies an observation, never a new test result.
type ReassessmentSelection struct {
	TaskID                 string         `json:"task_id"`
	ObservationOperationID string         `json:"observation_operation_id"`
	SourceBaseline         string         `json:"source_revision_id"`
	TargetBaseline         string         `json:"target_revision_id"`
	Unit                   AcceptanceUnit `json:"unit"`
	EvidenceReference      string         `json:"evidence_reference"`
}

// SpecReassessment is the reviewed subset of a read-only applicability preview.
type SpecReassessment struct {
	Selections []ReassessmentSelection `json:"selections"`
}

// EvidenceApplicability links immutable old evidence to another intent baseline.
// The original check keeps its source baseline, artefact and environment.
type EvidenceApplicability struct {
	ReassessmentSelection
	SpecID      string   `json:"spec_id"`
	OperationID string   `json:"operation_id"`
	Reason      string   `json:"reason"`
	Revision    int64    `json:"revision"`
	Evidence    Evidence `json:"evidence"`
}

type ReassessmentProposal struct {
	ReassessmentSelection
	Eligible bool     `json:"eligible"`
	Reason   string   `json:"reason,omitempty"`
	Evidence Evidence `json:"evidence"`
}

func requirementInputs(r SpecRevision, unit AcceptanceUnit) (SpecRequirement, map[string]string, error) {
	for _, requirement := range r.Requirements {
		if requirement.ID != unit.Requirement || !slices.Contains(requirement.Variants, unit.Variant) {
			continue
		}
		names := slices.Clone(requirement.Inputs)
		if len(names) == 0 {
			for name := range r.Files {
				names = append(names, name)
			}
		}
		if !slices.Contains(names, requirement.Path) {
			names = append(names, requirement.Path)
		}
		files := map[string]string{}
		for len(names) > 0 {
			name := names[len(names)-1]
			names = names[:len(names)-1]
			if _, visited := files[name]; visited {
				continue
			}
			content, ok := r.Files[name]
			if !ok {
				return SpecRequirement{}, nil, fmt.Errorf("unknown governing input %q", name)
			}
			files[name] = content
			for _, line := range strings.Split(content, "\n") {
				line = strings.TrimSpace(line)
				if !strings.HasPrefix(line, "include::") {
					continue
				}
				target, _, found := strings.Cut(strings.TrimPrefix(line, "include::"), "[")
				if !found {
					return SpecRequirement{}, nil, fmt.Errorf("invalid governing include")
				}
				names = append(names, path.Join(path.Dir(name), target))
			}
		}
		return requirement, files, nil
	}
	return SpecRequirement{}, nil, fmt.Errorf("acceptance unit is absent from baseline")
}

func unchangedAcceptanceInputs(s Snapshot, id, from, to string, unit AcceptanceUnit) error {
	spec, ok := s.Specifications[id]
	if !ok {
		return fmt.Errorf("unknown specification")
	}
	a, aok := spec.Revisions[from]
	b, bok := spec.Revisions[to]
	if !aok || !bok || from == to {
		return fmt.Errorf("reassessment needs distinct retained baselines")
	}
	ra, fa, err := requirementInputs(a, unit)
	if err != nil {
		return err
	}
	rb, fb, err := requirementInputs(b, unit)
	if err != nil {
		return err
	}
	// Changes to requirement metadata or declared scope require fresh review.
	if !sameSemantic(ra, rb) || !sameSemantic(fa, fb) || !sameGoverningInputs(s, a, b) {
		return fmt.Errorf("acceptance declaration or governing inputs changed")
	}
	if why := bindingProblem(s, SpecBinding{ID: id, Baseline: to, Units: []AcceptanceUnit{unit}}, true); why != "" {
		return fmt.Errorf("%s", why)
	}
	return nil
}

func sameGoverningInputs(s Snapshot, a, b SpecRevision) bool {
	if len(a.Governing) != len(b.Governing) {
		return false
	}
	content := func(doc SpecRevision) (map[string]string, bool) {
		result := map[string]string{}
		for _, binding := range doc.Governing {
			governor, ok := s.Specifications[binding.ID].Revisions[binding.Baseline]
			if !ok {
				return nil, false
			}
			result[binding.ID] = SpecDigest(governor)
		}
		return result, true
	}
	x, xok := content(a)
	y, yok := content(b)
	return xok && yok && sameSemantic(x, y)
}

func sourceReassessmentEvidence(s Snapshot, id string, p ReassessmentSelection) (Evidence, error) {
	task, ok := retainedEvidenceTask(s, p.TaskID)
	if !ok || !task.Submitted || task.Output == nil {
		return Evidence{}, fmt.Errorf("source task has no retained submitted artefact")
	}
	for i := len(task.History) - 1; i >= 0; i-- {
		verdict := task.History[i]
		if verdict.Action != "task.verify" && verdict.Action != "task.submit" {
			continue
		}
		if verdict.OperationID != p.ObservationOperationID || verdict.Action == "task.verify" && task.Verification != "passed" {
			return Evidence{}, fmt.Errorf("source observation is superseded or failed")
		}
		var found []Evidence
		for _, observed := range verdict.Evidence {
			c := observed.Check
			if c != nil && c.SpecID == id && c.Baseline == p.SourceBaseline && c.Unit == p.Unit && observed.Reference == p.EvidenceReference && strings.TrimSpace(observed.Reference) != "" && c.Outcome == "passed" && c.Artifact == *task.Output && strings.TrimSpace(c.Environment) != "" && strings.TrimSpace(c.Name) != "" {
				found = append(found, observed)
			}
		}
		if len(found) != 1 {
			return Evidence{}, fmt.Errorf("selection must identify exactly one passing retained check")
		}
		return found[0], nil
	}
	return Evidence{}, fmt.Errorf("source verification operation is absent")
}

func retainedEvidenceTask(s Snapshot, id string) (Task, bool) {
	for _, migration := range s.IDMigrations {
		if next, ok := migration.Tasks[id]; ok {
			id = next
		}
	}
	task, ok := s.Tasks[id]
	return task, ok
}

func eligibleReassessment(s Snapshot, id string, p ReassessmentSelection) (Evidence, error) {
	if !specBindingCurrent(s, SpecBinding{ID: id, Baseline: p.TargetBaseline}) {
		return Evidence{}, fmt.Errorf("target baseline is not intended")
	}
	if err := unchangedAcceptanceInputs(s, id, p.SourceBaseline, p.TargetBaseline, p.Unit); err != nil {
		return Evidence{}, err
	}
	return sourceReassessmentEvidence(s, id, p)
}

// ProposedSpecReassessment includes ineligible observations with explanations.
func ProposedSpecReassessment(s Snapshot, id string) ([]ReassessmentProposal, error) {
	spec, ok := s.Specifications[id]
	if !ok {
		return nil, fmt.Errorf("unknown specification")
	}
	ids := make([]string, 0, len(s.Tasks))
	for id := range s.Tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	items := []ReassessmentProposal{}
	for _, idTask := range ids {
		task := s.Tasks[idTask]
		for i := len(task.History) - 1; i >= 0; i-- {
			verdict := task.History[i]
			if verdict.Action != "task.verify" && verdict.Action != "task.submit" {
				continue
			}
			for _, e := range verdict.Evidence {
				c := e.Check
				if c == nil || c.SpecID != id || c.Baseline == spec.Current {
					continue
				}
				selection := ReassessmentSelection{TaskID: idTask, ObservationOperationID: verdict.OperationID, SourceBaseline: c.Baseline, TargetBaseline: spec.Current, Unit: c.Unit, EvidenceReference: e.Reference}
				_, err := eligibleReassessment(s, id, selection)
				item := ReassessmentProposal{ReassessmentSelection: selection, Eligible: err == nil, Evidence: e}
				if err != nil {
					item.Reason = err.Error()
				}
				items = append(items, item)
			}
			break
		}
	}
	return items, nil
}

func applySpecReassessment(s *Snapshot, r Request) error {
	if r.TaskID != "" || r.Task != nil || r.Role != "" || r.SessionID != "" {
		return fmt.Errorf("reassessment accepts observation selections without execution or task content")
	}
	if r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || r.Reassessment == nil || len(r.Reassessment.Selections) == 0 {
		return fmt.Errorf("reassessment requires selections, original revision/commit and a reason")
	}
	seen := map[ReassessmentSelection]bool{}
	records := make([]EvidenceApplicability, 0, len(r.Reassessment.Selections))
	for _, p := range r.Reassessment.Selections {
		if p.TargetBaseline != s.Specifications[r.SpecID].Current {
			return fmt.Errorf("select the current specification revision for reassessment")
		}
		if seen[p] {
			return fmt.Errorf("duplicate reassessment selection")
		}
		seen[p] = true
		evidence, err := eligibleReassessment(*s, r.SpecID, p)
		if err != nil {
			return err
		}
		for _, old := range s.EvidenceApplicability {
			if old.SpecID == r.SpecID && old.ReassessmentSelection == p {
				return fmt.Errorf("evidence already reassessed for this baseline")
			}
		}
		records = append(records, EvidenceApplicability{ReassessmentSelection: p, SpecID: r.SpecID, OperationID: r.OperationID, Reason: r.Reason, Revision: s.Revision + 1, Evidence: evidence})
	}
	s.EvidenceApplicability = append(s.EvidenceApplicability, records...)
	return nil
}

func validateApplicability(s Snapshot, r EvidenceApplicability) error {
	if r.OperationID == "" || r.Reason == "" || r.Revision < 1 || r.Revision > s.Revision {
		return fmt.Errorf("incomplete evidence applicability record")
	}
	spec, ok := s.Specifications[r.SpecID]
	if !ok {
		return fmt.Errorf("applicability references unknown specification")
	}
	if _, ok := spec.Revisions[r.SourceBaseline]; !ok {
		return fmt.Errorf("applicability source baseline is absent")
	}
	if _, ok := spec.Revisions[r.TargetBaseline]; !ok {
		return fmt.Errorf("applicability target baseline is absent")
	}
	c := r.Evidence.Check
	if c == nil || c.SpecID != r.SpecID || c.Baseline != r.SourceBaseline || c.Unit != r.Unit || c.Outcome != "passed" || r.Evidence.Reference != r.EvidenceReference {
		return fmt.Errorf("applicability does not preserve its source check")
	}
	// Later outcomes may invalidate applicability without invalidating history,
	// but the original observation must still exist byte for byte.
	sourceFound := false
	task, _ := retainedEvidenceTask(s, r.TaskID)
	for _, event := range task.History {
		if event.OperationID != r.ObservationOperationID || (event.Action != "task.submit" && event.Action != "task.verify") {
			continue
		}
		for _, e := range event.Evidence {
			if sameSemantic(e, r.Evidence) {
				sourceFound = true
			}
		}
	}
	if !sourceFound {
		return fmt.Errorf("applicability source observation is absent or altered")
	}
	for _, event := range s.History {
		if event.Action == "spec.reassess" && event.OperationID == r.OperationID && event.Revision == r.Revision {
			return nil
		}
	}
	return fmt.Errorf("applicability lacks its operation history")
}
