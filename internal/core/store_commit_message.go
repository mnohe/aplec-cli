package core

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// storeCommitMessage describes one published operation as
// "action(scope): title", followed by its Operation-ID and Revision trailers.
//
// The action leads the subject so history can be scanned and matched by
// operation; see storeCommitAction. Free text never enters the body: trailer
// readers such as specRevisionTrailer scan every line, so caller-supplied text
// there could forge a trailer. Task titles are collapsed onto the subject line.
func storeCommitMessage(action string, result Result) string {
	var subject strings.Builder
	subject.WriteString(action)
	switch {
	case result.Task != nil:
		subject.WriteString("(" + result.Task.ID + ")")
		if title := strings.Join(strings.Fields(result.Task.Title), " "); title != "" {
			subject.WriteString(": " + title)
		}
	case result.Resource != nil && result.Resource.Name != "":
		subject.WriteString("(" + strings.Join(strings.Fields(result.Resource.Name), " ") + ")")
	case len(result.RelatedTasks) > 0:
		ids := slices.Sorted(maps.Keys(result.RelatedTasks))
		const shown = 3
		subject.WriteString(": " + strings.Join(ids[:min(shown, len(ids))], ", "))
		if len(ids) > shown {
			subject.WriteString(" and " + strconv.Itoa(len(ids)-shown) + " more")
		}
	}
	return subject.String() + "\n\nOperation-ID: " + result.OperationID + "\nRevision: " + strconv.FormatInt(result.Revision, 10)
}

// storeCommitAction returns the operation named by a store commit subject
// written by storeCommitMessage.
func storeCommitAction(subject string) string {
	if end := strings.IndexAny(subject, "(:"); end >= 0 {
		return subject[:end]
	}
	return subject
}
