package core

type policyRequirement struct {
	action   string
	pending  bool
	reason   string
	question string
}

func policyRequirements(s Snapshot, t Task) []policyRequirement {
	p := EffectivePolicy(s, t)
	return []policyRequirement{
		{"task.review", enabled(p.Review) && t.Review != "passed", "review is pending", "Does the submitted work pass review?"},
		{"task.environment", enabled(p.Environment) && t.Environment != "passed", "environment preparation is pending", "Is the required environment prepared?"},
		{"task.pr", enabled(p.PR) && t.PR != "passed", "PR is pending", "Has the required pull request been prepared?"},
		{"task.merge", enabled(p.Merge) && t.Merge != "passed", "merge is pending", "Has the required merge completed?"},
	}
}

// NextPolicyQuestion identifies the next human handoff once automated
// verification has finished. An answer to the question carries no verdict.
func NextPolicyQuestion(s Snapshot, t Task) (action, question string) {
	if !t.Submitted || t.Claim != nil || (VerificationEnabled(s, t) && t.Verification == "pending") {
		return "", ""
	}
	for _, requirement := range policyRequirements(s, t) {
		if requirement.pending {
			return requirement.action, requirement.question
		}
	}
	return "", ""
}

// A policy decision can supply evidence during a question handoff. The
// respondent separately answers that handoff, which may concern another fact.
func evidenceDuringWait(t Task, r Request) error {
	if t.WaitGate != nil || r.GateID != "" {
		return checkCurrentGate(t, r, "question")
	}
	return nil
}

// CompletionReasons reports structural and policy blockers from one observation.
// It does not grant actor authority; Apply rechecks against committed state.
func CompletionReasons(s Snapshot, t Task) []string {
	var reasons []string
	if t.Action != nil && t.Action.Check != "" && t.Action.CheckStatus != "passed" && t.Action.CheckStatus != "waived" {
		reasons = append(reasons, "the manual action's named check is pending or failed")
	}
	if !t.Submitted || t.Claim != nil || t.WaitGate != nil || (t.State != "ready" && t.State != "waiting") {
		reasons = append(reasons, "complete requires unclaimed submitted work")
	}
	reasons = append(reasons, s.TaskProblems[t.ID]...)
	if len(t.Dependencies) > 0 {
		if reason := newDependencyAudit(s).decisionReason(t); reason != "" {
			reasons = appendUnique(reasons, reason)
		}
	}
	if VerificationEnabled(s, t) && t.Verification != "passed" && t.Verification != "skipped" {
		reasons = append(reasons, "verification is pending or failed")
	}
	for _, requirement := range policyRequirements(s, t) {
		if requirement.pending {
			reasons = append(reasons, requirement.reason)
		}
	}
	return reasons
}
