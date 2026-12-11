package core

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

func overlay(base Policy, p *Policy) Policy {
	if p == nil {
		return base
	}
	if p.Verification != nil {
		base.Verification = p.Verification
	}
	if p.Environment != nil {
		base.Environment = p.Environment
	}
	if p.Review != nil {
		base.Review = p.Review
	}
	if p.PR != nil {
		base.PR = p.PR
	}
	if p.Merge != nil {
		base.Merge = p.Merge
	}
	return base
}

// EffectivePolicy resolves product, stage, then task overrides. Grouping has no policy.
func EffectivePolicy(s Snapshot, t Task) Policy {
	p := overlay(Policy{Verification: Bool(false), Environment: Bool(false), Review: Bool(false), PR: Bool(false), Merge: Bool(false)}, &s.Policy)
	stage := s.Stages[t.StageID]
	p = overlay(p, stage.Policy)
	return overlay(p, t.Policy)
}
func enabled(v *bool) bool { return v != nil && *v }
func VerificationEnabled(s Snapshot, t Task) bool {
	if t.Action != nil {
		return false
	}
	return enabled(EffectivePolicy(s, t).Verification)
}
func contains(list []string, id string) bool {
	for _, v := range list {
		if v == id {
			return true
		}
	}
	return false
}
func appendUnique(list []string, id string) []string {
	if !contains(list, id) {
		return append(list, id)
	}
	return list
}
func validID(id string) bool {
	return strings.TrimSpace(id) != "" && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "\\/\x00\r\n")
}

// IsSupervisor reports established human or explicitly granted Supervisor authority
// within the requested scope. It does not authenticate the caller.

// Eligibility reports why a task cannot be dispatched for implementation. A ready task
// with no reasons is eligible; stages never imply dependencies.
func Eligibility(s Snapshot, t Task) []string {
	{
		var reasons []string
		if QueuePosition(s, t.ID) == 0 {
			reasons = append(reasons, "task is not in the execution queue")
		}
		if t.Outcome != "" {
			reasons = append(reasons, "task has a terminal outcome")
		}
		if t.Claim != nil {
			reasons = append(reasons, "task is already claimed")
		}
		for _, blocker := range TaskBlockers(s, t) {
			reasons = append(reasons, blocker.Reason)
		}
		return reasons
	}

}
func readyContent(t Task) error {
	if len(t.Unresolved) > 0 {
		return fmt.Errorf("unresolved issues block execution")
	}
	if len(t.Specifications) > 0 {
		if t.Scope != "" || len(t.AcceptanceCriteria) > 0 {
			return fmt.Errorf("specification-bound tasks reference acceptance instead of duplicating scope and criteria")
		}
		return nil
	}
	if t.Decision != nil {
		if strings.TrimSpace(t.Decision.Question) == "" || len(t.Decision.Outcomes) == 0 {
			return fmt.Errorf("ready decision needs a question and outcomes")
		}
		return nil
	}
	if strings.TrimSpace(t.Scope) == "" || len(t.AcceptanceCriteria) == 0 {
		return fmt.Errorf("ready needs scope and acceptance criteria")
	}
	for _, text := range t.AcceptanceCriteria {
		if strings.TrimSpace(text) == "" {
			return fmt.Errorf("acceptance criteria cannot be blank")
		}
	}
	if len(t.Unresolved) > 0 {
		return fmt.Errorf("unresolved import or scope issues block readiness")
	}
	return nil
}
func clearResults(t *Task) {
	t.Action = actionDefinition(t.Action)
	t.ImportedHandoff = nil
	t.Submitted = false
	t.Output, t.DependencyInputs, t.ReverificationInputs = nil, nil, nil
	t.SubmissionOrigin = ""
	t.Verification = ""
	t.VerificationWaived = false
	t.Review = ""
	t.Environment = ""
	t.PR = ""
	t.Merge = ""
	if t.WaitGate == nil {
		t.WaitReason = ""
		t.RetryAt = ""
	}
}
func annotate(t *Task, req Request, at time.Time) {
	for _, e := range req.Evidence {
		e.ExecutionKey = req.ExecutionKey
		e.At = at.UTC().Format(time.RFC3339Nano)
		t.Evidence = append(t.Evidence, e)
	}
}

