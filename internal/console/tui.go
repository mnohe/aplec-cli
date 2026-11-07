package console

import (
	"aplec/internal/core"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/tuingo"
	"github.com/rivo/tview"
)

// Keys are encoded tuples, including the absolute source path. A restored copy
// with the same StoreID is still a separate authority.
func tuple(parts ...string) string { b, _ := json.Marshal(parts); return string(b) }
func rowKey(r Row) string          { return tuple(r.StorePath, r.StoreID, r.ProjectID, r.TaskID) }
func projectKey(r Row) string      { return tuple(r.StorePath, r.StoreID, r.ProjectID) }
func uiText(s string) string       { return tview.Escape(clean(s)) }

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
func (f boardFrame) detail(key string) (string, bool) {
	for _, r := range f.view.Tasks {
		if rowKey(r) != key {
			continue
		}
		snap, ok := f.snapshots[tuple(r.StorePath, r.StoreID)]
		if !ok || snap.StoreID != r.StoreID {
			return "", false
		}
		task, ok := snap.Tasks[r.TaskID]
		if !ok || task.ID != r.TaskID || task.ProjectID != r.ProjectID {
			return "", false
		}
		var text strings.Builder
		text.WriteString("Recent history (latest eight; wrapped comments):\n")
		for _, event := range task.History[max(0, len(task.History)-8):] {
			fmt.Fprintf(&text, "%s | %s | %s\n  %s\n", clean(event.At), clean(event.Action), clean(event.ActorID), clean(event.Reason))
		}
		text.WriteString("\nSnapshot details and evidence:\n")
		if err := RenderTask(&text, r.StorePath, snap, task); err != nil {
			return "", false
		}
		// RenderTask cleans individual fields and supplies trusted newlines.
		return tview.Escape(text.String()), true
	}
	return "", false
}

