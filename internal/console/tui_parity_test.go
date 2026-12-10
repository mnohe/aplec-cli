package console

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/tuingo"
)

func TestLaneFilterTogglesAttentionWithoutHidingOtherWaitingTasks(t *testing.T) {
	b := newCardBoard(syntheticBoard(5), nil)
	b.taskctlDefaults()
	b.focused, b.statesOn = false, false
	b.filtersDialog()
	c := b.overlay.(*tuingo.Checklist)
	first, _ := c.GetItemText(0)
	if !strings.Contains(first, "projects") {
		t.Fatal("project filter should come first")
	}
	for i := 0; i < c.GetItemCount(); i++ {
		text, _ := c.GetItemText(i)
		if strings.Contains(text, "Needs attention") {
			c.SetCurrentItem(i)
			c.GetInputCapture()(tcell.NewEventKey(tcell.KeyRune, ' ', 0))
			break
		}
	}
	attention := Row{State: "waiting", Decision: true}
	other := Row{State: "waiting"}
	if b.visible(attention) || !b.visible(other) {
		t.Fatal("lane toggle must hide all attention tasks without hiding other waiting work")
	}
	b.closeOverlay()
	b.setLayout("graph")
	if !b.visible(attention) {
		t.Fatal("lane visibility leaked into Graph")
	}
	b.setLayout("lanes")
	path := filepath.Join(t.TempDir(), "board.json")
	if err := b.saveSettings(path); err != nil {
		t.Fatal(err)
	}
	next := newCardBoard(syntheticBoard(5), nil)
	if err := next.restoreSettings(path); err != nil {
		t.Fatal(err)
	}
	if next.visible(attention) || !next.visible(other) {
		t.Fatal("lane visibility was not restored from presentation settings")
	}
	next.focused = true
	next.extraKey(tcell.NewEventKey(tcell.KeyRune, 'w', 0))
	if !next.visible(attention) {
		t.Fatal("show all retained a hidden lane")
	}
}

func TestPresentationKeepsIndependentViewFiltersAndPlanningChoice(t *testing.T) {
	b := newCardBoard(syntheticBoard(5), nil)
	b.taskctlDefaults()
	b.states["planning"] = true
	if !b.visible(Row{State: "planning", Status: "planning"}) {
		t.Fatal("Planning filter was overridden by focused mode")
	}
	b.setLayout("graph")
	if b.states["planning"] {
		t.Fatal("lane filter leaked into Graph")
	}
	b.states["cancelled"] = true
	b.setLayout("lanes")
	if !b.states["planning"] || b.states["cancelled"] {
		t.Fatal("independent lane filter not restored")
	}
}

func TestPartialViewSettingsRetainUsableStateFilters(t *testing.T) {
	b := newCardBoard(syntheticBoard(5), nil)
	path := filepath.Join(t.TempDir(), "board.json")
	settings := boardSettings{Version: 1, Layout: "lanes", CardWidth: 26, Views: map[string]viewFilter{
		"graph": {Enabled: true, States: map[string]bool{"done": false}},
	}}
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := b.restoreSettings(path); err != nil {
		t.Fatal(err)
	}
	b.setLayout("graph")
	if !b.visible(Row{State: "ready", Status: "ready"}) || b.visible(Row{State: "done", Status: "done"}) {
		t.Fatal("partial view preferences lost omitted defaults or explicit state choices")
	}
	b.states["planning"] = false
	if b.visible(Row{State: "planning", Status: "planning"}) {
		t.Fatal("restored partial state map cannot be edited")
	}
}

func TestTaskQueryTokensAndCompleteHistory(t *testing.T) {
	r := Row{TaskID: "DEMO-0000AF", Title: "Inspection"}
	if !matchesTaskQuery(r, "demo af") || !matchesTaskQuery(r, "inspect") || matchesTaskQuery(r, "af demo") {
		t.Fatal("task query tokens do not preserve order")
	}
	task := core.Task{ID: r.TaskID, Title: r.Title, AcceptanceCriteria: []string{"Checked"}, CheckedCriteria: map[string]bool{"0": true}}
	for i := 0; i < 12; i++ {
		task.History = append(task.History, core.Event{Action: "task.note", Reason: "Retained comment"})
	}
	text := renderTestBlocks(renderBoardDetails(r, core.Snapshot{}, task), 100)
	if strings.Count(text, "Retained comment") != 12 || !strings.Contains(text, "☑") {
		t.Fatalf("history/checklist truncated: %s", text)
	}
}

