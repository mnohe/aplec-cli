package core

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

// SelectIDs resolves an exact ID or a pattern whose only wildcard is '*'.
func SelectIDs(selector string, candidates []string) ([]string, error) {
	if strings.TrimSpace(selector) == "" || selector == "-" || strings.ContainsAny(selector, "?[]{}\\/\x00\r\n") {
		return nil, fmt.Errorf("invalid selector %q: use an exact ID or a quoted pattern with *", selector)
	}
	matches := make([]string, 0)
	for _, id := range candidates {
		if match, _ := path.Match(selector, id); match {
			matches = append(matches, id)
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("selector %q matched no IDs", selector)
	}
	slices.Sort(matches)
	return slices.Compact(matches), nil
}

// SelectTasks resolves canonical task IDs without applying source aliases.
func SelectTasks(s Snapshot, selector string) ([]string, error) {
	return SelectIDs(selector, slices.Collect(maps.Keys(s.Tasks)))
}

func selectionTaskIDs(s Snapshot, r Request) ([]string, error) {
	if r.TaskID != "" || (r.TaskSelector == "") == (r.TaskIDs == nil) {
		return nil, fmt.Errorf("supply exactly one task selector or list of exact task IDs")
	}
	if r.TaskSelector != "" {
		return SelectTasks(s, r.TaskSelector)
	}
	if len(r.TaskIDs) == 0 {
		return nil, fmt.Errorf("no task IDs supplied")
	}
	ids := slices.Clone(r.TaskIDs)
	for _, id := range ids {
		if _, ok := s.Tasks[id]; !ok || strings.Contains(id, "*") {
			return nil, fmt.Errorf("unknown or inexact task ID %q", id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}
