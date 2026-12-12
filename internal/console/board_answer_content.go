package console

import (
	"regexp"
	"strconv"
	"strings"
)

// answerContent adapts the retained prose question for presentation. It never
// changes the gate or manufactures alternatives from ordinary sentences.
type answerContent struct {
	context, question string
	options           []string
	recommended       int
}

var numberedAnswer = regexp.MustCompile(`^\s*([1-9][0-9]*)[.)]?\s+(.+?)\s*$`)

func questionContent(prose string) answerContent {
	text := strings.TrimSpace(strings.ReplaceAll(prose, "\r\n", "\n"))
	content := answerContent{question: text, recommended: -1}
	lines := strings.Split(text, "\n")
	// Only an explicit, consecutive numbered list at the end is selectable.
	// Ambiguous lists and trailing qualifications remain intact as prose.
	for start, line := range lines {
		first := numberedAnswer.FindStringSubmatch(line)
		if first == nil || first[1] != "1" || start == 0 {
			continue
		}
		var options []string
		valid := true
		for _, option := range lines[start:] {
			if strings.TrimSpace(option) == "" {
				continue
			}
			match := numberedAnswer.FindStringSubmatch(option)
			if match == nil || match[1] != strconv.Itoa(len(options)+1) {
				valid = false
				break
			}
			options = append(options, match[2])
		}
		if valid && len(options) >= 2 {
			content.question = strings.TrimSpace(strings.Join(lines[:start], "\n"))
			content.options = options
			for i, option := range options {
				if strings.Contains(strings.ToLower(option), "(recommended)") {
					content.recommended = i
					break
				}
			}
			break
		}
	}
	if split := strings.LastIndex(content.question, "\n\n"); split >= 0 {
		content.context = strings.TrimSpace(content.question[:split])
		content.question = strings.TrimSpace(content.question[split+2:])
	}
	return content
}
