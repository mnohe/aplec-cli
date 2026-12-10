package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// AcceptanceUnit identifies an independently assessed obligation.
type AcceptanceUnit struct {
	Requirement string `json:"requirement"`
	Variant     string `json:"variant"`
}

// SpecRequirement declares identity separately from an editable file location.
type SpecRequirement struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Path     string   `json:"path"`
	Variants []string `json:"variants"`
	Inputs   []string `json:"inputs,omitempty"`
}

// SpecBinding is an immutable selection consumed by an execution attempt.
type SpecBinding struct {
	ID       string           `json:"id"`
	Baseline string           `json:"revision_id"`
	Units    []AcceptanceUnit `json:"units,omitempty"`
}

// SpecRevision is a resolved Git document used while evaluating an operation.
// Its text is never persisted in the coordination records.
type SpecRevision struct {
	governingContent map[string]string
	ID               string            `json:"id"`
	Title            string            `json:"title"`
	EntryPoint       string            `json:"entry_point"`
	Files            map[string]string `json:"files"`
	Requirements     []SpecRequirement `json:"requirements"`
	Governing        []SpecBinding     `json:"governing,omitempty"`
}

// Specification selects intended content while preserving every recorded input.
type Specification struct {
	ID        string                  `json:"id"`
	Current   string                  `json:"current"`
	Revisions map[string]SpecRevision `json:"revisions"`
}

// ConformanceCheck binds an observed check to intent, implementation and location.
type ConformanceCheck struct {
	SpecID      string          `json:"spec_id"`
	Baseline    string          `json:"revision_id"`
	Unit        AcceptanceUnit  `json:"unit"`
	Artifact    OutputReference `json:"artifact"`
	Name        string          `json:"name"`
	Environment string          `json:"environment"`
	Outcome     string          `json:"outcome"`
}

// SpecDigest compares document content independently of its Git revision identity.
func SpecDigest(revision SpecRevision) string {
	revision.Governing = slices.Clone(revision.Governing)
	for i := range revision.Governing {
		revision.Governing[i].Baseline = ""
	}
	data, _ := json.Marshal(struct {
		Document  SpecRevision
		Governing map[string]string
	}{revision, revision.governingContent})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validSpecPath(p string) bool {
	return p != "" && p != "." && path.Clean(p) == p && !strings.HasPrefix(p, "/") && p != ".." && !strings.HasPrefix(p, "../") && !strings.ContainsAny(p, "\\:\x00\r\n") && safeGitPath(p)
}

// ValidateSpecRevision is also used for direct API requests and restored data.
func ValidateSpecRevision(r SpecRevision) error {
	if !validID(r.ID) || strings.TrimSpace(r.Title) == "" || !validSpecPath(r.EntryPoint) || len(r.Requirements) == 0 || len(r.Files) == 0 || len(r.Files) > 256 {
		return fmt.Errorf("specification needs identity, title, entry point, files and requirements")
	}
	if _, ok := r.Files[r.EntryPoint]; !ok {
		return fmt.Errorf("entry point is not declared")
	}
	seenGoverning := map[string]bool{}
	for _, binding := range r.Governing {
		if !validID(binding.ID) || binding.ID == r.ID || seenGoverning[binding.ID] || !(validSpecRevisionID(binding.Baseline) || strings.HasPrefix(binding.Baseline, "git:") || binding.Baseline == "working") {
			return fmt.Errorf("invalid governing specification reference")
		}
		seenGoverning[binding.ID] = true
	}
	total := 0
	for name, content := range r.Files {
		total += len(content)
		if !validSpecPath(name) || !utf8.ValidString(content) || strings.ContainsRune(content, 0) || len(content) > 1024*1024 || total > 8*1024*1024 {
			return fmt.Errorf("invalid or oversized specification file %q", name)
		}
		for _, line := range strings.Split(content, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "include::") {
				continue
			}
			target, _, found := strings.Cut(strings.TrimPrefix(line, "include::"), "[")
			resolved := path.Join(path.Dir(name), target)
			if !found || strings.ContainsAny(target, ":{}\\") || !validSpecPath(resolved) {
				return fmt.Errorf("unsafe include in %s", name)
			}
			if _, ok := r.Files[resolved]; !ok {
				return fmt.Errorf("undeclared include %s", resolved)
			}
		}
	}
	seen := map[string]bool{}
	for _, req := range r.Requirements {
		if !validID(req.ID) || seen[req.ID] || strings.TrimSpace(req.Title) == "" || len(req.Variants) == 0 {
			return fmt.Errorf("invalid or repeated requirement %q", req.ID)
		}
		seen[req.ID] = true
		inputSet := map[string]bool{}
		for _, name := range req.Inputs {
			if _, ok := r.Files[name]; !ok || inputSet[name] {
				return fmt.Errorf("unknown or repeated requirement input %q", name)
			}
			inputSet[name] = true
		}
		if _, ok := r.Files[req.Path]; !ok {
			return fmt.Errorf("requirement path is not declared: %s", req.Path)
		}
		variants := map[string]bool{}
		for _, v := range req.Variants {
			if !validID(v) || variants[v] {
				return fmt.Errorf("invalid or repeated variant")
			}
			variants[v] = true
		}
	}
	return nil
}

