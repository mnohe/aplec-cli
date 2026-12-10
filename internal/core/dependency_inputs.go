package core

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
)

// OutputReference names immutable content. Recording one never resolves a path
// or executes Git in an agent-supplied working directory.
type OutputReference struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

var objectHash = regexp.MustCompile(`^[0-9a-f]+$`)

func validOutput(o *OutputReference) bool {
	if o == nil || !objectHash.MatchString(o.Value) {
		return false
	}
	switch o.Kind {
	case "git_commit":
		return len(o.Value) == 40 || len(o.Value) == 64
	case "sha256":
		return len(o.Value) == 64
	}
	return false
}

// DependencyInput identifies the particular submission used by a worker.
// Lineage covers its own inputs in declaration order, independent of ID aliases.
type DependencyInput struct {
	Origin  string           `json:"origin"`
	Legacy  bool             `json:"legacy,omitempty"`
	Output  *OutputReference `json:"output,omitempty"`
	Lineage string           `json:"lineage,omitempty"`
}

func sameOutput(a, b *OutputReference) bool { return a == b || a != nil && b != nil && *a == *b }

func equalInputs(a, b map[string]DependencyInput) bool {
	return maps.EqualFunc(a, b, func(x, y DependencyInput) bool {
		return x.Origin == y.Origin && x.Legacy == y.Legacy && x.Lineage == y.Lineage && sameOutput(x.Output, y.Output)
	})
}

// A completed parent may gain its first immutable reference later. Its origin
// already identifies the accepted submission; an absent reference at observation
// time can be enriched, while a recorded reference must continue to match.
func coversInput(observed, current DependencyInput) bool {
	return observed.Origin == current.Origin && observed.Legacy == current.Legacy && observed.Lineage == current.Lineage &&
		(observed.Output == nil || sameOutput(observed.Output, current.Output))
}

func inputRole(t Task) string {
	if t.Claim != nil {
		return t.Claim.Role
	}
	if t.Submitted || t.State == "done" {
		return "verifier"
	}
	return "implementer"
}

func hasEarlyEdge(t Task) bool {
	for _, mode := range t.DependencyMilestones {
		if mode == "implementation_finished" || mode == "submitted" {
			return true
		}
	}
	return false
}

func (a *dependencyAudit) inputs(t Task) map[string]DependencyInput {
	if len(t.Dependencies) == 0 {
		return nil
	}
	inputs := make(map[string]DependencyInput, len(t.Dependencies))
	for _, id := range t.Dependencies {
		parent := a.snapshot.Tasks[id]
		if parent.State == "cancelled" && parent.Decision == nil {
			event := a.latestNative(parent, "task.cancel")
			origin := "cancelled:" + event.OperationID
			if event.OperationID == "" {
				origin = fmt.Sprintf("legacy-cancellation:%d", a.importRevision)
			}
			inputs[id] = DependencyInput{Origin: origin, Legacy: event.OperationID == ""}
			continue
		}
		if parent.Decision != nil {
			inputs[id] = DependencyInput{Origin: parent.Decision.SelectionID}
			continue
		}
		input := DependencyInput{Origin: parent.SubmissionOrigin}
		if input.Origin == "" {
			input.Origin = a.latestNative(parent, "task.submit").OperationID
		}
		if input.Origin == "" {
			// Pre-upgrade completed work keeps its native completion or import clock.
			input.Origin = fmt.Sprintf("legacy-completion:%d", a.completionRevision(parent))
			input.Legacy = true
		}
		if t.DependencyMilestones[id] == "implementation_finished" {
			input.Output = parent.Output
		}
		if len(parent.DependencyInputs) > 0 {
			basis := make([]DependencyInput, 0, len(parent.Dependencies))
			for _, dep := range parent.Dependencies {
				observed := parent.DependencyInputs[dep]
				observed.Output = nil
				basis = append(basis, observed)
			}
			input.Lineage = digestTaskProjection(basis)
		}
		inputs[id] = input
	}
	return inputs
}

