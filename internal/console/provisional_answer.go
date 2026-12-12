package console

// PROVISIONAL UI: remove this composition when a Tuingo release supplies
// https://github.com/mnohe/tuingo/issues/33. The supervisor's 2026-12-12 rule
// permits missing generic functionality through this CR/provisional path;
// this is not an application-specific exception. Tuingo already owns the
// frame, dismissal/action chips, overflow and choice primitive. Interim child
// layout, focus, multiline editing and event routing below belong upstream.

import (
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/tuingo"
	"github.com/rivo/tview"
)

type answerDraft struct {
	text      string
	selection int
}

const (
	answerProse = iota
	answerChoices
	answerEditor
	answerSubmit
	answerDiscuss
)

type answerDialog struct {
	*tuingo.TextBox
	prose             *tview.TextView
	choices           *tuingo.Choice
	editor            *tview.TextArea
	options           []string
	parts             []int
	focus, selected   int
	title             string
	changed           func(answerDraft)
	submit, discuss   func()
	chipWidth         int
	folded, panelOpen bool
}

func newAnswerDialog(title string, content answerContent, restored *answerDraft, changed func(answerDraft), submit, discuss, cancel func()) *answerDialog {
	d := &answerDialog{title: title, options: content.options, changed: changed, submit: submit, discuss: discuss}
	d.TextBox = tuingo.NewTextBox(func(key rune) {
		switch key {
		case 's':
			submit()
		case 'd':
			discuss()
		}
	}, cancel)
	text := "[::b]" + tuingo.Literal(content.question) + "[::B]"
	if content.context != "" {
		text = tuingo.Literal(content.context) + "\n\n" + text
	}
	d.prose = tview.NewTextView().SetDynamicColors(true).SetWrap(true).SetWordWrap(true).SetScrollable(true).SetText(text)
	d.editor = tview.NewTextArea().SetPlaceholder("Type your answer…")
	d.editor.SetTextStyle(tcell.StyleDefault.Foreground(tview.Styles.PrimaryTextColor).Background(tview.Styles.ContrastBackgroundColor))
	d.editor.SetBackgroundColor(tview.Styles.ContrastBackgroundColor)
	d.selected = len(d.options)
	d.parts = []int{answerProse}
	if len(d.options) > 0 {
		d.selected = max(0, content.recommended)
		d.parts = append(d.parts, answerChoices)
	}
	d.parts = append(d.parts, answerEditor, answerSubmit, answerDiscuss)
	if restored != nil {
		d.editor.SetText(restored.text, true)
		if restored.selection >= 0 && restored.selection <= len(d.options) {
			d.selected = restored.selection
		}
	}
	if len(d.options) > 0 {
		d.choices = tuingo.NewChoice(func(key string) {
			index, _ := strconv.Atoi(key)
			d.choose(index)
			if index == len(d.options) {
				d.setPart(answerEditor)
			}
		}, func() {})
		options := make([]tuingo.Option, 0, len(d.options)+1)
		for i, option := range d.options {
			options = append(options, tuingo.Option{Key: strconv.Itoa(i), Label: strconv.Itoa(i+1) + " " + tuingo.Clean(option)})
		}
		options = append(options, tuingo.Option{Key: strconv.Itoa(len(d.options)), Label: "Or provide your own answer"})
		d.choices.Show("", options, strconv.Itoa(d.selected))
		d.choices.SetBorder(false).SetBorderPadding(0, 0, 0, 0).SetTitle("")
		d.choices.SetSelectedTextColor(tcell.ColorBlack).SetSelectedBackgroundColor(tcell.ColorWhite)
		d.choices.SetChangedFunc(func(index int, _, _ string, _ rune) {
			d.selected = index
			d.choices.Mark(strconv.Itoa(index))
			d.changed(d.draft())
		})
	}
	d.editor.SetChangedFunc(func() {
		d.choose(len(d.options))
	})
	// Render content during the frame's draw callback, then give TextBox only
	// its legend rows. Its action overflow panel is consequently drawn last,
	// above the editor rather than underneath it. A native content slot in
	// CR #33 replaces this provisional arrangement.
	const top, bottom, left, right = 1, 1, 2, 2
	d.SetBorderPadding(top, bottom, left, right)
	d.SetDrawFunc(func(screen tcell.Screen, x, y, w, h int) (int, int, int, int) {
		x, y = x+left+1, y+top+1
		w, h = max(0, w-left-right-2), max(0, h-top-bottom-2)
		bodyH := max(0, h-2)
		d.drawContent(screen, x, y, w, bodyH)
		_, _, outerW, _ := d.GetRect()
		d.folded = d.chipWidth > outerW-4
		return x, y + bodyH, w, min(2, h)
	})
	if d.selected == len(d.options) {
		d.setPart(answerEditor)
	} else {
		d.setPart(answerChoices)
	}
	return d
}