func specUnits(r SpecRevision) []AcceptanceUnit {
	var units []AcceptanceUnit
	for _, req := range r.Requirements {
		for _, v := range req.Variants {
			units = append(units, AcceptanceUnit{req.ID, v})
		}
	}
	return units
}

func bindingProblem(s Snapshot, b SpecBinding, current bool) string {
	return walkSpecBinding(s, b, current, map[string]bool{}, map[string]bool{}, 0)
}

func walkSpecBinding(s Snapshot, b SpecBinding, current bool, visiting, resolved map[string]bool, depth int) string {
	key := b.ID + "@" + b.Baseline
	if visiting[key] || depth > 128 {
		return "cyclic or excessively deep governing specification references"
	}
	visiting[key] = true
	defer delete(visiting, key)
	spec, ok := s.Specifications[b.ID]
	if !ok {
		return "unknown specification " + b.ID
	}
	r, ok := spec.Revisions[b.Baseline]
	if !ok {
		return "unknown specification baseline " + b.ID
	}
	if current && !specBindingCurrent(s, b) {
		return "specification requires reassessment: " + b.ID
	}
	units := specUnits(r)
	seen := map[AcceptanceUnit]bool{}
	for _, u := range b.Units {
		if !slices.Contains(units, u) || seen[u] {
			return "invalid acceptance selection for " + b.ID
		}
		seen[u] = true
	}
	if resolved[key] {
		return ""
	}
	for _, g := range r.Governing {
		// Registered baselines form a DAG: recording requires prior governing inputs.
		if reason := walkSpecBinding(s, g, current, visiting, resolved, depth+1); reason != "" {
			return reason
		}
	}
	resolved[key] = true
	return ""
}

// SpecificationProblem reports freshness without rewriting task history/custody.
func SpecificationProblem(s Snapshot, t Task) string {
	for _, b := range t.Specifications {
		if len(b.Units) == 0 {
			return "specification task needs selected acceptance units"
		}
		if why := bindingProblem(s, b, true); why != "" {
			return why
		}
	}
	return ""
}

// CoverageItem reports qualified results separately from historical task outcomes.
type CoverageItem struct {
	Unit          AcceptanceUnit          `json:"unit"`
	Status        string                  `json:"status"`
	Tasks         []string                `json:"tasks,omitempty"`
	Evidence      []Evidence              `json:"evidence,omitempty"`
	Applicability []EvidenceApplicability `json:"applicability,omitempty"`
}

func coveragePriority(status string) int {
	switch status {
	case "passed":
		return 5
	case "failed":
		return 4
	case "unavailable":
		return 3
	case "skipped":
		return 2
	case "pending":
		return 1
	default:
		return 0
	}
}

// SpecWork is a read-only proposal; applying it allocates an execution identity.
type SpecWork struct {
	WorkKey  string         `json:"work_key"`
	SpecID   string         `json:"spec_id"`
	Baseline string         `json:"revision_id"`
	Unit     AcceptanceUnit `json:"unit"`
	Title    string         `json:"title"`
}

// ValidateSpecReferences resolves declared governing inputs against a store.
func ValidateSpecReferences(s Snapshot, r SpecRevision) error {

	for _, binding := range r.Governing {
		if why := bindingProblem(s, binding, true); why != "" {
			return fmt.Errorf("%s", why)
		}
	}
	return nil
}

