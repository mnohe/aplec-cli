package console

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
)

func TestLaneMovesKeepFocusAndSelections(t *testing.T) {
	b := newCardBoard(syntheticBoard(8), nil)
	b.setLayout("lanes")
	b.focused, b.statesOn = false, false
	b.filterRows()
	selected := map[string]string{}
	for i, lane := range b.laneOrder {
		if len(b.rows[i]) > 1 {
			b.panes[i].Select(rowKey(b.rows[i][1]))
		}
		selected[lane] = b.panes[i].Selected()
		if lane == "In progress" {
			b.focus = i
		}
	}
	b.app.SetFocus(b.panes[b.focus])
	b.configureLanes()
	for _, move := range []struct {
		name  string
		event *tcell.EventKey
		order string
	}{
		{"right", tcell.NewEventKey(tcell.KeyRune, '>', 0), "Needs attention,Pending,Done,In progress,Cancelled"},
		{"right boundary", tcell.NewEventKey(tcell.KeyRune, '>', 0), "Needs attention,Pending,Done,In progress,Cancelled"},
		{"left", tcell.NewEventKey(tcell.KeyRune, '<', 0), "Needs attention,Pending,In progress,Done,Cancelled"},
		{"left again", tcell.NewEventKey(tcell.KeyRune, '<', 0), "Needs attention,In progress,Pending,Done,Cancelled"},
		{"left boundary", tcell.NewEventKey(tcell.KeyRune, '<', 0), "Needs attention,In progress,Pending,Done,Cancelled"},
		{"Ctrl+right", tcell.NewEventKey(tcell.KeyRight, 0, tcell.ModCtrl), "Needs attention,Pending,In progress,Done,Cancelled"},
		{"Ctrl+right again", tcell.NewEventKey(tcell.KeyRight, 0, tcell.ModCtrl), "Needs attention,Pending,Done,In progress,Cancelled"},
	} {
		b.key(move.event)
		if order := strings.Join(b.laneOrder, ","); order != move.order {
			t.Fatalf("%s: order=%s, want=%s", move.name, order, move.order)
		}
		if lane := b.laneOrder[b.focus]; lane != "In progress" || !b.panes[b.focus].HasFocus() {
			t.Fatalf("%s: focus moved to %s", move.name, lane)
		}
		for i, lane := range b.laneOrder {
			if key := b.panes[i].Selected(); key != selected[lane] {
				t.Fatalf("%s: %s selection=%s, want=%s", move.name, lane, key, selected[lane])
			}
		}
	}
	// A later refresh and view round-trip must retain the moved lane as well.
	b.apply(boardResult{frame: syntheticBoard(8)})
	b.setLayout("graph")
	b.setLayout("lanes")
	if lane := b.laneOrder[b.focus]; lane != "In progress" || !b.panes[b.focus].HasFocus() {
		t.Fatalf("focus lost after refresh and view round-trip: %s", lane)
	}
}