func (d *answerDialog) draft() answerDraft {
	return answerDraft{text: d.editor.GetText(), selection: d.selected}
}

func (d *answerDialog) answer() string {
	if d.selected < len(d.options) {
		return d.options[d.selected]
	}
	return d.editor.GetText()
}

func (d *answerDialog) choose(index int) {
	if d.choices != nil && d.choices.GetCurrentItem() != index {
		d.choices.SetCurrentItem(index)
		return
	}
	d.selected = index
	if d.choices != nil {
		d.choices.Mark(strconv.Itoa(index))
	}
	d.changed(d.draft())
}

func (d *answerDialog) setPart(part int) {
	d.focus = part
	d.panelOpen = false
	d.prose.Blur()
	d.editor.Blur()
	if d.choices != nil {
		d.choices.Blur()
	}
	switch part {
	case answerProse:
		d.prose.Focus(nil)
	case answerChoices:
		d.choices.Focus(nil)
	case answerEditor:
		d.editor.Focus(nil)
	}
	submitLabel, discussLabel := "Submit", "Discuss with agent"
	if part == answerSubmit {
		submitLabel += " ◀"
	} else if part == answerDiscuss {
		discussLabel += " ◀"
	}
	d.chipWidth = tuingo.Width("s "+submitLabel) + tuingo.Width("d "+discussLabel) + 6
	d.TextBox.Show(d.title, nil, []tuingo.Key{
		{Rune: 's', Label: submitLabel, Kind: tuingo.KeyCloses},
		{Rune: 'd', Label: discussLabel, Kind: tuingo.KeyCloses},
	}, "Tab: next | Ctrl+Enter: submit | Enter: newline in text")
}

func (d *answerDialog) Size(sw, sh int) (int, int) {
	w := min(100, max(1, sw*9/10))
	lines := len(tview.WordWrap(d.prose.GetText(false), max(1, w-6)))
	choices := 0
	if d.choices != nil {
		choices = min(8, len(d.options)+1) + 1
	}
	return w, min(sh, max(12, min(30, lines+choices+10)))
}

func (d *answerDialog) drawContent(screen tcell.Screen, x, y, w, h int) {
	d.prose.SetRect(x, y, 0, 0)
	d.editor.SetRect(x, y, 0, 0)
	if d.choices != nil {
		d.choices.SetRect(x, y, 0, 0)
	}
	if w <= 0 || h <= 0 {
		return
	}
	reserved := 2 // One question line and its separation from the editor.
	if d.choices != nil {
		reserved = 4 // Also keep an option and separation from its neighbours.
	}
	editorH := min(3, max(1, h-reserved))
	choicesH, gaps := 0, min(1, max(0, h-editorH-1))
	if d.choices != nil {
		proseLines := len(tview.WordWrap(d.prose.GetText(false), w))
		proseMin := min(proseLines, max(1, (h-editorH-2)/2))
		choicesH = min(len(d.options)+1, max(0, h-editorH-2-proseMin))
		gaps = min(2, max(0, h-editorH-choicesH-1))
	}
	proseH := max(0, h-editorH-choicesH-gaps)
	d.prose.SetRect(x, y, w, proseH)
	d.prose.Draw(screen)
	y += proseH
	if gaps > 0 {
		y++
	}
	if d.choices != nil {
		d.choices.SetRect(x, y, w, choicesH)
		d.choices.Draw(screen)
		y += choicesH
		if gaps > 1 {
			y++
		}
	}
	d.editor.SetRect(x, y, w, editorH)
	d.editor.Draw(screen)
}

func (d *answerDialog) Focus(delegate func(tview.Primitive)) {
	d.TextBox.Box.Focus(delegate)
	switch d.focus {
	case answerProse:
		d.prose.Focus(nil)
	case answerChoices:
		d.choices.Focus(nil)
	case answerEditor:
		d.editor.Focus(nil)
	}
}

