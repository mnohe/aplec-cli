package core

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"slices"
	"strings"
)

// AssessmentRecord is immutable semantic evidence bound to exact inputs.
type AssessmentRecord struct {
	ExecutionDirectory       string               `json:"execution_directory,omitempty"`
	SpecificationComponent   string               `json:"specification_component,omitempty"`
	AssessorConfigDigest     string               `json:"assessor_config_digest,omitempty"`
	TaskID                   string               `json:"task_id,omitempty"`
	ClaimOperationID         string               `json:"claim_operation_id,omitempty"`
	ExecutionKey             string               `json:"execution_key,omitempty"`
	ID                       string               `json:"id"`
	StoreID                  string               `json:"store_id"`
	SpecID                   string               `json:"spec_id"`
	SpecTree                 string               `json:"spec_tree"`
	SpecDigest               string               `json:"spec_digest"`
	Products                 []ProductInput       `json:"products"`
	Provider                 string               `json:"provider"`
	Model                    string               `json:"model"`
	ProviderExecutable       string               `json:"provider_executable"`
	ProviderExecutableDigest string               `json:"provider_executable_digest"`
	SessionID                string               `json:"session_id"`
	StartedAt                string               `json:"started_at"`
	CompletedAt              string               `json:"completed_at"`
	ExecutionDigest          string               `json:"execution_digest"`
	Usage                    map[string]any       `json:"usage"`
	Evidence                 []AssessmentEvidence `json:"evidence"`
	Findings                 []AssessmentFinding  `json:"findings"`
	Limitations              []string             `json:"limitations"`
	Supersedes               string               `json:"supersedes,omitempty"`
	Challenge                string               `json:"challenge,omitempty"`
}
type AssessmentEvidence struct {
	ID                string            `json:"id"`
	Component         string            `json:"component"`
	Argv              []string          `json:"argv"`
	ExitCode          int               `json:"exit_code"`
	Output            string            `json:"output"`
	Digest            string            `json:"digest"`
	ExecutableDigest  string            `json:"executable_digest"`
	EnvironmentDigest string            `json:"environment_digest"`
	Directory         string            `json:"directory"`
	StartedAt         string            `json:"started_at"`
	CompletedAt       string            `json:"completed_at"`
	Artifacts         map[string]string `json:"artifacts,omitempty"`
}
type AssessmentFinding struct {
	ID          string   `json:"id"`
	Requirement string   `json:"requirement"`
	Variant     string   `json:"variant"`
	Verdict     string   `json:"verdict"`
	Confidence  string   `json:"confidence"`
	Requires    string   `json:"requires"`
	Observed    string   `json:"observed"`
	Remediation string   `json:"remediation"`
	Evidence    []string `json:"evidence"`
}

// FindingDisposition records an operator decision; dismissal never implies pass.
type FindingDisposition struct {
	ID           string `json:"id"`
	AssessmentID string `json:"assessment_id"`
	FindingID    string `json:"finding_id"`
	Kind         string `json:"kind"`
	Reason       string `json:"reason"`
	Evidence     string `json:"evidence,omitempty"`
	At           string `json:"at"`
}

// RemediationPlan contains the exact tasks approved for materialisation.
type RemediationPlan struct {
	ID                string   `json:"id"`
	Direction         string   `json:"direction"`
	Assessments       []string `json:"assessments"`
	DispositionDigest string   `json:"disposition_digest"`
	Tasks             []Task   `json:"tasks"`
	Applied           bool     `json:"applied"`
}

// RemediationReference identifies the exact retained finding behind a task.
type RemediationReference struct {
	AssessmentID string `json:"assessment_id"`
	FindingID    string `json:"finding_id"`
}

func assessmentDocument(s Snapshot, id string) (SpecRevision, error) {
	spec, ok := s.Specifications[id]
	if !ok {
		return SpecRevision{}, fmt.Errorf("unknown specification %s", id)
	}
	return spec.Revisions[spec.Current], nil
}

