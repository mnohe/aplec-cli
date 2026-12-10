package console

import (
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestWaitGateControlsAttentionWithoutChangingState(t *testing.T) {
	frame := syntheticBoard(5)
	board := newCardBoard(frame, nil)
	board.taskctlDefaults()
	for _, kind := range []string{"question", "resource", "parked"} {
		row := Row{State: "waiting", Status: "waiting", WaitGate: &core.WaitGate{ID: "gate", Kind: kind, Value: "text"}}
		if needsAttention(row) != (kind == "question") {
			t.Fatalf("wrong attention for %s", kind)
		}
		if board.visible(row) == (kind == "parked") {
			t.Fatalf("wrong focused visibility for %s", kind)
		}
		board.focused = false
		if !board.visible(row) {
			t.Fatalf("show all hid %s", kind)
		}
		board.focused = true
	}
	row := Row{State: "waiting", Status: "waiting", WaitGate: &core.WaitGate{ID: "gate-[red]", Kind: "question", Value: "Can we continue?\x1b[2J"}}
	task := core.Task{ID: "DEMO-000001", State: row.State, WaitGate: row.WaitGate}
	details := renderTestBlocks(renderBoardDetails(row, core.Snapshot{}, task), 80)
	if !strings.Contains(details, "Wait gate ID:") || !strings.Contains(details, "Can we continue?") || strings.Contains(details, "\x1b") {
		t.Fatal("missing or unsafe gate details")
	}
}
