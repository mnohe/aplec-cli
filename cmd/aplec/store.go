package main

import (
	"fmt"
	"io"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/storepaths"
)

func storeCommand(words []string, o options, in io.Reader, out io.Writer) error {
	if len(words) == 2 && words[0] == "register" {
		return productCommand([]string{"add", words[1]}, out)
	}
	if len(words) != 1 {
		return fmt.Errorf("use store init, register PATH, inspect, validate or configure")
	}
	if words[0] == "configure" {
		return configureStore(o, in, out)
	}
	if words[0] == "init" {
		if len(o["store"]) > 1 {
			return fmt.Errorf("store init requires one destination")
		}
		if o.get("product") == "" {
			return fmt.Errorf("store init requires --product")
		}
		path := o.get("store")
		if path == "" {
			path = defaultStorePath
		}
		store, err := core.OpenProduct(path, o.get("product"))
		if err != nil {
			return err
		}
		defer store.Close()
		s, err := store.Snapshot()
		if err != nil {
			return err
		}
		observation, err := storeObservation(s)
		if err != nil {
			return err
		}
		return encode(out, observation)
	}
	if words[0] != "inspect" && words[0] != "validate" {
		return fmt.Errorf("unknown store operation %q", words[0])
	}
	path, err := storepaths.One(o["store"])
	if err != nil {
		return err
	}
	if words[0] == "validate" {
		s, err := core.ValidateStoreFiles(path)
		if err != nil {
			return err
		}
		return encode(out, map[string]any{"valid": true, "store_id": s.StoreID})
	}
	s, err := core.ReadSnapshot(path)
	if err != nil {
		return err
	}
	observation, err := storeObservation(s)
	if err != nil {
		return err
	}
	return encode(out, observation)
}
func storeObservation(s core.Snapshot) (map[string]any, error) {
	format := s.FormatVersion
	if format == 0 {
		if s.StoreID != "" {
			return nil, fmt.Errorf("datastore format observation is missing")
		}
		format = core.CanonicalFormatVersion
	}
	tasks := map[string]any{}
	for id, task := range s.Tasks {
		record, err := publicTask(task)
		if err != nil {
			return nil, err
		}
		tasks[id] = record
	}
	return map[string]any{"agent_harness": s.AgentHarness, "store_id": s.StoreID, "product_id": s.ProductID, "schema_version": core.SchemaVersion, "store_format": core.CanonicalFormat, "store_format_version": format, "revision": s.Revision, "authority_commit": s.AuthorityCommit, "tasks": tasks, "resources": s.Resources, "queue": s.Queue, "queue_focus": s.QueueFocus, "assessments": s.Assessments, "finding_dispositions": s.FindingDispositions, "remediation_plans": s.RemediationPlans, "specifications": s.Specifications, "guidance": ".agents/skills/aplec-tracking/SKILL.md"}, nil
}
