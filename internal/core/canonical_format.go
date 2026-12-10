package core

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

const CanonicalFormat = "aplec-git-yaml-asciidoc"
const CanonicalFormatVersion = 2
const markerPath = "store.yaml"

type canonicalFile struct {
	Mode string `json:"mode"`
	Data []byte `json:"data"`
}

// Receipt results are immutable wire evidence. result_json is the sole payload:
// retaining its original bytes preserves legacy receipt digests and replay
// equivalence without a second editable structured representation.
type receiptDocument struct {
	ID         string `json:"id"`
	Digest     string `json:"digest"`
	ResultJSON string `json:"result_json"`
}

var safeFilename = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func filePart(id string) string {
	base := strings.ToUpper(strings.Split(id, ".")[0])
	reserved := base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9'
	if safeFilename.MatchString(id) && !strings.HasSuffix(id, ".") && !strings.HasPrefix(id, "legacy-") && !reserved {
		return id
	}
	return "legacy-" + hex.EncodeToString([]byte(id))
}
func taskRecordPath(t Task) string {
	return "tasks/" + filePart(t.ID) + ".adoc"
}

// TaskRecordPath is the canonical relative path of a task's AsciiDoc record.
// Authored content is editable; coordination changes use guarded operations.
func TaskRecordPath(t Task) string { return taskRecordPath(t) }
func displayTitle(title string) string {
	return strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(title)
}
func recordHeader(kind, id, title string) string {
	return "[[aplec-" + kind + "-" + filePart(id) + "]]\n= " + displayTitle(id) + ": " + displayTitle(title) + "\n"
}
func splitDocument(raw []byte) (map[string]any, string, error) {
	if !utf8.Valid(raw) || bytes.ContainsAny(raw, "\x00") || !bytes.HasPrefix(raw, []byte("---\n")) {
		return nil, "", fmt.Errorf("record requires UTF-8 YAML front matter at byte zero")
	}
	end := bytes.Index(raw[4:], []byte("\n---\n"))
	if end < 0 {
		return nil, "", fmt.Errorf("front matter delimiter missing")
	}
	end += 4
	var front map[string]any
	if err := unmarshalYAML(raw[4:end+1], &front); err != nil {
		return nil, "", err
	}
	if len(front) != 1 {
		return nil, "", fmt.Errorf("front matter must contain only aplec")
	}
	record, ok := front["aplec"].(map[string]any)
	if !ok {
		return nil, "", fmt.Errorf("aplec front matter must be mapping")
	}
	return record, string(raw[end+5:]), nil
}

var reservedAnchorLine = regexp.MustCompile(`(?m)^\[\[(aplec-[A-Za-z0-9_-]+)\]\]\n`)

