package main

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/storepaths"
)

func taskCommand(words []string, o options, in io.Reader, out io.Writer) error {
	if len(words) == 0 {
		return fmt.Errorf("use task list, create or SELECTOR OPERATION")
	}
	operation := words[0]
	if operation != "list" && operation != "create" {
		if len(words) < 2 {
			return fmt.Errorf("task requires an explicit operation")
		}
		operation = words[1]
	}
	allowed := map[string]string{
		"list":     " store spec tag fields format ",
		"inspect":  " store full fields format ",
		"validate": " store ",
		"create":   " store file operation-id expected-revision expected-commit reason ",
		"update":   " store file operation-id expected-revision expected-commit reason ",
		"state":    " store operation-id expected-revision expected-commit reason ",
		"tag":      " store operation-id expected-revision expected-commit reason add remove ",
		"note":     " store operation-id expected-revision expected-commit ",
	}
	if allowed[operation] == "" {
		return fmt.Errorf("unknown task operation %q", operation)
	}
	if len(o["spec"]) > 1 {
		return fmt.Errorf("--spec accepts one selector")
	}
	for key := range o {
		if !strings.Contains(allowed[operation], " "+key+" ") {
			return fmt.Errorf("task %s does not accept --%s", operation, key)
		}
	}
	if (o.get("expected-revision") == "") != (o.get("expected-commit") == "") {
		return fmt.Errorf("expected-revision and expected-commit must be supplied together")
	}
	path, err := storepaths.One(o["store"])
	if err != nil {
		return err
	}
	if operation == "inspect" {
		if len(words) != 2 {
			return fmt.Errorf("use task SELECTOR inspect")
		}
		return selectedTaskCommand(path, words[0], o, out)
	}
	snapshot, err := core.ReadSnapshot(path)
	if err != nil {
		return err
	}
	if words[0] == "list" {
		if len(words) != 1 {
			return fmt.Errorf("task list takes no positional arguments")
		}
		ids := make([]string, 0, len(snapshot.Tasks))
		for id := range snapshot.Tasks {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		var specs []string
		if o.get("spec") != "" {
			candidates := make([]string, 0, len(snapshot.Specifications))
			for id := range snapshot.Specifications {
				candidates = append(candidates, id)
			}
			specs, err = core.SelectIDs(o.get("spec"), candidates)
			if err != nil {
				return err
			}
		}
		selected := ids[:0]
		for _, id := range ids {
			t := snapshot.Tasks[id]
			match := true
			for _, tag := range o["tag"] {
				if !slices.Contains(core.EffectiveTaskTags(t), tag) {
					match = false
				}
			}
			if specs != nil {
				bound := false
				for _, spec := range specs {
					if slices.Contains(core.EffectiveTaskTags(t), "spec:"+spec) {
						bound = true
					}
				}
				for _, b := range t.Specifications {
					if slices.Contains(specs, b.ID) {
						bound = true
					}
				}
				match = match && bound
			}
			if match {
				selected = append(selected, id)
			}
		}
		return writeTasks(out, snapshot, selected, o)
	}
	req, err := requestFromOptions(o)
	if err != nil {
		return err
	}
	if words[0] == "create" {
		if len(words) != 1 {
			return fmt.Errorf("task create takes its identity from --file")
		}
		req.Action = "task.create"
		req.Task = &core.Task{}
		if err = readAuthoredTask(o.get("file"), in, req.Task); err != nil {
			return err
		}
	} else {
		if len(words) < 2 {
			return fmt.Errorf("task requires an explicit operation")
		}
		ids, e := core.SelectTasks(snapshot, words[0])
		if e != nil {
			return e
		}
		switch words[1] {
		case "validate":
			if len(words) != 2 {
				return fmt.Errorf("use task SELECTOR validate")
			}
			for _, id := range ids {
				if _, e := core.ValidateTaskFile(path, id); e != nil {
					return e
				}
			}
			return encode(out, map[string]any{"valid": true, "task_ids": ids})
		case "update":
			if len(words) != 2 || len(ids) != 1 || strings.Contains(words[0], "*") {
				return fmt.Errorf("task update requires one exact ID")
			}
			req.Action, req.TaskID = "task.update", ids[0]
			req.Task = &core.Task{}
			if err = readAuthoredTask(o.get("file"), in, req.Task); err != nil {
				return err
			}
			if req.Task.ID != "" && req.Task.ID != ids[0] {
				return fmt.Errorf("task body ID disagrees with selector")
			}
			req.Task.ID = ids[0]
		case "state":
			if len(words) != 3 {
				return fmt.Errorf("use task SELECTOR state STATE")
			}
			req.Action, req.TaskSelector, req.Destination = "task.state", words[0], words[2]
		case "tag":
			if len(words) != 2 {
				return fmt.Errorf("use task SELECTOR tag --add TAG --remove TAG")
			}
			req.Action, req.TaskSelector = "task.tag", words[0]
			req.Tags = &core.TaskTagEdit{Add: o["add"], Remove: o["remove"]}
		case "note":
			if len(words) != 3 || strings.TrimSpace(words[2]) == "" {
				return fmt.Errorf("use task SELECTOR note TEXT")
			}
			req.Action, req.TaskSelector, req.Reason = "task.note", words[0], words[2]
		default:
			return fmt.Errorf("unknown task operation %q", words[1])
		}
	}
	store, err := core.Open(path)
	if err != nil {
		return err
	}
	defer store.Close()
	result, err := store.Apply(req)
	if err != nil {
		return err
	}
	return encode(out, result)
}

func selectedTaskCommand(path, selector string, o options, out io.Writer) error {
	inspection, err := core.InspectSelectedTasks(path, selector, o.get("full") == "true")
	if err != nil {
		return err
	}
	if o.get("full") == "true" {
		_, err := out.Write(inspection.Tasks[0].Document)
		return err
	}
	s := core.Snapshot{FormatVersion: inspection.FormatVersion, StoreID: inspection.StoreID, ProductID: inspection.ProductID, Revision: inspection.Revision, AuthorityCommit: inspection.AuthorityCommit, Tasks: map[string]core.Task{}}
	ids := make([]string, 0, len(inspection.Tasks))
	metadata := map[string]any{}
	for _, item := range inspection.Tasks {
		s.Tasks[item.ID] = item.Task
		ids = append(ids, item.ID)
		metadata[item.ID] = map[string]any{"authority_commit": inspection.AuthorityCommit, "revision": inspection.Revision, "store_format_version": inspection.FormatVersion, "store_id": inspection.StoreID, "working_changed": item.WorkingChanged, "execution_projection": "persisted", "task_state_projection": "selected_record", "global_freshness": "not_assessed", "history": "not_loaded"}
	}
	return writeTasks(out, s, ids, o, metadata)
}

func writeTasks(out io.Writer, s core.Snapshot, ids []string, o options, inspection ...map[string]any) error {
	format := o.get("format")
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "jsonl" && format != "ids" {
		return fmt.Errorf("task format must be json, jsonl or ids")
	}
	var fields []string
	if o.get("fields") != "" {
		fields = strings.Split(o.get("fields"), ",")
		for _, f := range fields {
			if !strings.Contains(" id title tags state specification_state execution_state outcome specifications dependencies component scope planning claim inspection agent_harness ", " "+f+" ") {
				return fmt.Errorf("unknown task field %q", f)
			}
		}
	}
	rows := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		if format == "ids" {
			continue
		}
		row, err := publicTask(s.Tasks[id])
		if err != nil {
			return err
		}
		if fields != nil {
			filtered := map[string]any{}
			for _, f := range fields {
				filtered[f] = row[f]
			}
			row = filtered
		}
		if len(inspection) > 0 {
			row["inspection"] = inspection[0][id]
		}
		rows = append(rows, row)
	}
	if format == "ids" {
		for _, id := range ids {
			if _, err := fmt.Fprintln(out, id); err != nil {
				return err
			}
		}
		return nil
	}
	if format == "jsonl" {
		enc := json.NewEncoder(out)
		for _, row := range rows {
			if err := enc.Encode(row); err != nil {
				return err
			}
		}
		return nil
	}
	return encode(out, rows)
}
func safeTaskText(value string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, value)
}
func optionArgs(o options) []string {
	var args []string
	for k, vs := range o {
		for _, v := range vs {
			args = append(args, "--"+k, v)
		}
	}
	return args
}
