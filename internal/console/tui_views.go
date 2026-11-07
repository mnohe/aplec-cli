package console

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/tuingo"
	"github.com/rivo/tview"
)

var boardStates = []string{"planning", "eligible", "blocked", "ongoing", "question", "paused", "verifying", "verification", "review", "environment", "pr", "merge", "closure", "done", "cancelled"}
var stateLanes = []string{"Needs attention", "Pending", "Ongoing", "Done", "Cancelled"}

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
	return r.Status == "question" || r.Verification == "failed" || r.Status == "review" || r.Status == "environment"
}
func laneName(r Row) string {
	if r.State == "done" {
		return "Done"
	}
	if r.State == "cancelled" {
		return "Cancelled"
	}
	if needsAttention(r) {
		return "Needs attention"
	}
	switch r.Status {
	case "eligible", "blocked", "ready":
		return "Pending"
	case "ongoing":
		return "Ongoing"
	case "verifying":
		return "Ongoing"
	default:
		return "Pending"
	}
}
func attentionRank(r Row) int {
	if needsAttention(r) {
		return 0
	}
	if r.Status == "eligible" {
		return 1
	}
	if r.Status == "blocked" {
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
	selected := ""
	if len(b.panes) > 0 {
		selected = b.panes[b.focus].Selected()
	}
	b.layout = layout
	b.panes = nil
	for _, title := range b.titles() {
		b.panes = append(b.panes, newBoardPane(title))
	}
	b.rows = make([][]Row, len(b.panes))
	b.focus = 0
	b.filterRows()
	for i, rows := range b.rows {
		for _, r := range rows {
			if rowKey(r) == selected {
				b.focus = i
				b.panes[i].Select(selected)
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

func (b *cardBoard) visible(r Row) bool {
	if b.project != "" && projectKey(r) != b.project {
		return false
	}
	if b.projectsEnabled && !b.projectsOn[projectKey(r)] {
		return false
	}
	if b.statesOn && !b.states[r.Status] && !b.states[r.State] {
		return false
	}
	if b.query != "" && !strings.Contains(strings.ToLower(r.TaskID+" "+r.Title), strings.ToLower(b.query)) {
		return false
	}
	if b.focused {
		if r.State == "planning" {
			return false
		}
		if r.State == "done" || r.State == "cancelled" {
			snap := b.frame.snapshots[tuple(r.StorePath, r.StoreID)]
			task := snap.Tasks[r.TaskID]
			now := time.Now()
			day := int(now.Weekday())
			if day == 0 {
				day = 7
			}
			since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, 1-day)
			recent := false
			for _, e := range task.History {
				if e.Action == "task.complete" || e.Action == "task.cancel" {
					at, err := time.Parse(time.RFC3339Nano, e.At)
					if err == nil && !at.Before(since) {
						recent = true
					}
				}
			}
			if !recent {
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
			if !ok || d.State != "done" {
				unmet++
			}
			if ok {
				if _, shown := visible[rowKey(d)]; shown && (!grouped || projectKey(d) == projectKey(r)) {
					if parent == "" || d.State != "done" {
						parent = rowKey(d)
					}
				}
			}
		}
		parents[rowKey(r)] = parent
		other[rowKey(r)] = unmet
		if d, ok := visible[parent]; ok && d.State != "done" {
			other[rowKey(r)]--
		}
	}
	// Break cycles and long chains into visible roots. Bound the cell plane's
	// horizontal expansion; details keep all edges, including split chains.
	for _, r := range rows {
		key := rowKey(r)
		seen := map[string]bool{key: true}
		p := parents[key]
		depth := 0
		for p != "" && !seen[p] && depth < 8 {
			seen[p] = true
			p = parents[p]
			depth++
		}
		if p != "" {
			if d, ok := visible[parents[key]]; ok && d.State != "done" {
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
	palette := map[string][2]string{"eligible": {"#2e7d32", "#ffffff"}, "ongoing": {"#1e5aa8", "#ffffff"}, "verifying": {"#1e5aa8", "#ffffff"}, "question": {"#ffb300", "#1a1a1a"}, "review": {"#7b1fa2", "#ffffff"}, "verification": {"#7b1fa2", "#ffffff"}, "environment": {"#7b1fa2", "#ffffff"}, "pr": {"#4fc3f7", "#1a1a1a"}, "merge": {"#4fc3f7", "#1a1a1a"}, "paused": {"#8d6e63", "#ffffff"}, "done": {"#6a6a6a", "#ffffff"}, "cancelled": {"#b23b3b", "#ffffff"}, "blocked": {"#4a4a4a", "#ffffff"}, "planning": {"#383838", "#9a9a9a"}}
	col, ok := palette[r.Status]
	if !ok {
		col = [2]string{"#4a4a4a", "#ffffff"}
	}
	title, body := tuingo.CardStyles(col[0], col[1], "#ececec", rowKey(r) == selected)
	if r.Status == "planning" {
		title, body = title.Italic(true), body.Italic(true)
	}
	glyph := ""
	if r.Status == "question" {
		glyph = "?"
	}
	if r.Verification == "failed" {
		glyph = "!"
	}
	if r.Status == "review" {
		glyph = "✓"
	}
	if r.Status == "verifying" {
		glyph = "V"
	}
	label := r.TaskID
	if len(sources) > 1 {
		label = fmt.Sprintf("S%d | %s", sources[tuple(r.StorePath, r.StoreID)], label)
	}
	text := r.Title
	if r.Status == "verifying" {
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
		y := 0
		lastProject := ""
		for _, n := range roots {
			r := index[n.ID]
			if b.grouped && projectKey(r) != lastProject {
				lastProject = projectKey(r)
				p.Put(0, y, cardText(r.ProjectID+" | "+r.StorePath), tcell.StyleDefault.Bold(true))
				y++
			}
			y += p.DrawTree(n, 0, y, min(cw, b.cardWidth), func(id string) tuingo.Card {
				c := b.card(index[id], sources, key)
				if other[id] > 0 {
					c.Label += fmt.Sprintf(" +%d", other[id])
				}
				return c
			}, tcell.StyleDefault.Foreground(tcell.ColorGray)) + 1
		}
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
	for j, r := range b.rows[i] {
		parent := ""
		if j%cols > 0 {
			parent = rowKey(b.rows[i][j-1])
		}
		p.DrawCard(rowKey(r), (j%cols)*(width+1), (j/cols)*4, width, b.card(r, sources, key), parent)
	}
}

func (b *cardBoard) filtersDialog() {
	var c *tuingo.Checklist
	rows := func() ([]tuingo.Row, map[string]bool) {
		rr := []tuingo.Row{{Key: "states", Label: "Filter states", Header: true}}
		checked := map[string]bool{"states": b.statesOn, "projects": b.projectsEnabled}
		for _, s := range boardStates {
			rr = append(rr, tuingo.Row{Key: "state:" + s, Label: s, Muted: !b.statesOn})
			checked["state:"+s] = b.states[s]
		}
		rr = append(rr, tuingo.Row{Key: "projects", Label: "Filter projects (all when off)", Header: true})
		for _, p := range b.frame.projects {
			rr = append(rr, tuingo.Row{Key: "project:" + p.key, Label: clean(p.label), Muted: !b.projectsEnabled})
			checked["project:"+p.key] = b.projectsOn[p.key]
		}
		return rr, checked
	}
	var lastRows []tuingo.Row
	updateRows := func() {
		at := c.GetCurrentItem()
		highlight := ""
		if at >= 0 && at < len(lastRows) {
			highlight = lastRows[at].Key
		}
		rr, ch := rows()
		c.Mark(rr, ch)
		for i, r := range rr {
			if r.Key == highlight {
				c.SetCurrentItem(i)
				break
			}
		}
		lastRows = rr
	}
	c = tuingo.NewChecklist(func(key string) {
		switch {
		case key == "states":
			b.statesOn = !b.statesOn
		case key == "projects":
			b.projectsEnabled = !b.projectsEnabled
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
	lastRows = rr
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
	if b.host != nil {
		b.host.Open("overlay", p)
	} else {
		b.app.SetFocus(p)
	}
}

type boardSettings struct {
	Version   int             `json:"version"`
	Layout    string          `json:"layout"`
	Grouped   bool            `json:"grouped"`
	Focused   bool            `json:"focused"`
	CardWidth int             `json:"card_width"`
	StatesOn  bool            `json:"states_on"`
	States    map[string]bool `json:"states"`
	LaneOrder []string        `json:"lane_order"`
	Columns   map[string]int  `json:"columns"`
}

func (b *cardBoard) restoreSettings(path string) error {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var s boardSettings
	if err = json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("board settings: %w", err)
	}
	if s.Version != 1 || (s.Layout != "compact" && s.Layout != "lanes" && s.Layout != "graph") || s.CardWidth < 12 || s.CardWidth > 100 {
		return fmt.Errorf("invalid board settings")
	}
	b.grouped, b.focused, b.cardWidth, b.statesOn = s.Grouped, s.Focused, s.CardWidth, s.StatesOn
	for _, state := range boardStates {
		b.states[state] = s.States[state]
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
		b.columns[name] = min(4, max(1, s.Columns[name]))
	}
	b.setLayout(s.Layout)
	return nil
}
func (b *cardBoard) saveSettings(path string) error {
	if path == "" {
		return nil
	}
	s := boardSettings{1, b.layout, b.grouped, b.focused, b.cardWidth, b.statesOn, b.states, b.laneOrder, b.columns}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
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
	switch e.Rune() {
	case 'v':
		next := map[string]string{"compact": "lanes", "lanes": "graph", "graph": "lanes"}
		b.setLayout(next[b.layout])
	case 'f':
		b.filtersDialog()
	case 'd':
		b.displayDialog()
	case 'g':
		b.grouped = !b.grouped
		b.filterRows()
		b.updateStatus()
	case 'w':
		b.focused = !b.focused
		b.statesOn = b.focused
		if b.focused {
			b.states["planning"], b.states["done"], b.states["cancelled"] = false, false, false
		}
		b.filterRows()
		b.updateStatus()
	case '+', '}':
		b.cardWidth = min(100, b.cardWidth+4)
		if b.layout == "lanes" {
			b.columns[b.laneOrder[b.focus]] = min(4, b.columns[b.laneOrder[b.focus]]+1)
		}
	case '-', '{':
		b.cardWidth = max(12, b.cardWidth-4)
		if b.layout == "lanes" {
			b.columns[b.laneOrder[b.focus]] = max(1, b.columns[b.laneOrder[b.focus]]-1)
		}
	case '[', ']':
		if b.layout == "lanes" && b.focus > 0 {
			j := b.focus - 1
			if e.Rune() == ']' {
				j = b.focus + 1
			}
			if j > 0 && j < len(b.laneOrder) {
				b.laneOrder[b.focus], b.laneOrder[j] = b.laneOrder[j], b.laneOrder[b.focus]
				b.setLayout("lanes")
			}
		}
	default:
		return false
	}
	return true
}

func sortAttention(rows []Row, grouped bool) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, c := rows[i], rows[j]
		if grouped && projectKey(a) != projectKey(c) {
			return projectKey(a) < projectKey(c)
		}
		if attentionRank(a) != attentionRank(c) {
			return attentionRank(a) < attentionRank(c)
		}
		return rowKey(a) < rowKey(c)
	})
}