func anchorPosition(body, name string) (int, int) {
	position := -1
	count := 0
	for _, match := range reservedAnchorLine.FindAllStringSubmatchIndex(body, -1) {
		if body[match[2]:match[3]] == name {
			position = match[0]
			count++
		}
	}
	return position, count
}
func sectionRange(body, anchor string) (int, int, int, error) {
	start, count := anchorPosition(body, anchor)
	if count != 1 {
		return 0, 0, 0, fmt.Errorf("narrative reference %s must resolve exactly once", anchor)
	}
	content := start + len("[["+anchor+"]]\n")
	headingEnd := strings.Index(body[content:], "\n\n")
	if headingEnd < 0 || !strings.HasPrefix(body[content:], "==") {
		return 0, 0, 0, fmt.Errorf("narrative reference requires a heading")
	}
	content += headingEnd + 2
	end := len(body)
	for _, match := range reservedAnchorLine.FindAllStringIndex(body[content:], -1) {
		end = content + match[0]
		break
	}
	if end <= content || body[end-1] != '\n' {
		return 0, 0, 0, fmt.Errorf("narrative section lacks terminating LF")
	}
	return start, content, end, nil
}
func narrative(body, ref string) (string, error) {
	if !strings.HasPrefix(ref, "adocref:") {
		return ref, nil
	}
	anchor := strings.TrimPrefix(ref, "adocref:")
	if !strings.HasPrefix(anchor, "aplec-field-") {
		return "", fmt.Errorf("unsupported narrative reference %s", ref)
	}
	_, content, end, err := sectionRange(body, anchor)
	if err != nil {
		return "", err
	}
	value := body[content : end-1]
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("empty narrative reference")
	}
	return value, nil
}
func narrativeSlots(record map[string]any, fn func(string, any) (any, error)) error {
	for _, key := range []string{"description", "scope", "status", "notes"} {
		if value, ok := record[key]; ok {
			next, err := fn(key, value)
			if err != nil {
				return err
			}
			record[key] = next
		}
	}
	for _, key := range []string{"steps", "acceptance_criteria"} {
		if values, ok := record[key].([]any); ok {
			for i, value := range values {
				next, err := fn(fmt.Sprintf("%s-%d", key, i+1), value)
				if err != nil {
					return err
				}
				values[i] = next
			}
			record[key] = values
		}
	}
	if evidence, ok := record["evidence"].([]any); ok {
		for i, value := range evidence {
			if mapping, ok := value.(map[string]any); ok {
				if summary, ok := mapping["summary"]; ok {
					next, err := fn(fmt.Sprintf("evidence-%d", i+1), summary)
					if err != nil {
						return err
					}
					mapping["summary"] = next
				}
			}
		}
	}
	return nil
}
func decodeDocument(raw []byte, kind, id string, out any) error {
	record, body, err := splitDocument(raw)
	if err != nil {
		return err
	}
	if kind == "task" {
		if _, shadow := record["history"]; shadow {
			return fmt.Errorf("inline task history is forbidden")
		}
	}
	title, _ := record["title"].(string)
	if record["id"] != id || !strings.HasPrefix(body, recordHeader(kind, id, title)) {
		return fmt.Errorf("record identity/title/body contract mismatch")
	}
	preamble := body
	if first := reservedAnchorLine.FindStringIndex(strings.TrimPrefix(body, recordHeader(kind, id, title))); first != nil {
		preamble = body[:len(recordHeader(kind, id, title))+first[0]]
	}
	if strings.Contains(preamble, "\n:state:") || strings.Contains(preamble, "\n:status:") {
		return fmt.Errorf("legacy machine state attributes are forbidden in body")
	}
	if err = narrativeSlots(record, func(_ string, value any) (any, error) {
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("narrative field must be string")
		}
		return narrative(body, text)
	}); err != nil {
		return err
	}
	rawJSON, err := json.Marshal(record)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(rawJSON))
	decoder.DisallowUnknownFields()
	return decoder.Decode(out)
}
func renderDocument(value any, kind, id, title string, old []byte) ([]byte, error) {
	generic, err := genericJSON(value)
	if err != nil {
		return nil, err
	}
	record := generic.(map[string]any)
	delete(record, "history")
	body := recordHeader(kind, id, title) + "\n// Workflow fields in YAML front matter are authoritative. Narrative fields reference the sections below.\n\n[[aplec-end]]\n"
	oldRefs := map[string]string{}
	if len(old) > 0 {
		front, existing, err := splitDocument(old)
		if err != nil {
			return nil, err
		}
		oldID, _ := front["id"].(string)
		oldTitle, _ := front["title"].(string)
		header := recordHeader(kind, oldID, oldTitle)
		if !strings.HasPrefix(existing, header) {
			return nil, fmt.Errorf("existing body contract mismatch")
		}
		body = recordHeader(kind, id, title) + strings.TrimPrefix(existing, header)
		_ = narrativeSlots(front, func(name string, value any) (any, error) {
			if text, ok := value.(string); ok && strings.HasPrefix(text, "adocref:") {
				oldRefs[name] = text
			}
			return value, nil
		})
	}
	usedNames := map[string]bool{}
	err = narrativeSlots(record, func(name string, value any) (any, error) {
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("narrative field must be string")
		}
		if strings.TrimSpace(text) == "" {
			return text, nil
		}
		usedNames[name] = true
		if reservedAnchorLine.MatchString(text) || strings.ContainsAny(text, "\x00") || !utf8.ValidString(text) {
			return nil, fmt.Errorf("narrative contains reserved anchor or invalid text")
		}
		anchor := "aplec-field-" + strings.ReplaceAll(name, "_", "-")
		ref := "adocref:" + anchor
		if prior, ok := oldRefs[name]; ok {
			ref = prior
			anchor = strings.TrimPrefix(ref, "adocref:")
			_, content, end, err := sectionRange(body, anchor)
			if err != nil {
				return nil, err
			}
			body = body[:content] + text + "\n" + body[end:]
		} else {
			group, heading, rank := narrativeHeading(name)
			section := "[[" + anchor + "]]\n" + heading + "\n\n" + text + "\n"
			groupMarker := "[[aplec-group-" + fmt.Sprint(rank) + "]]\n"
			if _, count := anchorPosition(body, "aplec-group-"+fmt.Sprint(rank)); count == 0 {
				section = groupMarker + "== " + group + "\n\n" + section
			}
			endPosition, endCount := anchorPosition(body, "aplec-end")
			if endCount != 1 {
				return nil, fmt.Errorf("record body must contain one aplec end marker")
			}
			position := endPosition
			for next := rank + 1; next <= 4; next++ {
				if at, count := anchorPosition(body, "aplec-group-"+fmt.Sprint(next)); count == 1 && at < position {
					position = at
				}
			}
			body = body[:position] + section + body[position:]
		}
		return ref, nil
	})
	if err != nil {
		return nil, err
	}
	for name, ref := range oldRefs {
		if usedNames[name] {
			continue
		}
		anchor := strings.TrimPrefix(ref, "adocref:")
		start, _, end, err := sectionRange(body, anchor)
		if err != nil {
			return nil, err
		}
		body = body[:start] + body[end:]
	}
	front, err := marshalYAML(map[string]any{"aplec": record})
	if err != nil {
		return nil, err
	}
	return append(append([]byte("---\n"), front...), []byte("---\n"+body)...), nil
}
func safeGitPath(p string) bool {
	if p == "" || p == "." || !utf8.ValidString(p) || path.Clean(p) != p || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "../") || strings.ContainsAny(p, "\\\x00\r\n") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		fold := strings.ToLower(strings.TrimRight(part, ". "))
		if fold == ".git" || strings.HasPrefix(fold, ".git~") || strings.HasPrefix(fold, "git~") || strings.ContainsAny(part, "<>:\"|?*") || strings.TrimRight(part, ". ") != part {
			return false
		}
		for _, r := range part {
			if r < 32 || r == 127 {
				return false
			}
		}
	}
	return true
}
func narrativeHeading(name string) (group, heading string, rank int) {
	switch {
	case name == "description":
		return "Description", "=== Purpose", 0
	case name == "scope":
		return "Scope", "=== Outcome and boundaries", 1
	case name == "status":
		return "Status", "=== Current progress", 2
	case name == "notes":
		return "Notes", "=== Working notes", 3
	case strings.HasPrefix(name, "steps-"):
		return "Steps", "=== Step " + strings.TrimPrefix(name, "steps-"), 2
	case strings.HasPrefix(name, "acceptance_criteria-"):
		return "Acceptance criteria", "=== Criterion " + strings.TrimPrefix(name, "acceptance_criteria-"), 3
	default:
		return "Evidence", "=== Evidence " + strings.TrimPrefix(name, "evidence-"), 4
	}
}