// ValidateAssessment rejects unsupported verdicts and unbound evidence.
func ValidateAssessment(s Snapshot, a AssessmentRecord) error {
	doc, err := assessmentDocument(s, a.SpecID)
	if err != nil {
		return err
	}
	if a.ID == "" || a.StoreID != s.StoreID || !sha256Identity(a.SpecDigest) || SpecDigest(doc) != a.SpecDigest || a.SpecTree == "" || len(a.Products) == 0 || a.Provider == "" || a.Model == "" || a.SessionID == "" || a.StartedAt == "" || a.CompletedAt == "" || !sha256Identity(a.ExecutionDigest) {
		return fmt.Errorf("assessment requires exact store/specification/product/provider/session/execution provenance")
	}
	if a.Supersedes != "" {
		prior, ok := s.Assessments[a.Supersedes]
		if !ok || prior.SpecID != a.SpecID || prior.SpecTree != a.SpecTree || prior.SpecDigest != a.SpecDigest || assessmentDigest(prior.Products) != assessmentDigest(a.Products) || strings.TrimSpace(a.Challenge) == "" {
			return fmt.Errorf("correction must identify the original assessment and same exact inputs with the challenge rationale")
		}
	}
	seen := map[string]bool{}
	for _, p := range a.Products {
		if !sha256Identity(p.Digest) || p.Head == "" || p.Root == "" || seen[p.Component] {
			return fmt.Errorf("invalid product input")
		}
		seen[p.Component] = true
	}
	evidence := map[string]AssessmentEvidence{}
	for _, e := range a.Evidence {
		sealed := e
		SealAssessmentEvidence(&sealed)
		if e.ID == "" || e.Digest != sealed.Digest || !sha256Identity(e.ExecutableDigest) || !sha256Identity(e.EnvironmentDigest) || e.Directory == "" || e.StartedAt == "" || e.CompletedAt == "" {
			return fmt.Errorf("invalid check evidence digest")
		}
		if _, ok := evidence[e.ID]; ok {
			return fmt.Errorf("duplicate evidence")
		}
		evidence[e.ID] = e
	}
	units := map[string]bool{}
	for _, r := range doc.Requirements {
		for _, v := range r.Variants {
			units[r.ID+"\x00"+v] = true
		}
	}
	findings := map[string]bool{}
	findingIDs := map[string]bool{}
	for _, f := range a.Findings {
		key := f.Requirement + "\x00" + f.Variant
		if !units[key] || findings[key] || findingIDs[f.ID] || f.ID == "" || strings.TrimSpace(f.Requires) == "" || strings.TrimSpace(f.Observed) == "" || !slices.Contains([]string{"high", "medium", "low"}, f.Confidence) {
			return fmt.Errorf("findings require distinct declared obligations, rationale and confidence")
		}
		findings[key] = true
		findingIDs[f.ID] = true
		if !slices.Contains([]string{"violation", "suspected", "insufficient_evidence", "conformant"}, f.Verdict) {
			return fmt.Errorf("unsupported assessment verdict %q", f.Verdict)
		}
		if (f.Verdict == "conformant" || f.Verdict == "violation") && len(f.Evidence) == 0 {
			return fmt.Errorf("demonstrated verdict requires behavioural evidence")
		}
		for _, id := range f.Evidence {
			e, ok := evidence[id]
			if !ok {
				return fmt.Errorf("unknown evidence %s", id)
			}
			if f.Verdict == "conformant" && e.ExitCode != 0 {
				return fmt.Errorf("failed check cannot support verified conformance")
			}
			if f.Verdict == "violation" && e.ExitCode < 0 {
				return fmt.Errorf("unavailable or interrupted check cannot demonstrate a behavioural violation")
			}
		}
		if (f.Verdict == "violation" || f.Verdict == "suspected") && strings.TrimSpace(f.Remediation) == "" {
			return fmt.Errorf("discrepancy requires remediation")
		}
	}
	if len(findings) != len(units) {
		return fmt.Errorf("assessment must account for every declared obligation; use insufficient_evidence for gaps")
	}
	return nil
}

// SealAssessmentEvidence binds the actual command, outcome and retained output.
func SealAssessmentEvidence(e *AssessmentEvidence) {
	e.Digest = ""
	e.Digest = assessmentDigest(*e)
}

