package planner

import (
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestQueueFocusDoesNotForecastOutsideWork(t *testing.T) {
	root := planTask("FOCS-0001", "FOCS", "PT1H", 0)
	outside := planTask("WORK-0001", "WORK", "PT1H", 1)
	snapshot := observed(root, outside)
	snapshot.QueueFocus = &core.QueueFocus{ActivationOperationID: "focus-one", Milestone: root.ID}
	result, err := Build([]core.Snapshot{snapshot}, Options{AsOf: anchor})
	if err != nil {
		t.Fatal(err)
	}
	row := findRow(t, result, outside.ID)
	if row.Kind != "undated" || row.Start != nil || row.End != nil || len(row.Phases) != 0 {
		t.Fatalf("forecast admitted outside-focus work: %+v", row)
	}
	for _, diagnostic := range result.Diagnostics {
		if diagnostic.Task == outside.ID && diagnostic.Code == "queue-focus" {
			return
		}
	}
	t.Fatal("forecast omitted the queue focus reason")
}
