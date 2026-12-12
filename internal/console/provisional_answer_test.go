package console

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

const answerExample = "The existing configuration works.\n\nHow should the agent continue?\n1 Keep the configuration\n2 Update it (recommended)\n3 Investigate further"

func answerScreen(t *testing.T, d *answerDialog, width, height int) tcell.SimulationScreen {
	t.Helper()
	s := tcell.NewSimulationScreen("UTF-8")
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Fini)
	s.SetSize(width, height)
	w, h := d.Size(width, height)
	d.SetRect((width-w)/2, (height-h)/2, w, h)
	d.Draw(s)
	return s
}

func screenText(s tcell.Screen) string {
	w, h := s.Size()
	var text strings.Builder
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			cell, _, _ := s.Get(x, y)
			if cell == "" {
				cell = " "
			}
			text.WriteString(cell)
		}
		text.WriteByte('\n')
	}
	return text.String()
}

func TestAnswerPaneUsesTuingoChromeAndExplicitSelection(t *testing.T) {
	var submitted string
	var draft answerDraft
	var d *answerDialog
	d = newAnswerDialog("Answer TASK-123", questionContent(answerExample), nil,
		func(value answerDraft) { draft = value }, func() { submitted = d.answer() }, func() {}, func() {})
	s := answerScreen(t, d, 110, 38)
	x, y, _, h := d.GetRect()
	rows := strings.Split(screenText(s), "\n")
	if !strings.HasPrefix(strings.TrimSpace(rows[y]), "╭") && !strings.HasPrefix(strings.TrimSpace(rows[y]), "┌") {
		t.Fatalf("missing frame: %s", screenText(s))
	}
	titleAt := strings.Index(rows[y], "Answer TASK-123")
	if titleAt < 0 || utf8.RuneCountInString(rows[y][:titleAt]) > x+3 || !strings.Contains(rows[y], "esc ✕") {
		t.Fatalf("title/close chip are not on the top border: %q", rows[y])
	}
	if !strings.Contains(rows[y+h-1], "s Submit") || !strings.Contains(rows[y+h-1], "d Discuss with agent") {
		t.Fatalf("actions are not on bottom border: %q", rows[y+h-1])
	}
	if _, _, _, eh := d.editor.GetRect(); eh != 3 {
		t.Fatalf("editor height = %d, want 3", eh)
	}
	if !strings.Contains(screenText(s), "Or provide your own answer") {
		t.Fatal("custom answer choice was unnecessarily hidden")
	}
	assertWeight := func(text string, bold bool) {
		t.Helper()
		for row, line := range rows {
			if column := strings.Index(line, text); column >= 0 {
				_, style, _ := s.Get(utf8.RuneCountInString(line[:column]), row)
				_, _, attrs := style.Decompose()
				if (attrs&tcell.AttrBold != 0) != bold {
					t.Errorf("%q bold = %t, want %t", text, attrs&tcell.AttrBold != 0, bold)
				}
				return
			}
		}
		t.Errorf("missing text %q: %s", text, screenText(s))
	}
	assertWeight("The existing configuration works.", false)
	assertWeight("How should the agent continue?", true)
	if d.answer() != "Update it (recommended)" || submitted != "" {
		t.Fatal("recommended selection submitted or was not selected")
	}
	input := d.InputHandler()
	input(tcell.NewEventKey(tcell.KeyRune, '1', 0), func(tview.Primitive) {})
	if submitted != "" || d.answer() != "Keep the configuration" || draft.selection != 0 {
		t.Fatal("numeric selection did not remain an unsubmitted choice")
	}
	input(tcell.NewEventKey(tcell.KeyDown, 0, 0), func(tview.Primitive) {})
	if d.answer() != "Update it (recommended)" || submitted != "" {
		t.Fatal("arrow selection submitted or failed")
	}
	input(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModCtrl), func(tview.Primitive) {})
	if submitted != "Update it (recommended)" {
		t.Fatalf("explicit submit recorded %q", submitted)
	}
}

func TestAnswerPaneCustomInputAndSelectionDraftRoundTrip(t *testing.T) {
	var saved answerDraft
	d := newAnswerDialog("Answer", questionContent(answerExample), nil, func(value answerDraft) { saved = value }, func() {}, func() {}, func() {})
	answerScreen(t, d, 110, 38)
	d.PasteHandler()("  [red] {{model}}\n", func(tview.Primitive) {})
	for _, key := range "1sdqr+" {
		d.InputHandler()(tcell.NewEventKey(tcell.KeyRune, key, 0), func(tview.Primitive) {})
	}
	want := "  [red] {{model}}\n1sdqr+"
	if d.answer() != want || saved.text != want || saved.selection != 3 {
		t.Fatalf("editor intercepted or changed literal answer: %+v", saved)
	}
	d.setPart(answerChoices)
	d.InputHandler()(tcell.NewEventKey(tcell.KeyRune, '3', 0), func(tview.Primitive) {})
	restored := newAnswerDialog("Answer", questionContent(answerExample), &saved, func(answerDraft) {}, func() {}, func() {}, func() {})
	if restored.answer() != "Investigate further" || restored.editor.GetText() != want || restored.selected != 2 {
		t.Fatalf("restoration lost selection or custom draft: %+v", restored.draft())
	}
	restored.choose(3)
	if restored.answer() != want {
		t.Fatal("selecting custom answer lost its text")
	}
}