func readBoardFrame(paths []string, filters Filters) (boardFrame, error) {
	f := boardFrame{snapshots: map[string]core.Snapshot{}}
	source := 0
	v, err := snapshotFiltered(paths, filters, func(path string, snap core.Snapshot) {
		source++
		f.snapshots[tuple(path, snap.StoreID)] = snap
		for _, p := range snap.Projects {
			if !(Filters{Projects: filters.Projects}).matches(Row{ProjectID: p.ID}) {
				continue
			}
			f.projects = append(f.projects, boardProject{
				tuple(path, snap.StoreID, p.ID),
				fmt.Sprintf("Source %d (%s) | %s | ID %s | %s | %s", source, filepath.Base(path), p.ID, snap.StoreID, p.Title, path),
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
	*tview.Box
	app                             *tview.Application
	header, status                  *tview.TextView
	panes                           []*tuingo.CardPane
	rows                            [][]Row
	layout                          string
	laneOrder                       []string
	columns                         map[string]int
	cardWidth                       int
	grouped, focused, statesOn      bool
	states, projectsOn              map[string]bool
	projectsEnabled                 bool
	host                            *tuingo.Host
	nativeRow                       *tuingo.LaneRow
	tabs                            *tuingo.Tabs
	nativeFooter                    *tuingo.Footer
	logResults                      chan boardLogResult
	logSeq                          uint64
	logBusy                         bool
	logPendingKey                   string
	refreshFilters                  func()
	logContext                      context.Context
	logCancel                       context.CancelFunc
	logFinished                     chan struct{}
	logReader                       boardLogReader
	frame                           boardFrame
	project, query, mode, detailKey string
	focus                           int
	overlay                         tview.Primitive
	refresh                         chan struct{}
	results                         chan boardResult
	load                            func() (boardFrame, error)
	lastError                       error
}

// RunBoard is a bounded, read-only committed snapshot browser. No file watcher or
// mutation API is used; all primitive changes happen on the tview event loop.
func RunBoard(ctx context.Context, paths []string, interval time.Duration, filters Filters) error {
	return RunBoardWithSettings(ctx, paths, interval, filters, "")
}

// Settings are optional presentation state, separate from datastore authority.
func RunBoardWithSettings(ctx context.Context, paths []string, interval time.Duration, filters Filters, settings string) error {
	if err := filters.Validate(); err != nil {
		return err
	}
	if interval <= 0 {
		return fmt.Errorf("interval must be a positive duration")
	}
	load := func() (boardFrame, error) { return readBoardFrame(paths, filters) }
	f, err := load()
	if err != nil {
		return err
	}
	b := newCardBoard(f, load)
	b.taskctlDefaults()
	if settings != "" {
		settings, err = validateSettingsPath(settings, paths)
		if err != nil {
			return err
		}
		if err := b.restoreSettings(settings); err != nil {
			return err
		}
	}
	// The loaded dataset already applies explicit CLI states. A focused-history
	// preset must not hide that requested dataset again (for example --state done).
	if len(filters.States) > 0 {
		b.focused, b.statesOn = false, false
		b.filterRows()
		b.updateStatus()
	}
	if err := b.run(ctx, interval); err != nil {
		return err
	}
	return b.saveSettings(settings)
}

func newCardBoard(f boardFrame, load func() (boardFrame, error)) *cardBoard {
	tuingo.RoundedTheme()
	b := &cardBoard{Box: tview.NewBox(), app: tview.NewApplication(),
		header: tview.NewTextView().SetDynamicColors(true).SetWrap(false), status: tview.NewTextView().SetDynamicColors(true),
		refresh: make(chan struct{}, 1), results: make(chan boardResult, 1), load: load}
	b.layout, b.cardWidth = "compact", 32
	b.nativeRow = tuingo.NewLaneRow(30, "Needs attention")
	b.tabs, b.nativeFooter = tuingo.NewTabs(), tuingo.NewFooter()
	b.logResults = make(chan boardLogResult, 4)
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
		b.panes = append(b.panes, newBoardPane(title))
	}
	b.rows = make([][]Row, len(b.panes))
	b.apply(boardResult{frame: f})
	b.host = tuingo.NewHost(b.app, b)
	b.app.SetRoot(b.host, true).SetFocus(b.panes[0]).SetInputCapture(b.key)
	return b
}

func (b *cardBoard) run(ctx context.Context, interval time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
	b.logContext = ctx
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
		if b.logCancel != nil {
			b.logCancel()
		}
		b.app.Stop()
		<-done
		if b.logFinished != nil {
			<-b.logFinished
		}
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
		index := b.overlay.(*tview.List).GetCurrentItem()
		if index > 0 && index <= len(b.frame.projects) {
			chooserKey = b.frame.projects[index-1].key
		}
	}
	b.frame, b.lastError = result.frame, nil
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
		if text, ok := b.frame.detail(b.detailKey); ok {
			b.overlay.(*tview.TextView).SetText(text)
		} else {
			b.closeOverlay()
		}
	} else if b.mode == "projects" {
		b.chooseProjectAt(chooserKey)
	} else if b.mode == "filters" && b.refreshFilters != nil {
		b.refreshFilters()
	} else if b.mode == "logs" {
		b.readLogs(b.detailKey)
	}
	if b.mode == "" {
		b.app.SetFocus(b.panes[b.focus])
	}
	b.updateStatus()
}

func (b *cardBoard) filterRows() {
	old := make([]string, len(b.panes))
	for i, p := range b.panes {
		old[i] = p.Selected()
	}
	b.rows = make([][]Row, len(b.panes))
	for _, r := range b.frame.view.Tasks {
		if !b.visible(r) {
			continue
		}
		i := b.rowPane(r)
		b.rows[i] = append(b.rows[i], r)
	}
	if b.layout != "compact" || b.grouped {
		for i := range b.rows {
			sortAttention(b.rows[i], b.grouped)
		}
	}
	// Rebuild rectangle identities immediately so selection cannot refer to a
	// disappeared row between an update and the next screen draw.
	for i, p := range b.panes {
		p.Clear()
		for j, r := range b.rows[i] {
			p.Place(rowKey(r), 0, j*4, 4, 3, "")
		}
		p.Select(old[i])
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
	}
}

func (b *cardBoard) updateStatus() {
	var s strings.Builder
	if b.lastError != nil {
		fmt.Fprintf(&s, "REFRESH ERROR (retained snapshot): %s\n", uiText(b.lastError.Error()))
	}
	s.WriteString("Tab panes  arrows move  Enter details  L logs  v view  f filters  d display  g grouping  w focused  p projects  / search  r refresh  ? help  q quit\n")
	count := 0
	for _, rows := range b.rows {
		count += len(rows)
	}
	fmt.Fprintf(&s, "Search: %s | %d matching tasks | view %s | states %t | projects %t | focused %t\n", uiText(b.query), count, b.layout, b.statesOn, b.projectsEnabled, b.focused)
	for _, st := range b.frame.view.Stores {
		fmt.Fprintf(&s, "Source: %s | ID %s | revision %d\n", uiText(st.Path), uiText(st.StoreID), st.Revision)
	}
	if key := b.panes[b.focus].Selected(); key != "" {
		for _, r := range b.rows[b.focus] {
			if rowKey(r) == key {
				fmt.Fprintf(&s, "Selected: %s | %s | %s / %s", uiText(r.StorePath), uiText(r.StoreID), uiText(r.ProjectID), uiText(r.TaskID))
			}
		}
	}
	b.status.SetText(s.String())
	label := "All qualified projects"
	for _, p := range b.frame.projects {
		if p.key == b.project {
			label = p.label
		}
	}
	heading := "Read-only board (" + b.layout + ") | " + uiText(label)
	if b.lastError != nil {
		heading = "REFRESH ERROR (retained snapshot) | " + heading
	}
	if key := b.panes[b.focus].Selected(); key != "" {
		for _, r := range b.rows[b.focus] {
			if rowKey(r) != key {
				continue
			}
			for i, st := range b.frame.view.Stores {
				if st.Path == r.StorePath && st.StoreID == r.StoreID {
					heading += fmt.Sprintf("\nID %s | revision %d | Source %d (%s) | %s / %s", uiText(st.StoreID), st.Revision, i+1, uiText(filepath.Base(st.Path)), uiText(r.ProjectID), uiText(r.TaskID))
				}
			}
		}
	}
	b.header.SetText(heading)
}

func (b *cardBoard) HasFocus() bool {
	if b.overlay != nil && b.overlay.HasFocus() {
		return true
	}
	for _, p := range b.panes {
		if p.HasFocus() {
			return true
		}
	}
	return b.Box.HasFocus()
}

func (b *cardBoard) Focus(delegate func(tview.Primitive)) {
	if b.overlay != nil {
		delegate(b.overlay)
	} else {
		delegate(b.panes[b.focus])
	}
}

func (b *cardBoard) InputHandler() func(*tcell.EventKey, func(tview.Primitive)) {
	return func(e *tcell.EventKey, focus func(tview.Primitive)) {
		if b.overlay != nil {
			if handler := b.overlay.InputHandler(); handler != nil {
				handler(e, focus)
			}
		}
	}
}

func (b *cardBoard) Draw(screen tcell.Screen) {
	if b.layout != "compact" {
		b.nativeDraw(screen)
		return
	}
	x, y, w, h := b.GetRect()
	if w <= 0 || h <= 0 {
		return
	}
	b.header.SetRect(x, y, w, min(2, h))
	b.header.Draw(screen)
	footer := min(6, max(0, h-2))
	bodyY, bodyH := y+min(2, h), max(0, h-2-footer)
	left := w * 3 / 5
	sources := make(map[string]int, len(b.frame.view.Stores))
	for i, st := range b.frame.view.Stores {
		sources[tuple(st.Path, st.StoreID)] = i + 1
	}
	for i, p := range b.panes {
		px, py, pw, ph := x, bodyY, left, bodyH
		if b.layout == "graph" {
			pw = w
		} else if b.layout == "lanes" {
			shown := max(1, w/max(18, b.cardWidth+2))
			start := max(1, b.focus-shown+2)
			position := -1
			if i == 0 {
				position = 0
			} else if i >= start && i < start+max(0, shown-1) {
				position = i - start + 1
			}
			if shown == 1 {
				if i == b.focus {
					position = 0
				} else {
					position = -1
				}
			}
			pw = max(1, w/shown)
			px = x + position*pw
			if position < 0 {
				p.SetRect(x, bodyY, 0, 0)
				continue
			}
		} else if i > 0 {
			px, pw, ph = x+left, w-left, bodyH/2
			if i == 2 {
				py, ph = bodyY+bodyH/2, bodyH-bodyH/2
			}
		}
		p.SetRect(px, py, max(0, pw), max(0, ph))
		key := p.Selected()
		p.Clear()
		_, _, inner, _ := p.GetInnerRect()
		cw := max(4, inner) // DrawCard truncation panics below four columns.
		b.drawRows(p, i, cw, sources, key)
		if len(b.rows[i]) == 0 {
			p.Put(0, 0, "No tasks.", tcell.StyleDefault)
		}
		p.Select(key)
		p.Reveal()
		if pw > 0 && ph > 0 {
			p.Draw(screen)
		}
	}
	b.status.SetRect(x, y+h-footer, w, footer)
	b.status.Draw(screen)
	if b.overlay != nil && b.host == nil {
		b.overlay.SetRect(x, bodyY, w, max(0, h-min(2, h)-min(footer, 2)))
		b.overlay.Draw(screen)
	}
}

func (b *cardBoard) closeOverlay() {
	if b.mode == "logs" {
		b.logSeq++
		b.logPendingKey = ""
		if b.logCancel != nil {
			b.logCancel()
		}
	}
	if b.host != nil {
		b.host.Close("overlay")
	}
	b.overlay, b.mode, b.detailKey = nil, "", ""
	b.app.SetFocus(b.panes[b.focus])
}

func (b *cardBoard) showDetails() {
	key := b.panes[b.focus].Selected()
	text, ok := b.frame.detail(key)
	if !ok {
		return
	}
	v := tview.NewTextView().SetDynamicColors(true).SetScrollable(true).SetWrap(true).SetText(text)
	v.SetBorder(true).SetTitle(" Snapshot details | arrows/PgUp/PgDn scroll | Esc return ")
	b.mode, b.detailKey, b.overlay = "details", key, v
	b.openOverlay(v)
}

func (b *cardBoard) chooseProject() {
	b.chooseProjectAt(b.project)
}

func (b *cardBoard) chooseProjectAt(highlight string) {
	l := tview.NewList().ShowSecondaryText(false)
	l.SetBorder(true).SetTitle(" Qualified projects | Enter select | Esc return ")
	selectProject := func(key string) func() {
		return func() { b.project = key; b.filterRows(); b.closeOverlay(); b.updateStatus() }
	}
	l.AddItem("All qualified projects", "", 0, selectProject(""))
	for i, p := range b.frame.projects {
		l.AddItem(uiText(p.label), "", 0, selectProject(p.key))
		if p.key == highlight {
			l.SetCurrentItem(i + 1)
		}
	}
	b.mode, b.overlay = "projects", l
	b.openOverlay(l)
}

func (b *cardBoard) search() {
	input := tview.NewInputField().SetLabel("ID/title: ").SetText(b.query)
	input.SetAcceptanceFunc(func(text string, _ rune) bool { return text == clean(text) })
	input.SetBorder(true).SetTitle(" Search | Enter apply | Esc cancel | empty clears ")
	input.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			b.query = clean(input.GetText())
			b.filterRows()
			b.closeOverlay()
			b.updateStatus()
		}
	})
	b.mode, b.overlay = "search", input
	b.openOverlay(input)
}

