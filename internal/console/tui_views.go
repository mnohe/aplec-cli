package console

import (
	"encoding/json"

	"fmt"
	"github.com/mnohe/aplec/internal/configfile"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/tuingo"
	"github.com/rivo/tview"
)

var boardStates = []string{"planning", "planned", "ready", "blocked", "ongoing", "stalled", "waiting", "done", "cancelled"}
var stateLanes = []string{"Needs attention", "Pending", "In progress", "Done", "Cancelled"}

func newBoardPane(title string) *tuingo.CardPane {
	return tuingo.NewCardPane(title).SetFocusColors(tcell.GetColor("#555555"), tcell.GetColor("#7aa2f7"))
}

func (f boardFrame) dependencyRows() []Row {
	var rows []Row
	for _, store := range f.view.Stores {
		if snap, ok := f.snapshots[tuple(store.Path, store.StoreID)]; ok {
			for _, task := range snap.Tasks {
				rows = append(rows, taskRow(store.Path, snap, task))
			}
		}
	}
	// Synthetic/in-memory frames may deliberately have no retained stores.
	if len(f.snapshots) == 0 {
		return f.view.Tasks
	}
	sort.Slice(rows, func(i, j int) bool { return rowKey(rows[i]) < rowKey(rows[j]) })
	return rows
}

func needsAttention(r Row) bool {
	if r.SpecificationState != "" {
		if r.ExecutionState != "blocked" || r.State == "planning" {
			return false
		}
		for _, b := range r.Blockers {
			if b.NeedsAttention && b.Kind != "specification" {
				return true
			}
		}
		return false
	}
	return (r.Decision || r.ManualAction) && r.State != "done" && r.State != "cancelled" || r.State == "waiting" && r.WaitGate != nil && r.WaitGate.Kind == "question"
}
func laneName(r Row) string {
	if needsAttention(r) {
		return "Needs attention"
	}
	if r.State == "done" {
		return "Done"
	}
	if r.State == "cancelled" {
		return "Cancelled"
	}
	switch r.State {
	case "ready":
		return "Pending"
	case "ongoing", "stalled":
		return "In progress"
	default:
		return "Pending"
	}
}
func attentionRank(r Row) int {
	if needsAttention(r) {
		return 0
	}
	if r.State == "ready" {
		return 1
	}
	if r.State == "waiting" {
		return 2
	}
	if r.State == "planning" {
		return 4
	}
	if r.State == "done" || r.State == "cancelled" {
		return 5
	}
	return 3
}

func (b *cardBoard) titles() []string {
	switch b.layout {
	case "graph":
		return []string{"Dependency graph (projection; full edges in details)"}
	case "lanes":
		return b.laneOrder
	default:
		return []string{"Work / pending", "Active / waiting", "Finished"}
	}
}

func (b *cardBoard) setLayout(layout string) {
	if len(b.panes) > 0 {
		b.viewMemory[b.layout] = tuingo.CaptureViewState(b.viewPanes(), b.titles()[b.focus])
	}
	if b.layout != layout {
		b.viewFilters[b.layout] = b.currentViewFilter()
		if filter, ok := b.viewFilters[layout]; ok {
			b.states, b.statesOn, b.focused = maps.Clone(filter.States), filter.Enabled, filter.Focused
			b.hiddenLanes = maps.Clone(filter.HiddenLanes)
		}
	}
	selected := ""
	if len(b.panes) > 0 {
		selected = b.panes[b.focus].Selected()
	}
	b.layout = layout
	b.panes = nil
	for _, title := range b.titles() {
		b.panes = append(b.panes, b.newPane(title, len(b.panes)))
	}
	b.rows = make([][]Row, len(b.panes))
	b.focus = 0
	b.configureBody()
	b.filterRows()
	for i, rows := range b.rows {
		for _, r := range rows {
			if rowKey(r) == selected {
				b.focus = i
				b.panes[i].Select(selected)
			}
		}
	}
	if memory, ok := b.viewMemory[layout]; ok {
		if key := memory.Restore(b.viewPanes()); key != "" {
			for i, name := range b.titles() {
				if name == key {
					b.focus = i
					break
				}
			}
		}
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
	b.app.SetFocus(b.panes[b.focus])
	b.updateStatus()
}

// View keys come from the layout definition, independently of decorated pane titles.
func (b *cardBoard) viewPanes() map[string]*tuingo.CardPane {
	panes := make(map[string]*tuingo.CardPane, len(b.panes))
	for i, key := range b.titles() {
		panes[key] = b.panes[i]
	}
	return panes
}

func (b *cardBoard) visible(r Row) bool {
	if r.SpecificationState != "" && r.ExecutionState == "" && r.Outcome == "" && r.ExecutionKey == "" && b.focused {
		if r.SpecificationState != "planning" || !b.statesOn || !b.states["planning"] {
			return false
		}
	}
	if b.layout == "lanes" && b.hiddenLanes[laneName(r)] {
		return false
	}
	if b.project != "" && projectKey(r) != b.project {
		return false
	}
	if b.projectsEnabled && !b.projectsOn[projectKey(r)] {
		return false
	}
	if b.statesOn && !b.states[r.Status] && !b.states[r.State] {
		return false
	}
	if b.query != "" && !strings.Contains(strings.ToLower(r.displayID()+" "+r.Title), strings.ToLower(b.query)) {
		return false
	}
	if b.focused {
		if r.WaitGate != nil && r.WaitGate.Kind == "parked" {
			return false
		}
		if (r.State == "done" || r.State == "cancelled") && !r.VerificationStale {
			now := time.Now()
			day := int(now.Weekday())
			if day == 0 {
				day = 7
			}
			since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, 1-day)
			if finishedTime(r.FinishedAt).Before(since) {
				return false
			}
		}
	}
	return true
}