func TestFinishedCardsSortByCompletionTime(t *testing.T) {
	rows := []Row{{TaskID: "DEMO-000001", State: "done", FinishedAt: "2026-12-01T10:00:00Z"}, {TaskID: "DEMO-00FFFF", State: "done", FinishedAt: "2026-12-05T10:00:00Z"}}
	sortAttention(rows, true)
	if rows[0].TaskID != "DEMO-00FFFF" {
		t.Fatal("finished cards sorted by ID instead of completion")
	}
}

func TestViewSwitchRestoresEachPanesSelectionAndOffset(t *testing.T) {
	b := newCardBoard(syntheticBoard(12), nil)
	b.setLayout("lanes")
	b.focused, b.statesOn = false, false
	b.filterRows()
	i := 1
	selected := rowKey(b.rows[i][len(b.rows[i])-1])
	b.focus = i
	b.panes[i].Select(selected)
	b.panes[i].ScrollTo(3, 12)
	b.setLayout("graph")
	b.setLayout("lanes")
	x, y := b.panes[i].Offset()
	if b.focus != i || b.panes[i].Selected() != selected || x != 3 || y != 12 {
		t.Fatalf("view position lost: focus=%d selected=%s offset=%d,%d", b.focus, b.panes[i].Selected(), x, y)
	}
}

func TestBoardNotePublishesAgainstDisplayedRevisionAndRejectsStaleAction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store")
	store(t, path, "Operator task")
	load := func() (boardFrame, error) { return readBoardFrame([]string{path}, Filters{}) }
	frame, err := load()
	if err != nil {
		t.Fatal(err)
	}
	r := frame.view.Tasks[0]
	original := frame.snapshots[tuple(r.StorePath, r.StoreID)]
	h := startBoard(t, frame, load, time.Hour)
	h.key(t, tcell.KeyEnter, 0)
	o := h.rune(t, 'n')
	if o.mode != "action-input" {
		t.Fatalf("note prompt missing: %s", o.mode)
	}
	for _, char := range "Reviewed progress" {
		h.rune(t, char)
	}
	o = h.key(t, tcell.KeyEnter, 0)
	if o.mode != "confirm-action" {
		t.Fatalf("confirmation missing: %s", o.mode)
	}
	h.rune(t, 'y')
	// Git publication runs asynchronously and can take longer than a frame
	// acknowledgement under concurrent storage-test load.
	h.nextWithin(t, time.Minute, func(o boardObservation) bool { return strings.Contains(o.screen, "task.note recorded") })
	snapshot, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	task := snapshot.Tasks[r.TaskID]
	if task.History[len(task.History)-1].Reason != "Reviewed progress" {
		t.Fatal("typed note lost characters or changed during refresh")
	}
	h.b.app.QueueUpdateDraw(func() {
		h.b.applyOperatorRequest(rowKey(r), r, core.Request{ExecutionKey: "operator", TaskID: r.TaskID, Action: "task.note", Reason: "Stale note", ExpectedRevision: &original.Revision, ExpectedCommit: original.AuthorityCommit})
	})
	h.nextWithin(t, time.Minute, func(o boardObservation) bool { return strings.Contains(o.screen, "Action failed") })
	after, err := core.ReadSnapshot(path)
	if err != nil || after.Revision != snapshot.Revision {
		t.Fatalf("stale board write changed store: %v", err)
	}
	h.cancel()
	h.finish(t)
}

func TestSettingsPersistWhileBoardIsOpen(t *testing.T) {
	f := syntheticBoard(3)
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	path := filepath.Join(t.TempDir(), "nested", "settings.yaml")
	h.b.app.QueueUpdateDraw(func() {
		h.b.settingsPath = path
		h.b.setLayout("lanes")
		h.b.columns["In progress"] = 9
		h.b.states["planning"] = true
		h.b.updateStatus()
	})
	deadline := time.After(5 * time.Second)
	for {
		data, err := os.ReadFile(path)
		var settings boardSettings
		if err == nil && configfile.Decode(data, &settings, true) == nil && settings.Columns["In progress"] == 9 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("presentation was not saved before exit")
		case <-time.After(10 * time.Millisecond):
		}
	}
	other := newCardBoard(f, nil)
	if err := other.restoreSettings(path); err != nil {
		t.Fatal(err)
	}
	if other.columns["In progress"] != 9 || !other.states["planning"] {
		t.Fatal("saved columns/filter lost on restore")
	}
	h.cancel()
	h.finish(t)
}