// AssessmentFreshness checks exact authored and product inputs.
func AssessmentFreshness(root string, s Snapshot, a AssessmentRecord) error {
	if err := ValidateAssessment(s, a); err != nil {
		return fmt.Errorf("%w: %v", ErrStale, err)
	}
	tree, err := CurrentAssessmentSpecTree(root)
	if err != nil {
		return err
	}
	if tree != a.SpecTree {
		return fmt.Errorf("%w: specification tree changed; run spec diff again", ErrStale)
	}
	for _, e := range a.Evidence {
		for name, want := range e.Artifacts {
			raw, err := os.ReadFile(name)
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != want {
				return fmt.Errorf("%w: check artifact %s changed; run spec diff again", ErrStale, name)
			}
		}
	}
	return CheckAssessmentProducts(a.Products)
}

func dispositionDigest(s Snapshot, ids []string) string {
	values := map[string]FindingDisposition{}
	for k, d := range s.FindingDispositions {
		if slices.Contains(ids, d.AssessmentID) {
			values[k] = d
		}
	}
	return assessmentDigest(values)
}

// NewRemediationPlan freezes exact tasks without executing or enqueuing them.
func NewRemediationPlan(s Snapshot, ids []string, direction string) (RemediationPlan, error) {
	p := RemediationPlan{ID: newID(), Direction: direction, Assessments: slices.Clone(ids), Tasks: []Task{}}
	if len(ids) == 0 || !slices.Contains([]string{"spec", "product"}, direction) {
		return p, fmt.Errorf("reconciliation needs assessments and --update spec|product")
	}
	slices.Sort(p.Assessments)
	p.Assessments = slices.Compact(p.Assessments)
	p.DispositionDigest = dispositionDigest(s, p.Assessments)
	specs := map[string]bool{}
	for _, id := range p.Assessments {
		a, ok := s.Assessments[id]
		if !ok {
			return p, fmt.Errorf("assessment %s is not retained", id)
		}
		if specs[a.SpecID] {
			return p, fmt.Errorf("contradictory assessments for specification %s; select one exact record", a.SpecID)
		}
		specs[a.SpecID] = true
		for _, other := range s.Assessments {
			if other.Supersedes == id {
				return p, fmt.Errorf("assessment %s was superseded by %s; reconcile the correction", id, other.ID)
			}
		}
		for _, f := range a.Findings {
			if f.Verdict != "violation" && f.Verdict != "suspected" {
				continue
			}
			dismissed := false
			for _, d := range s.FindingDispositions {
				if d.AssessmentID == id && d.FindingID == f.ID && d.Kind == "dismissed" {
					dismissed = true
				}
			}
			if dismissed {
				continue
			}
			// Task IDs are allocated by the store when retaining the plan, then remain fixed.
			change := f.Remediation
			if direction == "spec" {
				change = "Revise the specification to reflect the observed product behaviour: " + f.Observed + ". Review governing requirements and explicitly resolve any conflict before accepting the revised intent."
			}
			task := Task{Title: "Reconcile " + direction + ": " + a.SpecID + " / " + f.Requirement + " / " + f.Variant, State: "planning", Scope: "Update " + direction + ". Specification requires: " + f.Requires + "; product does: " + f.Observed + "; addressing this requires: " + change, AcceptanceCriteria: []string{"Resolve finding " + f.ID + " from assessment " + id + " in the chosen " + direction + " direction and retain behavioural evidence."}, Tags: []string{"reconcile:" + direction, "spec:" + a.SpecID}}
			task.Remediation = &RemediationReference{AssessmentID: id, FindingID: f.ID}
			if direction == "product" {
				task.Notes = task.Scope
				task.Scope = ""
				task.AcceptanceCriteria = nil
				task.Steps = []string{change, "Retain actual behavioural evidence for assessment " + id + " finding " + f.ID}
				task.Specifications = []SpecBinding{{ID: a.SpecID, Baseline: s.Specifications[a.SpecID].Current, Units: []AcceptanceUnit{{Requirement: f.Requirement, Variant: f.Variant}}}}
				task.SpecificationState = "planned"
				task.State = "ready"
				if len(a.Products) == 1 {
					task.Component = a.Products[0].Component
				}
			} else {
				task.Component = a.SpecificationComponent
				task.SpecificationState = "planned"
				task.State = "ready"
			}
			p.Tasks = append(p.Tasks, task)
		}
	}
	return p, nil
}

