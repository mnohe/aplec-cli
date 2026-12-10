package console

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/tuingo"
)

func TestControlFFindsAndOpensTaskWithoutChangingFilters(t *testing.T) {
	for _, event := range []*tcell.EventKey{
		tcell.NewEventKey(tcell.KeyCtrlF, 'f', tcell.ModCtrl),
		tcell.NewEventKey(tcell.KeyRune, 'f', tcell.ModCtrl),
	} {
		f := syntheticBoard(5)
		h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
		h.b.app.QueueEvent(event)
		h.next(t, func(o boardObservation) bool { return o.mode == "find" })
		for _, r := range "DEMO-000002" {
			h.rune(t, r)
		}
		o := h.key(t, tcell.KeyEnter, 0)
		if o.mode != "details" || !strings.Contains(o.detail, "DEMO-000002") || o.query != "" {
			t.Fatalf("find filtered board instead of opening details: %+v", o)
		}
		h.key(t, tcell.KeyEscape, 0)
		o = h.rune(t, 'f')
		if o.mode != "filters" {
			t.Fatalf("plain f no longer filters: %s", o.mode)
		}
		h.cancel()
		h.finish(t)
	}
}

func TestDetailsCenteredStyledAndLogsStayOutsideBoard(t *testing.T) {
	f := syntheticBoard(5)
	row := f.view.Tasks[0]
	snap := f.snapshots[tuple(row.StorePath, row.StoreID)]
	task := snap.Tasks[row.TaskID]
	task.Scope = "== Behavior\nA *bold* word and `code`.\n- [x] checked\n[red] literal\n\x1b[2J"
	task.History = []core.Event{{At: "2026-12-03", Action: "task.note", ExecutionKey: "author", Reason: strings.Repeat("wrapped comment ", 20)}}
	snap.Tasks[row.TaskID] = task
	f.snapshots[tuple(row.StorePath, row.StoreID)] = snap
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	o := h.key(t, tcell.KeyEnter, 0)
	if !strings.Contains(o.screen, "Behavior") || !strings.Contains(o.screen, "☑") {
		t.Fatal("styled scope missing")
	}
	if path := os.Getenv("APLEC_BOARD_EVIDENCE_DIR"); path != "" {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "details.txt"), []byte(o.screen), 0600); err != nil {
			t.Fatal(err)
		}
		cells := make(chan []map[string]any, 1)
		h.b.app.QueueUpdateDraw(func() {
			var all []map[string]any
			for y := 0; y < o.height; y++ {
				for x := 0; x < o.width; x++ {
					r, comb, style, _ := h.screen.GetContent(x, y)
					fg, bg, attrs := style.Decompose()
					all = append(all, map[string]any{"x": x, "y": y, "text": string(append([]rune{r}, comb...)), "fg": fg.Hex(), "bg": bg.Hex(), "bold": attrs&tcell.AttrBold != 0, "underline": attrs&tcell.AttrUnderline != 0, "italic": attrs&tcell.AttrItalic != 0})
				}
			}
			cells <- all
		})
		raw, err := json.Marshal(<-cells)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(path, "details-cells.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	checked := make(chan bool, 1)
	h.b.app.QueueUpdateDraw(func() {
		v := h.b.overlay.(*tuingo.TextBox)
		x, y, w, height := v.GetRect()
		text := v.GetText(false)
		checked <- x > 0 && y > 0 && w < 110 && height < 38 && strings.Contains(text, "[::bu]") && strings.Contains(text, "[::b]bold") && !strings.Contains(text, "\x1b")
	})
	if !<-checked {
		t.Fatal("details unstyled or full screen")
	}
	h.b.app.QueueEvent(tcell.NewEventKey(tcell.KeyEscape, 0, 0))
	h.next(t, func(o boardObservation) bool { return o.mode == "" })
	checkedLogs := make(chan bool, 1)
	h.b.app.QueueUpdateDraw(func() {
		h.b.key(tcell.NewEventKey(tcell.KeyRune, 'L', 0))
		checkedLogs <- h.b.mode == ""
	})
	if !<-checkedLogs {
		t.Fatal("board opened logs")
	}
	h.cancel()
	h.finish(t)
}