func (a *dependencyAudit) edgeReason(t Task, id, role string) string {
	if problem := a.snapshot.proofProblems[id]; problem != "" {
		return "dependency " + id + ": " + problem
	}
	parent, exists := a.snapshot.Tasks[id]
	if exists && parent.Decision != nil {
		return a.decisionEdgeReason(parent, t)
	}
	mode := t.DependencyMilestones[id]
	if parent.State == "cancelled" && (mode == "submitted" || mode == "implementation_finished") {
		return "cancelled dependency supplies no implementation artifact: " + id
	}
	if parent.WaitGate != nil && parent.WaitGate.WithholdSubmission {
		return "dependency submission withheld pending Supervisor decision: " + id
	}
	if !exists || parent.State == "done" || (mode != "submitted" && (role != "implementer" || mode != "implementation_finished")) {
		return a.usableReason(id)
	}
	key := mode + "\x00" + id
	if reason, found := a.checked[key]; found {
		return reason
	}
	if a.checking[key] {
		return "dependency cycle at " + id
	}
	a.checking[key] = true
	var reason string
	if !parent.Submitted || parent.State == "cancelled" || len(parent.Unresolved) > 0 || parent.SubmissionOrigin == "" || (mode == "implementation_finished" && !validOutput(parent.Output)) {
		reason = "dependency has no current evidence-bound implementation: " + id
	} else if mismatch := a.boundReason(parent, "implementer", parent.DependencyInputs); mismatch != "" {
		reason = "dependency " + id + " is stale: " + mismatch
	}
	delete(a.checking, key)
	a.checked[key] = reason
	return reason
}

func (a *dependencyAudit) boundReason(t Task, role string, saved map[string]DependencyInput) string {
	for _, id := range t.Dependencies {
		if reason := a.edgeReason(t, id, role); reason != "" {
			return reason
		}
	}
	current := a.inputs(t)
	for _, id := range t.Dependencies {
		if !coversInput(saved[id], current[id]) {
			return fmt.Sprintf("dependency %s changed since this attempt or submission (replaced or completed after its recorded proof)", id)
		}
	}
	if len(saved) != len(current) {
		return "declared dependency set changed since this attempt or submission"
	}
	return ""
}

// DependencyReasonForRole evaluates one declared edge at the requested phase.
func DependencyReasonForRole(s Snapshot, t Task, id, role string) string {
	a := newDependencyAudit(s)
	if role == "verifier" && contains(a.admissionWaits(t), id) {
		if _, reason := a.verificationPass(id); reason != "" || !contains(t.Dependencies, id) {
			return reason
		}
	}
	if !contains(t.Dependencies, id) {
		return "undeclared dependency: " + id
	}
	return a.edgeReason(t, id, role)
}