func transitionAssessment(s *Snapshot, r Request) error {
	if s.Assessments == nil {
		s.Assessments = map[string]AssessmentRecord{}
	}
	if s.FindingDispositions == nil {
		s.FindingDispositions = map[string]FindingDisposition{}
	}
	if s.RemediationPlans == nil {
		s.RemediationPlans = map[string]RemediationPlan{}
	}
	switch r.Action {
	case "assessment.record":
		if r.Assessment == nil {
			return fmt.Errorf("assessment required")
		}
		a := *r.Assessment
		if err := ValidateAssessment(*s, a); err != nil {
			return err
		}
		if _, ok := s.Assessments[a.ID]; ok {
			return fmt.Errorf("assessment ID already exists")
		}
		s.Assessments[a.ID] = a
	case "assessment.disposition":
		if r.Disposition == nil {
			return fmt.Errorf("disposition required")
		}
		d := *r.Disposition
		a, ok := s.Assessments[d.AssessmentID]
		if !ok {
			return fmt.Errorf("unknown assessment")
		}
		found := false
		for _, f := range a.Findings {
			found = found || f.ID == d.FindingID
		}
		if !found || d.ID == "" || d.At == "" || strings.TrimSpace(d.Reason) == "" || !slices.Contains([]string{"challenged", "dismissed"}, d.Kind) {
			return fmt.Errorf("disposition needs exact finding, rationale, time and kind")
		}
		if _, ok := s.FindingDispositions[d.ID]; ok {
			return fmt.Errorf("disposition ID exists")
		}
		s.FindingDispositions[d.ID] = d
	case "assessment.plan":
		if r.RemediationPlan == nil {
			return fmt.Errorf("plan required")
		}
		p := *r.RemediationPlan
		if p.ID == "" || p.Applied {
			return fmt.Errorf("new unapplied plan required")
		}
		if _, ok := s.RemediationPlans[p.ID]; ok {
			return fmt.Errorf("plan ID exists")
		}
		expected, err := NewRemediationPlan(*s, p.Assessments, p.Direction)
		if err != nil {
			return err
		}
		expected.ID = p.ID
		if assessmentDigest(expected) != assessmentDigest(p) {
			return fmt.Errorf("plan contradicts retained findings or dispositions")
		}
		if s.IssuedTaskIDs == nil {
			s.IssuedTaskIDs = map[string]bool{}
		}
		// Allocation must not mutate the caller's request or a retry's digest.
		p.Tasks = slices.Clone(p.Tasks)
		for i := range p.Tasks {
			id, err := allocateTaskID(*s, rand.Reader)
			if err != nil {
				return err
			}
			p.Tasks[i].ID = id
			p.Tasks[i].IDProfile = "native-v1"
			s.IssuedTaskIDs[id] = true
		}
		s.RemediationPlans[p.ID] = p
	case "assessment.materialize":
		p, ok := s.RemediationPlans[r.PlanID]
		if !ok {
			return fmt.Errorf("unknown saved plan")
		}
		if p.Applied {
			return nil
		}
		if dispositionDigest(*s, p.Assessments) != p.DispositionDigest {
			return fmt.Errorf("%w: finding dispositions changed; create another plan", ErrStale)
		}
		for id, other := range s.RemediationPlans {
			if id != p.ID && other.Applied {
				for _, assessment := range p.Assessments {
					if slices.Contains(other.Assessments, assessment) {
						for _, prior := range other.Tasks {
							if !remediationTaskOverlaps(*s, assessment, prior, p.Tasks) {
								continue
							}
							current, exists := s.Tasks[prior.ID]
							if !exists || TaskOutcome(*s, current) != "cancelled" || current.Claim != nil {
								return fmt.Errorf("%w: assessment already materialised in plan %s; explicitly cancel its tasks and settle all claims before applying another direction", ErrConflict, id)
							}
						}
					}
				}
			}
		}
		for _, t := range p.Tasks {
			if _, ok := s.Tasks[t.ID]; ok {
				return fmt.Errorf("saved task ID collision")
			}
			s.Tasks[t.ID] = t
		}
		p.Applied = true
		s.RemediationPlans[p.ID] = p
	default:
		return fmt.Errorf("unknown assessment operation")
	}
	return nil
}

