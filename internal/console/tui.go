package console

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/tuingo"
	"github.com/rivo/tview"
)

// Keys are encoded tuples, including the absolute source path. A restored copy
// with the same StoreID is still a separate authority.
func tuple(parts ...string) string { b, _ := json.Marshal(parts); return string(b) }
func rowKey(r Row) string          { return tuple(r.StorePath, r.StoreID, r.TaskID) }
func projectKey(r Row) string      { return tuple(r.StorePath, r.StoreID, r.Project) }
func uiText(s string) string       { return tuingo.Literal(clean(s)) }

// Tuingo 1.0 counts grapheme widths. Preserve Unicode while removing terminal
// controls; card text is literal cell content rather than tview markup.
func cardText(s string) string {
	return clean(s)
}

type boardProject struct{ key, label string }
type boardFrame struct {
	view      View
	snapshots map[string]core.Snapshot
	projects  []boardProject
}

// Render on demand from the full snapshot that supplied the selected row.
// Neither opening nor refreshing details opens another database connection.
func (f boardFrame) detailBlocks(key string) ([]tuingo.Block, bool) {
	for _, r := range f.view.Tasks {
		if rowKey(r) != key {
			continue
		}
		snap, ok := f.snapshots[tuple(r.StorePath, r.StoreID)]
		if !ok || snap.StoreID != r.StoreID {
			return nil, false
		}
		task, ok := snap.Tasks[r.TaskID]
		if !ok || task.ID != r.TaskID || task.Project != r.Project {
			return nil, false
		}
		return renderBoardDetails(r, snap, task), true
	}
	return nil, false
}

func readBoardFrame(paths []string, filters Filters) (boardFrame, error) {
	return readBoardFrameFrom(core.ReadSnapshot, paths, filters)
}

func readBoardFrameFrom(read func(string) (core.Snapshot, error), paths []string, filters Filters) (boardFrame, error) {
	f := boardFrame{snapshots: map[string]core.Snapshot{}}
	source := 0
	v, err := snapshotFiltered(read, paths, filters, func(path string, snap core.Snapshot) {
		source++
		f.snapshots[tuple(path, snap.StoreID)] = snap
		for group := range snap.Groupings() {
			if !(Filters{Projects: filters.Projects}).matches(Row{Project: group}) {
				continue
			}
			f.projects = append(f.projects, boardProject{
				tuple(path, snap.StoreID, group),
				fmt.Sprintf("Source %d (%s) | %s | ID %s | %s", source, filepath.Base(path), group, snap.StoreID, path),
			})
		}
	})
	if err != nil {
		return boardFrame{}, err
	}
	f.view = v
	sort.Slice(f.projects, func(i, j int) bool { return f.projects[i].key < f.projects[j].key })
	return f, nil
}

type boardResult struct {
	frame boardFrame
	err   error
}
type cardBoard struct {
	*tuingo.BoardScreen
	app *tview.Application

	panes                           []*tuingo.CardPane
	rows                            [][]Row
	layout                          string
	laneOrder                       []string
	columns                         map[string]int
	cardWidth                       int
	grouped, focused, statesOn      bool
	states, projectsOn              map[string]bool
	hiddenLanes                     map[string]bool
	projectsEnabled                 bool
	host                            *tuingo.Host
	nativeRow                       *tuingo.LaneRow
	tabs                            *tuingo.Tabs
	nativeFooter                    *tuingo.Footer
	refreshFilters                  func()
	frame                           boardFrame
	project, query, mode, detailKey string
	detailActions                   []tuingo.Key
	focus                           int
	overlay                         tview.Primitive
	refresh                         chan struct{}
	results                         chan boardResult
	load                            func() (boardFrame, error)
	lastError                       error
	tools                           BoardTools
	actionResults                   chan toolResult
	actionNotice                    string
	answerDrafts                    map[string]answerDraft
	actionBusy                      bool
	actionContext                   context.Context
	viewFilters                     map[string]viewFilter
	viewMemory                      map[string]tuingo.ViewState
	settingsPath                    string
	settingsWrites                  chan []byte
	lastSettings                    string
}

// RunBoard is a bounded, read-only committed snapshot browser. No file watcher or
// mutation API is used; all primitive changes happen on the tview event loop.
func RunBoard(ctx context.Context, paths []string, interval time.Duration, filters Filters) error {
	return RunBoardWithSettings(ctx, paths, interval, filters, "")
}

// Settings are optional presentation state, separate from datastore authority.
func RunBoardWithSettings(ctx context.Context, paths []string, interval time.Duration, filters Filters, settings string) error {
	return RunBoardSources(ctx, func() ([]string, error) { return paths, nil }, interval, filters, settings)
}
func RunBoardSources(ctx context.Context, sources func() ([]string, error), interval time.Duration, filters Filters, settings string) error {
	return RunBoardSourcesWithTools(ctx, sources, interval, filters, settings, DefaultBoardTools())
}