func (d *answerDialog) Blur() {
	d.TextBox.Box.Blur()
	d.prose.Blur()
	d.editor.Blur()
	if d.choices != nil {
		d.choices.Blur()
	}
}

func (d *answerDialog) InputHandler() func(*tcell.EventKey, func(tview.Primitive)) {
	return func(event *tcell.EventKey, setFocus func(tview.Primitive)) {
		if event.Key() == tcell.KeyEnter && event.Modifiers()&tcell.ModCtrl != 0 {
			d.submit()
			return
		}
		if d.panelOpen {
			if event.Key() == tcell.KeyEsc || strings.ContainsRune("sdq", event.Rune()) {
				d.panelOpen = false
			}
			d.TextBox.InputHandler()(event, setFocus)
			return
		}
		switch {
		case event.Key() == tcell.KeyEsc:
			d.TextBox.InputHandler()(event, setFocus)
			return
		case event.Key() == tcell.KeyTAB || event.Key() == tcell.KeyBacktab:
			step := 1
			if event.Key() == tcell.KeyBacktab {
				step = -1
			}
			for i, part := range d.parts {
				if part == d.focus {
					d.setPart(d.parts[(i+step+len(d.parts))%len(d.parts)])
					break
				}
			}
			return
		case d.focus == answerEditor:
			d.editor.InputHandler()(event, setFocus)
			return
		case event.Key() == tcell.KeyRune && strings.ContainsRune("sdq+", event.Rune()):
			d.panelOpen = event.Rune() == '+' && d.folded
			d.TextBox.InputHandler()(event, setFocus)
			return
		case event.Key() == tcell.KeyRune && event.Rune() >= '1' && event.Rune() <= '9' && int(event.Rune()-'1') < len(d.options):
			d.choose(int(event.Rune() - '1'))
			d.setPart(answerChoices)
			return
		case event.Key() == tcell.KeyEnter && d.focus == answerSubmit:
			d.submit()
			return
		case event.Key() == tcell.KeyEnter && d.focus == answerDiscuss:
			d.discuss()
			return
		case event.Key() == tcell.KeyEnter && d.focus == answerChoices:
			if d.selected == len(d.options) {
				d.setPart(answerEditor)
			} else {
				d.setPart(answerSubmit)
			}
			return
		}
		switch d.focus {
		case answerProse:
			d.prose.InputHandler()(event, setFocus)
		case answerChoices:
			d.choices.InputHandler()(event, setFocus)
		default:
			d.TextBox.InputHandler()(event, setFocus)
		}
	}
}

func (d *answerDialog) PasteHandler() func(string, func(tview.Primitive)) {
	return func(text string, setFocus func(tview.Primitive)) {
		d.setPart(answerEditor)
		d.editor.PasteHandler()(text, setFocus)
	}
}

func (d *answerDialog) MouseHandler() func(tview.MouseAction, *tcell.EventMouse, func(tview.Primitive)) (bool, tview.Primitive) {
	return func(action tview.MouseAction, event *tcell.EventMouse, setFocus func(tview.Primitive)) (bool, tview.Primitive) {
		x, y := event.Position()
		bx, by, bw, bh := d.GetRect()
		moreWidth := tuingo.Width("+ More…") + 3
		more := d.folded && bw-4 >= moreWidth && y == by+bh-1 && x >= bx+bw-1-moreWidth && x < bx+bw-2
		if d.panelOpen || more {
			wasOpen := d.panelOpen
			consumed, capture := d.TextBox.MouseHandler()(action, event, func(tview.Primitive) { setFocus(d) })
			if action == tview.MouseLeftClick {
				d.panelOpen = !wasOpen && more
			}
			return consumed, capture
		}
		for _, part := range []struct {
			id   int
			view tview.Primitive
		}{{answerEditor, d.editor}, {answerProse, d.prose}, {answerChoices, d.choices}} {
			if part.id == answerChoices && d.choices == nil {
				continue
			}
			px, py, pw, ph := part.view.GetRect()
			if x >= px && x < px+pw && y >= py && y < py+ph {
				return part.view.MouseHandler()(action, event, func(tview.Primitive) {
					setFocus(d)
					d.setPart(part.id)
				})
			}
		}
		return d.TextBox.MouseHandler()(action, event, func(tview.Primitive) { setFocus(d) })
	}
}
