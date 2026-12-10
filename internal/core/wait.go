package core

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// TaskResources lists the exclusive resources required by the current role and
// implementation step. Common resources apply to both roles. Submitted work
// awaits verification; an existing claim explicitly identifies the active role.
// The runner acquires external leases before publishing a claim.
func TaskResources(t Task) []string {
	names := append([]string(nil), t.RequiredResources...)
	role := "implementer"
	if t.Submitted {
		role = "verifier"
	}
	if t.Claim != nil {
		role = t.Claim.Role
	}
	for _, name := range t.RoleResources[role] {
		names = appendUnique(names, name)
	}
	if role == "implementer" {
		for _, name := range t.StepResources[strconv.Itoa(t.CurrentStep)] {
			names = appendUnique(names, name)
		}
	}
	for _, name := range t.RequestedResources {
		names = appendUnique(names, name)
	}
	return names
}

// ClaimResources retains granted custody when authored requirements change.
// Legacy claims predate this binding and use their original task declarations.
func ClaimResources(t Task) []string {
	if t.Claim != nil && t.Claim.ResourcesBound {
		return t.Claim.Resources
	}
	return TaskResources(t)
}

// UnavailableResource returns the first declared resource held by another
// claimed task in the same store. Apply rechecks this before granting a claim.
func UnavailableResource(s Snapshot, t Task) string {
	for _, name := range TaskResourceChecks(t) {
		if ResourceAvailability(s, name, evaluationTime(s)) != "" || resourceCapacityFull(s, t, name) {
			return name
		}
	}
	return ""
}

func validateTaskResources(t Task) error {
	if t.CurrentStep < 0 || (t.CurrentStep != 0 && t.CurrentStep >= len(t.Steps)) {
		return fmt.Errorf("current_step is outside the task's steps")
	}
	validate := func(names []string) error {
		seen := map[string]bool{}
		for _, name := range names {
			if strings.TrimSpace(name) == "" || strings.TrimSpace(name) != name || seen[name] ||
				name == "implementer" || name == "verifier" || strings.HasPrefix(name, "workspace:") || strings.HasPrefix(name, "dependency:") || strings.HasPrefix(name, queueFocusPrefix) {
				return fmt.Errorf("invalid, duplicate or reserved resource %q", name)
			}
			seen[name] = true
		}
		return nil
	}
	if err := validate(t.RequiredResources); err != nil {
		return err
	}
	for role, names := range t.RoleResources {
		if role != "implementer" && role != "verifier" {
			return fmt.Errorf("role_resources key %q must be implementer or verifier", role)
		}
		if err := validate(names); err != nil {
			return fmt.Errorf("%s resources: %w", role, err)
		}
	}
	for role, names := range t.AdmissionResources {
		if role != "implementer" && role != "verifier" {
			return fmt.Errorf("admission_resources key %q must be implementer or verifier", role)
		}
		if err := validate(names); err != nil {
			return fmt.Errorf("%s admission resources: %w", role, err)
		}
	}
	if err := validate(t.RequestedResources); err != nil {
		return err
	}
	for key, names := range t.StepResources {
		i, err := strconv.Atoi(key)
		if err != nil || i < 0 || i >= len(t.Steps) || strconv.Itoa(i) != key {
			return fmt.Errorf("step_resources key %q does not identify a step", key)
		}
		if err := validate(names); err != nil {
			return err
		}
	}
	return nil
}

func validateGate(s Snapshot, g WaitGate) error {
	if strings.TrimSpace(g.ID) == "" || strings.TrimSpace(g.Value) == "" {
		return fmt.Errorf("wait gate needs an ID and a value")
	}
	if g.WithholdSubmission && g.Kind != "question" {
		return fmt.Errorf("withholding a submission requires a question gate")
	}
	if g.Operation {
		if g.Kind != "resource" {
			return fmt.Errorf("only a resource gate can wait for an operation lease")
		}
		if _, ok := s.Resources[g.Value]; !ok {
			return fmt.Errorf("operation resource %q is not in the catalog", g.Value)
		}
	}
	switch g.Kind {
	case "question", "resource", "parked":
	default:
		return fmt.Errorf("unknown wait gate kind %q", g.Kind)
	}
	return nil
}