// RunBoardSourcesWithTools adds explicitly configured local inspection commands.
func RunBoardSourcesWithTools(ctx context.Context, sources func() ([]string, error), interval time.Duration, filters Filters, settings string, tools BoardTools) error {
	if err := filters.Validate(); err != nil {
		return err
	}
	if interval <= 0 {
		return fmt.Errorf("interval must be a positive duration")
	}
	// Each refresh reloads only the stores whose stamp changed.
	cache := &snapshotCache{}
	load := func() (boardFrame, error) {
		paths, e := sources()
		if e != nil {
			return boardFrame{}, e
		}
		if settings != "" {
			if _, e = validateSettingsPath(settings, paths); e != nil {
				return boardFrame{}, e
			}
		}
		return readBoardFrameFrom(cache.read, paths, Filters{})
	}
	f, err := load()
	if err != nil {
		return err
	}
	b := newCardBoard(f, load)
	b.tools = tools
	b.taskctlDefaults()
	if settings != "" {
		settings, err = resolvedSettingsPath(settings)
		if err != nil {
			return err
		}
		settings = b.restorePresentationSettings(settings)
	}
	b.settingsPath = settings
	// The loaded dataset already applies explicit CLI states. A focused-history
	// preset must not hide that requested dataset again (for example --state done).
	if len(filters.States) > 0 {
		b.focused, b.statesOn = false, false
		b.statesOn = true
		for state := range b.states {
			b.states[state] = false
		}
		for _, state := range filters.States {
			if state == "paused" {
				state = "waiting"
			}
			b.states[state] = true
		}
		b.viewFilters["lanes"], b.viewFilters["graph"] = b.currentViewFilter(), b.currentViewFilter()
		b.filterRows()
		b.updateStatus()
	}
	if len(filters.Projects) > 0 {
		b.projectsEnabled = true
		for _, r := range f.view.Tasks {
			b.projectsOn[projectKey(r)] = (Filters{Projects: filters.Projects}).matches(r)
		}
		b.filterRows()
		b.updateStatus()
	}
	if err := b.run(ctx, interval); err != nil {
		return err
	}
	if settings != "" {
		paths, e := sources()
		if e != nil {
			return e
		}
		if _, e = validateSettingsPath(settings, paths); e != nil {
			return e
		}
	}
	return b.saveSettings(settings)
}

func newCardBoard(f boardFrame, load func() (boardFrame, error)) *cardBoard {
	tuingo.RoundedTheme()
	b := &cardBoard{BoardScreen: tuingo.NewBoardScreen(nil), app: tview.NewApplication().EnablePaste(true),
		refresh: make(chan struct{}, 1), results: make(chan boardResult, 1), load: load,
		tools: DefaultBoardTools(), actionResults: make(chan toolResult, 4), actionContext: context.Background()}
	b.viewFilters = map[string]viewFilter{}
	b.viewMemory = map[string]tuingo.ViewState{}
	b.settingsWrites = make(chan []byte, 1)
	b.layout, b.cardWidth = "compact", 32
	b.nativeRow = tuingo.NewLaneRow(30, "Needs attention")
	b.tabs, b.nativeFooter = b.Tabs, b.Footer
	b.laneOrder = append([]string{}, stateLanes...)
	b.columns, b.states, b.projectsOn = map[string]int{}, map[string]bool{}, map[string]bool{}
	for _, state := range boardStates {
		b.states[state] = true
	}
	for _, lane := range stateLanes {
		b.columns[lane] = 1
	}
	for _, project := range f.projects {
		b.projectsOn[project.key] = true
	}
	for _, title := range []string{"Work / pending", "Active / waiting", "Finished"} {
		b.panes = append(b.panes, b.newPane(title, len(b.panes)))
	}
	b.rows = make([][]Row, len(b.panes))
	b.configureBody()
	b.apply(boardResult{frame: f})
	b.host = tuingo.NewHost(b.app, b).SetDialogColors(tcell.GetColor("#7aa2f7"), tcell.GetColor("#7aa2f7"))
	b.app.SetRoot(b.host, true).SetFocus(b.panes[0]).SetInputCapture(b.key)
	return b
}

func (b *cardBoard) run(ctx context.Context, interval time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	b.actionContext = ctx
	persistenceDone := make(chan struct{})
	go func() {
		defer close(persistenceDone)
		for {
			select {
			case <-ctx.Done():
				return
			case data := <-b.settingsWrites:
				if err := writeBoardSettings(b.settingsPath, data); err != nil {
					b.reportTool(toolResult{notice: "Could not save board settings: " + err.Error()})
				}
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer b.app.QueueEvent(tcell.NewEventKey(tcell.KeyCtrlC, 0, 0))
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-b.refresh:
			}
			f, err := b.load()
			select {
			case b.results <- boardResult{f, err}:
				b.app.QueueEvent(tcell.NewEventKey(tcell.KeyF24, 0, 0))
			case <-ctx.Done():
				return
			}
		}
	}()
	defer func() {
		cancel()
		b.app.Stop()
		<-done
		<-persistenceDone
	}()
	return b.app.Run()
}

