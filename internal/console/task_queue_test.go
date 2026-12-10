package console

import (
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestPendingLaneUsesQueueOrderAcrossProjectsAndWaitStates(t *testing.T) {
	f := boardFrame{view: View{Stores: []StoreView{{Path: "/queue", StoreID: "private", QueueFocus: true}}}}
	f.view.Tasks = []Row{
		{StorePath: "/queue", StoreID: "private", Project: "AAAA", TaskID: "AAAA-0001", State: "ready", Status: "ready", QueuePosition: 3},
		{StorePath: "/queue", StoreID: "private", Project: "ZZZZ", TaskID: "ZZZZ-0001", State: "waiting", Status: "waiting", QueuePosition: 1, WaitGate: &core.WaitGate{Kind: "resource", Value: "device"}},
		{StorePath: "/queue", StoreID: "private", Project: "AAAA", TaskID: "AAAA-0002", State: "ready", Status: "ready"},
	}
	b := newCardBoard(f, nil)
	b.setLayout("lanes")
	b.grouped = true
	b.filterRows()
	for i, lane := range b.laneOrder {
		if lane != "Pending" {
			continue
		}
		rows := b.rows[i]
		if len(rows) != 3 || rows[0].TaskID != "ZZZZ-0001" || rows[1].TaskID != "AAAA-0001" || rows[2].QueuePosition != 0 {
			t.Fatalf("project or readiness grouping overrode queue priority: %+v", rows)
		}
	}
	if !strings.Contains(b.Status.GetText(true), "automatic refill off") {
		t.Fatal("focused empty-refill policy was not visible on the board")
	}
}

func TestQueuePositionComesFromTheSameCommittedTaskSnapshot(t *testing.T) {
	task := core.Task{ID: "WORK-000001", Project: "WORK", SpecificationState: "planned", Scope: "Synthetic", AcceptanceCriteria: []string{"Checked"}}
	snapshot := core.Snapshot{Queue: &core.TaskQueue{Tasks: []string{task.ID}}, Tasks: map[string]core.Task{task.ID: task}}
	row := taskRow("private", snapshot, task)
	if row.QueuePosition != 1 || row.State != "ready" {
		t.Fatalf("queue display changed lifecycle or ignored authority: %+v", row)
	}
	snapshot.Queue.Tasks = nil
	row = taskRow("private", snapshot, task)
	if row.QueuePosition != 0 || row.State != "planned" || snapshot.Tasks[task.ID].SpecificationState != "planned" {
		t.Fatal("reading an unqueued task fabricated a state transition")
	}
}