const maxCanonicalFileBytes = 64 * 1024 * 1024
const maxCanonicalTreeBytes = 256 * 1024 * 1024
const maxPortableBackupBytes = 512 * 1024 * 1024

func validateFileMap(files map[string]canonicalFile) error {
	if len(files) > 100000 {
		return fmt.Errorf("canonical file count bound exceeded")
	}
	names := map[string]string{}
	var total int64
	for name, file := range files {
		if !safeGitPath(name) {
			return fmt.Errorf("unsafe canonical file path %q", name)
		}
		if file.Mode != "100644" && file.Mode != "100755" && file.Mode != "120000" {
			return fmt.Errorf("unsupported canonical file mode")
		}
		if len(file.Data) > maxCanonicalFileBytes {
			return fmt.Errorf("canonical file size bound exceeded")
		}
		total += int64(len(file.Data))
		if total > maxCanonicalTreeBytes {
			return fmt.Errorf("canonical tree size bound exceeded")
		}
		fold := strings.ToLower(name)
		if prior, ok := names[fold]; ok && prior != name {
			return fmt.Errorf("case-colliding canonical paths")
		}
		names[fold] = name
	}
	for name := range files {
		parts := strings.Split(strings.ToLower(name), "/")
		for i := 1; i < len(parts); i++ {
			if _, ok := names[strings.Join(parts[:i], "/")]; ok {
				return fmt.Errorf("file/directory prefix collision")
			}
		}
	}
	if file, ok := files[markerPath]; ok && file.Mode != "100644" {
		return fmt.Errorf("canonical marker must be a regular file")
	}
	return nil
}
