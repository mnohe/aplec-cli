// Package guard detects task-store references on product-facing surfaces.
// It supplies a generic hook primitive without imposing a company's workflow.
package guard

import (
	"sort"
	"strings"
	"unicode/utf8"
)

type Finding struct {
	Reference string `json:"reference"`
	Line      int    `json:"line"`
	Column    int    `json:"column"`
}

// AddedContent checks the new side of a staged patch. Removing a leaked
// reference must not itself be rejected because the old line names that task.
func AddedContent(diff string) string {
	var added []string
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "rename to ") {
			added = append(added, line)
		}
	}
	return strings.Join(added, "\n")
}

// Check matches complete known task references, case-insensitively. A longer
// identifier containing the same prefix is not mistaken for the shorter task.
func Check(content string, references []string) []Finding {
	var findings []Finding
	seen := map[string]bool{}
	lines := strings.Split(content, "\n")
	fold := func(value string) string {
		data := []byte(value)
		for i, b := range data {
			if b >= 'a' && b <= 'z' {
				data[i] = b - 'a' + 'A'
			}
		}
		return string(data)
	}
	upperLines := make([]string, len(lines))
	for i, text := range lines {
		upperLines[i] = fold(text)
	}
	word := func(b byte) bool { return b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' }
	for _, reference := range references {
		id := fold(reference)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		for line, text := range lines {
			upper := upperLines[line]
			for offset := 0; offset < len(upper); {
				at := strings.Index(upper[offset:], id)
				if at < 0 {
					break
				}
				at += offset
				end := at + len(id)
				if (at == 0 || !word(upper[at-1])) && (end == len(upper) || !word(upper[end])) {
					findings = append(findings, Finding{Reference: reference, Line: line + 1, Column: utf8.RuneCountInString(text[:at]) + 1})
				}
				offset = end
			}
		}
	}
	sort.Slice(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		return a.Reference < b.Reference
	})
	return findings
}
