package core

// CompletionReasons reports structural and policy blockers from one observation.
// It does not grant actor authority; Apply rechecks against committed state.
func CompletionReasons(s Snapshot, t Task) []string {
	var reasons []string
	if !t.Submitted || t.Claim != nil || t.State != "waiting" {
		reasons = append(reasons, "complete requires unclaimed submitted work")
	}
	reasons = append(reasons, s.TaskProblems[t.ID]...)
	policy := EffectivePolicy(s, t)
	if VerificationEnabled(s, t) && t.Verification != "passed" && t.Verification != "skipped" {
		reasons = append(reasons, "verification is pending or failed")
	}
	if enabled(policy.Review) && t.Review != "passed" {
		reasons = append(reasons, "review is pending")
	}
	if enabled(policy.Environment) && t.Environment != "passed" {
		reasons = append(reasons, "environment preparation is pending")
	}
	if enabled(policy.PR) && t.PR != "passed" {
		reasons = append(reasons, "PR is pending")
	}
	if enabled(policy.Merge) && t.Merge != "passed" {
		reasons = append(reasons, "merge is pending")
	}
	return reasons
}