// ProposedSpecWork uses the same evidence and existing-work test as application.
func ProposedSpecWork(s Snapshot, id string) ([]SpecWork, error) {
	spec, ok := s.Specifications[id]
	if !ok {
		return nil, fmt.Errorf("unknown specification")
	}
	if why := bindingProblem(s, SpecBinding{ID: spec.ID, Baseline: spec.Current}, true); why != "" {
		return nil, fmt.Errorf("reassess governing inputs before reconciliation: %s", why)
	}
	items, e := SpecCoverage(s, id)
	if e != nil {
		return nil, e
	}
	proposals := []SpecWork{}
	for _, item := range items {
		if item.Status == "passed" {
			continue
		}
		active := false
		for _, taskID := range item.Tasks {
			task := s.Tasks[taskID]
			if TaskOutcome(s, task) != "" {
				continue
			}
			for _, binding := range task.Specifications {
				if binding.ID == id && specBindingCurrent(s, binding) && slices.Contains(binding.Units, item.Unit) {
					active = true
				}
			}
		}
		if active {
			continue
		}
		key := digestTaskProjection(struct {
			ID, Baseline string
			Unit         AcceptanceUnit
		}{id, SpecDigest(spec.Revisions[spec.Current]), item.Unit})
		title := item.Unit.Requirement
		for _, requirement := range spec.Revisions[spec.Current].Requirements {
			if requirement.ID == item.Unit.Requirement {
				title = requirement.Title
			}
		}
		proposals = append(proposals, SpecWork{WorkKey: key, SpecID: id, Baseline: spec.Current, Unit: item.Unit, Title: "Implement " + title + " / " + item.Unit.Variant})
	}
	return proposals, nil
}

// SpecCoverage reports observed checks for retained submitted artefacts. Aplec
// does not infer a review workflow or independent identity from execution keys.
func SpecCoverage(s Snapshot, id string) ([]CoverageItem, error) {
	spec, ok := s.Specifications[id]
	if !ok {
		return nil, fmt.Errorf("unknown specification %s", id)
	}
	var items []CoverageItem
	for _, unit := range specUnits(spec.Revisions[spec.Current]) {
		item := CoverageItem{Unit: unit, Status: "missing"}
		ids := make([]string, 0, len(s.Tasks))
		for taskID := range s.Tasks {
			ids = append(ids, taskID)
		}
		sort.Strings(ids)
		for _, taskID := range ids {
			t := s.Tasks[taskID]
			for _, b := range t.Specifications {
				if b.ID != id || !slices.Contains(b.Units, unit) {
					continue
				}
				item.Tasks = append(item.Tasks, t.ID)
				if !specBindingCurrent(s, b) || SpecificationProblem(s, t) != "" {
					if item.Status == "missing" {
						item.Status = "stale"
					}
					continue
				}
				if item.Status == "missing" || item.Status == "stale" {
					item.Status = "pending"
				}
				if !t.Submitted || t.Output == nil {
					continue
				}
				for i := len(t.History) - 1; i >= 0; i-- {
					verdict := t.History[i]
					if verdict.Action != "task.verify" && verdict.Action != "task.submit" {
						continue
					}
					for _, observed := range verdict.Evidence {
						check := observed.Check
						if check == nil || check.SpecID != id || check.Baseline != b.Baseline || check.Unit != unit || check.Artifact != *t.Output {
							continue
						}
						item.Evidence = append(item.Evidence, observed)
						status := check.Outcome
						if status == "passed" && verdict.Action == "task.verify" && t.Verification != "passed" {
							status = "pending"
						}
						if coveragePriority(status) > coveragePriority(item.Status) {
							item.Status = status
						}
					}
					break
				}
			}
		}
		for _, record := range s.EvidenceApplicability {
			if record.SpecID != id || !specBindingCurrent(s, SpecBinding{ID: id, Baseline: record.TargetBaseline}) || record.Unit != unit {
				continue
			}
			if _, err := eligibleReassessment(s, id, record.ReassessmentSelection); err != nil {
				continue
			}
			item.Status = "passed"
			item.Tasks = appendUnique(item.Tasks, record.TaskID)
			item.Applicability = append(item.Applicability, record)
			item.Evidence = append(item.Evidence, record.Evidence)
		}
		items = append(items, item)
	}
	return items, nil
}