func transition(s *Snapshot, r Request) error {
	if strings.HasPrefix(r.Action, "assessment.") {
		return transitionAssessment(s, r)
	}
	if r.Outcome != "" && !slices.Contains([]string{"task.verify", "task.review", "task.environment", "task.pr", "task.merge", "task.decide", "task.decide.close", "task.action.check", "stage.review", "stage.environment"}, r.Action) {
		return fmt.Errorf("outcome requires an operation that records that result")
	}
	if r.Task != nil && r.TaskID != "" && r.TaskID != r.Task.ID {
		return fmt.Errorf("task selector disagrees with task payload")
	}
	if r.Action == "policy.set" && (r.TaskID != "" || r.StageID != "" || r.Project != "" || r.SpecID != "") {
		return fmt.Errorf("policy.set changes product policy and accepts no task, stage, project or specification selector")
	}
	if r.AgentHarness != nil && r.Action != "store.configure" {
		return fmt.Errorf("product agent_harness requires store.configure")
	}
	if r.Policy != nil && r.Action != "policy.set" || r.AgentCLIs != nil && r.Action != "policy.set" {
		return fmt.Errorf("product policy and agent_clis require policy.set; stage policy belongs inside stage")
	}
	if r.Stage != nil && r.Action != "stage.create" && r.Action != "stage.update" ||
		r.Task != nil && r.Action != "task.create" && r.Action != "task.update" && r.Action != "task.plan" ||
		r.Snapshot != nil && r.Action != "import" ||
		r.Resource != nil && r.Action != "resource.define" && r.Action != "resource.observe" && r.Action != "resource.delete" && r.Action != "resource.bind" {
		return fmt.Errorf("authored payload requires its matching operation")
	}
	if r.SpecCommit != nil && r.Action != "spec.commit" {
		return fmt.Errorf("spec_commit requires spec.commit")
	}
	if r.Reconciliation != nil && r.Action != "spec.reconcile" || r.Reassessment != nil && r.Action != "spec.reassess" || r.SpecSchedule != nil && r.Action != "spec.schedule" || r.SpecID != "" && !slices.Contains([]string{"spec.reconcile", "spec.reassess", "spec.schedule"}, r.Action) {
		return fmt.Errorf("specification fields require their matching operation")
	}
	if t, ok := s.Tasks[r.TaskID]; ok {
		switch r.Action {
		case "task.claim", "task.resume", "task.submit", "task.verify", "task.complete", "task.reverify":
			if why := SpecificationProblem(*s, t); why != "" {
				return fmt.Errorf("%s", why)
			}
		}
		if err := validateConformance(*s, t, r); err != nil {
			return err
		}
	}
	if r.Metadata != nil && r.Action != "task.note" {
		return fmt.Errorf("metadata edits use task.note")
	}
	if err := queueRequestFields(r); err != nil {
		return err
	}
	if r.QueueFocus != nil && r.Action != "queue.focus.set" && r.Action != "queue.focus.amend" ||
		r.ExpectedFocusID != "" && r.Action != "queue.focus.release" && r.Action != "queue.focus.amend" && r.Action != "task.update" {
		return fmt.Errorf("queue focus fields require their matching focus operation")
	}
	if r.Action == "task.update" && r.ExpectedFocusID != "" {
		f := s.QueueFocus
		if f == nil || f.ActivationOperationID != r.ExpectedFocusID || r.Task == nil || r.Task.Dependencies == nil ||
			len(f.HistoricalDependencies[r.Task.ID]) == 0 || r.ExpectedRevision == nil || r.ExpectedCommit == "" {
			return fmt.Errorf("replacing historical queue dependencies requires the current activation, its task, an explicit dependency list, and observed revision and commit")
		}
	}
	if r.WaitGate != nil && r.WaitGate.WithholdSubmission && r.Action != "task.wait" {
		return fmt.Errorf("a submission may be withheld only by task.wait")
	}
	if r.Recovery != nil && r.Action != "task.submit" {
		return fmt.Errorf("recovery requires task.submit")
	}
	if r.ExpectedClaim == "" && s.Tasks[r.TaskID].Claim != nil {
		switch r.Action {
		case "task.submit", "task.verify", "task.wait", "task.pause", "task.park", "task.release", "task.step", "task.steps":
			return fmt.Errorf("worker outcome requires the exact original expected_claim")
		}
	}
	if r.ExpectedClaim == "" && (r.Action == "task.wait" || r.Action == "task.step" || r.Action == "task.steps") {
		t := s.Tasks[r.TaskID]
		if t.Claim != nil && t.Claim.ExecutionKey == r.ExecutionKey && (hasEarlyEdge(t) || len(t.Claim.VerificationPasses) > 0) {
			return fmt.Errorf("worker handoff requires the original expected_claim")
		}
	}
	if r.ExpectedClaim != "" {
		t := s.Tasks[r.TaskID]
		if t.Claim == nil || t.Claim.OperationID != r.ExpectedClaim || t.Claim.ExecutionKey != r.ExecutionKey && !(r.Action == "task.settle" || r.Action == "task.retire") {
			return fmt.Errorf("request does not match the original expected_claim")
		}
		if r.Action == "task.wait" || r.Action == "task.steps" || r.Action == "task.step" {
			if reason := ClaimDependencyProblem(*s, t); reason != "" {
				return fmt.Errorf("requires a new attempt: %s", reason)
			}
		}
	}
	if r.Output != nil && ((r.Action != "task.submit" && r.Action != "task.output") || !validOutput(r.Output)) {
		return fmt.Errorf("output requires task.submit or task.output and a full git_commit or sha256 object hash")
	}
	for _, e := range r.Evidence {
		if strings.TrimSpace(e.Summary) == "" {
			return fmt.Errorf("evidence requires a nonblank summary")
		}
	}
	if isFocusDecision(*s, r) {
		t := s.Tasks[r.TaskID]
		if !t.Submitted || t.SubmissionOrigin == "" ||
			r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("recording a milestone decision requires its Supervisor, current submission, observed revision and commit, and reason")
		}
		for _, e := range r.Evidence {
			if e.Kind == s.QueueFocus.MilestoneCriterion && strings.TrimSpace(e.Reference) == "" {
				return fmt.Errorf("milestone decision needs referenced evidence")
			}
		}
	}
	if r.StepPlan != nil && (r.Task != nil ||
		(r.Action != "task.steps" && r.Action != "task.submit" && r.Action != "task.wait")) {
		return fmt.Errorf("a step plan is supported for task.steps or an implementation submission or wait")
	}
	if err := guardDependencyDecision(*s, r); err != nil {
		return err
	}
	switch r.Action {
	case "store.skill.update":
		if r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("skill update requires original revision/commit and a reason")
		}
		return nil
	case "spec.commit":
		if r.SpecCommit == nil || r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("spec commit requires the observed content token, revision/commit and a reason")
		}
		return nil
	case "spec.reconcile":
		return applySpecReconciliation(s, r)
	case "spec.reassess":
		return applySpecReassessment(s, r)
	case "spec.schedule":
		return applySpecSchedule(s, r)
	case "task.planned":
		return planSpecification(s, r)
	case "queue.place", "queue.add", "queue.move", "queue.remove", "queue.clear", "queue.policy", "queue.refill":
		return editTaskQueue(s, r)
	case "queue.focus.set", "queue.focus.amend", "queue.focus.release":
		return editQueueFocus(s, r)
	case "task.withdraw":
		return withdrawQuestion(s, r)
	case "task.decide", "task.decide.close":
		return evaluateDecision(s, r)
	case "task.perform", "task.action.check", "task.action.waive":
		return performAction(s, r)
	case "task.rework":
		return authorizeRework(s, r)
	case "resource.define", "resource.observe":
		return editResource(s, r)
	case "resource.delete":
		return deleteResource(s, r)
	case "resource.bind":
		return bindResourceAuthority(s, r)
	case "task.resources":
		return editTaskRoleResources(s, r)
	case "task.steps":
		return editTaskSteps(s, r)
	case "stage.create", "stage.update":
		if r.Stage == nil {
			return fmt.Errorf("stage is required")
		}
		st := *r.Stage
		if r.TaskID != "" || r.StageID != "" && r.StageID != st.ID {
			return fmt.Errorf("stage selector disagrees with stage payload")
		}
		if !validID(st.ID) || strings.TrimSpace(st.Title) == "" {
			return fmt.Errorf("stage needs id and title")
		}
		previous, exists := s.Stages[st.ID]
		if (r.Action == "stage.create" && exists) || (r.Action == "stage.update" && !exists) {
			return fmt.Errorf("stage create/update existence mismatch")
		}
		if st.Review != "" && st.Review != previous.Review || st.Environment != "" && st.Environment != previous.Environment ||
			len(st.ReviewedTasks) > 0 && !slices.Equal(st.ReviewedTasks, previous.ReviewedTasks) ||
			len(st.Evidence) > 0 && digestTaskProjection(st.Evidence) != digestTaskProjection(previous.Evidence) {
			return fmt.Errorf("stage observations use coordinated stage review/environment operations")
		}
		// Authored edits may round-trip existing observations but cannot replace
		// them or erase them by omitting fields from a Stage document.
		st.Review, st.Environment = previous.Review, previous.Environment
		st.ReviewedTasks, st.Evidence = previous.ReviewedTasks, previous.Evidence
		s.Stages[st.ID] = st
		return nil
	case "store.configure":
		if r.AgentHarness == nil || !ValidAgentHarnessName(*r.AgentHarness) {
			return fmt.Errorf("store.configure requires a valid agent_harness, or an empty string to inherit")
		}
		if r.TaskID != "" || r.Project != "" || r.StageID != "" {
			return fmt.Errorf("store.configure selects the product, not a task or grouping")
		}
		s.AgentHarness = *r.AgentHarness
		return nil
	case "policy.set":

		if r.Policy == nil {
			return fmt.Errorf("policy is required")
		}
		s.Policy = overlay(s.Policy, r.Policy)
		if r.AgentCLIs != nil {
			seen := map[string]bool{}
			for _, name := range r.AgentCLIs {
				if strings.TrimSpace(name) == "" || seen[name] {
					return fmt.Errorf("agent_clis must contain distinct nonempty names")
				}
				seen[name] = true
			}
			s.AgentCLIs = append([]string{}, r.AgentCLIs...)
		}
		return nil
	case "ids.migrate":
		return migrateIDs(s, r)
	case "ids.reconcile":
		return reconcileIssuedIDs(s, r)
	case "import":

		if r.Snapshot == nil {
			return fmt.Errorf("snapshot is required")
		}
		if len(s.Tasks) > 0 || len(s.Stages) > 0 {
			return fmt.Errorf("import requires an empty task store")
		}
		imported := *r.Snapshot
		imported.Tasks = make(map[string]Task, len(r.Snapshot.Tasks))
		for id, t := range r.Snapshot.Tasks {
			imported.Tasks[id] = t
		}
		if !supportedSchema(imported.SchemaVersion) {
			return fmt.Errorf("unsupported imported schema")
		}
		for id, t := range imported.Tasks {
			if h := t.ImportedHandoff; h != nil && (h.TaskID != id || !t.Submitted || !sourceHandoffMatches(t, *h)) {
				return fmt.Errorf("invalid source handoff candidate for %s", id)
			}
			if t.Claim != nil || t.SessionID != "" || len(t.Sessions) > 0 || len(t.RoleSessions) > 0 || t.State == "ongoing" {
				return fmt.Errorf("imported live claims/sessions must be converted to inert provenance")
			}
			if t.State == "ready" && len(t.Unresolved) > 0 {
				return fmt.Errorf("unresolved imported tasks must be paused or planning")
			}
			normalizeLegacyWait(&t, r.OperationID+"-"+id)

			t.IDProfile = "imported-v1"
			t.SubmissionOrigin, t.Output, t.DependencyInputs, t.ReverificationInputs = "", nil, nil, nil
			if t.WaitGate != nil && t.WaitGate.WithholdSubmission {
				return fmt.Errorf("a native submission hold requires an admitted submission and Supervisor receipt")
			}
			prepareImportedSubmission(&t)
			imported.Tasks[id] = t
		}
		s.Stages = imported.Stages
		s.Tasks = imported.Tasks
		if imported.QueueFocus != nil {
			if r.ExpectedRevision == nil || r.ExpectedCommit == "" {
				return fmt.Errorf("importing queue focus requires the observed revision and commit")
			}
			if err := activateQueueFocus(s, r, *imported.QueueFocus); err != nil {
				return err
			}
		}
		if err := importTaskQueue(s, imported); err != nil {
			return err
		}
		if len(imported.Resources) > 0 {
			if s.Resources == nil {
				s.Resources = map[string]Resource{}
			}
			for name, resource := range imported.Resources {
				resource.Observation = nil
				if prior, exists := s.Resources[name]; exists {
					prior.Observation = nil
					if !sameSemantic(prior, resource) {
						return fmt.Errorf("imported resource %s conflicts with an existing resource", name)
					}
					continue
				}
				s.Resources[name] = resource
			}
		}
		for id, issued := range imported.IssuedTaskIDs {
			if issued {
				s.IssuedTaskIDs[id] = true
			}
		}
		normalize(s)
		return nil
	case "stage.review", "stage.environment":
		if r.Action == "stage.environment" && r.Outcome != "" && r.Outcome != "passed" {
			return fmt.Errorf("stage environment accepts only an explicit successful observation")
		}
		stage, ok := s.Stages[r.StageID]
		if !ok {
			return fmt.Errorf("unknown stage")
		}

		if len(r.Evidence) == 0 && strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("shared stage closure needs evidence or a reason")
		}
		if r.Action == "stage.review" && r.Outcome != "passed" && r.Outcome != "changes-requested" {
			return fmt.Errorf("review outcome must be passed or changes-requested")
		}
		members := []string{}
		for id, t := range s.Tasks {
			if t.StageID != stage.ID || t.State == "done" || t.State == "cancelled" {
				continue
			}
			if t.Claim != nil {
				return fmt.Errorf("stage member %s is claimed", id)
			}
			if t.WaitGate != nil && (t.WaitGate.Kind != "question" || r.ExpectedRevision == nil || r.ExpectedCommit == "") {
				return fmt.Errorf("stage member %s must have an observed question gate or be unblocked", id)
			}
			if r.Action == "stage.review" && !t.Submitted {
				return fmt.Errorf("stage member %s has not submitted", id)
			}
			members = append(members, id)
		}
		if len(members) == 0 {
			return fmt.Errorf("stage has no current member tasks")
		}
		sort.Strings(members)
		for _, id := range members {
			t := s.Tasks[id]
			if r.Action == "stage.environment" {
				t.Environment = "passed"
			} else if r.Outcome == "passed" {
				t.Review = "passed"
			} else {
				clearResults(&t)
				if t.WaitGate == nil {
					t.State = "ready"
				}
			}
			annotate(&t, r, evaluationTime(*s))
			t.History = append(t.History, Event{OperationID: r.OperationID, Action: r.Action, ExecutionKey: r.ExecutionKey, TaskID: id, StageID: stage.ID, At: evaluationTime(*s).UTC().Format(time.RFC3339Nano), Reason: r.Reason, Evidence: r.Evidence, Revision: s.Revision + 1})
			s.Tasks[id] = t
		}
		if r.Action == "stage.environment" {
			stage.Environment = "passed"
		} else {
			stage.Review = r.Outcome
			stage.ReviewedTasks = members
		}
		stage.Evidence = append(stage.Evidence, r.Evidence...)
		s.Stages[stage.ID] = stage
		return nil
	case "task.plan":
		return editTaskPlan(s, r)
	case "task.create":
		if r.Task == nil {
			return fmt.Errorf("task is required")
		}
		t := *r.Task
		{
			if err := validateWorkflowTask(t); err != nil {
				return err
			}
			if t.ExecutionState != "" || t.Outcome != "" || t.Claim != nil {
				return fmt.Errorf("task.create accepts specification content only")
			}
			if t.SpecificationState == "planned" {
				t.State = "ready"
			}
		}
		if t.Action != nil && (t.Action.Performed || t.Action.AttemptID != "" || t.Action.CheckStatus != "") {
			return fmt.Errorf("new manual actions accept a definition, not performance or check results")
		}
		if t.Decision != nil && (t.Decision.Selected != "" || t.Decision.SelectionID != "" || t.Decision.Inputs != nil) {
			return fmt.Errorf("new decisions accept a definition, not an evaluation")
		}
		if err := validatePlanningAuthoring(t.Planning); err != nil {
			return err
		}
		t.IDProfile = "native-v1"
		if !NativeTaskID(t.ID, s.ProductID) {
			return fmt.Errorf("task ID must contain the product identifier and at least six uppercase hexadecimal digits")
		}
		if s.IssuedTaskIDs[t.ID] {
			return fmt.Errorf("task id was previously issued")
		}
		if _, ok := s.Tasks[t.ID]; ok {
			return fmt.Errorf("task already exists")
		}
		if t.State != "" && t.State != "planning" && t.State != "ready" {
			return fmt.Errorf("new tasks start in planning or ready")
		}
		if t.WaitGate != nil || t.WaitReason != "" || t.RetryAt != "" || t.CurrentStep != 0 || len(t.RequestedResources) != 0 || t.Review != "" || t.Environment != "" || t.PR != "" || t.Merge != "" || t.VerificationWaived {
			return fmt.Errorf("task.create accepts authored content only")
		}
		if t.ImportedHandoff != nil || t.Claim != nil || t.Submitted || t.SubmissionOrigin != "" || t.Output != nil || t.DependencyInputs != nil || t.ReverificationInputs != nil || len(t.Implementers) > 0 || len(t.History) > 0 || len(t.Evidence) > 0 || t.Verification != "" || t.VerificationFailures != 0 || t.SessionID != "" || len(t.Sessions) > 0 || len(t.RoleSessions) > 0 {
			return fmt.Errorf("task.create accepts authored content only; history belongs in import")
		}
		if t.State == "ready" {
			if err := readyContent(t); err != nil {
				return err
			}
		} else {
			t.State = "planning"
		}
		s.Tasks[t.ID] = t
		return nil
	case "task.update":
		if r.Task == nil {
			return fmt.Errorf("task is required")
		}
		old, ok := s.Tasks[r.Task.ID]
		if !ok {
			return fmt.Errorf("unknown task")
		}
		if old.State == "done" || old.State == "cancelled" {
			return fmt.Errorf("reopen terminal tasks before editing")
		}
		t := *r.Task
		if err := requireStepResourceRemap(old, t.Steps, len(t.StepResources) > 0); err != nil {
			return err
		}
		updated := old
		if t.Action != nil && (old.Action == nil || *t.Action != *old.Action) && (t.Action.Performed || t.Action.AttemptID != "" || t.Action.CheckStatus != "") {
			return fmt.Errorf("manual action results use performance/check operations")
		}
		if digestTaskProjection(actionDefinition(old.Action)) != digestTaskProjection(actionDefinition(t.Action)) {
			updated.Action = actionDefinition(t.Action)
		}
		if t.Decision != nil && (old.Decision == nil || t.Decision.Selected != old.Decision.Selected || t.Decision.SelectionID != old.Decision.SelectionID || !equalInputs(t.Decision.Inputs, old.Decision.Inputs)) && (t.Decision.Selected != "" || t.Decision.SelectionID != "" || t.Decision.Inputs != nil) {
			return fmt.Errorf("decision evaluations use task.decide")
		}
		if digestTaskProjection(decisionDefinition(old.Decision)) != digestTaskProjection(decisionDefinition(t.Decision)) {
			updated.Decision = decisionDefinition(t.Decision)
		}
		updated.Project = t.Project
		if old.Claim != nil && old.AgentHarness != t.AgentHarness {
			return fmt.Errorf("cannot change agent_harness while the task is claimed")
		}
		updated.AgentHarness = t.AgentHarness
		if old.Claim != nil && old.Component != t.Component {
			return fmt.Errorf("settle execution before changing its component")
		}
		updated.Component = t.Component
		updated.Tags = append([]string(nil), t.Tags...)
		updated.Title = t.Title
		updated.Specifications = t.Specifications
		updated.WorkKey = old.WorkKey
		updated.Scope = t.Scope
		updated.StageID = t.StageID
		updated.Steps = t.Steps
		updated.RequiredResources = t.RequiredResources
		updated.RoleResources = t.RoleResources
		updated.AdmissionResources = t.AdmissionResources
		updated.VerificationDependencies = t.VerificationDependencies
		updated.StepResources = t.StepResources
		updated.AcceptanceCriteria = t.AcceptanceCriteria
		if !slices.Equal(updated.AcceptanceCriteria, old.AcceptanceCriteria) {
			updated.CheckedCriteria = nil
		}
		updated.Dependencies = t.Dependencies
		updated.DependencyMilestones = t.DependencyMilestones
		if t.Policy != nil {

			updated.Policy = t.Policy
		}
		if len(old.Unresolved) > 0 && len(t.Unresolved) == 0 {
			if strings.TrimSpace(r.Reason) == "" {
				return fmt.Errorf("clearing import issues requires Supervisor authority and an explanation")
			}
		}
		updated.Unresolved = t.Unresolved
		if err := preserveStepLeases(old, updated); err != nil {
			return err
		}
		if old.Submitted && (replacementChangesContract(old, updated) || s.proofProblems[old.ID] != "" || contains(s.TaskProblems[old.ID], missingSubmissionBaseline)) {
			if old.WaitGate != nil && old.WaitGate.Kind == "resource" {
				return fmt.Errorf("resolve the submitted task's wait gate before editing its handoff")
			}
			clearResults(&updated)
			if updated.WaitGate == nil {
				updated.State = "ready"
			}
			updated.Claim = nil
		}
		if updated.State == "ready" {
			if err := readyContent(updated); err != nil {
				return err
			}
		}
		replaceFocusDependencies(s, updated, old, r.ExpectedFocusID != "")
		s.Tasks[updated.ID] = updated
		return nil
	}
	t, ok := s.Tasks[r.TaskID]
	if !ok {
		return fmt.Errorf("unknown task %q", r.TaskID)
	}
	if t.Outcome != "" && r.Action != "task.note" && r.Action != "task.tag" && r.Action != "task.reopen" &&
		!(t.Outcome == "done" && (r.Action == "task.reverify" || r.Action == "task.output")) &&
		!((r.Action == "task.release" || r.Action == "task.settle" || r.Action == "task.retire") && t.Claim != nil) {
		return fmt.Errorf("terminal task requires an explicit reopen before mutation")
	}
	if (t.State == "done" || t.State == "cancelled") && r.Action != "task.note" && r.Action != "task.tag" && r.Action != "task.reopen" && r.Action != "task.reverify" && !(r.Action == "task.output" && t.State == "done") {
		return fmt.Errorf("terminal task requires an explicit reopen before mutation")
	}

	owns := t.Claim != nil && t.Claim.ExecutionKey == r.ExecutionKey
	if t.Claim != nil && (t.Claim.Retired || t.Claim.Yielded) && r.Action != "task.note" && r.Action != "task.tag" && r.Action != "task.settle" && r.Action != "task.retire" && r.Action != "task.cancel" && r.Action != "task.defer" {
		return fmt.Errorf("execution attempt is retired; settle custody before another operation")
	}
	if r.StepPlan != nil {
		if !owns || t.Claim.Role != "implementer" {
			return fmt.Errorf("a plan attached to an outcome requires the current implementation claim")
		}
		updated, err := replaceStepPlan(t, r)
		if err != nil {
			return err
		}
		t = updated
	}
	switch r.Action {
	case "task.retire", "task.settle":
		if t.Claim == nil || r.ExpectedClaim == "" || r.ExpectedClaim != t.Claim.OperationID {
			return fmt.Errorf("attempt retirement and settlement require the exact current claim")
		}
		if r.Action == "task.retire" {
			claim := *t.Claim
			claim.Retired = true
			t.Claim = &claim
		} else {
			t.Claim = nil
			switch {
			case t.Outcome != "":
				t.State = t.Outcome
			case t.WaitGate != nil:
				t.State = "waiting"
			case t.SpecificationState == "planned":
				t.State = "ready"
			default:
				t.State = "planning"
			}
		}
	case "task.output":
		if t.SubmissionOrigin == "" {
			t.SubmissionOrigin = newDependencyAudit(*s).latestNative(t, "task.submit").OperationID
		}
		if r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || len(r.Evidence) == 0 || r.Output == nil || !t.Submitted || t.SubmissionOrigin == "" {
			return fmt.Errorf("task.output requires a Supervisor, original observation tokens, reason, evidence, an immutable reference and a retained native submission")
		}
		if t.Output != nil && !sameOutput(t.Output, r.Output) {
			return fmt.Errorf("the submitted output is already bound; resubmit replacement content")
		}
		t.Output = r.Output
		if t.DependencyInputs == nil {
			t.DependencyInputs = newDependencyAudit(*s).inputs(t)
		}
	case "task.reverify":
		if err := reverify(*s, &t, r, true); err != nil {
			return err
		}
	case "task.admit":
		if err := admitImportedTask(*s, &t, r, true); err != nil {
			return err
		}
	case "task.claim", "task.resume":
		if reason := QueueFocusReason(*s, t); reason != "" {
			return fmt.Errorf("%s", reason)
		}
		if s.Queue != nil && QueuePosition(*s, t.ID) == 0 {
			return fmt.Errorf("task %s is not in the execution queue", t.ID)
		}
		if t.WaitGate != nil || r.GateID != "" {
			resolvedID := r.GateID
			if err := resolveResource(*s, &t, r, true); err != nil {
				return err
			}
			{
				t.Blockers = slices.DeleteFunc(slices.Clone(t.Blockers), func(b Blocker) bool { return b.ID == resolvedID })
			}
		}
		if len(TaskBlockers(*s, t)) > 0 {
			return fmt.Errorf("task has unresolved prerequisites")
		}
		if t.Claim != nil {
			return fmt.Errorf("task is already claimed")
		}
		role := r.Role
		if role == "" {
			role = "implementer"
		}
		if role != "implementer" && role != "verifier" {
			return fmt.Errorf("claim role must be implementer or verifier")
		}
		session := r.SessionID
		if s.legacySessionRole != "" {
			rememberTaskSession(&t, s.legacySessionRole, r.ExecutionKey, t.Sessions[r.ExecutionKey])
		}
		if r.Action == "task.resume" {
			previous := RetainedTaskSession(t, r.ExecutionKey, role)
			if previous == "" || (session != "" && session != previous) {
				return fmt.Errorf("resume needs the actor's retained session; use a fresh claim for a replacement")
			}
			session = previous
		}
		if retiredSession(*s, session) {
			return fmt.Errorf("session was retired by an ID migration; use an explicitly new session")
		}
		if strings.TrimSpace(session) == "" {
			return fmt.Errorf("claim needs a session_id")
		}
		// Timed waits apply to implementation resumption and verification dispatch,
		// including explicit claims that would otherwise bypass a verifier's wait.
		if t.RetryAt != "" && (r.Action == "task.resume" || role == "verifier") {
			when, err := time.Parse(time.RFC3339Nano, t.RetryAt)
			if err != nil {
				return fmt.Errorf("retry_at must be RFC3339")
			}
			if evaluationTime(*s).Before(when) {
				return fmt.Errorf("retry is not due")
			}
		}
		if resource := UnavailableResource(*s, t); resource != "" {
			if reason := ResourceAvailability(*s, resource, evaluationTime(*s)); reason != "" {
				return fmt.Errorf("%s", reason)
			}
			return fmt.Errorf("resource %s is already held", resource)
		}
		if role == "verifier" {
			if !t.Submitted || (t.State != "ready" && t.State != "waiting" && t.State != "paused") || t.Verification != "pending" {
				return fmt.Errorf("task has no pending verification")
			}
			if !VerificationEnabled(*s, t) {
				return fmt.Errorf("verification is unavailable or disabled")
			}
		} else {
			if t.Submitted {
				return fmt.Errorf("submitted task cannot be claimed for implementation")
			}
			if r.Action == "task.resume" {
				if t.State != "ready" && t.State != "paused" && t.State != "waiting" {
					return fmt.Errorf("resume requires ready work or a legacy pause")
				}
				t.State = "ready"
			}
			if reasons := Eligibility(*s, t); len(reasons) > 0 {
				return fmt.Errorf("not eligible: %s", strings.Join(reasons, "; "))
			}
			if err := readyContent(t); err != nil {
				return err
			}
			clearResults(&t)
			t.Implementers = appendUnique(t.Implementers, r.ExecutionKey)
		}
		t.Claim = &Claim{ExecutionKey: r.ExecutionKey, Role: role, SessionID: session, OperationID: r.OperationID, ContractDigest: AuthoredTaskDigest(t), DependencyInputs: newDependencyAudit(*s).inputs(t)}
		{
			t.Claim.ResourcesBound = true
			t.Claim.Resources = append([]string{}, TaskResources(t)...)
		}
		if role == "verifier" {
			a := newDependencyAudit(*s)
			for _, id := range a.admissionWaits(s.Tasks[t.ID]) {
				pass, reason := a.verificationPass(id)
				if reason != "" {
					return fmt.Errorf("%s", reason)
				}
				if t.Claim.VerificationPasses == nil {
					t.Claim.VerificationPasses = map[string]string{}
				}
				t.Claim.VerificationPasses[id] = pass
			}
			t.VerificationDependencies = nil
		}
		t.SessionID = session
		if t.Sessions == nil {
			t.Sessions = map[string]string{}
		}
		t.Sessions[r.ExecutionKey] = session
		rememberTaskSession(&t, role, r.ExecutionKey, session)
		t.State = "ongoing"
		t.WaitReason = ""
		t.RetryAt = ""
	case "task.park", "task.wait", "task.pause", "task.release":
		if err := requestWait(*s, &t, r, owns, true); err != nil {
			return err
		}
	case "task.answer", "task.unpark", "task.resolve":
		if err := resolveWait(*s, &t, r, true); err != nil {
			return err
		}
	case "task.normalize":
		if t.WaitGate != nil || (t.State != "paused" && t.State != "waiting") {
			return fmt.Errorf("normalize requires a Supervisor and a legacy pause or wait")
		}
		normalizeLegacyWait(&t, r.OperationID)
	case "task.step":
		if !owns || t.Claim.Role != "implementer" || r.Step == nil || *r.Step != t.CurrentStep+1 || *r.Step >= len(t.Steps) {
			return fmt.Errorf("the implementation claimant can advance one step at a time")
		}
		previous := TaskResources(t)
		t.CurrentStep = *r.Step
		t.RequestedResources = nil
		for _, resource := range TaskResources(t) {
			if !contains(previous, resource) {
				// Yield before the first instruction needing a new external lease.
				t.Claim = nil
				t.State = "waiting"
				t.WaitGate = &WaitGate{ID: r.OperationID, Kind: "resource", Value: resource}
				break
			}
		}
	case "task.submit":
		if r.Recovery != nil {
			if err := validateRecovery(*s, t, r); err != nil {
				return err
			}
			t.WaitGate, t.WaitReason, t.RetryAt = nil, "", ""
		} else if !owns || t.Claim.Role != "implementer" || t.State != "ongoing" {
			return fmt.Errorf("submit requires the implementation claimant")
		}
		if len(r.Evidence) == 0 {
			return fmt.Errorf("submission needs evidence")
		}
		t.Submitted = true
		t.SubmissionOrigin, t.Output = r.OperationID, r.Output
		t.DependencyInputs = newDependencyAudit(*s).inputs(t)
		t.ReverificationInputs = nil
		t.RequestedResources = nil
		t.State = "ready"
		t.Claim = nil
		if VerificationEnabled(*s, t) {
			t.Verification = "pending"
		} else if enabled(EffectivePolicy(*s, t).Verification) {
			t.Verification = "unavailable"
		} else {
			t.Verification = "skipped"
		}
	case "task.verify":
		if !owns || t.Claim.Role != "verifier" || !t.Submitted {
			return fmt.Errorf("verify requires the verification claimant")
		}
		if r.Outcome != "passed" && r.Outcome != "failed" {
			return fmt.Errorf("verification outcome must be passed or failed")
		}
		if len(r.Evidence) == 0 {
			return fmt.Errorf("verification needs evidence")
		}
		t.Verification = r.Outcome
		if r.Outcome == "passed" {
			t.DependencyInputs = t.Claim.DependencyInputs
		}
		t.ReverificationInputs = nil
		t.Claim = nil
		t.RequestedResources = nil
		t.State = "ready"
		if r.Outcome == "failed" {
			t.ImportedHandoff = nil
			t.Submitted = false
			t.SubmissionOrigin, t.Output, t.DependencyInputs = "", nil, nil
			t.CurrentStep = 0
			incrementCorrectionCount(&t)
			if t.VerificationFailures >= 3 {
				t.State = "waiting"
				t.WaitGate = &WaitGate{
					ID: r.OperationID, Kind: "question",
					Value: fmt.Sprintf("Completion has been invalidated %d times. Does the Supervisor authorize another implementation attempt after reviewing the recorded findings?", t.VerificationFailures),
				}
			}
		}
	case "task.verification.skip":
		if strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("verification skip needs Supervisor authority and a reason")
		}
		if !t.Submitted {
			return fmt.Errorf("no submission to skip verification for")
		}
		if t.Claim != nil {
			return fmt.Errorf("release active claim before skipping verification")
		}
		if err := evidenceDuringWait(t, r); err != nil {
			return err
		}
		t.Verification = "skipped"
		t.VerificationWaived = true
		if t.WaitGate == nil {
			t.State = "ready"
		}
	case "task.review", "task.environment", "task.pr", "task.merge":

		if !t.Submitted || t.Claim != nil {
			return fmt.Errorf("closure step requires unclaimed submitted work")
		}
		if err := evidenceDuringWait(t, r); err != nil {
			return err
		}
		if len(r.Evidence) == 0 && strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("closure step needs evidence or a reason")
		}
		switch r.Action {
		case "task.review":
			if r.Outcome == "changes-requested" {
				clearResults(&t)
				if t.WaitGate == nil {
					t.State = "ready"
				}
			} else if r.Outcome == "passed" {
				t.Review = "passed"
			} else {
				return fmt.Errorf("review outcome must be passed or changes-requested")
			}
		case "task.environment":
			if r.Outcome != "" && r.Outcome != "passed" && r.Outcome != "cleared" {
				return fmt.Errorf("environment outcome must be passed or cleared")
			}
			if r.Outcome == "cleared" {
				t.Environment = ""
			} else {
				t.Environment = "passed"
			}
		case "task.pr":
			if r.Outcome != "" && r.Outcome != "passed" {
				return fmt.Errorf("PR outcome must be passed")
			}
			t.PR = "passed"
		case "task.merge":
			if r.Outcome != "" && r.Outcome != "passed" {
				return fmt.Errorf("merge outcome must be passed")
			}
			t.Merge = "passed"
		}
	case "task.complete":
		if reasons := CompletionReasons(*s, t); len(reasons) > 0 {
			return fmt.Errorf("%s", strings.Join(reasons, "; "))
		}
		t.State = "done"
	case "task.cancel":

		if strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("cancellation needs a reason")
		}
		if t.State == "done" || t.State == "cancelled" {
			return fmt.Errorf("task is already terminal")
		}
		t.State = "cancelled"
		if t.Claim != nil {
			t.Outcome = "cancelled"
			t.State = "ongoing"
		} else {
			t.Claim = nil
		}
		t.WaitGate = nil
		t.WaitReason = ""
		t.RetryAt = ""
	case "task.reopen":
		if t.Claim != nil {
			return fmt.Errorf("settle the retired attempt before reopening")
		}
		if strings.TrimSpace(r.Reason) == "" {
			return fmt.Errorf("reopen needs Supervisor authority and reason")
		}
		if t.State != "done" && t.State != "cancelled" {
			return fmt.Errorf("reopen requires a terminal task")
		}
		clearResults(&t)
		t.State = "planning"
		{
			t.Outcome = ""
			if t.SpecificationState == "planned" {
				t.State = "ready"
			}
		}
		t.Claim = nil
		t.CurrentStep = 0
		t.RequestedResources = nil
	case "task.tag":
		if err := editTaskTags(&t, r.Tags); err != nil {
			return err
		}
	case "task.note":
		if strings.TrimSpace(r.Reason) == "" && len(r.Evidence) == 0 && r.Metadata == nil {
			return fmt.Errorf("note needs a reason or evidence")
		}
		if err := editTaskMetadata(*s, &t, r); err != nil {
			return err
		}
	case "task.defer":

		clearResults(&t)
		t.State = "planning"
		{
			t.SpecificationState = "planning"
			if t.Claim != nil {
				claim := *t.Claim
				claim.Retired = true
				t.Claim = &claim
				t.State = "ongoing"
			}
		}
	default:
		return fmt.Errorf("unknown action %q", r.Action)
	}
	annotate(&t, r, evaluationTime(*s))
	s.Tasks[t.ID] = t
	return nil
}

