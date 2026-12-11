package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

func authoredTaskProjection(t Task) Task {
	// Verification leases are scheduling metadata; changing them does not
	// change the implementation covered by an existing submission.
	var roleResources map[string][]string
	if names := t.RoleResources["implementer"]; len(names) != 0 {
		roleResources = map[string][]string{"implementer": names}
	}
	return Task{
		Specifications: slices.Clone(t.Specifications),
		Action:         actionDefinition(t.Action),
		Decision:       decisionDefinition(t.Decision),
		ID:             t.ID, StageID: t.StageID, Title: t.Title, Scope: t.Scope, Component: t.Component, AgentHarness: t.AgentHarness,
		Steps: t.Steps, AcceptanceCriteria: t.AcceptanceCriteria, Dependencies: t.Dependencies, DependencyMilestones: t.DependencyMilestones,
		Unresolved: t.Unresolved, Policy: t.Policy, RequiredResources: t.RequiredResources,
		RoleResources: roleResources, StepResources: t.StepResources,
	}
}

// AuthoredTaskDigest identifies the acceptance contract covered by a submission.
// An implementation plan can change its wording, order and resource indices
// while retaining the same declared resource requirements.
func AuthoredTaskDigest(t Task) string {
	bindings := t.Specifications
	t = authoredTaskProjection(t)
	var milestones map[string]string
	for id, mode := range t.DependencyMilestones {
		if mode != "done" {
			if milestones == nil {
				milestones = map[string]string{}
			}
			milestones[id] = mode
		}
	}
	base := digestTaskProjection(struct {
		ID, Project, Stage, Title, Scope, Component string
		Criteria, Dependencies, Unresolved, Tags    []string
		Policy                                      *Policy
		RequiredResources                           []string            `json:",omitempty"`
		RoleResources                               map[string][]string `json:",omitempty"`
		StepRequirements                            []string            `json:",omitempty"`
		DependencyMilestones                        map[string]string   `json:",omitempty"`
	}{t.ID, "", t.StageID, t.Title, t.Scope, t.Component, t.AcceptanceCriteria, t.Dependencies, t.Unresolved, t.Tags, t.Policy, t.RequiredResources, t.RoleResources, stepRequirements(t.StepResources), milestones})
	if t.AgentHarness != "" {
		base = digestTaskProjection(struct{ Base, AgentHarness string }{base, t.AgentHarness})
	}
	if t.Decision != nil {
		return digestTaskProjection(struct {
			Base     string
			Decision *Decision
		}{base, t.Decision})
	}
	if t.Action != nil {
		return digestTaskProjection(struct {
			Base   string
			Action *ActionTask
		}{base, t.Action})
	}
	if len(bindings) > 0 {
		return digestTaskProjection(struct {
			Base           string
			Specifications []SpecBinding
		}{base, bindings})
	}
	return base
}

// LegacyAuthoredTaskDigest preserves the original digest for retained provider
// invocations created before steps became an editable implementation plan.
func LegacyAuthoredTaskDigest(t Task) string {
	t = authoredTaskProjection(t)
	return digestTaskProjection(struct {
		ID, Project, Stage, Title, Scope                string
		Steps, Criteria, Dependencies, Unresolved, Tags []string
		Policy                                          *Policy
		RequiredResources                               []string            `json:",omitempty"`
		RoleResources                                   map[string][]string `json:",omitempty"`
		StepResources                                   map[string][]string `json:",omitempty"`
	}{t.ID, t.Project, t.StageID, t.Title, t.Scope, t.Steps, t.AcceptanceCriteria, t.Dependencies, t.Unresolved, t.Tags, t.Policy, t.RequiredResources, t.RoleResources, t.StepResources})
}

