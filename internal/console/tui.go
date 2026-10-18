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

// tuingo's cell plane counts runes, not graphemes or terminal columns. Cards use
// printable ASCII fallbacks; the scrolling detail view retains full Unicode.
func cardText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r > 126 {
			return '?'
		}
		return r
	}, clean(s))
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
	panes                           [3]*tuingo.CardPane
	rows                            [3][]Row
	frame                           boardFrame
	project, query, mode, detailKey string
	focus                           int
	overlay                         tview.Primitive
	refresh                         chan struct{}
	results                         chan boardResult
	load                            func() (boardFrame, error)
	lastError                       error
}

// RunBoard is a bounded, read-only SQLite snapshot browser. No file watcher or
// mutation API is used; all primitive changes happen on the tview event loop.
func RunBoard(ctx context.Context, paths []string, interval time.Duration, filters Filters) error {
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
	return newCardBoard(f, load).run(ctx, interval)
}

func newCardBoard(f boardFrame, load func() (boardFrame, error)) *cardBoard {
	b := &cardBoard{Box: tview.NewBox(), app: tview.NewApplication(),
		header: tview.NewTextView().SetDynamicColors(true).SetWrap(false), status: tview.NewTextView().SetDynamicColors(true),
		refresh: make(chan struct{}, 1), results: make(chan boardResult, 1), load: load}
	for i, title := range []string{"Work / pending", "Active / waiting", "Finished"} {
		b.panes[i] = tuingo.NewCardPane(title)
	}
	b.apply(boardResult{frame: f})
	b.app.SetRoot(b, true).SetFocus(b.panes[0]).SetInputCapture(b.key)
	return b
}

func (b *cardBoard) run(ctx context.Context, interval time.Duration) error {
	ctx, cancel := context.WithCancel(ctx)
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
	defer func() { cancel(); b.app.Stop(); <-done }()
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
	}
	if b.mode == "" {
		b.app.SetFocus(b.panes[b.focus])
	}
	b.updateStatus()
}

func (b *cardBoard) filterRows() {
	var old [3]string
	for i, p := range b.panes {
		old[i] = p.Selected()
	}
	b.rows = [3][]Row{}
	for _, r := range b.frame.view.Tasks {
		if b.project != "" && projectKey(r) != b.project {
			continue
		}
		if b.query != "" && !strings.Contains(strings.ToLower(r.TaskID+" "+r.Title), strings.ToLower(b.query)) {
			continue
		}
		i := paneFor(r)
		b.rows[i] = append(b.rows[i], r)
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
}

func (b *cardBoard) updateStatus() {
	var s strings.Builder
	if b.lastError != nil {
		fmt.Fprintf(&s, "REFRESH ERROR (retained snapshot): %s\n", uiText(b.lastError.Error()))
	}
	s.WriteString("Tab/ShiftTab panes  arrows/hjkl move  Enter details  p projects  / search  r refresh  ? help  q quit\n")
	fmt.Fprintf(&s, "Search: %s | %d matching tasks\n", uiText(b.query), len(b.rows[0])+len(b.rows[1])+len(b.rows[2]))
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
	heading := "Read-only board | " + uiText(label)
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
		if i > 0 {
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
		for j, r := range b.rows[i] {
			title := tcell.StyleDefault.Foreground(tcell.ColorWhite).Background(tcell.ColorDarkSlateGray)
			if rowKey(r) == key {
				title = title.Background(tcell.ColorBlue)
			}
			p.DrawCard(rowKey(r), 0, j*4, cw, tuingo.Card{
				Label: cardText(fmt.Sprintf("S%d | %s / %s", sources[tuple(r.StorePath, r.StoreID)], r.ProjectID, r.TaskID)),
				Text:  cardText(r.Status + " | " + r.Title), Title: title, Body: tcell.StyleDefault,
			}, "")
		}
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
	if b.overlay != nil {
		b.overlay.SetRect(x, bodyY, w, max(0, h-min(2, h)-min(footer, 2)))
		b.overlay.Draw(screen)
	}
}

func (b *cardBoard) closeOverlay() {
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
	b.app.SetFocus(v)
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
	b.app.SetFocus(l)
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
	b.app.SetFocus(input)
}

func (b *cardBoard) key(e *tcell.EventKey) *tcell.EventKey {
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
	switch {
	case e.Key() == tcell.KeyTAB || e.Key() == tcell.KeyRight || e.Rune() == 'l':
		b.focus = (b.focus + 1) % 3
	case e.Key() == tcell.KeyBacktab || e.Key() == tcell.KeyLeft || e.Rune() == 'h':
		b.focus = (b.focus + 2) % 3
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
	case e.Rune() == '/':
		b.search()
		return nil
	case e.Rune() == '?':
		text := "Read-only snapshot browser\nTab / ShiftTab or h / l: pane focus\nUp / Down or k / j: card selection (scrolls)\nEnter: snapshot details, arrows / PgUp / PgDn scroll\np / P: qualified project chooser\n/: ID/title search (empty clears)\nr: refresh, retaining project/state/search filters\nEsc: return to board\nq / Ctrl-C: quit\nCards use ASCII fallbacks; details retain Unicode.\nSource paths, IDs and revisions identify each snapshot.\n\nSource inventory (scroll with arrows/PgDn):\n"
		for i, st := range b.frame.view.Stores {
			text += fmt.Sprintf("Source %d: %s | ID %s | revision %d\n", i+1, uiText(st.Path), uiText(st.StoreID), st.Revision)
		}
		v := tview.NewTextView().SetDynamicColors(true).SetScrollable(true).SetText(text)
		v.SetBorder(true).SetTitle(" Help | Esc return ")
		b.mode, b.overlay = "help", v
		b.app.SetFocus(v)
		return nil
	default:
		return e
	}
	b.app.SetFocus(b.panes[b.focus])
	b.updateStatus()
	return nil
}
