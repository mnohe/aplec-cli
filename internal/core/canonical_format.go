package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const CanonicalFormat = "aplec-git-yaml-asciidoc"
const CanonicalFormatVersion = 1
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
type historyDocument struct {
	Events map[string]Event    `json:"events"`
	Store  []string            `json:"store"`
	Tasks  map[string][]string `json:"tasks"`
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
	return "projects/" + filePart(t.ProjectID) + "/tasks/" + filePart(t.ID) + ".adoc"
}
func projectRecordPath(p Project) string { return "projects/" + filePart(p.ID) + "/project.adoc" }
func encodeHistory(s Snapshot) historyDocument {
	h := historyDocument{Events: map[string]Event{}, Store: []string{}, Tasks: map[string][]string{}}
	add := func(event Event) string {
		raw, _ := json.Marshal(event)
		sum := sha256.Sum256(raw)
		id := "event-" + hex.EncodeToString(sum[:])
		h.Events[id] = event
		return id
	}
	for _, e := range s.History {
		h.Store = append(h.Store, add(e))
	}
	for id, t := range s.Tasks {
		var ids []string
		for _, e := range t.History {
			ids = append(ids, add(e))
		}
		if ids == nil {
			ids = []string{}
		}
		h.Tasks[id] = ids
	}
	return h
}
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
	for _, key := range []string{"description", "scope"} {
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
func renderFiles(s Snapshot, receipts []receipt, old map[string]canonicalFile) (map[string]canonicalFile, error) {
	files := map[string]canonicalFile{}
	for p, file := range old {
		files[p] = file
	}
	oldManaged := map[string]bool{markerPath: true, "history.yaml": true}
	oldProjects := map[string]string{}
	oldTasks := map[string]string{}
	if prior, ok := old[markerPath]; ok {
		var registry map[string]any
		if err := unmarshalYAML(prior.Data, &registry); err != nil {
			return nil, err
		}
		for _, kind := range []string{"projects", "tasks", "receipts"} {
			if refs, ok := registry[kind].(map[string]any); ok {
				for id, value := range refs {
					if p, ok := value.(string); ok {
						oldManaged[p] = true
						if kind == "projects" {
							oldProjects[id] = p
						}
						if kind == "tasks" {
							oldTasks[id] = p
						}
					}
				}
			}
		}
	}
	ensureManaged := func(p string) error {
		if _, exists := old[p]; exists && !oldManaged[p] {
			return fmt.Errorf("managed path collides with unmanaged resource %s", p)
		}
		return nil
	}
	stateAny, err := genericJSON(s)
	if err != nil {
		return nil, err
	}
	state := stateAny.(map[string]any)
	delete(state, "history")
	state["projects"] = map[string]string{}
	state["tasks"] = map[string]string{}
	state["receipts"] = map[string]string{}
	state["format"] = CanonicalFormat
	state["format_version"] = CanonicalFormatVersion
	projectRefs := state["projects"].(map[string]string)
	taskRefs := state["tasks"].(map[string]string)
	receiptRefs := state["receipts"].(map[string]string)
	managed := map[string]bool{markerPath: true, "history.yaml": true}
	for _, p := range s.Projects {
		recordPath := projectRecordPath(p)
		projectRefs[p.ID] = recordPath
		if err := ensureManaged(recordPath); err != nil {
			return nil, err
		}
		previous := old[oldProjects[p.ID]].Data
		if len(previous) == 0 {
			for _, m := range s.IDMigrations {
				for oldID, target := range m.Projects {
					if target == p.ID {
						previous = old[oldProjects[oldID]].Data
					}
				}
			}
		}
		raw, err := renderDocument(p, "project", p.ID, p.Title, previous)
		if err != nil {
			return nil, err
		}
		files[recordPath] = canonicalFile{"100644", raw}
		managed[recordPath] = true
	}
	for _, t := range s.Tasks {
		recordPath := taskRecordPath(t)
		taskRefs[t.ID] = recordPath
		if err := ensureManaged(recordPath); err != nil {
			return nil, err
		}
		previous := old[oldTasks[t.ID]].Data
		if len(previous) == 0 {
			for _, m := range s.IDMigrations {
				for oldID, target := range m.Tasks {
					if target == t.ID {
						previous = old[oldTasks[oldID]].Data
					}
				}
			}
		}
		raw, err := renderDocument(t, "task", t.ID, t.Title, previous)
		if err != nil {
			return nil, err
		}
		files[recordPath] = canonicalFile{"100644", raw}
		managed[recordPath] = true
	}
	metadata, err := marshalYAML(state)
	if err != nil {
		return nil, err
	}
	files[markerPath] = canonicalFile{"100644", metadata}
	journal, err := marshalYAML(encodeHistory(s))
	if err != nil {
		return nil, err
	}
	files["history.yaml"] = canonicalFile{"100644", journal}
	for _, r := range receipts {
		sum := sha256.Sum256([]byte(r.ID))
		name := "receipts/" + hex.EncodeToString(sum[:]) + ".yaml"
		if err := ensureManaged(name); err != nil {
			return nil, err
		}
		receiptRefs[r.ID] = name
		raw, err := marshalYAML(receiptDocument{ID: r.ID, Digest: r.Digest, ResultJSON: string(r.Result)})
		if err != nil {
			return nil, err
		}
		files[name] = canonicalFile{"100644", raw}
		managed[name] = true
	}
	metadata, err = marshalYAML(state)
	if err != nil {
		return nil, err
	}
	files[markerPath] = canonicalFile{"100644", metadata}
	// Remove only formerly registered records, never opaque files.
	if oldMarker, ok := old[markerPath]; ok {
		var prior map[string]any
		if err := unmarshalYAML(oldMarker.Data, &prior); err != nil {
			return nil, err
		}
		for _, kind := range []string{"projects", "tasks", "receipts"} {
			if refs, ok := prior[kind].(map[string]any); ok {
				for _, value := range refs {
					if p, ok := value.(string); ok && !managed[p] {
						delete(files, p)
					}
				}
			}
		}
	}
	collisions := map[string]string{}
	for p := range files {
		if !safeGitPath(p) {
			return nil, fmt.Errorf("unsafe canonical path %s", p)
		}
		lower := strings.ToLower(p)
		if other, ok := collisions[lower]; ok && other != p {
			return nil, fmt.Errorf("case-colliding paths %s and %s", other, p)
		}
		collisions[lower] = p
	}
	if err := validateFileMap(files); err != nil {
		return nil, err
	}
	return files, nil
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
func decodeFiles(files map[string]canonicalFile) (Snapshot, []receipt, error) {
	if err := validateFileMap(files); err != nil {
		return Snapshot{}, nil, err
	}
	var zero Snapshot
	marker, ok := files[markerPath]
	if !ok {
		return zero, nil, fmt.Errorf("missing canonical store.yaml declaration")
	}
	var metadata map[string]any
	if err := unmarshalYAML(marker.Data, &metadata); err != nil {
		return zero, nil, err
	}
	if metadata["format"] != CanonicalFormat || fmt.Sprint(metadata["format_version"]) != "1" {
		return zero, nil, fmt.Errorf("unsupported canonical format declaration")
	}
	if _, shadow := metadata["history"]; shadow {
		return zero, nil, fmt.Errorf("inline store history is forbidden")
	}
	delete(metadata, "format")
	delete(metadata, "format_version")
	projectRefs, ok := metadata["projects"].(map[string]any)
	if !ok {
		return zero, nil, fmt.Errorf("missing project registry")
	}
	taskRefs, ok := metadata["tasks"].(map[string]any)
	if !ok {
		return zero, nil, fmt.Errorf("missing task registry")
	}
	receiptRefs, ok := metadata["receipts"].(map[string]any)
	if !ok {
		return zero, nil, fmt.Errorf("missing receipt registry")
	}
	delete(metadata, "receipts")
	metadata["projects"] = map[string]any{}
	metadata["tasks"] = map[string]any{}
	raw, _ := json.Marshal(metadata)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var s Snapshot
	if err := decoder.Decode(&s); err != nil {
		return zero, nil, err
	}
	registered := map[string]bool{}
	for id, value := range projectRefs {
		p, ok := value.(string)
		file, exists := files[p]
		if !ok || !exists || file.Mode != "100644" || registered[p] {
			return zero, nil, fmt.Errorf("invalid project registry reference")
		}
		var project Project
		if err := decodeDocument(file.Data, "project", id, &project); err != nil {
			return zero, nil, err
		}
		if projectRecordPath(project) != p {
			return zero, nil, fmt.Errorf("project registry path mismatch")
		}
		s.Projects[id] = project
		registered[p] = true
	}
	for id, value := range taskRefs {
		p, ok := value.(string)
		file, exists := files[p]
		if !ok || !exists || file.Mode != "100644" || registered[p] {
			return zero, nil, fmt.Errorf("invalid task registry reference")
		}
		var task Task
		if err := decodeDocument(file.Data, "task", id, &task); err != nil {
			return zero, nil, err
		}
		if taskRecordPath(task) != p {
			return zero, nil, fmt.Errorf("task registry path mismatch")
		}
		s.Tasks[id] = task
		registered[p] = true
	}
	var history historyDocument
	file, ok := files["history.yaml"]
	if !ok {
		return zero, nil, fmt.Errorf("missing history.yaml")
	}
	if err := unmarshalYAML(file.Data, &history); err != nil {
		return zero, nil, err
	}
	if history.Events == nil || history.Store == nil || history.Tasks == nil || len(history.Tasks) != len(s.Tasks) {
		return zero, nil, fmt.Errorf("incomplete canonical history registry")
	}
	used := map[string]bool{}
	resolve := func(ids []string) ([]Event, error) {
		var result []Event
		for _, id := range ids {
			event, ok := history.Events[id]
			if !ok {
				return nil, fmt.Errorf("dangling history event")
			}
			encoded, _ := json.Marshal(event)
			sum := sha256.Sum256(encoded)
			if id != "event-"+hex.EncodeToString(sum[:]) {
				return nil, fmt.Errorf("history event hash mismatch")
			}
			result = append(result, event)
			used[id] = true
		}
		return result, nil
	}
	var err error
	s.History, err = resolve(history.Store)
	if err != nil {
		return zero, nil, err
	}
	for id, ids := range history.Tasks {
		if ids == nil {
			return zero, nil, fmt.Errorf("task history must be an explicit sequence")
		}
		task, ok := s.Tasks[id]
		if !ok {
			return zero, nil, fmt.Errorf("orphan task history")
		}
		task.History, err = resolve(ids)
		if err != nil {
			return zero, nil, err
		}
		s.Tasks[id] = task
	}
	if len(used) != len(history.Events) {
		return zero, nil, fmt.Errorf("unreferenced history event")
	}
	var receipts []receipt
	for id, value := range receiptRefs {
		p, ok := value.(string)
		if !ok {
			return zero, nil, fmt.Errorf("invalid receipt registry path")
		}
		file, exists := files[p]
		if !exists || file.Mode != "100644" {
			return zero, nil, fmt.Errorf("invalid receipt registry entry")
		}
		var document receiptDocument
		if err := unmarshalYAML(file.Data, &document); err != nil {
			return zero, nil, err
		}
		r := receipt{ID: document.ID, Digest: document.Digest, Result: json.RawMessage(document.ResultJSON)}
		sum := sha256.Sum256([]byte(r.ID))
		if r.ID != id || p != "receipts/"+hex.EncodeToString(sum[:])+".yaml" {
			return zero, nil, fmt.Errorf("receipt registry identity mismatch")
		}
		receipts = append(receipts, r)
	}
	sort.Slice(receipts, func(i, j int) bool { return receipts[i].ID < receipts[j].ID })
	if err := ValidateSnapshot(s); err != nil {
		return zero, nil, err
	}
	if err := validateReceipts(s, receipts); err != nil {
		return zero, nil, err
	}
	return s, receipts, nil
}

func narrativeHeading(name string) (group, heading string, rank int) {
	switch {
	case name == "description":
		return "Description", "=== Purpose", 0
	case name == "scope":
		return "Scope", "=== Outcome and boundaries", 1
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
	for _, name := range []string{markerPath, "history.yaml"} {
		if file, ok := files[name]; ok && file.Mode != "100644" {
			return fmt.Errorf("canonical marker and journal must be regular files")
		}
	}
	return nil
}