func (b *cardBoard) key(e *tcell.EventKey) *tcell.EventKey {
	if e.Key() == tcell.KeyF23 {
		select {
		case result := <-b.logResults:
			b.logBusy = false
			if b.mode == "logs" && result.seq == b.logSeq && result.key == b.detailKey {
				b.overlay.(*tview.TextView).SetText(result.text)
			}
			pending := b.logPendingKey
			b.logPendingKey = ""
			if pending != "" && b.mode == "logs" {
				b.readLogs(b.detailKey)
			}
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
	if e.Key() == tcell.KeyEscape && b.mode != "" {
		b.closeOverlay()
		return nil
	}
	if e.Rune() == 'L' && (b.mode == "" || b.mode == "details" || b.mode == "logs") {
		b.showLogs()
		return nil
	}
	if b.mode == "search" {
		return e
	}
	if e.Rune() == 'q' {
		b.app.Stop()
		return nil
	}
	if e.Rune() == 'r' {
		select {
		case b.refresh <- struct{}{}:
		default:
		}
		return nil
	}
	if b.mode != "" {
		if e.Rune() == 'j' {
			return tcell.NewEventKey(tcell.KeyDown, 0, 0)
		}
		if e.Rune() == 'k' {
			return tcell.NewEventKey(tcell.KeyUp, 0, 0)
		}
		return e
	}
	if b.extraKey(e) {
		return nil
	}
	if b.layout == "graph" && (e.Key() == tcell.KeyRight || e.Key() == tcell.KeyLeft || e.Rune() == 'h' || e.Rune() == 'l') {
		direction := 1
		if e.Key() == tcell.KeyLeft || e.Rune() == 'h' {
			direction = -1
		}
		b.panes[0].Move(direction, 0)
		b.updateStatus()
		return nil
	}
	switch {
	case e.Key() == tcell.KeyTAB || e.Key() == tcell.KeyRight || e.Rune() == 'l':
		if b.layout == "lanes" && (e.Key() == tcell.KeyRight || e.Rune() == 'l') {
			b.panes[b.focus].Move(1, 0)
		} else {
			b.focusNext(1)
		}
	case e.Key() == tcell.KeyBacktab || e.Key() == tcell.KeyLeft || e.Rune() == 'h':
		if b.layout == "lanes" && (e.Key() == tcell.KeyLeft || e.Rune() == 'h') {
			b.panes[b.focus].Move(-1, 0)
		} else {
			b.focusNext(-1)
		}
	case e.Key() == tcell.KeyUp || e.Rune() == 'k':
		b.panes[b.focus].Move(0, -1)
	case e.Key() == tcell.KeyDown || e.Rune() == 'j':
		b.panes[b.focus].Move(0, 1)
	case e.Key() == tcell.KeyEnter:
		b.showDetails()
		return nil
	case e.Rune() == 'p' || e.Rune() == 'P':
		b.chooseProject()
		return nil
	case e.Rune() == '/' || e.Key() == tcell.KeyCtrlF:
		b.search()
		return nil
	case e.Rune() == '?':
		text := "Read-only snapshot browser\nTab / ShiftTab or h / l: pane focus\nUp / Down or k / j: card selection (scrolls)\nEnter: snapshot details, arrows / PgUp / PgDn scroll\np / P: qualified project chooser\n/: ID/title search (empty clears)\nr: refresh, retaining project/state/search filters\nEsc: return to board\nq / Ctrl-C: quit\nCards and details retain Unicode; terminal font support applies.\nSource paths, IDs and revisions identify each snapshot.\n\nSource inventory (scroll with arrows/PgDn):\n"
		for i, st := range b.frame.view.Stores {
			text += fmt.Sprintf("Source %d: %s | ID %s | revision %d\n", i+1, uiText(st.Path), uiText(st.StoreID), st.Revision)
		}
		text += "\nv: lanes / dependency graph\nf: multi-select filters | d: display chooser | g: project grouping\nw: focused preset / all history | +/-: card width / lane columns\n[ / ]: reorder lane (attention stays pinned)\nGraph arrows: parent/child; +N: additional unmet dependencies\nL: selected task logs (all retained attempts; last 50 events)\n"
		v := tview.NewTextView().SetDynamicColors(true).SetScrollable(true).SetText(text)
		v.SetBorder(true).SetTitle(" Help | Esc return ")
		b.mode, b.overlay = "help", v
		b.openOverlay(v)
		return nil
	default:
		return e
	}
	b.app.SetFocus(b.panes[b.focus])
	b.updateStatus()
	return nil
}
