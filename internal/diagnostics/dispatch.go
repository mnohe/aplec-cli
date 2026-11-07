package diagnostics

import (
	"aplec/internal/core"
	"aplec/internal/runner"
	"path/filepath"
	"sort"
	"time"
)

func inspectDispatch(r *Result, st inspected, c *runner.Config, now time.Time) {
	ids := make([]string, 0, len(st.snap.Tasks))
	for id := range st.snap.Tasks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		t := st.snap.Tasks[id]
		for _, role := range []string{"implementer", "verifier"} {
			commands := scopeCommands(c, st.path, t.ProjectID, role)
			if len(commands) == 0 {
				commands = []runner.Command{{Role: role}}
			}
			for _, cmd := range commands {
				d := Dispatch{StorePath: st.path, StoreID: st.snap.StoreID, ProjectID: t.ProjectID, TaskID: id, State: t.State, Command: cmd.Name, ActorID: cmd.ActorID, Role: role, Reasons: []string{}, ClosureGates: closureGates(st.snap, t), RetryAt: t.RetryAt, WaitReason: t.WaitReason, Capacity: "unknown: worker capacity, directory locks and monitor ownership were not acquired or tested"}
				d.Action, d.Reasons = dispatchDecision(st, t, cmd, now)
				if cmd.Name == "" {
					d.Reasons = append(d.Reasons, "no configured command for this project and role")
				}
				d.Eligible = len(d.Reasons) == 0 && d.Action != ""
				r.Dispatch = append(r.Dispatch, d)
			}
		}
	}
}
func dispatchDecision(st inspected, t core.Task, cmd runner.Command, now time.Time) (string, []string) {
	role := commandRole(cmd)
	var reasons []string
	action := ""
	if t.Claim != nil {
		// The only claimed task the monitor can dispatch is an explicitly resumed,
		// stopped retained phase. A retained process never manufactures permission.
		s, ok := st.sessions[t.Claim.SessionID]
		approved := false
		if ok && (s.Status == "exited" || s.Status == "recovered") && t.Claim.ActorID == cmd.ActorID && t.Claim.Role == role {
			for i := len(t.History) - 1; i >= 0; i-- {
				e := t.History[i]
				if e.Action == "task.claim" || e.Action == "task.resume" {
					approved = e.Revision > s.ClaimRevision && e.ActorID == s.ActorID
					break
				}
			}
		}
		if approved {
			action = "adopt"
		} else {
			reasons = append(reasons, "task is already claimed; no matching explicitly resumed stopped session")
		}
	} else if role == "verifier" {
		if !t.Submitted || t.State != "waiting" || t.Verification != "pending" {
			reasons = append(reasons, "monitor requires unclaimed waiting submission with pending verification")
		}
		if !core.VerificationEnabled(st.snap, t) {
			reasons = append(reasons, "independent verification is unavailable or disabled")
		}
		if retry := retryReason(t.RetryAt, now); retry != "" {
			reasons = append(reasons, retry)
		}
		if len(reasons) == 0 {
			action = "task.claim"
		}
	} else {
		reasons = core.Eligibility(st.snap, t)
		if len(reasons) == 0 {
			action = "task.claim"
		} else if !t.Submitted && t.State == "waiting" && t.RetryAt != "" {
			if retry := retryReason(t.RetryAt, now); retry != "" {
				reasons = append(reasons, retry)
			} else {
				candidate := t
				candidate.State = "ready"
				reasons = core.Eligibility(st.snap, candidate)
				if len(reasons) == 0 {
					action = "task.resume"
				}
			}
		}
	}
	if reasons == nil {
		reasons = []string{}
	}
	reasons = append(reasons, st.snap.TaskProblems[t.ID]...)
	if cmd.ActorID != "" {
		if _, ok := st.snap.Actors[cmd.ActorID]; !ok {
			reasons = append(reasons, "command actor is not registered")
		}
		if role == "verifier" && includes(t.Implementers, cmd.ActorID) && !verificationWaiver(st.snap, t, cmd.ActorID) {
			reasons = append(reasons, "implementer cannot verify the same task without an explicit same-task Supervisor waiver")
		}
		if action == "task.resume" && !includes(t.Implementers, cmd.ActorID) && !core.IsSupervisor(st.snap, cmd.ActorID, t.ProjectID, t.ID) {
			reasons = append(reasons, "resumption requires recorded implementer or scoped Supervisor authority")
		}
		// Continuation identity and path binding are prerequisites independent of
		// scheduling eligibility; labels and newest-file timestamps cannot select it.
		sid := t.Sessions[cmd.ActorID]
		if t.Claim != nil && t.Claim.ActorID == cmd.ActorID && t.Claim.Role == role {
			sid = t.Claim.SessionID
		}
		if sid != "" {
			s, ok := st.sessions[sid]
			if !ok {
				reasons = append(reasons, "retained continuation session is missing or invalid")
			} else if s.TaskID != t.ID || s.ProjectID != t.ProjectID || s.ActorID != cmd.ActorID {
				reasons = append(reasons, "retained continuation identity does not match command and task")
			} else if s.Role == role {
				if filepath.Clean(s.Directory) != filepath.Clean(cmd.Directory) || filepath.Clean(s.Executable) != filepath.Clean(cmd.Executable) {
					reasons = append(reasons, "retained continuation executable or directory differs from configured binding")
				}
				if s.Status == "running" || s.Status == "starting" || s.Status == "uncertain" {
					reasons = append(reasons, "retained worker is running or ownership is uncertain; monitor reconciliation is required")
				}
			}
		}
	}
	return action, reasons
}
func retryReason(at string, now time.Time) string {
	if at == "" {
		return ""
	}
	when, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return "retry_at is invalid; expected RFC3339"
	}
	if now.Before(when) {
		return "retry is not due"
	}
	return ""
}
func includes(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
func verificationWaiver(s core.Snapshot, t core.Task, actor string) bool {
	for _, g := range s.Grants {
		if g.Role == "same-task-verification" && g.Recipient == actor && g.TaskID == t.ID {
			return true
		}
	}
	return false
}
func closureGates(s core.Snapshot, t core.Task) []string {
	gates := append([]string(nil), s.TaskProblems[t.ID]...)
	if !t.Submitted {
		return gates
	}
	p := core.EffectivePolicy(s, t)
	if t.Claim != nil {
		gates = append(gates, "task is claimed")
	}
	if core.VerificationEnabled(s, t) && t.Verification != "passed" && t.Verification != "skipped" {
		gates = append(gates, "verification is pending or failed")
	}
	for _, gate := range []struct {
		name, value string
		enabled     *bool
	}{{"review", t.Review, p.Review}, {"environment", t.Environment, p.Environment}, {"pr", t.PR, p.PR}, {"merge", t.Merge, p.Merge}} {
		if gate.enabled != nil && *gate.enabled && gate.value != "passed" {
			gates = append(gates, gate.name+" is pending")
		}
	}
	if t.State != "waiting" {
		gates = append(gates, "completion requires waiting state")
	}
	if len(gates) == 0 {
		gates = append(gates, "recorded closure gates satisfied; completion still requires an authorized implementation actor and transactional recheck")
	}
	return gates
}
