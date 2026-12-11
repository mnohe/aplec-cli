package console

import (
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/aplec/internal/core"
	"github.com/rivo/tview"
)

// answerDialog keeps the question and editor in one modal. Tab traverses the
// scrollable question, editor and buttons; typing never invokes board shortcuts.
type answerDialog struct {
	*tview.Flex
	editor *tview.TextArea
}

func (d *answerDialog) Size(width, height int) (int, int) {
	return min(100, width), min(30, height)
}

func (b *cardBoard) answerQuestion() {
	key := b.detailKey
	r, snap, task, err := b.frame.selectedTask(key)
	if err != nil || task.WaitGate == nil || task.WaitGate.Kind != "question" {
		return
	}
	req := core.Request{TaskID: task.ID, GateID: task.WaitGate.ID,
		ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit}
	b.showAnswer(key, r, task, req)
}

func (b *cardBoard) showAnswer(key string, row Row, task core.Task, req core.Request) {
	if task.WaitGate == nil || task.WaitGate.Kind != "question" {
		return
	}
	draftKey := tuple(key, task.WaitGate.ID)
	if b.answerDrafts == nil {
		b.answerDrafts = make(map[string]string)
	}
	question := tview.NewTextView().SetText(task.WaitGate.Value).SetWrap(true).SetScrollable(true)
	question.SetBorder(true).SetTitle(" Question ")
	editor := tview.NewTextArea().SetText(b.answerDrafts[draftKey], true)
	editor.SetBorder(true).SetTitle(" Answer | Enter: newline ")
	editor.SetChangedFunc(func() { b.answerDrafts[draftKey] = editor.GetText() })
	submit := tview.NewButton("Submit")
	cancel := tview.NewButton("Cancel")
	discuss := tview.NewButton("Discuss with agent")
	back := func() { b.closeOverlay(); b.showDetailsFor(key) }
	cancel.SetSelectedFunc(func() {
		if b.actionBusy {
			return
		}
		delete(b.answerDrafts, draftKey)
		back()
	})
	submit.SetSelectedFunc(func() {
		if b.actionBusy {
			return
		}
		answer := editor.GetText()
		if strings.TrimSpace(answer) == "" {
			b.actionNotice = "Answer is empty; enter text before submitting"
			b.updateStatus()
			return
		}
		req.Action, req.Reason = "task.answer", answer
		req.Evidence = []core.Evidence{{Kind: "operator", Summary: answer}}
		b.applyOperatorRequest(key, row, req)
	})
	discuss.SetSelectedFunc(func() {
		if b.actionBusy {
			return
		}
		b.answerDrafts[draftKey] = editor.GetText()
		back()
		b.openChat()
	})
	buttons := tview.NewFlex().AddItem(submit, 0, 1, false).
		AddItem(cancel, 0, 1, false).AddItem(discuss, 0, 2, false)
	hint := tview.NewTextView().SetText("Tab: next | Shift-Tab: previous | Esc: cancel").SetTextAlign(tview.AlignCenter)
	d := &answerDialog{Flex: tview.NewFlex().SetDirection(tview.FlexRow), editor: editor}
	d.AddItem(question, 0, 1, false).AddItem(editor, 0, 2, true).
		AddItem(buttons, 1, 0, false).AddItem(hint, 1, 0, false)
	d.SetBorder(true).SetTitle(" Answer " + task.ID + " ")
	controls := []tview.Primitive{question, editor, submit, cancel, discuss}
	d.SetInputCapture(func(event *tcell.EventKey) *tcell.EventKey {
		switch event.Key() {
		case tcell.KeyEsc:
			if b.actionBusy {
				return nil
			}
			delete(b.answerDrafts, draftKey)
			back()
			return nil
		case tcell.KeyTAB, tcell.KeyBacktab:
			current := 1
			for i, control := range controls {
				if control.HasFocus() {
					current = i
					break
				}
			}
			step := 1
			if event.Key() == tcell.KeyBacktab {
				step = -1
			}
			b.app.SetFocus(controls[(current+step+len(controls))%len(controls)])
			return nil
		}
		return event
	})
	b.mode, b.detailKey, b.overlay = "answer", key, d
	b.openOverlay(d)
}