func requestWait(s Snapshot, t *Task, r Request, owns, isSupervisor bool) error {
	replacingRetry := t.WaitGate != nil && r.Action == "task.wait" && r.WaitGate != nil && r.WaitGate.Kind == "question" &&
		r.RetryAt == "" && guardedDispatchRetry(*t, r, true)
	if !replacingRetry && (t.WaitGate != nil || (t.State != "ready" && t.State != "ongoing")) {
		return fmt.Errorf("a new wait requires ready or ongoing work without a gate")
	}
	var g WaitGate
	switch r.Action {
	case "task.wait":
		if r.WaitGate == nil {
			return fmt.Errorf("task.wait needs a typed wait_gate")
		}
		g = *r.WaitGate
		if g.Kind == "resource" && strings.HasPrefix(g.Value, queueFocusPrefix) {
			valid := g.Value == QueueFocusResource(s, *t)
			if g.Value == QueueWaitResource {
				valid = s.Queue != nil && QueuePosition(s, t.ID) == 0
			}
			if !r.Schedule || r.RetryAt != "" || g.Operation || !valid {
				return fmt.Errorf("a queue wait requires the scheduler and a current queue exclusion")
			}
		}
		if g.WithholdSubmission {
			if !t.Submitted || t.SubmissionOrigin == "" || r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || len(r.Evidence) == 0 || r.RetryAt != "" {
				return fmt.Errorf("withholding a submission requires its Supervisor, current submission, observed revision and commit, reason and evidence")
			}
			if err := readyContent(*t); err != nil {
				return err
			}
		}
	case "task.park":
		g = WaitGate{Kind: "parked", Value: r.Reason}
	case "task.pause", "task.release":
		if t.Claim == nil || strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("release or pause needs a claimed task and a reason")
		}
		if r.RetryAt != "" {
			g = WaitGate{Kind: "resource", Value: t.Claim.Role}
		} else if r.Action == "task.release" {
			t.State = "ready"
			t.Claim = nil
			return nil
		} else {
			g = WaitGate{Kind: "question", Value: r.Reason}
		}
	}
	if (g.ID != "" && g.ID != r.OperationID) || (!replacingRetry && r.GateID != "" && r.GateID != r.OperationID) {
		return fmt.Errorf("a new gate's ID is its opening operation_id")
	}
	g.ID = r.OperationID
	if err := validateGate(s, g); err != nil {
		return err
	}
	if r.RetryAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, r.RetryAt); err != nil {
			return fmt.Errorf("retry_at must be RFC3339")
		}
	}
	if g.Kind == "resource" && !g.Operation && g.Value != "implementer" && g.Value != "verifier" &&
		!strings.HasPrefix(g.Value, "workspace:") && !strings.HasPrefix(g.Value, "dependency:") && !strings.HasPrefix(g.Value, queueFocusPrefix) && !contains(TaskResources(*t), g.Value) && !isAdmissionResource(*t, g.Value) {
		t.RequestedResources = appendUnique(t.RequestedResources, g.Value)
	}
	t.State = "waiting"
	t.WaitGate = &g
	t.Claim = nil
	t.WaitReason = ""
	t.RetryAt = r.RetryAt
	return nil
}

// Only an exact role dispatch timer can be superseded. Access, capacity,
// dependency and operation gates retain their own resolution checks.
func guardedDispatchRetry(t Task, r Request, isSupervisor bool) bool {
	g := t.WaitGate
	return t.State == "waiting" && t.Claim == nil && g != nil && g.Kind == "resource" &&
		!g.Operation && (g.Value == "implementer" || g.Value == "verifier") && t.RetryAt != "" &&
		r.GateID == g.ID && r.ExpectedRevision != nil && r.ExpectedCommit != "" && strings.TrimSpace(r.Reason) != "" && len(r.Evidence) > 0
}

func checkCurrentGate(t Task, r Request, kind string) error {
	if t.State != "waiting" || t.WaitGate == nil || r.GateID == "" || t.WaitGate.ID != r.GateID || t.WaitGate.Kind != kind {
		return fmt.Errorf("request does not match the current %s gate", kind)
	}
	return nil
}

