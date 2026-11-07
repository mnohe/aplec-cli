// Package importer converts inert snapshots without executing referenced tools or paths.
package importer

import (
	"aplec/internal/core"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type Issue struct {
	Code   string `json:"code"`
	TaskID string `json:"task_id,omitempty"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail"`
}
type Record struct {
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	Content string `json:"content"`
}
type Provenance struct {
	Kind         string            `json:"kind"`
	StoreID      string            `json:"store_id"`
	SourceState  string            `json:"source_state"`
	ProjectState string            `json:"project_state,omitempty"`
	Fields       map[string]string `json:"fields,omitempty"`
	Records      []Record          `json:"records"`
}
type Counts struct {
	Projects        int            `json:"projects"`
	Tasks           int            `json:"tasks"`
	TrackerOnly     int            `json:"tracker_only"`
	UnresolvedTasks int            `json:"unresolved_tasks"`
	SourceStates    map[string]int `json:"source_states"`
}
type Report struct {
	StoreRecords   []Record            `json:"store_records,omitempty"`
	FormatVersion  int                 `json:"format_version"`
	Kind           string              `json:"kind"`
	StoreID        string              `json:"store_id"`
	Counts         Counts              `json:"counts"`
	Issues         []Issue             `json:"issues"`
	Snapshot       core.Snapshot       `json:"snapshot"`
	ProjectRecords map[string][]Record `json:"project_records"`
}
type Options struct{ Root, Kind, StoreID string }
type reader struct {
	root    string
	report  Report
	records map[string]Record
}

var idRE = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,7}-(?:[A-F0-9]{4}|[0-9]+)\b`)
var headRE = regexp.MustCompile(`(?m)^={2,4} +([A-Z][A-Z0-9]{1,7}-(?:[A-F0-9]{4}|[0-9]+))\s*(?::|—|–| -)\s*(.+)$`)
var attrRE = regexp.MustCompile(`(?m)^:([^:\n]+):[ \t]*(.*)$`)
var fieldRE = regexp.MustCompile(`(?m)^([A-Za-z][^:\n]{0,75})::[ \t]*(.*)$`)

// Import only reads recognized tracker paths. Source references remain inert provenance.
func Import(root, kind, storeID string) (Report, error) { return Convert(Options{root, kind, storeID}) }
func Convert(o Options) (Report, error) {
	o.Kind = strings.ToLower(o.Kind)
	if o.StoreID == "" {
		return Report{}, fmt.Errorf("store ID is required")
	}
	if o.Kind != "taskctl" && o.Kind != "itur" && o.Kind != "cvai" && o.Kind != "braid" {
		return Report{}, fmt.Errorf("unsupported source kind %q", o.Kind)
	}
	root, err := filepath.Abs(o.Root)
	if err != nil {
		return Report{}, err
	}
	r := reader{root: root, records: map[string]Record{}, report: Report{FormatVersion: 1, Kind: o.Kind, StoreID: o.StoreID, Issues: []Issue{}, Counts: Counts{SourceStates: map[string]int{}}, ProjectRecords: map[string][]Record{}, Snapshot: core.Snapshot{SchemaVersion: core.SchemaVersion, StoreID: o.StoreID, Projects: map[string]core.Project{}, Stages: map[string]core.Stage{}, Tasks: map[string]core.Task{}, Actors: map[string]core.Actor{}}}}
	base := ""
	if o.Kind != "taskctl" {
		base = "docs/projects"
	}
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(base)))
	if err != nil {
		return Report{}, err
	}
	registry, registryOK, err := r.read(join(base, "index.adoc"))
	if err != nil {
		return Report{}, err
	}
	type location struct{ name, rel string }
	locations := []location{}
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			locations = append(locations, location{e.Name(), join(base, e.Name())})
		}
	}
	if o.Kind == "braid" {
		archive, err := os.ReadDir(filepath.Join(root, "docs", "archive"))
		if err != nil && !os.IsNotExist(err) {
			return Report{}, err
		}
		for _, e := range archive {
			if e.IsDir() {
				locations = append(locations, location{e.Name(), join("docs/archive", e.Name())})
			}
		}
	}
	if registryOK {
		r.report.StoreRecords = append(r.report.StoreRecords, r.records[join(base, "index.adoc")])
	}
	storeProblem := ""
	if o.Kind == "taskctl" {
		marker, ok, err := r.read("taskdb.yaml")
		if err != nil {
			return Report{}, err
		}
		if ok {
			r.report.StoreRecords = append(r.report.StoreRecords, r.records["taskdb.yaml"])
		}
		if !ok || !regexp.MustCompile("(?m)^protocol: 1\\s*$").MatchString(marker) {
			storeProblem = "missing or unsupported taskctl protocol marker"
			r.issue("source-protocol", "", "taskdb.yaml", storeProblem)
		}
	}
	for _, loc := range locations {
		rel := loc.rel
		pn := "project.adoc"
		if o.Kind == "taskctl" {
			pn = "project.yaml"
		}
		ptext, ok, err := r.read(join(rel, pn))
		if err != nil {
			return Report{}, err
		}
		if !ok {
			continue
		}
		pf := parseFields(ptext)
		id := strings.ToLower(strings.TrimPrefix(loc.name, "_"))
		if x := pf["project-id"]; x != "" {
			id = clean(x)
		}
		state := first(pf["status"], registryState(registry, id))
		title := documentTitle(ptext)
		if o.Kind == "braid" {
			id = first(scalar(ptext, "identifier"), id)
			state = first(scalar(ptext, "status"), state)
			title = first(scalar(ptext, "name"), title)
		}
		if o.Kind == "taskctl" {
			title = first(scalar(ptext, "name"), id)
		}
		if state == "" && strings.HasPrefix(loc.name, "_") {
			state = "terminal-unknown"
		}
		if _, ok := r.report.Snapshot.Projects[id]; ok {
			r.issue("duplicate-project", "", rel, "project identity already exists")
			continue
		}
		r.report.Snapshot.Projects[id] = core.Project{ID: id, Title: title, Description: ptext}
		r.report.ProjectRecords[id] = []Record{r.records[join(rel, pn)]}
		if o.Kind == "taskctl" {
			err = r.taskctl(rel, id, state)
		} else if o.Kind == "braid" {
			err = r.braid(rel, id, state)
		} else {
			err = r.prose(rel, id, state)
		}
		if err != nil {
			return Report{}, err
		}
	}
	for id, t := range r.report.Snapshot.Tasks {
		if storeProblem != "" {
			t.Unresolved = unique(t.Unresolved, storeProblem)
			t.State = "paused"
		}
		for _, dep := range t.Dependencies {
			if _, ok := r.report.Snapshot.Tasks[dep]; !ok {
				r.issue("unknown-dependency", id, "", dep)
				t.Unresolved = unique(t.Unresolved, "unknown dependency: "+dep)
				t.State = "paused"
			}
		}
		r.report.Snapshot.Tasks[id] = t
	}
	r.cycles()
	for _, t := range r.report.Snapshot.Tasks {
		if len(t.Unresolved) > 0 {
			r.report.Counts.UnresolvedTasks++
		}
	}
	r.report.Counts.Projects = len(r.report.Snapshot.Projects)
	r.report.Counts.Tasks = len(r.report.Snapshot.Tasks)
	sort.Slice(r.report.Issues, func(i, j int) bool {
		a, b := r.report.Issues[i], r.report.Issues[j]
		return a.TaskID+"|"+a.Code+"|"+a.Path+"|"+a.Detail < b.TaskID+"|"+b.Code+"|"+b.Path+"|"+b.Detail
	})
	return r.report, nil
}
func join(a, b string) string { return filepath.ToSlash(filepath.Join(a, b)) }
func (r *reader) read(rel string) (string, bool, error) {
	rel = filepath.ToSlash(rel)
	if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false, fmt.Errorf("unsafe snapshot reference %q", rel)
	}
	cur := r.root
	for _, part := range strings.Split(rel, "/") {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", false, fmt.Errorf("snapshot symlink rejected: %s", rel)
		}
	}
	b, err := os.ReadFile(cur)
	if err != nil {
		return "", false, err
	}
	sum := sha256.Sum256(b)
	r.records[rel] = Record{rel, hex.EncodeToString(sum[:]), string(b)}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), true, nil
}
func (r *reader) issue(code, id, p, detail string) {
	r.report.Issues = append(r.report.Issues, Issue{code, id, p, detail})
}
func (r *reader) add(t core.Task, p Provenance) {
	if old, ok := r.report.Snapshot.Tasks[t.ID]; ok {
		old.Unresolved = unique(old.Unresolved, "duplicate task identity")
		old.State = "paused"
		r.report.Snapshot.Tasks[t.ID] = old
		var previous Provenance
		_ = json.Unmarshal(old.Provenance, &previous)
		previous.Records = append(previous.Records, p.Records...)
		old.Provenance, _ = json.Marshal(previous)
		r.report.Snapshot.Tasks[t.ID] = old
		sourcePath := ""
		if len(p.Records) > 0 {
			sourcePath = p.Records[0].Path
		}
		r.issue("duplicate-task", t.ID, sourcePath, "duplicate task identity; conflicting records retained")
		return
	}
	if t.State == "ready" && (strings.TrimSpace(t.Scope) == "" || len(t.Steps) == 0 || len(t.AcceptanceCriteria) == 0) {
		t.Unresolved = unique(t.Unresolved, "source handoff lacks explicit steps or acceptance criteria")
		r.issue("incomplete-handoff", t.ID, "", "source handoff lacks explicit steps or acceptance criteria")
	}
	p.Kind = r.report.Kind
	p.StoreID = r.report.StoreID
	t.Provenance, _ = json.Marshal(p)
	r.report.Counts.SourceStates[p.SourceState]++
	if len(t.Unresolved) > 0 {
		t.State = "paused"
	}
	r.report.Snapshot.Tasks[t.ID] = t
}
func parseFields(s string) map[string]string {
	out := map[string]string{}
	for _, re := range []*regexp.Regexp{attrRE, fieldRE} {
		for _, m := range re.FindAllStringSubmatch(s, -1) {
			out[strings.ToLower(strings.TrimSpace(m[1]))] = strings.TrimSpace(m[2])
		}
	}
	return out
}
func documentTitle(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "= ") {
			return strings.TrimSpace(l[2:])
		}
	}
	return ""
}
func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
func clean(s string) string { return strings.Trim(strings.TrimSpace(s), "\x60\"'") }
func unique(a []string, s string) []string {
	for _, v := range a {
		if v == s {
			return a
		}
	}
	return append(a, s)
}
func terminal(s string) bool { return s == "done" || s == "cancelled" }
func ids(s string) []string {
	a := []string{}
	for _, id := range idRE.FindAllString(s, -1) {
		a = unique(a, id)
	}
	return a
}
func mapped(s string) (string, bool) {
	switch strings.ToLower(clean(s)) {
	case "done", "completed", "history.completed":
		return "done", true
	case "cancelled", "canceled", "history.cancelled":
		return "cancelled", true
	case "planning", "draft":
		return "planning", true
	case "backlog", "backlog.available", "available", "ready", "incomplete":
		return "ready", true
	case "paused", "backlog.paused", "backlog.deferred", "current.awaiting_verification", "supervisor_review", "blocked":
		return "paused", true
	case "ongoing", "current", "current.implementation", "current.verification", "current.claimed", "current.implementing", "current.verifying":
		return "paused", true
	}
	return "paused", false
}
func gate(t *core.Task, s string) {
	switch strings.ToLower(s) {
	case "paused", "planning", "cancelled", "completed", "dormant", "terminal-unknown":
		if !terminal(t.State) {
			t.Unresolved = unique(t.Unresolved, "source project gate: "+s)
			t.State = "paused"
		}
	}
}
func registryState(s, id string) string {
	state := ""
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "== ") {
			state = strings.ToLower(strings.TrimSpace(l[3:]))
		}
		if strings.Contains(l, "[\x60"+id+"\x60]") || strings.TrimSpace(l) == "| \x60"+id+"\x60" {
			return state
		}
	}
	return ""
}

// Scalar and list extraction deliberately read only the root braid mapping.
// Nested attempt/review evidence is retained verbatim, never flattened or executed.
func scalar(s, key string) string {
	s = frontMatter(s)
	prefix := "  " + key + ":"
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, prefix) {
			v := strings.TrimSpace(strings.TrimPrefix(l, prefix))
			if strings.HasPrefix(v, "\"") {
				var q string
				if json.Unmarshal([]byte(v), &q) == nil {
					return q
				}
			}
			return clean(v)
		}
	}
	return ""
}
func list(s, key string) []string {
	s = frontMatter(s)
	prefix := "  " + key + ":"
	lines := strings.Split(s, "\n")
	out := []string{}
	for i, l := range lines {
		if !strings.HasPrefix(l, prefix) {
			continue
		}
		tail := strings.TrimSpace(strings.TrimPrefix(l, prefix))
		if strings.HasPrefix(tail, "[") {
			for _, v := range strings.Split(strings.Trim(tail, "[]"), ",") {
				if clean(v) != "" {
					out = append(out, clean(v))
				}
			}
			return out
		}
		for _, next := range lines[i+1:] {
			if strings.TrimSpace(next) == "" {
				continue
			}
			n := len(next) - len(strings.TrimLeft(next, " "))
			if n <= 2 {
				break
			}
			v := strings.TrimSpace(next)
			if strings.HasPrefix(v, "- ") {
				out = append(out, clean(v[2:]))
			}
		}
		return out
	}
	return out
}
func extractLists(s string) (steps, criteria []string) {
	mode := ""
	for _, line := range strings.Split(s, "\n") {
		l := strings.TrimSpace(line)
		low := strings.ToLower(l)
		if strings.HasPrefix(l, "=") {
			if strings.Contains(low, "acceptance") {
				mode = "criteria"
			} else if strings.Contains(low, "steps") || strings.Contains(low, "implementation plan") {
				mode = "steps"
			} else {
				mode = ""
			}
			continue
		}
		if low == ".steps" || low == "steps::" {
			mode = "steps"
			continue
		}
		if strings.HasPrefix(l, "- [") && len(l) > 6 {
			criteria = append(criteria, l[6:])
			continue
		}
		if strings.HasPrefix(l, "* ") || strings.HasPrefix(l, "- ") || strings.HasPrefix(l, ". ") {
			v := strings.TrimSpace(l[2:])
			if mode == "criteria" {
				criteria = append(criteria, v)
			}
			if mode == "steps" {
				steps = append(steps, v)
			}
		}
	}
	return
}
func sourceHistory(s string) []core.Event {
	out := []core.Event{}
	re := regexp.MustCompile(`(?m)^={2,4} +(.*(?:[Aa]ttempt|[Vv]erif|[Rr]eview|[Rr]ecorded transition|[Hh]istory|[Cc]omplet|[Ss]upervisor).*)$`)
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		out = append(out, core.Event{Action: "source-record", Reason: m[1]})
	}
	return out
}
func taskFrom(id, project, title, text, state string) core.Task {
	f := parseFields(text)
	ms, known := mapped(state)
	t := core.Task{ID: id, ProjectID: project, Title: title, Scope: text, State: ms, Dependencies: ids(first(f["depends on"], f["depends-on"])), History: sourceHistory(text)}
	t.Steps, t.AcceptanceCriteria = extractLists(text)
	if !known {
		t.Unresolved = append(t.Unresolved, "unmapped source state: "+state)
	}
	if x := f["blocked by"]; x != "" {
		t.WaitReason = x
		t.State = "paused"
	}
	t.RetryAt = f["retry after"]
	if strings.EqualFold(f["status"], "SUPERVISOR_REVIEW") {
		t.Unresolved = append(t.Unresolved, "Supervisor review required")
		t.State = "paused"
	}
	if !terminal(t.State) && (f["claimed by"] != "" || f["claimed-by"] != "" || strings.HasPrefix(state, "current") || state == "ongoing") {
		t.Unresolved = append(t.Unresolved, "historical claim requires explicit recovery")
		t.State = "paused"
	}
	return t
}
func (r *reader) taskctl(rel, project, ps string) error {
	entries, err := os.ReadDir(filepath.Join(r.root, filepath.FromSlash(rel), "tasks"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".adoc") || e.Name() == "index.adoc" {
			continue
		}
		p := join(rel, "tasks/"+e.Name())
		s, _, err := r.read(p)
		if err != nil {
			return err
		}
		id := strings.TrimSuffix(e.Name(), ".adoc")
		f := parseFields(s)
		// Current taskctl uses state; status is the historical dialect. Missing or
		// contradictory lifecycle fields cannot authorize a runnable import.
		state := first(f["state"], f["status"])
		if state == "" {
			state = "missing"
		}
		t := taskFrom(id, project, documentTitle(s), s, state)
		if f["state"] != "" && f["status"] != "" && !strings.EqualFold(f["state"], f["status"]) {
			t.State = "paused"
			t.Unresolved = unique(t.Unresolved, "conflicting state/status lifecycle attributes")
			r.issue("state-conflict", id, p, "state and historical status disagree")
		}
		// Qualified dependencies and decisions need an explicit semantic mapping;
		// reducing them to plain IDs could dispatch the wrong alternative/branch.
		if strings.Contains(f["depends-on"], "(") || strings.Contains(f["depends on"], "(") {
			t.State = "paused"
			t.Unresolved = unique(t.Unresolved, "qualified dependency semantics require explicit mapping")
			r.issue("dependency-mapping", id, p, "conditional/stacked dependency retained as provenance")
		}
		gate(&t, ps)
		t.History = taskctlHistory(s)
		if state == "paused" {
			for _, event := range t.History {
				if event.Action == "source-status:paused" {
					t.WaitReason = event.Reason
				}
			}
		}
		if _, decision := f["decision"]; decision {
			t.Unresolved = unique(t.Unresolved, "decision branch semantics require explicit mapping")
			t.State = "paused"
			r.issue("decision-mapping", id, p, "decision branch semantics retained in source record")
		}
		if m := regexp.MustCompile(`(?m)^_Stage ([0-9]+)\._`).FindStringSubmatch(s); len(m) > 0 {
			sid := project + "-stage-" + m[1]
			t.StageID = sid
			r.report.Snapshot.Stages[sid] = core.Stage{ID: sid, ProjectID: project, Title: "Stage " + m[1]}
		}
		r.add(t, Provenance{ProjectState: ps, SourceState: state, Fields: f, Records: []Record{r.records[p]}})
	}
	return nil
}

type entry struct{ id, title, state, path, text string }

func entries(s, p, state string) []entry {
	matches := headRE.FindAllStringSubmatchIndex(s, -1)
	out := []entry{}
	for i, m := range matches {
		end := len(s)
		if i+1 < len(matches) {
			end = matches[i+1][0]
		}
		out = append(out, entry{s[m[2]:m[3]], s[m[4]:m[5]], state, p, s[m[0]:end]})
	}
	return out
}
func (r *reader) prose(rel, project, ps string) error {
	grouped := map[string][]entry{}
	for _, life := range []string{"backlog", "current", "history"} {
		p := join(rel, life+".adoc")
		s, ok, err := r.read(p)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		r.report.ProjectRecords[project] = append(r.report.ProjectRecords[project], r.records[p])
		state := life
		if life == "history" {
			state = "completed"
		}
		parsed := entries(s, p, state)
		if life == "history" {
			parsed = append(parsed, bulletEntries(s, p, state)...)
		}
		for _, e := range parsed {
			grouped[e.id] = append(grouped[e.id], e)
		}
		if life == "history" {
			re := regexp.MustCompile(`^\|\s*\x60?([A-Z][A-Z0-9]{1,7}-(?:[A-F0-9]{4}|[0-9]+))\x60?(?:\s|\||$)`)
			for _, l := range strings.Split(s, "\n") {
				m := re.FindStringSubmatch(l)
				if len(m) > 0 && len(grouped[m[1]]) == 0 {
					grouped[m[1]] = []entry{{m[1], m[1], state, p, l}}
				}
			}
		}
	}
	details := map[string]string{}
	es, err := os.ReadDir(filepath.Join(r.root, filepath.FromSlash(rel), "tasks"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, e := range es {
		if e.IsDir() || e.Name() == "index.adoc" || !strings.HasSuffix(e.Name(), ".adoc") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".adoc")
		p := join(rel, "tasks/"+e.Name())
		s, _, err := r.read(p)
		if err != nil {
			return err
		}
		details[id] = s
		if len(grouped[id]) == 0 {
			grouped[id] = []entry{{id, documentTitle(s), "unlocated", p, ""}}
		}
	}
	keys := make([]string, 0, len(grouped))
	for k := range grouped {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, id := range keys {
		es := grouped[id]
		e := es[0]
		f := parseFields(e.text)
		state := e.state
		if strings.EqualFold(f["status"], "INCOMPLETE") {
			state = "incomplete"
		}
		if strings.EqualFold(f["status"], "SUPERVISOR_REVIEW") {
			state = "supervisor_review"
		}
		if strings.EqualFold(f["status"], "CANCELLED") {
			state = "cancelled"
		}
		text := e.text
		records := []Record{}
		for _, v := range es {
			records = append(records, record(v.path, v.text))
		}
		if d, ok := details[id]; ok {
			text += "\n" + d
			records = append(records, r.records[join(rel, "tasks/"+id+".adoc")])
		} else {
			r.report.Counts.TrackerOnly++
		}
		title := e.title
		if title == id && details[id] != "" {
			title = first(documentTitle(details[id]), title)
		}
		t := taskFrom(id, project, title, text, state)
		t.Dependencies = ids(first(f["depends on"], f["depends-on"]))
		t.WaitReason = f["blocked by"]
		t.RetryAt = f["retry after"]
		if t.RetryAt != "" && !terminal(t.State) {
			t.State = "waiting"
		}
		lifecycles := map[string]bool{}
		for _, v := range es {
			lifecycles[v.state] = true
		}
		if len(lifecycles) > 1 {
			r.issue("conflicting-lifecycle", id, e.path, "multiple canonical tracker entries")
			t.Unresolved = append(t.Unresolved, "multiple canonical tracker entries")
			t.State = "paused"
		}
		if state == "unlocated" {
			r.issue("unlocated-detail", id, e.path, "detail file has no canonical lifecycle entry")
		}
		if e.state == "completed" {
			v := strings.ToLower(first(f["verification"], f["verified by"]))
			if regexp.MustCompile(`(?i)verification (?:remains |is )?pending`).MatchString(e.text) {
				v = "pending"
			}
			var unresolved bool
			t.Verification, unresolved = verification(v)
			if unresolved {
				t.State = "paused"
				t.Unresolved = unique(t.Unresolved, "source completion verification: "+t.Verification)
				r.issue("completion-verification", id, e.path, "source completion verification: "+t.Verification)
			}
		}
		gate(&t, ps)
		r.add(t, Provenance{ProjectState: ps, SourceState: state, Fields: f, Records: records})
	}
	return nil
}
func (r *reader) braid(rel, project, ps string) error {
	membership := map[string][]string{}
	protocolProblem := false
	re := regexp.MustCompile(`(?:^\s*-\s+|^\s*task:\s+)['"]?(tasks/[^'"\s]+\.adoc)`)
	for _, life := range []string{"backlog", "current", "history"} {
		p := join(rel, life+".yaml")
		s, ok, err := r.read(p)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		r.report.ProjectRecords[project] = append(r.report.ProjectRecords[project], r.records[p])
		if rootScalar(s, "binding") != "git-yaml-asciidoc" || rootScalar(s, "binding_version") != "0.1.0" {
			protocolProblem = true
			r.issue("source-protocol", "", p, "unsupported Braid lifecycle binding/version")
		}
		for _, l := range strings.Split(s, "\n") {
			m := re.FindStringSubmatch(l)
			if len(m) > 0 {
				id := strings.TrimSuffix(filepath.Base(m[1]), ".adoc")
				membership[id] = unique(membership[id], life)
			}
		}
	}
	es, err := os.ReadDir(filepath.Join(r.root, filepath.FromSlash(rel), "tasks"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, e := range es {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".adoc") {
			continue
		}
		p := join(rel, "tasks/"+e.Name())
		s, _, err := r.read(p)
		if err != nil {
			return err
		}
		id := first(scalar(s, "identifier"), strings.TrimSuffix(e.Name(), ".adoc"))
		seen[id] = true
		state := scalar(s, "state")
		t := taskFrom(id, project, first(scalar(s, "title"), documentTitle(s)), s, state)
		t.Dependencies = ids(strings.Join(list(s, "dependencies"), " "))
		if protocolProblem {
			t.Unresolved = unique(t.Unresolved, "unsupported Braid lifecycle binding/version")
		}
		if !declaredListValid(s, "dependencies") {
			t.Unresolved = unique(t.Unresolved, "unsupported structured dependency syntax")
			r.issue("dependency-syntax", id, p, "unsupported structured dependency syntax")
		}
		if scalar(s, "owner_project") != project {
			t.Unresolved = append(t.Unresolved, "owner project disagrees with directory")
			r.issue("owner-mismatch", id, p, "owner project disagrees with directory")
		}
		if len(membership[id]) != 1 {
			t.Unresolved = append(t.Unresolved, "missing or conflicting lifecycle manifest")
			r.issue("manifest-membership", id, p, "expected one lifecycle manifest")
		} else {
			expected := strings.Split(state, ".")[0]
			if state == "cancelled" {
				expected = "history"
			}
			if expected != membership[id][0] {
				t.Unresolved = append(t.Unresolved, "task state disagrees with lifecycle manifest")
				r.issue("manifest-state", id, p, "task state disagrees with lifecycle manifest")
			}
		}
		if !strings.HasPrefix(s, "---\n") {
			t.Unresolved = append(t.Unresolved, "missing authoritative YAML front matter")
			r.issue("front-matter", id, p, "missing authoritative YAML front matter")
		}
		if len(list(s, "active_implementation_claims")) > 0 || len(list(s, "active_verifier_claims")) > 0 {
			t.Unresolved = append(t.Unresolved, "historical claim requires explicit recovery")
		}
		t.Implementers = list(s, "implementers")
		t.Verification = "unavailable"
		t.History = braidHistory(s)
		lastAdverse := false
		for _, event := range t.History {
			if event.Action != "verification" {
				continue
			}
			m := regexp.MustCompile("(?m)^        verdict: (.+)$").FindStringSubmatch(event.Reason)
			if len(m) > 0 {
				t.Verification, lastAdverse = verification(m[1])
				t.Evidence = append(t.Evidence, core.Evidence{Kind: "source-verification", Summary: clean(m[1]), Reference: p, At: event.At})
			}
		}
		if lastAdverse && terminal(t.State) {
			t.Unresolved = unique(t.Unresolved, "terminal source state conflicts with adverse verification")
			r.issue("verification-state", id, p, "terminal source state conflicts with adverse verification")
		}
		gate(&t, ps)
		r.add(t, Provenance{ProjectState: ps, SourceState: state, Records: []Record{r.records[p]}})
	}
	for id := range membership {
		if !seen[id] {
			r.issue("missing-task-file", id, rel, "lifecycle manifest references missing task detail")
		}
	}
	return nil
}
func (r *reader) cycles() {
	// Preserve legacy cycles, but quarantine every participant and dependent.
	for id, t := range r.report.Snapshot.Tasks {
		var reaches func(string, map[string]bool) bool
		reaches = func(cur string, seen map[string]bool) bool {
			for _, d := range r.report.Snapshot.Tasks[cur].Dependencies {
				if d == id {
					return true
				}
				if !seen[d] {
					seen[d] = true
					if reaches(d, seen) {
						return true
					}
				}
			}
			return false
		}
		if reaches(id, map[string]bool{id: true}) {
			t.Unresolved = unique(t.Unresolved, "dependency cycle")
			t.State = "paused"
			r.report.Snapshot.Tasks[id] = t
			r.issue("dependency-cycle", id, "", "source dependency cycle retained for reconciliation")
		}
	}
}

func frontMatter(s string) string {
	if strings.HasPrefix(s, "---\n") {
		if end := strings.Index(s[4:], "\n---"); end >= 0 {
			return s[4 : 4+end]
		}
	}
	return s
}
func record(p, s string) Record {
	sum := sha256.Sum256([]byte(s))
	return Record{p, hex.EncodeToString(sum[:]), s}
}

func taskctlHistory(s string) []core.Event {
	out := []core.Event{}
	re := regexp.MustCompile(`(?m)^\|\s*(\d{4}-\d\d-\d\dT[^|]+?)\s*\|\s*(\w+)\s*\|\s*(.*?)\s*$`)
	for _, m := range re.FindAllStringSubmatch(s, -1) {
		out = append(out, core.Event{Action: "source-status:" + m[2], At: m[1], Reason: m[3]})
	}
	return out
}
func braidHistory(s string) []core.Event {
	s = frontMatter(s)
	lines := strings.Split(s, "\n")
	out := []core.Event{}
	active := false
	var block []string
	flush := func() {
		if len(block) == 0 {
			return
		}
		text := strings.Join(block, "\n")
		ev := core.Event{Action: "source-event", Reason: text}
		for _, l := range block {
			for key, target := range map[string]*string{"type": &ev.Action, "at": &ev.At, "id": &ev.OperationID} {
				prefix := "      " + key + ":"
				if strings.HasPrefix(l, prefix) {
					*target = clean(strings.TrimSpace(strings.TrimPrefix(l, prefix)))
				}
			}
		}
		out = append(out, ev)
		block = nil
	}
	for _, l := range lines {
		if l == "  events:" {
			active = true
			continue
		}
		if !active {
			continue
		}
		if strings.TrimSpace(l) != "" && len(l)-len(strings.TrimLeft(l, " ")) <= 2 {
			flush()
			break
		}
		if l == "    -" {
			flush()
		} else {
			block = append(block, l)
		}
	}
	flush()
	return out
}

// History indexes also use dated bullets with either a literal ID or an xref.
// Only the leading bullet's first ID identifies a record; mentions in its body
// never become extra tasks.
func bulletEntries(s, p, state string) []entry {
	re := regexp.MustCompile(`(?m)^\* (?:\d{4}-\d\d-\d\d|xref:tasks/[A-Z][A-Z0-9]{1,7}-(?:[A-F0-9]{4}|[0-9]+)|[A-Z][A-Z0-9]{1,7}-(?:[A-F0-9]{4}|[0-9]+))[^\n]*`)
	ms := re.FindAllStringIndex(s, -1)
	out := []entry{}
	for i, m := range ms {
		end := len(s)
		if i+1 < len(ms) {
			end = ms[i+1][0]
		}
		id := idRE.FindString(s[m[0]:m[1]])
		if id != "" {
			out = append(out, entry{id, id, state, p, s[m[0]:end]})
		}
	}
	return out
}

func verification(text string) (string, bool) {
	s := strings.ToLower(clean(text))
	if s == "" {
		return "unavailable", false
	}
	if strings.Contains(s, "fail") || strings.Contains(s, "reject") {
		return "failed", true
	}
	if strings.Contains(s, "pending") {
		return "pending", true
	}
	if s == "waived" || s == "skipped" || ((strings.HasPrefix(s, "waived by ") || strings.HasPrefix(s, "skipped by ")) && !strings.Contains(s, "requested") && !strings.Contains(s, "not ")) {
		return "skipped", false
	}
	if s == "pass" || s == "passed" || strings.HasPrefix(s, "passed ") || strings.HasPrefix(s, "passed;") {
		return "passed", false
	}
	return "unavailable", true
}

func rootScalar(s, key string) string {
	prefix := key + ":"
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, prefix) {
			return clean(strings.TrimPrefix(l, prefix))
		}
	}
	return ""
}
func declaredListValid(s, key string) bool {
	s = frontMatter(s)
	prefix := "  " + key + ":"
	lines := strings.Split(s, "\n")
	found := false
	inline := false
	items := 0
	for i, l := range lines {
		if !strings.HasPrefix(l, prefix) {
			continue
		}
		found = true
		v := strings.TrimSpace(strings.TrimPrefix(l, prefix))
		if v != "" {
			if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
				return false
			}
			inline = true
			break
		}
		for _, child := range lines[i+1:] {
			if strings.TrimSpace(child) == "" {
				continue
			}
			indent := len(child) - len(strings.TrimLeft(child, " "))
			if indent <= 2 {
				break
			}
			if indent != 4 || !strings.HasPrefix(child, "    - ") {
				return false
			}
			items++
		}
		break
	}
	if !found {
		return true
	}
	if !inline && items == 0 {
		return false
	}
	for _, v := range list(s, key) {
		if idRE.FindString(v) != v {
			return false
		}
	}
	return true
}