func digestTaskProjection(projection any) string {
	data, _ := json.Marshal(projection)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func replacementChangesContract(before, after Task) bool {
	return AuthoredTaskDigest(before) != AuthoredTaskDigest(after) ||
		!slices.Equal(before.RoleResources["verifier"], after.RoleResources["verifier"])
}

// A human Git commit may change authored content without changing workflow
// metadata. Forward decisions must still refer to the retained submission facts.
func submissionFreshness(snapshot Snapshot, receipts []receipt, req Request) error {
	if req.Action == "queue.focus.release" {
		if err := queueFocusReleaseReceipt(snapshot, req, submissionResults(receipts)); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, err)
		}
	}
	task := snapshot.Tasks[snapshot.ResolveTaskID(req.TaskID)]
	if req.WaitGate != nil && req.WaitGate.WithholdSubmission {
		find := submissionResults(receipts)
		a := newDependencyAudit(snapshot)
		e := a.originEvent(task)
		record, ok := find(e.OperationID)
		if task.SubmissionOrigin == "" || e.OperationID != task.SubmissionOrigin || !ok || !attestedTaskResult(snapshot, e, record) ||
			!record.Task.Submitted || !latestSubmissionBaseline(snapshot, task, find).fresh || a.receiptProblem(task, find) != "" {
			return fmt.Errorf("%w: withholding requires the retained submission and its original receipt", ErrInvalid)
		}
	}
	if req.Recovery != nil {
		if err := checkRecoveryReceipts(snapshot, task, req, submissionResults(receipts)); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, err)
		}
	}
	if req.Action == "task.admit" && req.Admission != nil && req.Admission.Handoff != nil {
		if err := checkImportHandoff(snapshot, task, *req.Admission.Handoff, submissionResults(receipts)); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, err)
		}
	}
	if (req.Action == "task.claim" || req.Action == "task.resume") && req.Role == "verifier" {
		find := submissionResults(receipts)
		a := newDependencyAudit(snapshot)
		if err := a.checkVerificationWaitReceipt(task, find); err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, err)
		}
		for _, id := range a.admissionWaits(task) {
			p := snapshot.Tasks[id]
			op, why := a.verificationPass(id)
			if why != "" {
				return fmt.Errorf("%w: %s", ErrInvalid, why)
			}
			r, ok := find(op)
			evt := a.latestNative(p, "task.verify")
			if evt.OperationID != "" {
				if !ok || !attestedTaskResult(snapshot, evt, r) || r.Task.Verification != "passed" || r.Task.SubmissionOrigin != p.SubmissionOrigin {
					return fmt.Errorf("%w: missing passed verdict receipt for %s", ErrInvalid, id)
				}
			} else {
				base, original, present := a.importedBaseline(p, find)
				if !present || base.State != "done" || base.Verification != "passed" || AuthoredTaskDigest(rebaseAuthoredTaskIDs(snapshot, base, original.Revision, find)) != AuthoredTaskDigest(p) {
					return fmt.Errorf("%w: missing original imported pass for %s", ErrInvalid, id)
				}
			}
		}
	}
	if req.Action == "task.output" {
		task := snapshot.Tasks[snapshot.ResolveTaskID(req.TaskID)]
		find := submissionResults(receipts)
		event := newDependencyAudit(snapshot).originEvent(task)
		result, found := find(event.OperationID)
		if !found || !attestedTaskResult(snapshot, event, result) || !result.Task.Submitted || !latestSubmissionBaseline(snapshot, task, find).fresh || (task.SubmissionOrigin != "" && task.SubmissionOrigin != event.OperationID) || snapshot.proofProblems[task.ID] != "" {
			return fmt.Errorf("%w: task.output requires the current native submission receipt and unchanged contract", ErrInvalid)
		}
	}
	if req.Action == "task.admit" || req.Action == "task.reverify" {
		task := snapshot.Tasks[snapshot.ResolveTaskID(req.TaskID)]
		if task.Submitted || (req.Action == "task.reverify" && task.State == "done") {
			if err := newDependencyAudit(snapshot).checkVerificationWaitReceipt(task, submissionResults(receipts)); err != nil {
				return fmt.Errorf("%w: %s", ErrInvalid, err)
			}
			baseline := latestSubmissionBaseline(snapshot, task, submissionResults(receipts))
			if !baseline.fresh || (req.Action == "task.admit" && baseline.action != "import" && baseline.action != "task.admit") {
				return fmt.Errorf("%w: task %s %s", ErrInvalid, task.ID, missingSubmissionBaseline)
			}
			if !task.Submitted && baseline.action != "import" {
				return fmt.Errorf("%w: task %s requires a historical import attestation or a retained submission", ErrInvalid, task.ID)
			}
		}
		return nil
	}
	check := false
	switch req.Action {
	case "task.claim", "task.resume":
		check = req.Role == "verifier"
	case "task.verify", "task.rework", "task.verification.skip", "task.environment", "task.pr", "task.merge", "task.complete":
		check = true
	case "task.review", "stage.review":
		check = req.Outcome == "passed"
	case "stage.environment":
		check = true
	}
	if !check {
		return nil
	}
	find := submissionResults(receipts)
	checkTask := func(task Task) error {
		if reason := authoredSubmissionProblem(snapshot, task, find); reason != "" {
			return fmt.Errorf("%w: task %s %s", ErrInvalid, task.ID, reason)
		}
		return nil
	}
	if req.Action == "stage.review" || req.Action == "stage.environment" {
		for _, task := range snapshot.Tasks {
			if task.StageID == req.StageID && task.State != "done" && task.State != "cancelled" {
				if err := checkTask(task); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if task, exists := snapshot.Tasks[snapshot.ResolveTaskID(req.TaskID)]; exists {
		return checkTask(task)
	}
	return nil
}

func submissionResults(receipts []receipt) func(string) (Result, bool) {
	byID := make(map[string]receipt, len(receipts))
	for _, r := range receipts {
		byID[r.ID] = r
	}
	results := map[string]Result{}
	return func(id string) (Result, bool) {
		if result, ok := results[id]; ok {
			return result, result.OperationID == id
		}
		var result Result
		if r, ok := byID[id]; ok && json.Unmarshal(r.Result, &result) == nil && result.OperationID == id {
			results[id] = result
			return result, true
		}
		results[id] = Result{}
		return Result{}, false
	}
}

type submissionBaseline struct {
	action   string
	fresh    bool
	admitted bool
}

func latestSubmissionBaseline(s Snapshot, task Task, find func(string) (Result, bool)) submissionBaseline {
	for i := len(task.History) - 1; i >= 0; i-- {
		event := task.History[i]
		switch event.Action {
		case "task.submit", "import", "task.admit", "task.reverify", "task.perform":
		default:
			continue
		}
		result, found := find(event.OperationID)
		if !found || result.StoreID != s.StoreID || result.Action != event.Action || result.Revision != event.Revision {
			return submissionBaseline{}
		}
		var authored Task
		admitted := event.Action == "task.submit" || event.Action == "task.reverify" || event.Action == "task.perform"
		if event.Action == "import" {
			authored = result.ImportedSubmissionBaselines[event.TaskID]
		} else if result.Task != nil && result.Task.Submitted {
			authored = *result.Task
			if event.Action == "task.admit" {
				if result.Admission == nil {
					return submissionBaseline{}
				}
				admitted = result.Admission.State == "ready" || result.Admission.State == "waiting"
			}
		}
		if event.TaskID == "" || authored.ID != event.TaskID {
			return submissionBaseline{}
		}
		authored = rebaseAuthoredTaskIDs(s, authored, result.Revision, find)
		return submissionBaseline{action: event.Action, fresh: AuthoredTaskDigest(authored) == AuthoredTaskDigest(task), admitted: admitted}
	}
	return submissionBaseline{}
}

func rebaseAuthoredTaskIDs(s Snapshot, task Task, revision int64, find func(string) (Result, bool)) Task {
	task.Dependencies = append([]string(nil), task.Dependencies...)
	for _, migration := range s.IDMigrations {
		if migration.Revision <= revision || !observedIDMigration(s, migration, find) {
			continue
		}
		if id, ok := migration.Tasks[task.ID]; ok {
			task.ID = id
		}
		rename := func(key string) string {
			if id, ok := migration.Tasks[key]; ok {
				return id
			}
			return key
		}
		task.DependencyMilestones = remapDependencyKeys(task.DependencyMilestones, rename)
		task.Decision = remapDecision(task.Decision, rename)
		task.VerificationDependencies = remapWaitIDs(task.VerificationDependencies, rename)
		task.DependencyInputs = remapDependencyKeys(task.DependencyInputs, rename)
		task.ReverificationInputs = remapDependencyKeys(task.ReverificationInputs, rename)
		for i, dependency := range task.Dependencies {
			if id, ok := migration.Tasks[dependency]; ok {
				task.Dependencies[i] = id
			}
		}
	}
	return task
}

func observedIDMigration(s Snapshot, migration IDMigration, find func(string) (Result, bool)) bool {
	result, ok := find(migration.OperationID)
	if !ok || result.StoreID != s.StoreID || result.Action != "ids.migrate" || result.Revision != migration.Revision {
		return false
	}
	if result.IDMigration != nil {
		return maps.Equal(result.IDMigration.Tasks, migration.Tasks)
	}
	// Older migration receipts identify the committed operation. The matching
	// store journal event ties its legacy alias audit to the same observation.
	for _, event := range s.History {
		if event.OperationID == migration.OperationID && event.Action == result.Action &&
			event.Revision == migration.Revision && event.ExecutionKey == migration.ExecutionKey && event.Reason == migration.Reason {
			return true
		}
	}
	return false
}

const missingSubmissionBaseline = "content changed after submission or its submission baseline is missing; task.update against the current revision and commit, then resubmit and reverify"

func authoredSubmissionProblem(snapshot Snapshot, task Task, find func(string) (Result, bool)) string {
	if !task.Submitted || task.State == "done" || task.State == "cancelled" {
		return ""
	}
	baseline := latestSubmissionBaseline(snapshot, task, find)
	switch {
	case !baseline.fresh:
		return missingSubmissionBaseline
	case !baseline.admitted:
		return "awaits explicit Supervisor task.admit before verification or closure"
	case len(task.Unresolved) > 0:
		return "has unresolved import issues"
	}
	return ""
}

// submissionProblems derives display/dispatch diagnostics from the same immutable
// observation. Historical terminal verdicts stay readable and are not relabeled.
func submissionProblems(snapshot Snapshot, receipts []receipt) map[string][]string {
	return taskSubmissionProblems(snapshot, submissionResults(receipts))
}

func taskSubmissionProblems(snapshot Snapshot, find func(string) (Result, bool)) map[string][]string {
	dependencies := newDependencyAudit(snapshot)
	var problems map[string][]string
	for id, task := range snapshot.Tasks {
		if task.Decision != nil {
			if task.Decision.Selected != "" {
				if reason := dependencies.boundReason(task, "verifier", task.Decision.Inputs); reason != "" {
					if problems == nil {
						problems = map[string][]string{}
					}
					problems[id] = []string{"decision inputs changed: " + reason}
				}
			}
			continue
		}
		if (!task.Submitted && task.State != "done") || task.State == "cancelled" {
			continue
		}
		reason := authoredSubmissionProblem(snapshot, task, find)
		if reason == "" {
			reason = dependencies.submissionProblem(task)
		}
		if reason != "" {
			if problems == nil {
				problems = map[string][]string{}
			}
			problems[id] = []string{reason}
		}
	}
	return problems
}