func paneFor(r Row) int {
	switch r.State {
	case "done", "cancelled":
		return 2
	case "ongoing", "waiting", "paused":
		return 1
	default:
		return 0
	}
}

func (b *cardBoard) apply(result boardResult) {
	if result.err != nil {
		b.lastError = result.err
		b.updateStatus()
		return // Retain the entire last valid frame and its coherent details.
	}
	selected := b.panes[b.focus].Selected()
	chooserKey := ""
	if b.mode == "projects" {
		chooserKey = b.overlay.(*tuingo.Selection).Selected()
	}
	b.frame, b.lastError = result.frame, nil
	for _, project := range b.frame.projects {
		if _, known := b.projectsOn[project.key]; !known {
			b.projectsOn[project.key] = true
		}
	}
	if b.project != "" {
		found := false
		for _, p := range b.frame.projects {
			if p.key == b.project {
				found = true
			}
		}
		if !found {
			b.project = ""
		}
	}
	b.filterRows()
	for i, rows := range b.rows {
		for _, r := range rows {
			if rowKey(r) == selected {
				b.focus = i
				b.panes[i].Select(selected)
			}
		}
	}
	if b.mode == "details" {
		if blocks, ok := b.frame.detailBlocks(b.detailKey); ok {
			view := b.overlay.(*tuingo.TextBox)
			keys := b.detailKeys(b.detailKey)
			if !slices.Equal(keys, b.detailActions) {
				view.ShowBlocks("Task details", blocks, keys, "")
				b.detailActions = keys
			} else {
				view.SetBlocks(blocks)
			}
		} else {
			b.closeOverlay()
		}
	} else if b.mode == "projects" {
		b.chooseProjectAt(chooserKey)
	} else if b.mode == "chats" {
		if _, _, _, err := b.frame.selectedTask(b.detailKey); err != nil {
			b.closeOverlay()
		}
	} else if b.mode == "filters" && b.refreshFilters != nil {
		b.refreshFilters()
	} else if b.mode == "find" {
		b.overlay.(*tuingo.Finder).Refresh()
	}
	if b.mode == "" {
		b.app.SetFocus(b.panes[b.focus])
	}
	b.updateStatus()
}

func (b *cardBoard) filterRows() {
	b.rows = make([][]Row, len(b.panes))
	for _, r := range b.frame.view.Tasks {
		if b.visible(r) {
			i := b.rowPane(r)
			b.rows[i] = append(b.rows[i], r)
		}
	}
	if b.layout != "compact" || b.grouped {
		for i := range b.rows {
			workflow := slices.ContainsFunc(b.rows[i], func(row Row) bool { return row.SpecificationState != "" })
			if b.layout == "lanes" && (b.laneOrder[i] == "Pending" || workflow && (b.laneOrder[i] == "Needs attention" || b.laneOrder[i] == "In progress")) {
				sortQueueRows(b.rows[i])
			} else {
				sortAttention(b.rows[i], b.grouped)
			}
		}
	}
	// Reconcile identities before the next key can reach a disappeared card.
	for _, p := range b.panes {
		p.Render()
	}
	if b.layout == "lanes" {
		shown := b.shownPanes()
		found := false
		for _, i := range shown {
			if i == b.focus {
				found = true
			}
		}
		if !found {
			b.focus = shown[0]
		}
		b.nativeRow.Reveal(b.laneOrder[b.focus])
	}
}

func (b *cardBoard) updateStatus() { b.updateChrome(); b.requestSettings() }

func (b *cardBoard) closeOverlay() {
	if b.host != nil {
		b.host.Close("overlay")
	}
	b.overlay, b.mode, b.detailKey = nil, "", ""
	b.app.SetFocus(b.panes[b.focus])
}

func (b *cardBoard) showDetails() {
	key := b.panes[b.focus].Selected()
	b.showDetailsFor(key)
}

func (b *cardBoard) showDetailsFor(key string) {
	blocks, ok := b.frame.detailBlocks(key)
	if !ok {
		return
	}
	v := tuingo.NewTextBox(b.detailAction, b.closeOverlay)
	b.detailActions = b.detailKeys(key)
	v.ShowBlocks("Task details", blocks, b.detailActions, "")
	b.mode, b.detailKey, b.overlay = "details", key, v
	b.openOverlay(v)
}

func (b *cardBoard) chooseProject() { b.chooseProjectAt(b.project) }

