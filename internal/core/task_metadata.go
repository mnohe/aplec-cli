package core

import (
	"fmt"
	"maps"
	"strconv"
)

// TaskMetadata edits progress and inspection facts without replacing the task's
// acceptance contract. Pointer fields distinguish clearing a value from no edit.
type TaskMetadata struct {
	Project   *string        `json:"project,omitempty"`
	Status    *string        `json:"status,omitempty"`
	Notes     *string        `json:"notes,omitempty"`
	Branch    *string        `json:"branch,omitempty"`
	Worktree  *string        `json:"worktree,omitempty"`
	Location  *string        `json:"location,omitempty"`
	Criterion *CriterionMark `json:"criterion,omitempty"`
}

// CriterionMark records an operator's check of one zero-based acceptance criterion.
type CriterionMark struct {
	Index   int  `json:"index"`
	Checked bool `json:"checked"`
}

func editTaskMetadata(s Snapshot, t *Task, r Request) error {
	if r.Metadata == nil {
		return nil
	}
	if r.ExpectedRevision == nil || r.ExpectedCommit == "" {
		return fmt.Errorf("metadata edits require the displayed revision and commit")
	}

	m := r.Metadata
	if m.Project == nil && m.Status == nil && m.Notes == nil && m.Branch == nil && m.Worktree == nil && m.Location == nil && m.Criterion == nil {
		return fmt.Errorf("metadata edit has no fields")
	}
	for _, edit := range []struct {
		target *string
		value  *string
	}{
		{&t.Project, m.Project},
		{&t.Status, m.Status}, {&t.Notes, m.Notes}, {&t.Branch, m.Branch}, {&t.Worktree, m.Worktree}, {&t.Location, m.Location},
	} {
		if edit.value != nil {
			*edit.target = *edit.value
		}
	}
	if mark := m.Criterion; mark != nil {
		if mark.Index < 0 || mark.Index >= len(t.AcceptanceCriteria) {
			return fmt.Errorf("criterion index is outside the task's acceptance criteria")
		}
		t.CheckedCriteria = maps.Clone(t.CheckedCriteria)
		if t.CheckedCriteria == nil {
			t.CheckedCriteria = map[string]bool{}
		}
		t.CheckedCriteria[strconv.Itoa(mark.Index)] = mark.Checked
	}
	return nil
}