func remediationTaskOverlaps(s Snapshot, assessmentID string, prior Task, next []Task) bool {
	for _, candidate := range next {
		if candidate.Remediation != nil && candidate.Remediation.AssessmentID != assessmentID {
			continue
		}
		if prior.Remediation != nil {
			if prior.Remediation.AssessmentID != assessmentID {
				continue
			}
			if candidate.Remediation != nil {
				if prior.Remediation.FindingID == candidate.Remediation.FindingID {
					return true
				}
				continue
			}
		}
		a, known := s.Assessments[assessmentID]
		if !known {
			return true
		}
		priorFindings := taskAssessmentFindings(prior, a)
		nextFindings := taskAssessmentFindings(candidate, a)
		for finding := range priorFindings {
			if nextFindings[finding] {
				return true
			}
		}
	}
	return false
}

func taskAssessmentFindings(task Task, a AssessmentRecord) map[string]bool {
	found := map[string]bool{}
	if task.Remediation != nil {
		if task.Remediation.AssessmentID == a.ID {
			found[task.Remediation.FindingID] = true
		}
		return found
	}
	for _, binding := range task.Specifications {
		if binding.ID == a.SpecID {
			for _, f := range a.Findings {
				if len(binding.Units) == 0 {
					found[f.ID] = true
				}
				for _, u := range binding.Units {
					if u.Requirement == f.Requirement && u.Variant == f.Variant {
						found[f.ID] = true
					}
				}
			}
		}
	}
	if len(found) == 0 && slices.Contains(task.Tags, "spec:"+a.SpecID) {
		for _, f := range a.Findings {
			found[f.ID] = true
		}
	}
	return found
}

func guardAssessmentRequest(root string, s Snapshot, r Request) error {
	var records []AssessmentRecord
	records = append(records, r.CompletionAssessments...)
	if r.Assessment != nil {
		records = append(records, *r.Assessment)
	}
	if r.Disposition != nil {
		a, ok := s.Assessments[r.Disposition.AssessmentID]
		if !ok {
			return fmt.Errorf("unknown assessment")
		}
		records = append(records, a)
	}
	ids := []string{}
	if r.RemediationPlan != nil {
		ids = r.RemediationPlan.Assessments
	}
	if r.Action == "assessment.materialize" {
		p, ok := s.RemediationPlans[r.PlanID]
		if !ok {
			return fmt.Errorf("unknown saved plan")
		}
		if p.Applied {
			return nil
		}
		ids = p.Assessments
	}
	for _, id := range ids {
		a, ok := s.Assessments[id]
		if !ok {
			return fmt.Errorf("unknown retained assessment %s", id)
		}
		records = append(records, a)
	}
	for _, a := range records {
		for _, other := range s.Assessments {
			if other.Supersedes == a.ID {
				return fmt.Errorf("%w: assessment %s was corrected by %s; select the retained correction", ErrStale, a.ID, other.ID)
			}
		}
		if err := AssessmentFreshness(root, s, a); err != nil {
			return err
		}
	}
	return nil
}

func validateCompletionAssessments(s Snapshot, r Request) error {
	if len(r.CompletionAssessments) == 0 {
		return nil
	}
	if r.Action != "task.submit" && r.Action != "task.verify" {
		return fmt.Errorf("completion assessments require task submission or verification")
	}
	t, ok := s.Tasks[r.TaskID]
	if !ok || t.Claim == nil || t.Claim.OperationID != r.ExpectedClaim || t.Claim.ExecutionKey != r.ExecutionKey {
		return fmt.Errorf("completion assessment requires the exact current task claim")
	}
	seen := map[string]bool{}
	for _, a := range r.CompletionAssessments {
		if a.TaskID != t.ID || a.ClaimOperationID != r.ExpectedClaim || a.ExecutionKey != r.ExecutionKey || seen[a.SpecID] {
			return fmt.Errorf("completion assessment attempt binding mismatch")
		}
		seen[a.SpecID] = true
		bound := false
		for _, binding := range t.Specifications {
			bound = bound || binding.ID == a.SpecID
		}
		if !bound {
			return fmt.Errorf("completion assessment is outside claimed specification bindings")
		}
		if _, exists := s.Assessments[a.ID]; exists {
			return fmt.Errorf("completion assessment ID already exists")
		}
		if err := ValidateAssessment(s, a); err != nil {
			return err
		}
	}
	return nil
}
