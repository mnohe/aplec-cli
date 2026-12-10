package console

import (
	"context"
	"errors"
	"fmt"
	"github.com/mnohe/aplec/internal/core"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/tuingo"
	"github.com/rivo/tview"
)

type boardObservation struct {
	mode, project, query, detail, screen string
	selected                             [3]string
	counts                               [3]int
	focus, scroll, width, height         int
	err                                  bool
}

func renderTestBlocks(blocks []tuingo.Block, width int) string {
	var lines []string
	for _, block := range blocks {
		lines = append(lines, block.Render(width)...)
	}
	return strings.Join(lines, "\n")
}

func (f boardFrame) detail(key string) (string, bool) {
	blocks, ok := f.detailBlocks(key)
	return renderTestBlocks(blocks, 100), ok
}

type boardHarness struct {
	b       *cardBoard
	screen  tcell.SimulationScreen
	draws   chan boardObservation
	done    chan error
	cancel  context.CancelFunc
	stopped bool
}

func startBoard(t *testing.T, f boardFrame, load func() (boardFrame, error), interval time.Duration) *boardHarness {
	t.Helper()
	b := newCardBoard(f, load)
	s := tcell.NewSimulationScreen("UTF-8")
	b.app.SetScreen(s)
	s.SetSize(110, 38)
	h := &boardHarness{b: b, screen: s, draws: make(chan boardObservation, 128), done: make(chan error, 1)}
	b.app.SetAfterDrawFunc(func(s tcell.Screen) {
		o := boardObservation{mode: b.mode, project: b.project, query: b.query, focus: b.focus, err: b.lastError != nil}
		for i, p := range b.panes {
			if i >= len(o.selected) {
				break
			} // Legacy observations cover the compact three-pane view.
			o.selected[i] = p.Selected()
			o.counts[i] = len(b.rows[i])
		}
		if v, ok := b.overlay.(*tview.TextView); ok {
			o.detail = v.GetText(false)
			o.scroll, _ = v.GetScrollOffset()
		}
		if v, ok := b.overlay.(*tuingo.TextBox); ok {
			o.detail = v.GetText(true)
			o.scroll, _ = v.GetScrollOffset()
		}
		o.width, o.height = s.Size()
		var text strings.Builder
		for y := 0; y < o.height; y++ {
			for x := 0; x < o.width; x++ {
				r, comb, _, _ := s.GetContent(x, y)
				text.WriteRune(r)
				for _, r := range comb {
					text.WriteRune(r)
				}
			}
			text.WriteByte('\n')
		}
		o.screen = text.String()
		select {
		case h.draws <- o:
		default:
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- b.run(ctx, interval) }()
	h.next(t, func(boardObservation) bool { return true }) // Real first-frame acknowledgement.
	t.Cleanup(func() {
		if !h.stopped {
			h.cancel()
			h.finish(t)
		}
	})
	return h
}

func (h *boardHarness) next(t *testing.T, match func(boardObservation) bool) boardObservation {
	t.Helper()
	return h.nextWithin(t, 5*time.Second, match)
}

func (h *boardHarness) nextWithin(t *testing.T, limit time.Duration, match func(boardObservation) bool) boardObservation {
	t.Helper()
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	for {
		select {
		case o := <-h.draws:
			if match(o) {
				return o
			}
		case err := <-h.done:
			h.stopped = true
			t.Fatalf("board exited before frame acknowledgement: %v", err)
		case <-deadline.C:
			t.Fatal("missing frame acknowledgement")
		}
	}
}
func (h *boardHarness) key(t *testing.T, key tcell.Key, r rune) boardObservation {
	t.Helper()
	// Drop earlier draw notifications on the application loop before enqueueing
	// this event. Otherwise a stale frame can acknowledge an unprocessed key.
	h.b.app.QueueUpdate(func() {
		for {
			select {
			case <-h.draws:
			default:
				h.b.app.QueueEvent(tcell.NewEventKey(key, r, 0))
				return
			}
		}
	})
	return h.next(t, func(boardObservation) bool { return true })
}
func (h *boardHarness) rune(t *testing.T, r rune) boardObservation { return h.key(t, tcell.KeyRune, r) }
func (h *boardHarness) finish(t *testing.T) {
	t.Helper()
	select {
	case err := <-h.done:
		h.stopped = true
		if err != nil {
			t.Errorf("board exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("board did not acknowledge shutdown")
	}
}

func syntheticBoard(n int) boardFrame {
	f := boardFrame{view: View{Stores: []StoreView{{Path: "/first", StoreID: "same", Revision: 7}, {Path: "/copy", StoreID: "same", Revision: 7}}}, snapshots: map[string]core.Snapshot{}}
	for _, path := range []string{"/first", "/copy"} {
		snap := core.Snapshot{StoreID: "same", Revision: 7, Tasks: map[string]core.Task{}}
		f.projects = append(f.projects, boardProject{tuple(path, "same", "DEMO"), path + " | same | DEMO"})
		for i := 0; i < n; i++ {
			state := "planning"
			if i == 1 {
				state = "ongoing"
			}
			if i == 2 {
				state = "done"
			}
			r := Row{StorePath: path, StoreID: "same", Project: "DEMO", TaskID: fmt.Sprintf("DEMO-%06d", i), Title: fmt.Sprintf("task %d", i), State: state, Status: state}
			f.view.Tasks = append(f.view.Tasks, r)
			task := core.Task{ID: r.TaskID, Project: r.Project, Title: r.Title, State: state}
			task.Scope, task.AcceptanceCriteria, task.SpecificationState = "Bounded fixture", []string{"Checked result"}, "planned"
			if state == "done" {
				task.Outcome = "done"
			}
			for j := 0; j < 100; j++ {
				task.Steps = append(task.Steps, "Scope line")
			}
			snap.Tasks[task.ID] = task
		}
		f.snapshots[tuple(path, "same")] = snap
	}
	return f
}

func TestBoardSimulationNavigationSearchProjectsDetailsAndResize(t *testing.T) {
	f := syntheticBoard(80)
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	first := rowKey(f.view.Tasks[0])
	o := h.rune(t, 'j')
	if o.selected[0] == first {
		t.Fatal("j did not move card")
	}
	for i := 0; i < 40; i++ {
		h.key(t, tcell.KeyDown, 0)
	}
	var offset int
	h.b.app.QueueUpdateDraw(func() { _, offset = h.b.panes[0].Offset() })
	h.next(t, func(boardObservation) bool { return true })
	if offset == 0 {
		t.Fatal("large card pane did not scroll")
	}
	o = h.key(t, tcell.KeyTAB, 0)
	if o.focus != 1 {
		t.Fatal("Tab focus")
	}
	o = h.key(t, tcell.KeyBacktab, 0)
	if o.focus != 0 {
		t.Fatal("ShiftTab focus")
	}
	o = h.key(t, tcell.KeyRight, 0)
	if o.focus != 1 {
		t.Fatal("horizontal arrow delegated to parent/child navigation")
	}
	o = h.rune(t, 'l')
	if o.focus != 2 {
		t.Fatal("l focus")
	}
	o = h.rune(t, 'h')
	if o.focus != 1 {
		t.Fatal("h focus")
	}
	o = h.key(t, tcell.KeyEnter, 0)
	if o.mode != "details" || !strings.Contains(o.detail, "Store revision: 7") {
		t.Fatal("missing details")
	}
	o = h.key(t, tcell.KeyPgDn, 0)
	if o.scroll == 0 {
		t.Fatal("details not scrollable")
	}
	h.rune(t, 'r')
	o = h.next(t, func(boardObservation) bool { return true })
	if o.mode != "details" || o.scroll == 0 {
		t.Fatal("refresh reset scrolling details")
	}
	for _, size := range [][2]int{{1, 1}, {2, 3}, {110, 38}} {
		h.b.app.QueueUpdateDraw(func() { h.screen.SetSize(size[0], size[1]) })
		h.next(t, func(o boardObservation) bool { return o.width == size[0] && o.height == size[1] })
	}
	h.key(t, tcell.KeyEscape, 0)
	o = h.rune(t, 'P')
	if o.mode != "projects" {
		t.Fatal("missing chooser")
	}
	h.key(t, tcell.KeyDown, 0)
	o = h.key(t, tcell.KeyEnter, 0)
	if o.project != f.projects[0].key || o.counts[0] != 78 {
		t.Fatalf("qualified project selection: %+v", o)
	}
	h.rune(t, '/')
	h.rune(t, '\u009b') // A terminal control delivered as text must not enter the field.
	for _, r := range "DEMO-000079" {
		h.rune(t, r)
	}
	o = h.key(t, tcell.KeyEnter, 0)
	if o.query != "DEMO-000079" || o.counts[0] != 1 {
		t.Fatal("ID search failed")
	}
	h.rune(t, '/')
	h.key(t, tcell.KeyCtrlU, 0)
	for _, r := range "task 78" {
		h.rune(t, r)
	}
	o = h.key(t, tcell.KeyEnter, 0)
	if o.counts[0] != 1 || o.query != "task 78" {
		t.Fatal("title search failed")
	}
	h.rune(t, 'r')
	o = h.next(t, func(boardObservation) bool { return true })
	if o.query != "task 78" || o.project != f.projects[0].key || o.counts[0] != 1 {
		t.Fatal("refresh lost search/project filters")
	}
	h.rune(t, '/')
	h.key(t, tcell.KeyCtrlU, 0)
	for _, r := range "absent" {
		h.rune(t, r)
	}
	o = h.key(t, tcell.KeyEnter, 0)
	if o.counts != [3]int{} || !strings.Contains(o.screen, "revision 7") || !strings.Contains(o.screen, "0 matching tasks") {
		t.Fatal("empty board lost source metadata")
	}
	o = h.rune(t, '?')
	if o.mode != "help" {
		t.Fatal("help key")
	}
	h.key(t, tcell.KeyEscape, 0)
	for _, size := range [][2]int{{1, 1}, {3, 4}, {7, 9}, {110, 38}} {
		h.b.app.QueueUpdateDraw(func() { h.screen.SetSize(size[0], size[1]) })
		h.next(t, func(o boardObservation) bool { return o.width == size[0] && o.height == size[1] })
		h.rune(t, 'p')
		h.key(t, tcell.KeyEscape, 0)
	}
	h.b.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, 'q', 0))
	h.finish(t)
}

func TestBoardRefreshRetainsErrorsAndReconcilesAuthorityAndSelection(t *testing.T) {
	f := syntheticBoard(4)
	loads := make(chan boardResult, 4)
	h := startBoard(t, f, func() (boardFrame, error) { r := <-loads; return r.frame, r.err }, time.Hour)
	first := rowKey(f.view.Tasks[0])
	loads <- boardResult{err: errors.New("[red][\"region\"] denied\x1b[2J")}
	h.rune(t, 'r')
	o := h.next(t, func(o boardObservation) bool { return o.err })
	if o.selected[0] != first || !strings.Contains(o.screen, "REFRESH ERROR") || !strings.Contains(o.screen, "[red]") {
		t.Fatal("refresh error was blanked, hidden or parsed")
	}
	o = h.key(t, tcell.KeyEnter, 0)
	absFirst, _ := filepath.Abs("/first")
	if !strings.Contains(o.detail, absFirst) {
		t.Fatal("retained detail lost")
	}
	// The selected task moves pane within the same authority.
	f.view.Tasks[0].State = "ongoing"
	loads <- boardResult{frame: f}
	h.rune(t, 'r')
	o = h.next(t, func(o boardObservation) bool { return !o.err && o.focus == 1 })
	if o.selected[1] != first {
		t.Fatal("selection did not follow state change")
	}
	// Replacement at the same path has another StoreID. Old detail must close.
	replacement := syntheticBoard(4)
	for i := range replacement.view.Tasks {
		if replacement.view.Tasks[i].StorePath == "/first" {
			replacement.view.Tasks[i].StoreID = "replacement"
		}
	}
	snap := replacement.snapshots[tuple("/first", "same")]
	snap.StoreID = "replacement"
	delete(replacement.snapshots, tuple("/first", "same"))
	replacement.snapshots[tuple("/first", "replacement")] = snap
	replacement.projects[0].key = tuple("/first", "replacement", "DEMO")
	loads <- boardResult{frame: replacement}
	h.rune(t, 'r')
	o = h.next(t, func(o boardObservation) bool { return o.mode == "" })
	if o.selected[0] == first || o.selected[1] == first {
		t.Fatal("replacement retained stale authority")
	}
	// Disappearance reconciles to a surviving row, then to an empty selection.
	empty := boardFrame{view: View{Stores: f.view.Stores}}
	loads <- boardResult{frame: empty}
	h.rune(t, 'r')
	o = h.next(t, func(o boardObservation) bool { return o.counts == [3]int{} })
	if o.selected != [3]string{} {
		t.Fatal("disappeared task remained selected")
	}
	h.cancel()
	h.finish(t)
}

func TestBoardPollingAndCancellationAcknowledged(t *testing.T) {
	f := syntheticBoard(3)
	loaded := make(chan struct{}, 1)
	h := startBoard(t, f, func() (boardFrame, error) {
		select {
		case loaded <- struct{}{}:
		default:
		}
		return f, nil
	}, 10*time.Millisecond)
	select {
	case <-loaded:
	case <-time.After(5 * time.Second):
		t.Fatal("poll did not load")
	}
	h.next(t, func(boardObservation) bool { return true })
	h.cancel()
	h.finish(t) // run waits for the polling worker, not just terminal exit.
}

func TestBoardCancellationDuringSnapshotAndScreenError(t *testing.T) {
	f := syntheticBoard(3)
	started, release := make(chan struct{}), make(chan struct{})
	h := startBoard(t, f, func() (boardFrame, error) {
		close(started)
		<-release
		return f, nil
	}, time.Hour)
	h.rune(t, 'r')
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not start")
	}
	h.cancel()
	close(release)
	h.finish(t)

	h = startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	h.b.app.QueueEvent(tcell.NewEventError(errors.New("screen lost")))
	select {
	case err := <-h.done:
		h.stopped = true
		if err == nil || !strings.Contains(err.Error(), "screen lost") {
			t.Fatalf("screen error not returned: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("screen error did not acknowledge terminal/worker shutdown")
	}
}

func TestBoardLargeProjectChooserAndMarkup(t *testing.T) {
	f := syntheticBoard(3)
	for i := 0; i < 150; i++ {
		f.projects = append(f.projects, boardProject{tuple("/first", "same", fmt.Sprint(i)), fmt.Sprintf("Project %d [red][\"region\"]\x1b[2J", i)})
	}
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	o := h.rune(t, 'p')
	if !strings.Contains(o.screen, "[red][\"region\"]") {
		t.Fatal("project label parsed as markup")
	}
	h.key(t, tcell.KeyEnd, 0)
	h.rune(t, 'r')
	o = h.next(t, func(boardObservation) bool { return true })
	if o.mode != "projects" {
		t.Fatal("refresh interrupted project chooser")
	}
	o = h.key(t, tcell.KeyEnter, 0)
	if o.project != f.projects[len(f.projects)-1].key || o.counts != [3]int{} {
		t.Fatal("large chooser could not select empty final project")
	}
	o = h.key(t, tcell.KeyEnter, 0)
	if o.mode != "" {
		t.Fatal("empty pane fabricated details")
	}
	h.rune(t, 'p')
	h.key(t, tcell.KeyHome, 0)
	o = h.key(t, tcell.KeyEnter, 0)
	if o.project != "" || o.counts[0] != 2 {
		t.Fatal("all projects did not restore rows")
	}
	h.b.app.QueueEvent(tcell.NewEventKey(tcell.KeyCtrlC, 0, 0))
	h.finish(t)
}

func TestBoardTupleKeysAndCardUnicodeColumnSafety(t *testing.T) {
	if tuple("a|b", "c") == tuple("a", "b|c") {
		t.Fatal("tuple delimiter collision")
	}
	a := Row{StorePath: "a", StoreID: "same", Project: "P", TaskID: "T"}
	b := a
	b.StorePath = "b"
	if rowKey(a) == rowKey(b) || projectKey(a) == projectKey(b) {
		t.Fatal("restored copies conflated")
	}
	for _, s := range []string{"a", "中日", "e\u0301", "[red][\"region\"]\x1b[2J\u009b"} {
		got := cardText(s)
		if got != clean(s) || strings.ContainsAny(got, "\x1b\u009b") {
			t.Fatalf("unsafe card %q", got)
		}
		p := newCardBoard(syntheticBoard(1), nil)
		p.frame.view.Tasks[0].Title = s
		p.filterRows()
		screen := tcell.NewSimulationScreen("UTF-8")
		if err := screen.Init(); err != nil {
			t.Fatal(err)
		}
		for _, w := range []int{1, 2, 3, 4, 10, 60} {
			screen.SetSize(w, 8)
			p.SetRect(0, 0, w, 8)
			p.Draw(screen)
		}
		screen.Fini()
	}
}

func TestBoardGitFrameRestoredCopiesCommittedDetailsAndReplacement(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.db"), filepath.Join(dir, "b.db")
	store(t, a, "[red][\"region\"] 中 e\u0301\x1b[2J\u009b")
	backupPath := filepath.Join(dir, "snapshot.json")
	if err := core.Backup(a, backupPath); err != nil {
		t.Fatal(err)
	}
	backupFile, err := os.Open(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	err = core.Restore(b, backupFile)
	backupFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	f, err := readBoardFrame([]string{a, b}, Filters{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.view.Tasks) != 2 || len(f.projects) != 2 || len(f.snapshots) != 2 || f.view.Stores[0].StoreID != f.view.Stores[1].StoreID {
		t.Fatal("copy qualification lost")
	}
	key := rowKey(f.view.Tasks[0])
	detail, ok := f.detail(key)
	if !ok {
		t.Fatal("missing retained snapshot detail")
	}
	for _, want := range []string{tview.Escape("[red][\"region\"]"), "中 e\u0301", "Dependencies:", "Acceptance criteria:", "Evidence:", "Gates enabled:", a} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail lacks %q", want)
		}
	}
	if strings.ContainsAny(detail, "\x1b\u009b") {
		t.Fatal("detail includes terminal controls")
	}
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	o := h.key(t, tcell.KeyEnter, 0)
	// SimulationScreen includes a padding cell after a wide glyph.
	for _, want := range []string{"[red][\"region\"]", "中", "e\u0301"} {
		if !strings.Contains(o.screen, want) {
			t.Fatalf("simulation details lost literal Unicode/markup %q", want)
		}
	}
	h.cancel()
	h.finish(t)
	// Keep an API handle open: a new frame must see the next authority commit.
	w, err := core.Open(a)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := w.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	task := snap.Tasks["DEMO-000001"]
	task.Title = "new committed title"
	_, err = w.Apply(core.Request{Action: "task.update", ExecutionKey: "operator", TaskID: task.ID, Task: &task, ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, OperationID: "git-update"})
	if err != nil {
		t.Fatal(err)
	}
	newFrame, err := readBoardFrame([]string{a, b}, Filters{})
	if err != nil {
		t.Fatal(err)
	}
	if newFrame.view.Tasks[0].Title != "new committed title" || newFrame.view.Stores[0].Revision <= f.view.Stores[0].Revision {
		t.Fatal("poll missed authority commit")
	}
	oldDetail, _ := f.detail(key)
	if oldDetail != detail || strings.Contains(detail, "new committed title") {
		t.Fatal("old frame details changed")
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(a, a+".old"); err != nil {
		t.Fatal(err)
	}
	store(t, a, "replacement task")
	// Opening details on the old frame still uses its original snapshot.
	board := newCardBoard(f, nil)
	board.showDetails()
	board.SetRect(0, 0, 110, 38)
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	screen.SetSize(110, 38)
	board.host.SetRect(0, 0, 110, 38)
	board.host.Draw(screen)
	screen.Fini()
	if !strings.Contains(board.overlay.(*tuingo.TextBox).GetText(false), "Store revision:") || strings.Contains(board.overlay.(*tuingo.TextBox).GetText(false), "replacement task") {
		t.Fatal("detail silently read replacement database")
	}
	replaced, err := readBoardFrame([]string{a, b}, Filters{})
	if err != nil {
		t.Fatal(err)
	}
	board.apply(boardResult{frame: replaced})
	if board.mode != "" || rowKey(replaced.view.Tasks[0]) == key {
		t.Fatal("refresh retained replacement authority")
	}
	filtered, err := readBoardFrame([]string{a, b}, Filters{Projects: []string{"UNKNOWN"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.view.Tasks) != 0 || len(filtered.view.Stores) != 2 {
		t.Fatal("no-match source inventory lost")
	}
	if _, err = readBoardFrame([]string{a, filepath.Join(dir, "absent.db")}, Filters{}); err == nil {
		t.Fatal("partial aggregate accepted")
	}
}
