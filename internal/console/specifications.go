package console

import (
	"fmt"
	"strings"

	"github.com/mnohe/aplec/internal/core"
)

// Render only retained inputs; viewing work never rereads a mutable checkout.
func taskSpecificationText(s core.Snapshot, t core.Task) string {
	var text strings.Builder
	for _, binding := range t.Specifications {
		revision := s.Specifications[binding.ID].Revisions[binding.Baseline]
		fmt.Fprintf(&text, "%s — %s\nBaseline: %s\n", binding.ID, revision.Title, binding.Baseline)
		files := map[string]bool{}
		for _, unit := range binding.Units {
			fmt.Fprintf(&text, "Acceptance: %s / %s\n", unit.Requirement, unit.Variant)
			for _, requirement := range revision.Requirements {
				if requirement.ID == unit.Requirement && !files[requirement.Path] {
					files[requirement.Path] = true
					fmt.Fprintf(&text, "\n%s\n%s\n", requirement.Path, revision.Files[requirement.Path])
				}
			}
		}
	}
	return text.String()
}