// DependencyGateReasons checks the complete set of prerequisites at gate resolution.
// Older manual gates may additionally name a dependency outside the task's graph.
func DependencyGateReasons(s Snapshot, t Task, id, role string) []string {
	id = s.ResolveTaskID(id)
	reasons := DependencyReasonsForRole(s, t, role)
	if !contains(t.Dependencies, id) && !(role == "verifier" && contains(VerificationAdmissionDependencies(s, t), id)) {
		if reason := newDependencyAudit(s).usableReason(id); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	return reasons
}

// DependencyReasonsForRole lists unmet prerequisites for implementation or verification.
func DependencyReasonsForRole(s Snapshot, t Task, role string) []string {
	a := newDependencyAudit(s)
	var reasons []string
	for _, id := range t.Dependencies {
		if reason := a.edgeReason(t, id, role); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	if role == "verifier" {
		for _, id := range a.admissionWaits(t) {
			if _, reason := a.verificationPass(id); reason != "" {
				reasons = appendUnique(reasons, reason)
			}
		}
	}
	return reasons
}

func (a *dependencyAudit) verificationPass(id string) (string, string) {
	p, ok := a.snapshot.Tasks[id]
	if p.WaitGate != nil && p.WaitGate.WithholdSubmission {
		return "", "verification submission withheld pending Supervisor decision: " + id
	}
	if !ok || p.Verification != "passed" || p.VerificationWaived || p.State == "cancelled" || (!p.Submitted && p.State != "done") || len(p.Unresolved) > 0 {
		return "", "verification requires an explicit pass: " + id
	}
	if reason := a.decisionReason(p); reason != "" {
		return "", "verification dependency " + id + ": " + reason
	}
	event := a.latestNative(p, "task.verify", "task.reverify", "task.submit", "task.reopen", "task.rework", "task.verification.skip", "task.cancel")
	if event.Action == "task.verify" {
		return event.OperationID, ""
	}
	if event.OperationID != "" {
		return "", "verification dependency has no current pass: " + id
	}
	// Only the per-task baseline in the actual import receipt can attest this
	// case. The store verifies that receipt before accepting a verifier claim.
	a.loadJournal()
	for _, evt := range a.snapshot.History {
		if evt.Action == "import" && evt.Revision == a.importRevision && p.State == "done" {
			return evt.OperationID, ""
		}
	}
	return "", "verification dependency has no recorded pass: " + id
}

// A release or resource wait ends the claim, not the submitted generation.
// Preserve the consumed admission witnesses when its verifier resumes.
func (a *dependencyAudit) priorVerificationPasses(t Task) Event {
	return a.latestNative(t, "task.claim", "task.resume", "task.verify", "task.submit", "task.admit", "task.reverify", "task.reopen", "task.cancel", "task.rework")
}

// VerificationAdmissionDependencies includes unfinished verification that was
// checkpointed by a previous version before it restored pending waits.
func VerificationAdmissionDependencies(s Snapshot, t Task) []string {
	return newDependencyAudit(s).admissionWaits(t)
}

func (a *dependencyAudit) admissionWaits(t Task) []string {
	ids := t.VerificationDependencies
	if !t.Submitted || t.Claim != nil || t.Verification != "pending" || (len(t.Sessions) == 0 && len(t.RoleSessions["verifier"]) == 0) {
		return ids
	}
	prior := a.priorVerificationPasses(t)
	if (prior.Action != "task.claim" && prior.Action != "task.resume") || len(prior.VerificationPasses) == 0 {
		return ids
	}
	ids = slices.Clone(ids)
	for _, id := range slices.Sorted(maps.Keys(prior.VerificationPasses)) {
		ids = appendUnique(ids, a.snapshot.ResolveTaskID(id))
	}
	return ids
}

// ClaimDependencyProblem reports whether the active worker must checkpoint before
// accepting a new attempt. Ordinary verification of the same upstream output
// preserves the implementation claim and its original inputs.
func ClaimDependencyProblem(s Snapshot, t Task) string {
	if why := SpecificationProblem(s, t); why != "" {
		return why
	}
	if t.Claim == nil {
		return ""
	}
	return newDependencyAudit(s).claimProblem(t)
}

// SubmissionDependencyProblem reports a damaged or stale handoff. A child's
// intact implementation may still need to wait for ordinary parent closure.
func SubmissionDependencyProblem(s Snapshot, t Task) string {
	return newDependencyAudit(s).submissionProblem(t)
}

func (a *dependencyAudit) submissionProblem(t Task) string {
	if !t.Submitted && t.State != "done" {
		return ""
	}
	if t.ReverificationInputs != nil {
		return a.verificationReason(t)
	}
	if !t.Submitted || t.State == "done" || t.Claim != nil || t.Verification == "passed" || t.VerificationWaived {
		return a.decisionReason(t)
	}
	if reason := a.snapshot.proofProblems[t.ID]; reason != "" {
		return reason
	}
	if t.DependencyInputs != nil {
		return a.boundReason(t, "implementer", t.DependencyInputs)
	}
	return a.decisionReason(t)
}

func (a *dependencyAudit) claimProblem(t Task) string {
	if reason := a.snapshot.proofProblems[t.ID]; reason != "" {
		return reason
	}
	if t.Claim.ContractDigest != "" && t.Claim.ContractDigest != AuthoredTaskDigest(t) {
		return "task contract changed during this attempt"
	}
	if t.Claim.OperationID != "" {
		if reason := a.interruptedByHold(t, *t.Claim); reason != "" {
			return reason
		}
		return a.boundReason(t, t.Claim.Role, t.Claim.DependencyInputs)
	}
	// Legacy claims predate witnesses. Use the existing journal clock.
	if hasEarlyEdge(t) {
		return "early dependency requires a new input-bound claim"
	}
	start := a.actorRevision(t, t.Claim.ExecutionKey, "task.claim", "task.resume")
	return a.freshnessReason(t, start)
}

func remapDependencyKeys[V any](keys map[string]V, rename func(string) string) map[string]V {
	if len(keys) == 0 {
		return nil
	}
	result := make(map[string]V, len(keys))
	for key, value := range keys {
		result[rename(key)] = value
	}
	return result
}

func remapWaitIDs(ids []string, rename func(string) string) []string {
	out := append([]string(nil), ids...)
	for i, id := range out {
		out[i] = rename(id)
	}
	return out
}
