package core

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

func validGrouping(label string) bool {
	if len(label) > 256 || !utf8.ValidString(label) || strings.TrimSpace(label) != label {
		return false
	}
	for _, r := range label {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// Groupings derives presentation choices from task attributes. The empty key
// represents ungrouped work; this view owns no policy, authority or lifecycle.
func (s Snapshot) Groupings() map[string]string {
	groups := map[string]string{}
	for _, task := range s.Tasks {
		groups[task.Project] = task.Project
	}
	return groups
}