func resolveResource(s Snapshot, t *Task, r Request, isSupervisor bool) error {
	if err := checkCurrentGate(*t, r, "resource"); err != nil {
		return err
	}
	resource := t.WaitGate.Value
	if strings.HasPrefix(resource, queueFocusPrefix) {
		if s.Queue != nil && QueuePosition(s, t.ID) == 0 {
			return fmt.Errorf("task %s is not in the execution queue", t.ID)
		}
		if reason := QueueFocusReason(s, *t); reason != "" {
			return fmt.Errorf("%s", reason)
		}
	}
	if resource == "implementer" || resource == "verifier" {
		if r.Role != resource {
			return fmt.Errorf("resource gate requires the %s role", resource)
		}
	}
	if dep, found := strings.CutPrefix(resource, "dependency:"); found {
		if reasons := DependencyGateReasons(s, *t, dep, inputRole(*t)); len(reasons) > 0 {
			return fmt.Errorf("dependency %s is outstanding: %s", dep, strings.Join(reasons, "; "))
		}
	}
	if t.RetryAt != "" {
		when, err := time.Parse(time.RFC3339Nano, t.RetryAt)
		if err != nil || evaluationTime(s).Before(when) {
			return fmt.Errorf("retry is not due")
		}
	}
	if reason := ResourceAvailability(s, resource, evaluationTime(s)); reason != "" {
		return fmt.Errorf("%s", reason)
	}
	if resourceCapacityFull(s, *t, resource) {
		return fmt.Errorf("resource %s is at capacity", resource)
	}
	t.WaitGate = nil
	t.WaitReason = ""
	t.RetryAt = ""
	t.State = "ready"
	return nil
}

func resolveWait(s Snapshot, t *Task, r Request, isSupervisor bool) error {
	target := r.ResumeState
	if target == "" {
		target = "ready"
	}
	if target != "ready" && (target != "planning" || r.Action == "task.resolve") {
		return fmt.Errorf("use ready, or a Supervisor return to planning")
	}
	switch r.Action {
	case "task.resolve":
		return resolveResource(s, t, r, true)
	case "task.answer":
		if err := checkCurrentGate(*t, r, "question"); err != nil {
			return err
		}
		if t.WaitGate.WithholdSubmission && (r.ExpectedRevision == nil || r.ExpectedCommit == "" || len(r.Evidence) == 0) {
			return fmt.Errorf("answering a withheld submission requires its Supervisor, original observation and evidence")
		}
		if strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("answer text is required")
		}
	case "task.unpark":
		if err := checkCurrentGate(*t, r, "parked"); err != nil {
			return err
		}

	}
	if target == "ready" {
		if err := readyContent(*t); err != nil {
			return err
		}
	} else if t.Submitted {
		clearResults(t)
	}
	if r.Action == "task.answer" {
		// Keep the human's words in the task document as well as immutable
		// history. The next session can interpret them without another chat.
		entry := fmt.Sprintf("Question [%s]:\n%s\n\nAnswer:\n%s", t.WaitGate.ID, t.WaitGate.Value, r.Reason)
		if t.Notes != "" {
			t.Notes = strings.TrimRight(t.Notes, "\n") + "\n\n" + entry
		} else {
			t.Notes = entry
		}
	}
	t.State = target
	if target == "planning" {
		t.SpecificationState = "planning"
	}
	t.WaitGate = nil
	t.RetryAt = ""
	t.WaitReason = ""
	return nil
}

// normalizeLegacyWait is used only by an explicit import or normalization
// operation. Opening a store or replaying a receipt preserves its old record.
func normalizeLegacyWait(t *Task, id string) {
	if t.WaitGate != nil || (t.State != "paused" && t.State != "waiting") {
		return
	}
	if len(t.Unresolved) != 0 {
		t.State = "planning"
		t.RetryAt = ""
		return
	}
	if t.RetryAt != "" {
		role := "implementer"
		if t.Submitted && t.Verification == "pending" {
			role = "verifier"
		}
		t.WaitGate = &WaitGate{ID: id, Kind: "resource", Value: role}
	} else if strings.TrimSpace(t.WaitReason) != "" {
		t.WaitGate = &WaitGate{ID: id, Kind: "question", Value: t.WaitReason}
	} else if t.Submitted {
		t.State = "ready"
		return
	} else {
		t.State = "planning"
		return
	}
	t.State = "waiting"
	t.WaitReason = ""
}
