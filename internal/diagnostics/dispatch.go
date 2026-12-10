package diagnostics

import (
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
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
			commands := scopeCommands(c, st.path, t.Project, role)
			commands = matchingComponent(commands, t.Component)
			if len(commands) == 0 {
				commands = []runner.Command{{Role: role}}
			}
			for _, cmd := range commands {
				d := Dispatch{StorePath: st.path, StoreID: st.snap.StoreID, Project: t.Project, TaskID: id, State: t.State, Command: cmd.Name, ExecutionKey: cmd.ExecutionKey, Role: role, Reasons: []string{}, ClosureGates: closureGates(st.snap, t), RetryAt: t.RetryAt, WaitReason: t.WaitReason, WaitGate: t.WaitGate, Capacity: "unknown: worker capacity, directory locks and monitor ownership were not acquired or tested"}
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
func matchingComponent(commands []runner.Command, component string) []runner.Command {
	var matches []runner.Command
	for _, command := range commands {
		if command.MatchesComponent(component) {
			matches = append(matches, command)
		}
	}
	return matches
}
func dispatchDecision(st inspected, t core.Task, cmd runner.Command, now time.Time) (string, []string) {
	if reason := core.QueueFocusReason(st.snap, t); reason != "" {
		return "", []string{reason}
	}
	role := commandRole(cmd)
	var reasons []string
	action := ""
	if gate := t.WaitGate; gate != nil {
		if gate.Kind != "resource" {
			return "", []string{"current " + gate.Kind + " gate requires explicit guarded resolution"}
		}
		if (gate.Value == "implementer" || gate.Value == "verifier") && gate.Value != role {
			return "", []string{"resource gate requires the " + gate.Value + " role"}
		}
		if strings.HasPrefix(gate.Value, "workspace:") && strings.TrimPrefix(gate.Value, "workspace:") != cmd.Directory {
			return "", []string{"resource gate belongs to another workspace"}
		}
		dependencyRole := role
		if t.Submitted {
			dependencyRole = "verifier"
		}
		var blocked []string
		if dependency, ok := strings.CutPrefix(gate.Value, "dependency:"); ok {
			blocked = core.DependencyGateReasons(st.snap, t, dependency, dependencyRole)
		} else {
			blocked = core.DependencyReasonsForRole(st.snap, t, dependencyRole)
		}
		if len(blocked) > 0 {
			return "", blocked
		}
		if retry := retryReason(t.RetryAt, now); retry != "" {
			return "", []string{retry}
		}
		// Inspect the candidate that an atomic resource resolution/claim would
		// evaluate. This copy never grants a resource or mutates the authority.
		t.State, t.WaitGate = "ready", nil
	}
	if resource := core.UnavailableResource(st.snap, t); resource != "" {
		return "", []string{"resource is held: " + resource}
	}
	if t.Claim != nil {
		if reason := core.ClaimDependencyProblem(st.snap, t); reason != "" {
			return "", []string{reason}
		}
		// The only claimed task the monitor can dispatch is an explicitly resumed,
		// stopped retained phase. A retained process never manufactures permission.
		s, ok := st.sessions[t.Claim.SessionID]
		approved := false
		if ok && (s.Status == "exited" || s.Status == "recovered") && t.Claim.ExecutionKey == cmd.ExecutionKey && t.Claim.Role == role {
			for i := len(t.History) - 1; i >= 0; i-- {
				e := t.History[i]
				if e.Action == "task.claim" || e.Action == "task.resume" {
					approved = e.Revision > s.ClaimRevision && e.ExecutionKey == s.ExecutionKey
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
		reasons = core.DependencyReasonsForRole(st.snap, t, role)
		if !t.Submitted || (t.State != "ready" && t.State != "waiting") || t.Verification != "pending" {
			reasons = append(reasons, "monitor requires an unclaimed ready submission with pending verification")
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
		if t.Submitted {
			reasons = append(reasons, "submitted work does not require implementation")
		}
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
	if cmd.ExecutionKey != "" {
		// Continuation identity and path binding are prerequisites independent of
		// scheduling eligibility; labels and newest-file timestamps cannot select it.
		sid := t.Sessions[cmd.ExecutionKey]
		if t.Claim != nil && t.Claim.ExecutionKey == cmd.ExecutionKey && t.Claim.Role == role {
			sid = t.Claim.SessionID
		}
		if sid != "" {
			s, ok := st.sessions[sid]
			if !ok {
				if t.Claim != nil {
					reasons = append(reasons, "claimed continuation session is missing or invalid")
				}
			} else if s.TaskID != t.ID || s.ExecutionKey != cmd.ExecutionKey {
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

func closureGates(s core.Snapshot, t core.Task) []string {
	if !t.Submitted {
		return append([]string(nil), s.TaskProblems[t.ID]...)
	}
	gates := core.CompletionReasons(s, t)
	if len(gates) == 0 {
		gates = append(gates, "recorded closure gates satisfied; completion still requires an explicit decision and transactional recheck")
	}
	return gates
}
