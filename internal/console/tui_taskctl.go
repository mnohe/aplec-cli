package console

import (
	"fmt"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/tuingo"
)

// The donor's presentation is the baseline. Roles and qualified store identities
// remain Aplec facts, rather than creating one lane per internal status.
func (b *cardBoard) taskctlDefaults() {
	b.cardWidth = 26
	b.focused = true
	b.statesOn = true
	b.states["planning"], b.states["done"], b.states["cancelled"] = false, false, false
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

func (b *cardBoard) nativeDraw(screen tcell.Screen) {
	x, y, w, h := b.GetRect()
	if w <= 0 || h <= 0 {
		return
	}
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
	b.tabs.SetRect(x, y, w, 1)
	b.tabs.Draw(screen)
	bodyH := max(0, h-3)
	sources := map[string]int{}
	for i, s := range b.frame.view.Stores {
		sources[tuple(s.Path, s.StoreID)] = i + 1
	}
	render := func(i int) {
		p := b.panes[i]
		key := p.Selected()
		p.Clear()
		b.drawRows(p, i, b.cardWidth*max(1, b.columns[b.laneOrder[min(i, len(b.laneOrder)-1)]]), sources, key)
		if len(b.rows[i]) == 0 {
			p.Put(1, 0, "None.", tcell.StyleDefault.Dim(true))
		}
		p.Select(key)
		p.Reveal()
	}
	if b.layout == "graph" {
		render(0)
		b.panes[0].SetRect(x, y+1, w, bodyH)
		if bodyH > 0 {
			b.panes[0].Draw(screen)
		}
	} else {
		b.nativeRow.SetOrder(b.laneOrder[1:])
		b.nativeRow.SetLayFunc(func(width int) {
			var lanes []tuingo.Lane
			for _, i := range b.shownPanes() {
				name := b.laneOrder[i]
				cols := max(1, b.columns[name])
				width := 4 + cols*b.cardWidth + (cols - 1)
				if name == "Pending" {
					width = 0
				}
				render(i)
				lanes = append(lanes, tuingo.Lane{Key: name, Item: b.panes[i], Width: width})
			}
			b.nativeRow.SetLanes(lanes...)
			b.nativeRow.Reveal(b.laneOrder[b.focus])
		})
		b.nativeRow.SetFillFunc(func(width int) {
			for i, name := range b.laneOrder {
				if name == "Pending" {
					cols := max(1, (width-4+1)/(b.cardWidth+1))
					b.columns[name] = cols
					render(i)
					break
				}
			}
		})
		b.nativeRow.SetRect(x, y+1, w, bodyH)
		if bodyH > 0 {
			b.nativeRow.Draw(screen)
		}
	}
	notice := fmt.Sprintf("%d matching tasks", total)
	if len(b.frame.view.Stores) == 1 && b.frame.view.Stores[0].Commit != "" {
		notice += " | " + b.frame.view.Stores[0].Commit[:min(12, len(b.frame.view.Stores[0].Commit))]
	}
	if b.lastError != nil {
		notice = "REFRESH ERROR (retained snapshot): " + uiText(b.lastError.Error())
	} else {
		for _, r := range b.rows[b.focus] {
			if rowKey(r) == b.panes[b.focus].Selected() {
				notice += fmt.Sprintf(" | S%d | %s | %s", sources[tuple(r.StorePath, r.StoreID)], uiText(r.TaskID), uiText(r.Status))
				for _, s := range b.frame.view.Stores {
					if s.Path == r.StorePath && s.StoreID == r.StoreID {
						notice += fmt.Sprintf(" | revision %d", s.Revision)
					}
				}
				break
			}
		}
	}
	b.header.SetText(notice).SetRect(x, y+max(0, h-2), w, min(1, h))
	b.header.Draw(screen)
	keys := []string{"tab", "lane", "←↑↓→", "move", "enter", "details", "ctrl+f", "find", "v", "view", "f", "filter"}
	if b.layout == "lanes" {
		keys = append(keys, "{}", "width")
	} else {
		keys = append(keys, "d", "display")
	}
	keys = append(keys, "L", "logs", "w", "all/focused", "q", "quit")
	b.nativeFooter.Set(keys...)
	if b.statesOn || b.projectsEnabled {
		b.nativeFooter.SetText(b.nativeFooter.GetText(false) + " [#ff9800]filtered[-]")
	}
	b.nativeFooter.SetRect(x, y+max(0, h-1), w, min(1, h))
	b.nativeFooter.Draw(screen)
}