// Reconcile derived verification availability after configuration changes without
// pretending that an unavailable verifier passed or dropping an explicit waiver.
func reconcileVerification(s *Snapshot) {
	for id, t := range s.Tasks {
		if !t.Submitted || t.State == "done" || t.State == "cancelled" || t.Claim != nil {
			continue
		}
		if t.Verification == "passed" || t.Verification == "failed" || t.VerificationWaived {
			continue
		}
		if VerificationEnabled(*s, t) {
			t.Verification = "pending"
		} else if enabled(EffectivePolicy(*s, t).Verification) {
			t.Verification = "unavailable"
		} else {
			t.Verification = "skipped"
		}
		s.Tasks[id] = t
	}
}
func normalize(s *Snapshot) {
	if s.Stages == nil {
		s.Stages = map[string]Stage{}
	}
	if s.Tasks == nil {
		s.Tasks = map[string]Task{}
	}
}

// ValidateSnapshot checks persisted format and graph integrity. Explicitly unresolved imported
// records may retain missing/cyclic dependencies while quarantined; they cannot be dispatched.
func ValidateSnapshot(s Snapshot) error {
	if !ValidAgentHarnessName(s.AgentHarness) {
		return fmt.Errorf("invalid product agent_harness")
	}
	if err := validateSpecifications(s); err != nil {
		return err
	}
	if !supportedSchema(s.SchemaVersion) {
		return fmt.Errorf("unsupported schema version %d", s.SchemaVersion)
	}
	if err := validateTaskQueue(s); err != nil {
		return err
	}
	if err := validateQueueFocus(s); err != nil {
		return err
	}
	if err := validateResourceCatalog(s.Resources); err != nil {
		return err
	}

	if !ValidProductID(s.ProductID) {
		return fmt.Errorf("invalid product ID")
	}
	if !validID(s.StoreID) || s.Revision < 0 {
		return fmt.Errorf("invalid store identity/revision")
	}
	for id, st := range s.Stages {
		if id != st.ID || !validID(id) || strings.TrimSpace(st.Title) == "" {
			return fmt.Errorf("invalid stage %q", id)
		}
	}
	for id, t := range s.Tasks {
		if id != t.ID || !validID(id) || strings.TrimSpace(t.Title) == "" {
			return fmt.Errorf("invalid task %q", id)
		}
		{
			if err := validateWorkflowTask(t); err != nil {
				return err
			}
		}
		if err := validateDecision(s, t); err != nil {
			return err
		}
		if err := validateActionTask(t); err != nil {
			return fmt.Errorf("task %s: %w", id, err)
		}
		if !validIDProfile(t.IDProfile) || (t.IDProfile == "native-v1" && !NativeTaskID(id, s.ProductID)) {
			return fmt.Errorf("invalid task ID profile %q", id)
		}
		if !validGrouping(t.Project) {
			return fmt.Errorf("invalid task grouping for %s", id)
		}
		if !ValidComponent(t.Component) {
			return fmt.Errorf("invalid task component for %s", id)
		}
		if t.StageID != "" {
			_, ok := s.Stages[t.StageID]
			if !ok {
				return fmt.Errorf("invalid stage for %s", id)
			}
		}
		if !contains([]string{"planning", "ready", "ongoing", "waiting", "paused", "done", "cancelled"}, t.State) {
			return fmt.Errorf("invalid task state for %s", id)
		}
		if t.VerificationFailures < 0 {
			return fmt.Errorf("task %s has a negative verification failure count", id)
		}
		if err := validateTaskResources(t); err != nil {
			return fmt.Errorf("task %s: %w", id, err)
		}
		if err := validateRoleSessions(t.RoleSessions); err != nil {
			return fmt.Errorf("task %s: %w", id, err)
		}
		if err := validateResourceSpelling(t, s.Resources); err != nil {
			return fmt.Errorf("task %s: %w", id, err)
		}
		if t.WaitGate != nil {
			if t.State != "waiting" && !(s.SchemaVersion >= SchemaVersion && t.Claim != nil) {
				return fmt.Errorf("task %s has a gate outside waiting", id)
			}
			if err := validateGate(s, *t.WaitGate); err != nil {
				return fmt.Errorf("task %s: %w", id, err)
			}
		}
		{
			for _, blocker := range t.Blockers {
				if blocker.Kind == "question" || blocker.Kind == "resource" {
					if err := validateGate(s, *blockerGate(blocker)); err != nil {
						return fmt.Errorf("task %s blocker %s: %w", id, blocker.ID, err)
					}
				}
			}
		}

		if t.Claim != nil {
			if t.State != "ongoing" || t.Claim.SessionID == "" || (t.Claim.Role != "implementer" && t.Claim.Role != "verifier") {
				return fmt.Errorf("invalid claim for %s", id)
			}
			for _, name := range ClaimResources(t) {
				if resourceCapacityFull(s, t, name) {
					return fmt.Errorf("resource %s claimed above its capacity", name)
				}
			}
		} else if t.State == "ongoing" {
			return fmt.Errorf("ongoing task %s needs a claim", id)
		}
		seen := map[string]bool{}
		for parent, mode := range t.DependencyMilestones {
			if !contains(t.Dependencies, parent) || (mode != "done" && mode != "implementation_finished" && mode != "submitted") {
				return fmt.Errorf("task %s: invalid milestone %q for dependency %q", id, mode, parent)
			}
		}
		if t.Output != nil && (!validOutput(t.Output) || t.SubmissionOrigin == "") {
			return fmt.Errorf("task %s: output needs an immutable reference and submission origin", id)
		}
		waitSeen := map[string]bool{}
		for _, dep := range t.VerificationDependencies {
			_, ok := s.Tasks[dep]
			if dep == "" || waitSeen[dep] || ((!ok || dep == id) && len(t.Unresolved) == 0) {
				return fmt.Errorf("invalid verification dependency %q in %s", dep, id)
			}
			waitSeen[dep] = true
		}
		for _, dep := range t.Dependencies {
			if seen[dep] {
				return fmt.Errorf("duplicate dependency in %s", id)
			}
			seen[dep] = true
			if _, ok := s.Tasks[dep]; !ok && len(t.Unresolved) == 0 {
				return fmt.Errorf("unknown dependency %s in %s", dep, id)
			}
		}
	}
	if err := validateIDLedger(s); err != nil {
		return err
	}
	marks := map[string]int{}
	var visit func(string, []string) error
	visit = func(id string, path []string) error {
		if marks[id] == 2 {
			return nil
		}
		if marks[id] == 1 {
			start := 0
			for i, p := range path {
				if p == id {
					start = i
					break
				}
			}
			for _, member := range path[start:] {
				if len(s.Tasks[member].Unresolved) == 0 {
					return fmt.Errorf("cyclic dependency involving %s", id)
				}
			}
			return nil
		}
		marks[id] = 1
		t, ok := s.Tasks[id]
		if !ok {
			marks[id] = 2
			return nil
		}
		for _, dep := range t.Dependencies {
			if err := visit(dep, append(path, id)); err != nil {
				return err
			}
		}
		marks[id] = 2
		return nil
	}
	ids := make([]string, 0, len(s.Tasks))
	for id := range s.Tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := visit(id, nil); err != nil {
			return err
		}
	}
	return nil
}