func (b *cardBoard) rowPane(r Row) int {
	if b.layout == "graph" {
		return 0
	}
	if b.layout == "lanes" {
		for i, n := range b.laneOrder {
			if n == laneName(r) {
				return i
			}
		}
		return 0
	}
	return paneFor(r)
}

// The parent edge is only a layout choice. Hidden/missing/other prerequisites
// still count, and neither filtering nor layout changes scheduling eligibility.
func graphRows(rows, all []Row, grouped bool) ([]*tuingo.Node, map[string]int) {
	visible := map[string]Row{}
	index := map[string]Row{}
	parents := map[string]string{}
	other := map[string]int{}
	depKey := func(r Row, id string) string { return tuple(r.StorePath, r.StoreID, id) }
	satisfied := func(child Row, parent Row, id string) bool {
		if child.SatisfiedDependencies != nil {
			return child.SatisfiedDependencies[id]
		}
		return parent.State == "done" || parent.State == "cancelled"
	}
	for _, r := range all {
		index[depKey(r, r.TaskID)] = r
	}
	for _, r := range rows {
		visible[rowKey(r)] = r
	}
	for _, r := range rows {
		parent := ""
		unmet := 0
		for _, id := range r.Dependencies {
			d, ok := index[depKey(r, id)]
			if !ok || !satisfied(r, d, id) {
				unmet++
			}
			if ok {
				if _, shown := visible[rowKey(d)]; shown && (!grouped || projectKey(d) == projectKey(r)) {
					current := visible[parent]
					unmet := !satisfied(r, d, id)
					currentUnmet := parent != "" && !satisfied(r, current, current.TaskID)
					if parent == "" || unmet && (!currentUnmet || d.QueuePosition == 0 || current.QueuePosition == 0 || d.QueuePosition >= current.QueuePosition) || !unmet && !currentUnmet && finishedTime(d.FinishedAt).After(finishedTime(current.FinishedAt)) {
						parent = rowKey(d)
					}
				}
			}
		}
		parents[rowKey(r)] = parent
		other[rowKey(r)] = unmet
		if d, ok := visible[parent]; ok && !satisfied(r, d, d.TaskID) {
			other[rowKey(r)]--
		}
	}
	// Resolve cycle reachability once per node; long acyclic chains stay whole.
	resolved, cyclic := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		var path []string
		seen := map[string]bool{}
		p := rowKey(r)
		for p != "" && !resolved[p] && !seen[p] {
			seen[p] = true
			path = append(path, p)
			p = parents[p]
		}
		cycle := p != "" && (seen[p] || cyclic[p])
		for _, key := range path {
			resolved[key], cyclic[key] = true, cycle
		}
	}
	for _, r := range rows {
		key := rowKey(r)
		if cyclic[key] {
			if d, ok := visible[parents[key]]; ok && !satisfied(r, d, d.TaskID) {
				other[key]++
			}
			parents[key] = ""
		}
	}
	nodes := map[string]*tuingo.Node{}
	for _, r := range rows {
		nodes[rowKey(r)] = &tuingo.Node{ID: rowKey(r)}
	}
	var roots []*tuingo.Node
	for _, r := range rows {
		key := rowKey(r)
		if p := nodes[parents[key]]; p != nil {
			p.Children = append(p.Children, nodes[key])
		} else {
			roots = append(roots, nodes[key])
		}
	}
	return roots, other
}