func validateConformance(s Snapshot, t Task, r Request) error {
	for _, e := range r.Evidence {
		c := e.Check
		if c == nil {
			continue
		}
		if r.Action != "task.submit" && r.Action != "task.verify" {
			return fmt.Errorf("conformance evidence belongs to submission or verification")
		}
		if strings.TrimSpace(c.Name) == "" || strings.TrimSpace(c.Environment) == "" || strings.TrimSpace(e.Reference) == "" || !validOutput(&c.Artifact) || !slices.Contains([]string{"passed", "failed", "skipped", "unavailable"}, c.Outcome) {
			return fmt.Errorf("check needs artifact, name, environment, outcome and retained reference")
		}
		matched := false
		for _, b := range t.Specifications {
			if !validSpecRevisionID(b.Baseline) {
				return fmt.Errorf("task specifications require durable commit-message revision IDs")
			}
			if c.SpecID == b.ID && c.Baseline == b.Baseline && slices.Contains(b.Units, c.Unit) {
				matched = true
			}
		}
		if !matched {
			return fmt.Errorf("check does not match the task specification selection")
		}
		if r.Action == "task.verify" && r.Outcome == "passed" && c.Outcome != "passed" {
			return fmt.Errorf("a passing verdict cannot contain failed, skipped or unavailable acceptance checks")
		}
		artifact := t.Output
		if r.Action == "task.submit" {
			artifact = r.Output
		}
		if artifact == nil || *artifact != c.Artifact {
			return fmt.Errorf("check does not match submitted artifact")
		}
	}
	if r.Action == "task.verify" && r.Outcome == "passed" {
		for _, b := range t.Specifications {
			for _, u := range b.Units {
				found := false
				for _, e := range r.Evidence {
					if e.Check != nil && e.Check.SpecID == b.ID && e.Check.Baseline == b.Baseline && e.Check.Unit == u && e.Check.Outcome == "passed" {
						found = true
					}
				}
				if !found {
					return fmt.Errorf("aggregate pass must cover every selected acceptance unit")
				}
			}
		}
	}
	return nil
}

func validateSpecifications(s Snapshot) error {
	for operation, plan := range s.Reconciliations {
		if plan.OperationID != operation || plan.Revision < 1 || plan.Revision > s.Revision {
			return fmt.Errorf("invalid retained reconciliation")
		}
		if _, ok := s.Specifications[plan.SpecID].Revisions[plan.Baseline]; plan.SpecID != "" && !ok {
			return fmt.Errorf("reconciliation baseline is absent")
		}
		found := false
		for _, event := range s.History {
			if event.Action == "spec.reconcile" && event.OperationID == operation && event.Revision == plan.Revision {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("reconciliation lacks its operation history")
		}
		ids := map[string]bool{}
		for _, item := range plan.Packages {
			if item.TaskID == "" || ids[item.TaskID] || plan.SpecID != "" && item.SpecID != plan.SpecID || item.Baseline != plan.Baseline {
				return fmt.Errorf("invalid retained reconciliation package")
			}
			if _, ok := s.Specifications[item.SpecID].Revisions[item.Baseline]; !ok {
				return fmt.Errorf("reconciliation specification revision is absent")
			}
			ids[item.TaskID] = true
		}
	}
	for id, spec := range s.Specifications {
		if id != spec.ID || spec.Revisions == nil {
			return fmt.Errorf("invalid specification registry")
		}
		if _, ok := spec.Revisions[spec.Current]; spec.Current != "" && !ok {
			return fmt.Errorf("missing intended specification baseline")
		}
		for digest, r := range spec.Revisions {
			if r.ID != id || digest == "" {
				return fmt.Errorf("specification revision identity changed")
			}
			if err := ValidateSpecRevision(r); err != nil {
				return err
			}
			for _, g := range r.Governing {
				if g.ID == id {
					return fmt.Errorf("specification cannot govern itself")
				}
				if why := bindingProblem(s, g, false); why != "" {
					return fmt.Errorf("%s", why)
				}
			}
		}
	}
	for _, t := range s.Tasks {
		if len(t.Specifications) > 0 && (t.Action != nil || t.Decision != nil) {
			return fmt.Errorf("manual actions/decisions retain their explicit execution contract")
		}
		for _, b := range t.Specifications {
			if len(b.Units) == 0 {
				return fmt.Errorf("specification task needs selected obligations")
			}
			if !validSpecRevisionID(b.Baseline) {
				return fmt.Errorf("task specifications require durable commit-message revision IDs")
			}
			if why := bindingProblem(s, b, false); why != "" {
				return fmt.Errorf("%s", why)
			}
		}
	}
	for _, record := range s.EvidenceApplicability {
		if err := validateApplicability(s, record); err != nil {
			return err
		}
	}
	return nil
}

// SpecificationInputs assembles immutable contract context, including governing inputs.
func SpecificationInputs(s Snapshot, t Task) map[string]SpecRevision {
	if len(t.Specifications) == 0 {
		return nil
	}
	inputs := map[string]SpecRevision{}
	var add func(SpecBinding)
	add = func(b SpecBinding) {
		key := b.ID + "@" + b.Baseline
		if _, ok := inputs[key]; ok {
			return
		}
		r := s.Specifications[b.ID].Revisions[b.Baseline]
		inputs[key] = r
		for _, g := range r.Governing {
			add(g)
		}
	}
	for _, b := range t.Specifications {
		add(b)
	}
	return inputs
}
