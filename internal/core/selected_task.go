package core

import (
	"bytes"
	"context"
	"fmt"
	"strings"
)

// SelectedTaskInspection reads one authority observation and only the selected
// task documents. It deliberately omits histories, receipts, dependencies and ID
// reservation reconstruction. ExecutionState remains the persisted projection.
type SelectedTaskInspection struct {
	StoreID         string
	ProductID       string
	Revision        int64
	FormatVersion   int
	AuthorityCommit string
	Tasks           []InspectedTask
}

// InspectedTask combines committed execution facts with editable authoring.
// Document is the working document, including malformed bytes in raw mode.
type InspectedTask struct {
	ID             string
	Task           Task
	Document       []byte
	WorkingChanged bool
}

// InspectSelectedTasks never loads a whole-store authority snapshot. An exact
// selector uses its deterministic filename directly; a wildcard enumerates only
// committed task filenames before reading the matching blobs.
func InspectSelectedTasks(store, selector string, raw bool) (SelectedTaskInspection, error) {
	var result SelectedTaskInspection
	if _, err := SelectIDs(selector, []string{selector}); err != nil {
		return result, err
	}
	root, err := dedicatedRoot(context.Background(), store)
	if err != nil {
		return result, err
	}
	commit, err := gitText(context.Background(), root, "rev-parse", "--verify", AuthorityRef+"^{commit}")
	if err != nil {
		return result, err
	}
	ctx := context.Background()
	reader := authorityReader{}
	paths := []string{markerPath}
	exact := !strings.Contains(selector, "*")
	if exact {
		paths = append(paths, taskRecordPath(Task{ID: selector}))
	}
	files, err := reader.readTree(ctx, root, commit, paths...)
	if err != nil {
		return result, err
	}
	marker, ok := files[markerPath]
	if !ok || marker.Mode != "100644" {
		return result, fmt.Errorf("store marker must be a committed regular file")
	}
	metadata, err := decodeStoreMetadata(marker.Data)
	if err != nil {
		return result, err
	}
	if !validID(metadata.StoreID) || metadata.ProductID != "" && !ValidProductID(metadata.ProductID) {
		return result, fmt.Errorf("invalid datastore identity")
	}
	result.StoreID, result.ProductID, result.Revision, result.FormatVersion, result.AuthorityCommit = metadata.StoreID, metadata.ProductID, metadata.Revision, metadata.FormatVersion, commit
	ids := []string{selector}
	if !exact {
		listing, err := reader.run(ctx, root, nil, "ls-tree", "-r", "--name-only", "-z", commit, "--", "tasks/")
		if err != nil {
			return result, err
		}
		var candidates []string
		for _, name := range bytes.Split(listing, []byte{0}) {
			if len(name) == 0 {
				continue
			}
			id, err := taskIDFromRecordPath(string(name))
			if err != nil {
				return result, err
			}
			candidates = append(candidates, id)
		}
		ids, err = SelectIDs(selector, candidates)
		if err != nil {
			return result, err
		}
		if raw && len(ids) != 1 {
			return result, fmt.Errorf("--full requires one selected task")
		}
		selectedPaths := make([]string, 0, len(ids))
		for _, id := range ids {
			selectedPaths = append(selectedPaths, taskRecordPath(Task{ID: id}))
		}
		files, err = reader.readTree(ctx, root, commit, selectedPaths...)
		if err != nil {
			return result, err
		}
	}
	for _, id := range ids {
		path := taskRecordPath(Task{ID: id})
		decodedID, err := taskIDFromRecordPath(path)
		if err != nil || decodedID != id {
			return result, fmt.Errorf("invalid task ID or deterministic filename %q", id)
		}
		committed, ok := files[path]
		if !ok {
			return result, fmt.Errorf("unknown committed task %q", id)
		}
		if committed.Mode != "100644" {
			return result, fmt.Errorf("task %s must be a committed regular file", id)
		}
		document, err := readValidationFile(root, path)
		if err != nil {
			return result, fmt.Errorf("task %s: %w", id, err)
		}
		item := InspectedTask{ID: id, Document: document, WorkingChanged: !bytes.Equal(document, committed.Data)}
		if !raw {
			var base, edited Task
			if err := decodeDocument(committed.Data, "task", id, &base); err != nil {
				return result, fmt.Errorf("committed task %s: %w", id, err)
			}
			if err := decodeDocument(document, "task", id, &edited); err != nil {
				return result, fmt.Errorf("editable task %s: %w", id, err)
			}
			item.Task = authoredEdits(base, edited)
			// This projection uses only this task's persisted facts. In particular it
			// does not recalculate execution readiness from unrelated dependencies.
			local := Snapshot{Tasks: map[string]Task{id: item.Task}}
			prepareWorkflowTasks(&local)
			item.Task = local.Tasks[id]
		}
		result.Tasks = append(result.Tasks, item)
	}
	return result, nil
}