func (b *cardBoard) card(r Row, sources map[string]int, selected string) tuingo.Card {
	palette := map[string][2]string{"ready": {"#2e7d32", "#ffffff"}, "ongoing": {"#1e5aa8", "#ffffff"}, "waiting": {"#8d6e63", "#ffffff"}, "done": {"#6a6a6a", "#ffffff"}, "cancelled": {"#b23b3b", "#ffffff"}, "planning": {"#383838", "#9a9a9a"}}
	col, ok := palette[r.State]
	if !ok {
		col = [2]string{"#4a4a4a", "#ffffff"}
	}
	if needsAttention(r) || r.VerificationStale {
		col = [2]string{"#ffb300", "#1a1a1a"}
	}
	title, body := tuingo.CardStyles(col[0], col[1], "#ececec", rowKey(r) == selected)
	if r.State == "planning" {
		title, body = title.Italic(true), body.Italic(true)
	}
	glyph := ""
	if needsAttention(r) {
		glyph = "!"
	}
	if r.Outcome == "" && r.State != "done" && r.State != "cancelled" {
		for _, blocker := range r.Blockers {
			if blocker.Kind == "question" {
				glyph = "?"
				break
			}
		}
		if r.WaitGate != nil && r.WaitGate.Kind == "question" {
			glyph = "?"
		}
	}
	if r.Verification == "failed" || r.VerificationStale {
		glyph = "!"
	}
	if r.State == "ongoing" && r.Role == "verifier" {
		glyph = "V"
	}
	label := r.displayID()
	if laneName(r) == "Pending" && r.QueuePosition > 0 {
		label = fmt.Sprintf("%d | %s", r.QueuePosition, label)
	}
	if len(sources) > 1 {
		label = fmt.Sprintf("S%d | %s", sources[tuple(r.StorePath, r.StoreID)], label)
	}
	text := r.Title
	if r.State == "ongoing" && r.Role == "verifier" {
		text = "Verification: " + text
	}
	return tuingo.Card{Label: cardText(label), Glyph: glyph, Text: cardText(text), Title: title, Body: body}
}

func (b *cardBoard) drawRows(p *tuingo.CardPane, i, cw int, sources map[string]int, key string) {
	if b.layout == "graph" {
		roots, other := graphRows(b.rows[0], b.frame.dependencyRows(), b.grouped)
		index := map[string]Row{}
		for _, r := range b.rows[0] {
			index[rowKey(r)] = r
		}
		var groups []tuingo.TreeGroup
		lastProject := ""
		for _, n := range roots {
			r := index[n.ID]
			if len(groups) == 0 || (b.grouped && projectKey(r) != lastProject) {
				lastProject = projectKey(r)
				label := ""
				if b.grouped {
					label = r.Project + " | " + r.StorePath
				}
				groups = append(groups, tuingo.TreeGroup{Label: label})
			}
			groups[len(groups)-1].Roots = append(groups[len(groups)-1].Roots, n)
		}
		p.DrawForest(groups, min(cw, b.cardWidth), func(id string) tuingo.Card {
			c := b.card(index[id], sources, key)
			if other[id] > 0 {
				c.Label += fmt.Sprintf(" +%d", other[id])
			}
			return c
		}, tcell.StyleDefault.Foreground(tcell.ColorGray))
		return
	}
	cols := 1
	if b.layout == "lanes" {
		cols = max(1, b.columns[b.laneOrder[i]])
	}
	width := max(4, cw/cols)
	if b.layout == "lanes" {
		width = b.cardWidth
	}
	items := make([]tuingo.CardItem, 0, len(b.rows[i]))
	for _, r := range b.rows[i] {
		items = append(items, tuingo.CardItem{ID: rowKey(r), Card: b.card(r, sources, key)})
	}
	p.DrawGrid(items, width, cols)
}

