package core

import (
	"fmt"
	"slices"
	"strings"
)

// TaskTagEdit applies an arbitrary string set edit.
type TaskTagEdit struct {
	Add    []string `json:"add,omitempty"`
	Remove []string `json:"remove,omitempty"`
}

func validateTagEdit(edit *TaskTagEdit) error {
	if edit == nil || len(edit.Add)+len(edit.Remove) == 0 {
		return fmt.Errorf("tag edit requires add or remove")
	}
	for _, tag := range append(slices.Clone(edit.Add), edit.Remove...) {
		if strings.TrimSpace(tag) == "" {
			return fmt.Errorf("tags must be nonblank")
		}
	}
	for _, tag := range edit.Add {
		if slices.Contains(edit.Remove, tag) {
			return fmt.Errorf("tag %q cannot be added and removed together", tag)
		}
	}
	return nil
}
func editTaskTags(t *Task, edit *TaskTagEdit) error {
	if err := validateTagEdit(edit); err != nil {
		return err
	}
	tags := slices.Clone(t.Tags)
	if t.Project != "" {
		tags = append(tags, "project:"+t.Project)
		t.Project = ""
	}
	for _, tag := range edit.Remove {
		tags = slices.DeleteFunc(tags, func(value string) bool { return value == tag })
	}
	tags = append(tags, edit.Add...)
	slices.Sort(tags)
	t.Tags = slices.Compact(tags)
	return nil
}

// EffectiveTaskTags exposes retained grouping through its canonical tag convention.
// A supported tag edit persists the normalization without changing custody.
func EffectiveTaskTags(t Task) []string {
	tags := slices.Clone(t.Tags)
	if t.Project != "" {
		tags = append(tags, "project:"+t.Project)
	}
	slices.Sort(tags)
	return slices.Compact(tags)
}
