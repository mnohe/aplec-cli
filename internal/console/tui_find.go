package console

import (
	"sort"
	"strings"

	"github.com/mnohe/tuingo"
)

// Find opens a task independently of presentation filters. The query policy and
// qualified identities belong to Aplec; the finder interaction belongs to Tuingo.
func (b *cardBoard) find() {
	f := tuingo.NewFinder(func(query string) []tuingo.FindItem {
		query = strings.ToLower(strings.TrimSpace(query))
		var found []tuingo.FindItem
		exact := map[string]bool{}
		for _, r := range b.frame.view.Tasks {
			if query != "" && !matchesTaskQuery(r, query) {
				continue
			}
			label := r.displayID()
			if len(b.frame.view.Stores) > 1 {
				label += " | " + r.StorePath
			}
			found = append(found, tuingo.FindItem{Key: rowKey(r), Label: label, Text: r.Title})
			exact[rowKey(r)] = strings.EqualFold(r.TaskID, query) || strings.EqualFold(r.displayID(), query)
		}
		sort.SliceStable(found, func(i, j int) bool {
			return exact[found[i].Key] && !exact[found[j].Key]
		})
		return found
	}, func(key string) { b.closeOverlay(); b.showDetailsFor(key) }, b.closeOverlay)
	b.mode, b.overlay = "find", f
	b.openOverlay(f)
}

func matchesTaskQuery(r Row, query string) bool {
	query = strings.ToLower(query)
	if strings.Contains(strings.ToLower(r.Title), query) || strings.Contains(strings.ToLower(r.displayID()), query) {
		return true
	}
	id := strings.ToLower(r.TaskID)
	for _, word := range strings.FieldsFunc(query, func(c rune) bool { return c == '-' || c == ' ' || c == '\t' }) {
		at := strings.Index(id, word)
		if at < 0 {
			return false
		}
		id = id[at+len(word):]
	}
	return true
}
