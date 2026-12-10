package console

import (
	"fmt"

	"github.com/mnohe/tuingo"
)

// The donor's presentation is the baseline. Roles and qualified store identities
// remain Aplec facts, rather than creating one lane per internal status.
func (b *cardBoard) taskctlDefaults() {
	b.cardWidth = 26
	b.focused = true
	b.statesOn = true
	b.states["planning"], b.states["done"], b.states["cancelled"] = false, true, false
	b.viewFilters["lanes"], b.viewFilters["graph"] = b.currentViewFilter(), b.currentViewFilter()
	b.setLayout("lanes")
}

func (b *cardBoard) shownPanes() []int {
	var out []int
	for i := range b.panes {
		if b.layout != "lanes" || b.laneOrder[i] == "Pending" || len(b.rows[i]) > 0 {
			out = append(out, i)
		}
	}
	return out
}

func (b *cardBoard) focusNext(step int) {
	if b.layout == "lanes" {
		b.configureLanes()
		key := b.nativeRow.FocusNext(b.laneOrder[b.focus], step)
		for i, name := range b.laneOrder {
			if name == key {
				b.focus = i
				break
			}
		}
		return
	}
	shown := b.shownPanes()
	at := 0
	for j, i := range shown {
		if i == b.focus {
			at = j
			break
		}
	}
	b.focus = shown[(at+step+len(shown))%len(shown)]
}

func (b *cardBoard) newPane(title string, i int) *tuingo.CardPane {
	return newBoardPane(title).SetEmptyText("None.").SetSelectedFunc(b.showDetailsFor).
		SetChangedFunc(b.updateStatus).SetRenderFunc(func(p *tuingo.CardPane, width int) {
		sources := map[string]int{}
		for j, s := range b.frame.view.Stores {
			sources[tuple(s.Path, s.StoreID)] = j + 1
		}
		b.drawRows(p, i, width, sources, p.Selected())
	})
}

// Compose Tuingo primitives; all rectangles, clipping and plane layout live there.
func (b *cardBoard) configureBody() {
	switch b.layout {
	case "graph":
		b.SetBody(b.panes[0])
	case "lanes":
		b.nativeRow.SetOrder(b.laneOrder[1:])
		b.nativeRow.SetLayFunc(func(int) { b.configureLanes() })
		b.nativeRow.SetFillFunc(func(width int) {
			b.columns["Pending"] = max(1, (width-3)/(b.cardWidth+1))
		})
		b.SetBody(b.nativeRow)
	default:
		b.SetBody(tuingo.Split(false, tuingo.Part{Item: b.panes[0], Weight: 3},
			tuingo.Part{Item: tuingo.Split(true, tuingo.Part{Item: b.panes[1]}, tuingo.Part{Item: b.panes[2]}), Weight: 2}))
	}
}

func (b *cardBoard) configureLanes() {
	var lanes []tuingo.Lane
	for _, i := range b.shownPanes() {
		name := b.laneOrder[i]
		cols := max(1, b.columns[name])
		width := 4 + cols*b.cardWidth + cols - 1
		if name == "Pending" {
			width = 0
		}
		lanes = append(lanes, tuingo.Lane{Key: name, Item: b.panes[i], Width: width})
	}
	b.nativeRow.SetLanes(lanes...)
}

func (b *cardBoard) updateChrome() {
	active := 0
	if b.layout == "graph" {
		active = 1
	}
	b.tabs.Set([]string{"Lanes", "Graph"}, active)
	total := 0
	for _, rows := range b.rows {
		total += len(rows)
	}
	b.tabs.SetStamp(fmt.Sprintf("%d tasks", total))
	notice := fmt.Sprintf("%d matching tasks", total)
	selected := false
	if b.lastError != nil {
		notice = "REFRESH ERROR (retained snapshot): " + uiText(b.lastError.Error())
	} else {
		for _, r := range b.rows[b.focus] {
			if rowKey(r) == b.panes[b.focus].Selected() {
				selected = true
				notice += fmt.Sprintf(" | %s | %s", uiText(r.displayID()), uiText(r.Status))
				for i, s := range b.frame.view.Stores {
					if s.Path == r.StorePath && s.StoreID == r.StoreID {
						notice += fmt.Sprintf(" | S%d | revision %d | %s", i+1, s.Revision, uiText(s.StoreID))
						if s.QueueFocus {
							notice += " | Queue focus: automatic refill off"
						}
						break
					}
				}
				break
			}
		}
	}
	if !selected && b.lastError == nil && len(b.frame.view.Stores) > 0 {
		notice += fmt.Sprintf(" | revision %d", b.frame.view.Stores[0].Revision)
		if b.frame.view.Stores[0].QueueFocus {
			notice += " | Queue focus: automatic refill off"
		}
	}
	b.Status.SetText(notice)
	if b.actionNotice != "" {
		b.Status.SetText(uiText(b.actionNotice) + " | " + notice)
	}
	keys := []string{"tab", "lane", "←↑↓→", "move", "enter", "details", "ctrl+f", "find", "v", "view", "f", "filter"}
	if b.layout == "lanes" {
		keys = append(keys, "{}", "columns", "<>", "order", "[]", "scroll")
	} else {
		keys = append(keys, "d", "display")
	}
	keys = append(keys, "w", "all/focused", "q", "quit")
	b.nativeFooter.Set(keys...)
	lanesFiltered := false
	if b.layout == "lanes" {
		for _, hidden := range b.hiddenLanes {
			lanesFiltered = lanesFiltered || hidden
		}
	}
	if b.statesOn || b.projectsEnabled || lanesFiltered {
		b.nativeFooter.SetText(b.nativeFooter.GetText(false) + " [#ff9800]filtered[-]")
	}
}