func (b *cardBoard) filtersDialog() {
	var c *tuingo.Checklist
	rows := func() ([]tuingo.Row, map[string]bool) {
		rr := []tuingo.Row{{Key: "projects", Label: "Filter projects (all when off)", Header: true}}
		checked := map[string]bool{"states": b.statesOn, "projects": b.projectsEnabled}
		for _, p := range b.frame.projects {
			rr = append(rr, tuingo.Row{Key: "project:" + p.key, Label: clean(p.label), Muted: !b.projectsEnabled})
			checked["project:"+p.key] = b.projectsOn[p.key]
		}
		if b.layout == "lanes" {
			for _, lane := range b.laneOrder {
				key := "lane:" + lane
				rr = append(rr, tuingo.Row{Key: key, Label: lane, Header: true})
				checked[key] = !b.hiddenLanes[lane]
			}
		}
		rr = append(rr, tuingo.Row{Key: "states", Label: "Filter states (all when off)", Header: true})
		for _, s := range boardStates {
			rr = append(rr, tuingo.Row{Key: "state:" + s, Label: strings.ToUpper(s[:1]) + s[1:], Muted: !b.statesOn})
			checked["state:"+s] = b.states[s]
		}
		return rr, checked
	}
	updateRows := func() {
		rr, ch := rows()
		c.Update(rr, ch)
	}
	c = tuingo.NewChecklist(func(key string) {
		switch {
		case key == "states":
			b.statesOn = !b.statesOn
		case key == "projects":
			b.projectsEnabled = !b.projectsEnabled
		case strings.HasPrefix(key, "lane:"):
			if b.hiddenLanes == nil {
				b.hiddenLanes = map[string]bool{}
			}
			lane := strings.TrimPrefix(key, "lane:")
			b.hiddenLanes[lane] = !b.hiddenLanes[lane]
		case strings.HasPrefix(key, "state:"):
			s := strings.TrimPrefix(key, "state:")
			b.states[s] = !b.states[s]
			b.statesOn = true
		case strings.HasPrefix(key, "project:"):
			k := strings.TrimPrefix(key, "project:")
			b.projectsOn[k] = !b.projectsOn[k]
			b.projectsEnabled = true
		}
		updateRows()
		b.filterRows()
		b.updateStatus()
	}, b.closeOverlay)
	rr, ch := rows()
	c.Show("Filters | Space toggles | Enter/Esc return", rr, ch)
	b.refreshFilters = updateRows
	b.mode, b.overlay = "filters", c
	b.openOverlay(c)
}

func (b *cardBoard) displayDialog() {
	var c *tuingo.Choice
	c = tuingo.NewChoice(func(key string) { b.grouped = key == "grouped"; b.filterRows(); c.Mark(key); b.updateStatus() }, b.closeOverlay)
	current := "flat"
	if b.grouped {
		current = "grouped"
	}
	c.Show("Graph display | Space selects | Enter/Esc return", []tuingo.Option{{Key: "flat", Label: "One dependency forest"}, {Key: "grouped", Label: "Grouped by project"}}, current)
	b.mode, b.overlay = "display", c
	b.openOverlay(c)
}

func (b *cardBoard) openOverlay(p tview.Primitive) {
	if list, ok := p.(interface {
		SetSelectedTextColor(tcell.Color) *tview.List
		SetSelectedBackgroundColor(tcell.Color) *tview.List
	}); ok {
		// The terminal's default foreground may be white, like the list highlight.
		// Set both colours so selection stays readable on light and dark terminals.
		list.SetSelectedTextColor(tcell.ColorBlack).SetSelectedBackgroundColor(tcell.ColorWhite)
	}
	if b.host != nil {
		// Aplec chooses the opening action; Tuingo owns sizing and placement.
		key := map[string]string{"find": "ctrl+f", "filters": "f", "display": "d"}[b.mode]
		if key != "" {
			b.host.OpenDialog("overlay", p, b.nativeFooter, key)
		} else {
			b.host.OpenDialog("overlay", p, nil, "")
		}
	} else {
		b.app.SetFocus(p)
	}
}

type boardSettings struct {
	Version   int                   `json:"version"`
	Layout    string                `json:"layout"`
	Grouped   bool                  `json:"grouped"`
	Focused   bool                  `json:"focused"`
	CardWidth int                   `json:"card_width"`
	StatesOn  bool                  `json:"states_on"`
	States    map[string]bool       `json:"states"`
	LaneOrder []string              `json:"lane_order"`
	Columns   map[string]int        `json:"columns"`
	Views     map[string]viewFilter `json:"views,omitempty"`
}

func validateBoardSettings(settings boardSettings) error {
	if settings.Version != 1 || (settings.Layout != "compact" && settings.Layout != "lanes" && settings.Layout != "graph") || settings.CardWidth < 12 || settings.CardWidth > 100 {
		return fmt.Errorf("invalid board settings")
	}
	return nil
}

