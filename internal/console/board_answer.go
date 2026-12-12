package console

import (
	"strings"

	"github.com/mnohe/aplec/internal/core"
)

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
		b.answerDrafts = make(map[string]answerDraft)
	}
	var restored *answerDraft
	if draft, ok := b.answerDrafts[draftKey]; ok {
		restored = &draft
	}
	back := func() { b.closeOverlay(); b.showDetailsFor(key) }
	cancel := func() {
		if !b.actionBusy {
			delete(b.answerDrafts, draftKey)
			back()
		}
	}
	var dialog *answerDialog
	submit := func() {
		if b.actionBusy {
			return
		}
		answer := dialog.answer()
		if strings.TrimSpace(answer) == "" {
			b.actionNotice = "Answer is empty; enter text before submitting"
			b.updateStatus()
			return
		}
		req.Action, req.Reason = "task.answer", answer
		req.Evidence = []core.Evidence{{Kind: "operator", Summary: answer}}
		b.applyOperatorRequest(key, row, req)
	}
	discuss := func() {
		if !b.actionBusy {
			b.answerDrafts[draftKey] = dialog.draft()
			back()
			b.openChat()
		}
	}
	dialog = newAnswerDialog("Answer "+task.ID, questionContent(task.WaitGate.Value), restored,
		func(draft answerDraft) { b.answerDrafts[draftKey] = draft }, submit, discuss, cancel)
	b.mode, b.detailKey, b.overlay = "answer", key, dialog
	b.openOverlay(dialog)
}