func (b *cardBoard) chooseProjectAt(highlight string) {
	l := tuingo.NewSelection(func(key string) {
		b.project = key
		b.filterRows()
		b.closeOverlay()
		b.updateStatus()
	}, b.closeOverlay)
	options := []tuingo.Option{{Key: "", Label: "All qualified projects"}}
	for _, p := range b.frame.projects {
		options = append(options, tuingo.Option{Key: p.key, Label: p.label})
	}
	l.Show("Qualified projects", options, highlight)
	b.mode, b.overlay = "projects", l
	b.openOverlay(l)
}

func (b *cardBoard) search() {
	input := tuingo.Prompt("ID/title (empty clears)", func(answer string, ok bool) {
		if ok {
			b.query = clean(answer)
			b.filterRows()
			b.updateStatus()
		}
		b.closeOverlay()
	}).SetAllowEmpty(true).SetText(b.query)
	input.SetAcceptanceFunc(func(text string, _ rune) bool { return text == clean(text) })
	b.mode, b.overlay = "search", input
	b.openOverlay(input)
}
func (b *cardBoard) key(e *tcell.EventKey) *tcell.EventKey {
	if e.Key() == tcell.KeyF23 {
		select {
		case result := <-b.actionResults:
			b.actionNotice = result.notice
			if result.answerDraftKey != "" {
				delete(b.answerDrafts, result.answerDraftKey)
			}
			if result.complete {
				b.actionBusy = false
			}
			if result.chooseChat && result.key == b.detailKey {
				b.chatMenu()
			}
			if result.closeKey != "" && b.detailKey == result.closeKey {
				b.closeOverlay()
			}
			if result.request != nil {
				b.applyOperatorRequest(result.key, result.row, *result.request)
			}
			b.updateStatus()
		default:
		}
		return nil
	}
	if e.Key() == tcell.KeyF24 {
		select {
		case r := <-b.results:
			b.apply(r)
		default:
		}
		return nil
	}
	if e.Key() == tcell.KeyCtrlC {
		b.app.Stop()
		return nil
	}
	// Refresh is application work; all other modal interaction belongs to Tuingo.
	if e.Rune() == 'r' && b.mode != "search" && b.mode != "find" && b.mode != "action-input" && b.mode != "answer" {
		select {
		case b.refresh <- struct{}{}:
		default:
		}
		return nil
	}
	if b.host != nil && b.host.Modal() {
		return e
	}
	if e.Rune() == 'q' {
		b.app.Stop()
		return nil
	}
	// Terminals report Ctrl+F either as a control key or as a modified rune.
	// Handle it before rune shortcuts so it cannot open the 'f' filter dialog.
	if e.Key() == tcell.KeyCtrlF || (e.Rune() == 'f' && e.Modifiers()&tcell.ModCtrl != 0) {
		b.find()
		return nil
	}
	if b.extraKey(e) {
		return nil
	}
	switch {
	case e.Key() == tcell.KeyTAB:
		b.focusNext(1)
	case e.Key() == tcell.KeyBacktab:
		b.focusNext(-1)
	case b.layout == "compact" && (e.Key() == tcell.KeyRight || e.Rune() == 'l'):
		b.focusNext(1)
	case b.layout == "compact" && (e.Key() == tcell.KeyLeft || e.Rune() == 'h'):
		b.focusNext(-1)
	case e.Rune() == 'p' || e.Rune() == 'P':
		b.chooseProject()
		return nil
	case e.Rune() == '/':
		b.search()
		return nil
	case e.Rune() == '?':
		b.help()
		return nil
	default:
		return e // CardPane owns arrows, vi movement and Enter.
	}
	b.app.SetFocus(b.panes[b.focus])
	b.updateStatus()
	return nil
}

func (b *cardBoard) help() {
	text := "Task board\nTab / ShiftTab: lane focus\nArrows / h j k l: card selection\nEnter: task details and operator actions\np: qualified projects\n/: ID/title filter\nCtrl+F: find and open a task\nf: filters | v: lanes / graph | d: graph display\nw: focused / all history\n{ / }: lane columns | < / > or Ctrl-arrows: reorder lane\n[ / ] or Alt-arrows: scroll lanes\n+ / -: card width | r: refresh | q / Ctrl-C: quit\nDetails: o worktree | c chat | s state | n note | e edit | t checklist\nLogs: use the separate aplec log command.\n\nSource inventory:\n"
	for i, st := range b.frame.view.Stores {
		text += fmt.Sprintf("Source %d: %s | ID %s | revision %d\n", i+1, st.Path, st.StoreID, st.Revision)
	}
	v := tuingo.NewTextBox(func(rune) {}, b.closeOverlay)
	v.ShowBlocks("Help", []tuingo.Block{tuingo.Document(text)}, nil, "")
	b.mode, b.overlay = "help", v
	b.openOverlay(v)
}