type viewFilter struct {
	States      map[string]bool `json:"states"`
	Enabled     bool            `json:"enabled"`
	Focused     bool            `json:"focused"`
	HiddenLanes map[string]bool `json:"hidden_lanes,omitempty"`
}

func (b *cardBoard) currentViewFilter() viewFilter {
	return viewFilter{States: maps.Clone(b.states), Enabled: b.statesOn, Focused: b.focused, HiddenLanes: maps.Clone(b.hiddenLanes)}
}

func (b *cardBoard) restorePresentationSettings(path string) string {
	if err := b.restoreSettings(path); err != nil {
		b.actionNotice = "Settings ignored; automatic saving disabled: " + err.Error()
		// Keep inspection available without replacing retained bad preferences
		// with defaults. A valid selected file enables persistence again.
		return ""
	}
	return path
}

func (b *cardBoard) restoreSettings(path string) error {
	if path == "" {
		return nil
	}
	var s boardSettings
	data, err := configfile.Read(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = configfile.Decode(data, &s, false); err != nil {
		return fmt.Errorf("board settings: %w", err)
	}
	if err := validateBoardSettings(s); err != nil {
		return err
	}
	for i, name := range s.LaneOrder {
		if name == "Ongoing" {
			s.LaneOrder[i] = "In progress"
		}
	}
	if old, ok := s.Columns["Ongoing"]; ok {
		if _, exists := s.Columns["In progress"]; !exists {
			s.Columns["In progress"] = old
		}
	}
	for name, filter := range s.Views {
		if hidden, ok := filter.HiddenLanes["Ongoing"]; ok {
			filter.HiddenLanes["In progress"] = hidden
			delete(filter.HiddenLanes, "Ongoing")
		}
		s.Views[name] = filter
	}
	b.grouped, b.focused, b.cardWidth, b.statesOn = s.Grouped, s.Focused, s.CardWidth, s.StatesOn
	for _, state := range boardStates {
		if visible, ok := s.States[state]; ok {
			b.states[state] = visible
		}
	}
	order := []string{"Needs attention"}
	seen := map[string]bool{"Needs attention": true}
	for _, name := range append(s.LaneOrder, stateLanes...) {
		for _, known := range stateLanes {
			if known == name && !seen[name] {
				order = append(order, name)
				seen[name] = true
			}
		}
	}
	b.laneOrder = order
	for _, name := range order {
		b.columns[name] = max(1, s.Columns[name])
	}
	b.viewFilters = s.Views
	if b.viewFilters == nil {
		b.viewFilters = map[string]viewFilter{}
	}
	for layout, filter := range b.viewFilters {
		// Older or hand-edited settings may omit individual state values.
		// Complete the map before a dialog can toggle one of those values.
		states := maps.Clone(b.states)
		for _, state := range boardStates {
			if visible, ok := filter.States[state]; ok {
				states[state] = visible
			}
		}
		filter.States = states
		b.viewFilters[layout] = filter
	}
	b.hiddenLanes = maps.Clone(b.viewFilters[s.Layout].HiddenLanes)
	b.viewFilters[s.Layout] = b.currentViewFilter()
	b.setLayout(s.Layout)
	return nil
}
func (b *cardBoard) saveSettings(path string) error {
	if path == "" {
		return nil
	}
	data, err := b.settingsData()
	if err != nil {
		return err
	}
	return writeBoardSettings(path, data)
}

func (b *cardBoard) settingsData() ([]byte, error) {
	views := maps.Clone(b.viewFilters)
	views[b.layout] = b.currentViewFilter()
	return configfile.Encode(boardSettings{Version: 1, Layout: b.layout, Grouped: b.grouped, Focused: b.focused,
		CardWidth: b.cardWidth, StatesOn: b.statesOn, States: b.states, LaneOrder: b.laneOrder, Columns: b.columns, Views: views})
}

// requestSettings coalesces rapid changes; disk writes never run on the UI loop.
func (b *cardBoard) requestSettings() {
	if b.settingsPath == "" {
		return
	}
	data, err := b.settingsData()
	if err != nil || string(data) == b.lastSettings {
		return
	}
	b.lastSettings = string(data)
	select {
	case <-b.settingsWrites:
	default:
	}
	b.settingsWrites <- data
}

func writeBoardSettings(path string, data []byte) error {
	if path == "" {
		return nil
	}
	// Explicit legacy JSON paths retain their selected format on writes.
	if strings.EqualFold(filepath.Ext(path), ".json") {
		var value any
		if err := configfile.Decode(data, &value, false); err != nil {
			return err
		}
		var err error
		data, err = json.MarshalIndent(value, "", "  ")
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".board-settings-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(append(data, '\n'))
	}
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}

func (b *cardBoard) extraKey(e *tcell.EventKey) bool {
	if b.layout == "lanes" && (e.Key() == tcell.KeyLeft || e.Key() == tcell.KeyRight) {
		step := 1
		if e.Key() == tcell.KeyLeft {
			step = -1
		}
		if e.Modifiers()&tcell.ModCtrl != 0 {
			b.moveLane(step)
			return true
		}
		if e.Modifiers()&tcell.ModAlt != 0 {
			b.nativeRow.ScrollBy(step)
			return true
		}
	}
	switch e.Rune() {
	case 'v':
		next := map[string]string{"compact": "lanes", "lanes": "graph", "graph": "lanes"}
		b.setLayout(next[b.layout])
	case 'f':
		b.filtersDialog()
	case 'd':
		if b.layout == "graph" {
			b.displayDialog()
		}
	case 'g':
		b.grouped = !b.grouped
		b.filterRows()
		b.updateStatus()
	case 'w':
		b.focused = !b.focused
		b.statesOn = b.focused
		b.hiddenLanes = nil
		if b.focused {
			b.states["planning"], b.states["done"], b.states["cancelled"] = false, false, false
		}
		b.filterRows()
		b.updateStatus()
	case '+':
		b.cardWidth = min(100, b.cardWidth+4)
	case '-':
		b.cardWidth = max(12, b.cardWidth-4)
	case '{', '}':
		if b.layout == "lanes" && b.laneOrder[b.focus] != "Pending" {
			step := 1
			if e.Rune() == '{' {
				step = -1
			}
			name := b.laneOrder[b.focus]
			b.columns[name] = max(1, b.columns[name]+step)
		}
	case '[', ']':
		if b.layout == "lanes" {
			step := 1
			if e.Rune() == '[' {
				step = -1
			}
			b.nativeRow.ScrollBy(step)
		}
	case '<', '>':
		if b.layout == "lanes" {
			step := 1
			if e.Rune() == '<' {
				step = -1
			}
			b.moveLane(step)
		}
	default:
		return false
	}
	b.requestSettings()
	return true
}

func (b *cardBoard) moveLane(step int) {
	lane := b.laneOrder[b.focus]
	if b.nativeRow.Move(lane, step) {
		// Capture before changing the names that identify the existing panes.
		memory := tuingo.CaptureViewState(b.viewPanes(), lane)
		b.laneOrder = append([]string{"Needs attention"}, b.nativeRow.Order()...)
		b.setLayout("lanes")
		b.viewMemory["lanes"] = memory
		memory.Restore(b.viewPanes())
		for i, name := range b.laneOrder {
			if name == lane {
				b.focus = i
				break
			}
		}
		b.configureLanes()
		b.nativeRow.Reveal(lane)
		b.app.SetFocus(b.panes[b.focus])
		b.updateStatus()
	}
}

func sortAttention(rows []Row, grouped bool) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, c := rows[i], rows[j]
		if (a.State == "done" || a.State == "cancelled") && a.State == c.State {
			at, ct := finishedTime(a.FinishedAt), finishedTime(c.FinishedAt)
			if !at.Equal(ct) {
				return at.After(ct)
			}
		}
		if grouped && projectKey(a) != projectKey(c) {
			return projectKey(a) < projectKey(c)
		}
		if attentionRank(a) != attentionRank(c) {
			return attentionRank(a) < attentionRank(c)
		}
		return rowKey(a) < rowKey(c)
	})
}

func finishedTime(value string) time.Time {
	if at, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return at
	}
	at, _ := time.ParseInLocation(time.DateOnly, value, time.Local)
	return at
}

func sortQueueRows(rows []Row) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.StorePath != b.StorePath {
			return a.StorePath < b.StorePath
		}
		if a.QueuePosition != b.QueuePosition {
			if a.QueuePosition == 0 {
				return false
			}
			if b.QueuePosition == 0 {
				return true
			}
			return a.QueuePosition < b.QueuePosition
		}
		return rowKey(a) < rowKey(b)
	})
}