func TestAnswerPaneMouseChipsAndNarrowScrolling(t *testing.T) {
	for _, action := range []string{"s Submit", "d Discuss", "esc ✕"} {
		t.Run(action, func(t *testing.T) {
			got := ""
			d := newAnswerDialog("Answer", questionContent(answerExample), nil, func(answerDraft) {},
				func() { got = "s Submit" }, func() { got = "d Discuss" }, func() { got = "esc ✕" })
			s := answerScreen(t, d, 110, 38)
			for y, line := range strings.Split(screenText(s), "\n") {
				if x := strings.Index(line, action); x >= 0 {
					d.MouseHandler()(tview.MouseLeftClick, tcell.NewEventMouse(utf8.RuneCountInString(line[:x]), y, tcell.Button1, 0), func(tview.Primitive) {})
					break
				}
			}
			if got != action {
				t.Fatalf("chip %q invoked %q", action, got)
			}
		})
	}
	text := strings.Repeat("Long context that must remain scrollable.\n", 30) + "\nWhich option?\n"
	for i := 1; i <= 12; i++ {
		text += fmt.Sprintf("%d Alternative %d\n", i, i)
	}
	d := newAnswerDialog("Answer", questionContent(text), nil, func(answerDraft) {}, func() {}, func() {}, func() {})
	for _, size := range [][2]int{{110, 38}, {40, 20}, {24, 12}, {12, 6}, {110, 38}} {
		s := answerScreen(t, d, size[0], size[1])
		d.setPart(answerChoices)
		d.choose(0)
		for i := 0; i < 11; i++ {
			d.InputHandler()(tcell.NewEventKey(tcell.KeyDown, 0, 0), func(tview.Primitive) {})
		}
		d.Draw(s)
		if d.answer() != "Alternative 12" {
			t.Fatalf("resizing or navigation lost alternative 12: %q", d.answer())
		}
		x, y, w, h := d.GetRect()
		if x < 0 || y < 0 || x+w > size[0] || y+h > size[1] {
			t.Fatalf("pane escaped %v: %d,%d %dx%d", size, x, y, w, h)
		}
		if size[1] >= 20 {
			d.setPart(answerProse)
			d.InputHandler()(tcell.NewEventKey(tcell.KeyEnd, 0, 0), func(tview.Primitive) {})
			d.Draw(s)
			if row, _ := d.prose.GetScrollOffset(); row == 0 {
				t.Fatal("long question cannot be scrolled")
			}
		}
	}
}

func TestAnswerPaneOverflowPanelStaysAboveEditorAndHandlesMouse(t *testing.T) {
	discussed, cancelled := false, false
	d := newAnswerDialog("Answer", questionContent(answerExample), nil, func(answerDraft) {}, func() {},
		func() { discussed = true }, func() { cancelled = true })
	s := answerScreen(t, d, 40, 24)
	if !strings.Contains(screenText(s), "+ More…") {
		t.Fatal("narrow pane did not fold its actions")
	}
	input := d.InputHandler()
	input(tcell.NewEventKey(tcell.KeyRune, '+', 0), func(tview.Primitive) {})
	d.Draw(s)
	if !strings.Contains(screenText(s), "d Discuss with agent") {
		t.Fatalf("editor covered the overflow panel: %s", screenText(s))
	}
	input(tcell.NewEventKey(tcell.KeyEsc, 0, 0), func(tview.Primitive) {})
	if cancelled || d.panelOpen {
		t.Fatal("Escape cancelled the pane instead of closing its menu")
	}
	d.Draw(s)
	clickText := func(text string) {
		t.Helper()
		for y, line := range strings.Split(screenText(s), "\n") {
			if x := strings.Index(line, text); x >= 0 {
				d.MouseHandler()(tview.MouseLeftClick, tcell.NewEventMouse(utf8.RuneCountInString(line[:x]), y, tcell.Button1, 0), func(tview.Primitive) { d.Focus(nil) })
				return
			}
		}
		t.Fatalf("cannot find %q: %s", text, screenText(s))
	}
	clickText("+ More…")
	d.Draw(s)
	clickText("d Discuss with agent")
	if !discussed || cancelled {
		t.Fatal("overflow action did not reach its callback")
	}
}
