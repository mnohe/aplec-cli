package core

import (
	"fmt"
)

// ReadTaskFile reads the current editable task document. History remains in its
// existing journal. This is inspection, not a claim or a publication operation.
func ReadTaskFile(store string, snapshot Snapshot, id string) (Task, []byte, error) {
	current, ok := snapshot.Tasks[snapshot.ResolveTaskID(id)]
	if !ok {
		return Task{}, nil, fmt.Errorf("unknown task %q", id)
	}
	data, err := readValidationFile(store, TaskRecordPath(current))
	if err != nil {
		return Task{}, nil, err
	}
	var edited Task
	if err = decodeDocument(data, "task", current.ID, &edited); err != nil {
		return Task{}, data, err
	}
	edited.History = current.History
	if edited.State == "" {
		edited.State = "planning"
	}
	{
		edited = authoredEdits(current, edited)
		working := snapshot
		working.Tasks = map[string]Task{edited.ID: edited}
		prepareWorkflowTasks(&working)
		edited = working.Tasks[edited.ID]
		edited.ExecutionState = CalculateExecutionStatus(snapshot, edited, current.ExecutionState != "stalled")
	}
	return edited, data, nil
}
