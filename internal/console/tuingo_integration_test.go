package console

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/tuingo"
)

func TestBoardStatusUsesTheSelectedAuthorityRevision(t *testing.T) {
	f := syntheticBoard(3)
	f.view.Stores[1].Revision = 19
	b := newCardBoard(f, nil)
	b.panes[0].Select(rowKey(f.view.Tasks[3]))
	b.updateStatus()
	status := b.Status.GetText(true)
	if !strings.Contains(status, "revision 19") || strings.Contains(status, "revision 7") {
		t.Fatalf("status mixed source revisions: %s", status)
	}
}

func TestTuingoDetailsDismissAndAnchoredDialogs(t *testing.T) {
	f := syntheticBoard(5)
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	h.key(t, tcell.KeyEnter, 0)
	o := h.rune(t, 'q')
	if o.mode != "" {
		t.Fatal("q did not dismiss details")
	}
	for _, key := range []rune{'f', 'p', '?', '/'} {
		h.rune(t, key)
		checked := make(chan bool, 1)
		h.b.app.QueueUpdateDraw(func() {
			x, y, w, height := h.b.overlay.GetRect()
			checked <- x >= 0 && y >= 0 && w <= 110 && height < 38 && h.b.host.Modal()
		})
		if !<-checked {
			t.Fatalf("%c dialog filled the screen or lost modality", key)
		}
		h.key(t, tcell.KeyEscape, 0)
	}
	h.rune(t, 'f')
	o = h.rune(t, 'q')
	if o.mode != "filters" {
		t.Fatal("filter dialog intercepted board quit")
	}
	h.key(t, tcell.KeyEscape, 0)
	h.cancel()
	h.finish(t)
}

func TestTuingoLaneControlsAndGraphUsePrimitiveNavigation(t *testing.T) {
	f := syntheticBoard(30)
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	h.rune(t, 'v')
	checked := make(chan bool, 1)
	h.b.app.QueueUpdateDraw(func() {
		b := h.b
		b.focused, b.statesOn = false, false
		b.filterRows()
		for i, name := range b.laneOrder {
			if name == "In progress" {
				b.focus = i
			}
		}
		b.app.SetFocus(b.panes[b.focus])
		width := b.cardWidth
		b.extraKey(tcell.NewEventKey(tcell.KeyRune, '}', 0))
		checked <- b.columns["In progress"] == 2 && b.cardWidth == width
	})
	if !<-checked {
		t.Fatal("lane columns changed global card width")
	}
	h.next(t, func(boardObservation) bool { return true })
	h.rune(t, '>')
	h.b.app.QueueUpdateDraw(func() {
		b := h.b
		checked <- strings.Join(b.nativeRow.Order(), ",") == strings.Join(b.laneOrder[1:], ",") && b.laneOrder[0] == "Needs attention"
	})
	if !<-checked {
		t.Fatal("Aplec order diverged from LaneRow")
	}
	h.rune(t, 'v')
	h.b.app.QueueUpdateDraw(func() {
		_, ok := h.b.overlay.(*tuingo.TextBox)
		checked <- h.b.layout == "graph" && !ok && len(h.b.panes[0].Rects()) == len(f.view.Tasks)
	})
	if !<-checked {
		t.Fatal("graph lost rows")
	}
	h.key(t, tcell.KeyEnter, 0)
	h.key(t, tcell.KeyEscape, 0)
	h.cancel()
	h.finish(t)
}
