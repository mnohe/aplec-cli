package console

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/aplec/internal/core"
	"github.com/rivo/tview"
)

func answerBoardFixture(t *testing.T, question string) (string, core.Task, boardFrame, func() (boardFrame, error)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store")
	store(t, path, "Question collector test")
	s, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	task := snap.Tasks["DEMO-000001"]
	task.Scope = "Keep the implementation unchanged until the next session."
	task.AcceptanceCriteria = []string{"Human answer recorded"}
	for i, req := range []core.Request{
		{Action: "task.update", TaskID: task.ID, Task: &task, ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit},
		{Action: "task.planned", TaskID: task.ID},
		{Action: "queue.add", TaskID: task.ID},
		{Action: "task.wait", TaskID: task.ID, WaitGate: &core.WaitGate{ID: "question-1", Kind: "question", Value: question}},
	} {
		req.ExecutionKey = "operator"
		req.OperationID = "answer-fixture-" + string(rune('a'+i))
		if req.Action == "task.wait" {
			req.WaitGate.ID = req.OperationID
		}
		if _, err = s.Apply(req); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()
	load := func() (boardFrame, error) { return readBoardFrame([]string{path}, Filters{}) }
	f, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if len(f.view.Tasks) != 1 || f.view.Tasks[0].WaitGate == nil || f.view.Tasks[0].WaitGate.Kind != "question" {
		t.Fatalf("question fixture did not retain its exact gate: %+v", f.view.Tasks)
	}

	return path, task, f, load
}

func openAnswerBoard(t *testing.T) (*boardHarness, string, core.Task) {
	t.Helper()
	path, task, f, load := answerBoardFixture(t, "Choose A (change behavior) or B (retain behavior).")
	h := startBoard(t, f, load, time.Hour)
	// Direct answering must not depend on any usable agent configuration.
	h.b.app.QueueUpdateDraw(func() { h.b.tools = BoardTools{} })
	h.key(t, tcell.KeyEnter, 0)
	if o := h.rune(t, 'a'); o.mode != "answer" || !strings.Contains(o.screen, "Choose A") {
		t.Fatalf("answer dialog missing question: %s", o.screen)
	}
	return h, path, task
}

func pasteBoardAnswer(t *testing.T, h *boardHarness, text string) {
	t.Helper()
	h.b.app.QueueUpdateDraw(func() {
		h.b.overlay.PasteHandler()(text, func(p tview.Primitive) { h.b.app.SetFocus(p) })
	})
}

func TestBoardAnswerEditorSubmitsArbitraryMultilineText(t *testing.T) {
	h, path, task := openAnswerBoard(t)
	pasteBoardAnswer(t, h, "  Neither option [red] — keep {{model}} literally.")
	h.key(t, tcell.KeyEnter, 0)
	h.rune(t, 'r') // Must reach the editor, not trigger board refresh.
	h.rune(t, 'q') // Must not quit the board.
	pasteBoardAnswer(t, h, "  ")
	answer := "  Neither option [red] — keep {{model}} literally.\nrq  "
	h.key(t, tcell.KeyTAB, 0) // Editor -> Submit.
	h.key(t, tcell.KeyEnter, 0)
	h.nextWithin(t, time.Minute, func(o boardObservation) bool {
		return strings.Contains(o.screen, "task.answer recorded") && o.mode != "answer"
	})
	snap, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	got := snap.Tasks[task.ID]
	if got.WaitGate != nil || got.State != "ready" || got.Scope != task.Scope {
		t.Fatalf("incorrect answer transition: %+v", got)
	}
	last := got.History[len(got.History)-1]
	if last.Reason != answer || !strings.Contains(got.Notes, answer) {
		t.Fatalf("answer changed: %q, want %q", last.Reason, answer)
	}
	h.b.app.QueueUpdateDraw(func() {
		if len(h.b.answerDrafts) != 0 {
			t.Error("successful answer retained its draft")
		}
	})
}

func TestBoardAnswerBlankAndCancelDoNotMutate(t *testing.T) {
	h, path, _ := openAnswerBoard(t)
	before, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	pasteBoardAnswer(t, h, " \n  ")
	h.key(t, tcell.KeyTAB, 0)
	if o := h.key(t, tcell.KeyEnter, 0); o.mode != "answer" || !strings.Contains(o.screen, "Answer is empty") {
		t.Fatalf("blank answer was not rejected: %s", o.screen)
	}
	h.key(t, tcell.KeyEsc, 0)
	h.rune(t, 'a')
	h.b.app.QueueUpdateDraw(func() {
		if got := h.b.overlay.(*answerDialog).editor.GetText(); got != "" {
			t.Errorf("cancel retained %q", got)
		}
	})
	after, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if before.AuthorityCommit != after.AuthorityCommit {
		t.Fatal("blank/cancel changed the store")
	}
}

func TestBoardAnswerDiscussionPreservesQualifiedDraft(t *testing.T) {
	h, path, _ := openAnswerBoard(t)
	before, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	pasteBoardAnswer(t, h, "My own answer\nwith a qualification")
	// Editor -> Submit -> Discuss; Escape is the pane's cancellation action.
	for i := 0; i < 2; i++ {
		h.key(t, tcell.KeyTAB, 0)
	}
	if o := h.key(t, tcell.KeyEnter, 0); o.mode != "chats" {
		t.Fatalf("discussion did not offer chat: %s", o.screen)
	}
	h.key(t, tcell.KeyEsc, 0)
	h.rune(t, 'a')
	h.b.app.QueueUpdateDraw(func() {
		if got := h.b.overlay.(*answerDialog).editor.GetText(); got != "My own answer\nwith a qualification" {
			t.Errorf("discussion lost draft: %q", got)
		}
		// A replacement question cannot inherit the original question's draft.
		key := h.b.detailKey
		r, snap, task, e := h.b.frame.selectedTask(key)
		if e != nil {
			t.Fatal(e)
		}
		gate := *task.WaitGate
		gate.ID = "replacement-question"
		task.WaitGate = &gate
		h.b.showAnswer(key, r, task, core.Request{TaskID: task.ID, GateID: gate.ID, ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit})
		if got := h.b.overlay.(*answerDialog).editor.GetText(); got != "" {
			t.Errorf("replacement inherited %q", got)
		}
	})
	after, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if before.AuthorityCommit != after.AuthorityCommit {
		t.Fatal("discussion answered the question")
	}
}

func TestBoardAnswerStaleSubmissionKeepsEditorAndDraft(t *testing.T) {
	h, path, task := openAnswerBoard(t)
	pasteBoardAnswer(t, h, "An answer worth keeping")
	s, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Apply(core.Request{Action: "task.note", TaskID: task.ID, Reason: "Concurrent edit", OperationID: "concurrent-note"})
	_ = s.Close()
	if err != nil {
		t.Fatal(err)
	}
	h.key(t, tcell.KeyTAB, 0)
	h.key(t, tcell.KeyEnter, 0)
	h.nextWithin(t, time.Minute, func(o boardObservation) bool { return strings.Contains(o.screen, "Action failed") })
	h.b.app.QueueUpdateDraw(func() {
		if h.b.mode != "answer" || h.b.overlay.(*answerDialog).editor.GetText() != "An answer worth keeping" {
			t.Error("stale submission discarded the editor")
		}
	})
	snap, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Tasks[task.ID].WaitGate == nil {
		t.Fatal("stale submission answered the question")
	}
}

func TestBoardAnswerNumberedSelectionSubmitsOnlyExplicitly(t *testing.T) {
	path, task, frame, load := answerBoardFixture(t, answerExample)
	h := startBoard(t, frame, load, time.Hour)
	h.b.app.QueueUpdateDraw(func() { h.b.tools = BoardTools{} })
	h.key(t, tcell.KeyEnter, 0)
	if o := h.rune(t, 'a'); o.mode != "answer" || !strings.Contains(o.screen, "Or provide your own answer") {
		t.Fatalf("numbered answer pane missing: %s", o.screen)
	}
	h.rune(t, '3')
	snap, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Tasks[task.ID].WaitGate == nil {
		t.Fatal("selecting an alternative answered without Submit")
	}
	h.b.app.QueueEvent(tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModCtrl))
	h.nextWithin(t, time.Minute, func(o boardObservation) bool {
		return strings.Contains(o.screen, "task.answer recorded") && o.mode != "answer"
	})
	snap, err = core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	got := snap.Tasks[task.ID]
	if got.WaitGate != nil || got.History[len(got.History)-1].Reason != "Investigate further" || !strings.Contains(got.Notes, answerExample) {
		t.Fatalf("numbered answer lost exact gate/question binding: %+v", got)
	}
}
