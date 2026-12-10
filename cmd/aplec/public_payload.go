package main

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
)

// Refuse retired authoring fields while preserving retained runtime decoding.
func validateAuthoredTaskFields(fields map[string]any) error {
	for _, name := range []string{"project", "stage_id", "policy"} {
		if _, ok := fields[name]; ok {
			return fmt.Errorf("task field %s is unsupported; use tags for grouping", name)
		}
	}
	return nil
}
func readAuthoredTask(path string, in io.Reader, task *core.Task) error {
	var fields map[string]any
	if err := readJSON(path, in, &fields); err != nil {
		return err
	}
	if err := validateAuthoredTaskFields(fields); err != nil {
		return err
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	return configfile.Decode(raw, task, true)
}
func validateFinalRPCPayload(raw json.RawMessage) error {
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	_, revision := fields["expected_revision"]
	_, commit := fields["expected_commit"]
	if revision != commit {
		return fmt.Errorf("expected_revision and expected_commit must be supplied together")
	}
	for _, name := range []string{"project", "stage_id", "stage", "policy", "agent_clis", "snapshot", "id_migration", "spec_commit", "spec_schedule", "reconciliation", "reassessment", "expected_reconciled"} {
		if _, ok := fields[name]; ok {
			return fmt.Errorf("unsupported coordination field %s", name)
		}
	}
	if task, ok := fields["task"].(map[string]any); ok {
		if err := validateAuthoredTaskFields(task); err != nil {
			return err
		}
	}
	if metadata, ok := fields["metadata"].(map[string]any); ok {
		if _, exists := metadata["project"]; exists {
			return fmt.Errorf("metadata.project is unsupported; use task tags")
		}
	}
	return nil
}
func publicTask(task core.Task) (map[string]any, error) {
	raw, err := json.Marshal(task)
	if err != nil {
		return nil, err
	}
	var fields map[string]any
	if err = json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	delete(fields, "project")
	delete(fields, "stage_id")
	delete(fields, "policy")
	fields["tags"] = core.EffectiveTaskTags(task)
	return fields, nil
}
