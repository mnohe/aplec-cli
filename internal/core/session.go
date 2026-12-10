package core

import (
	"fmt"
	"strings"
)

// RetainedTaskSession finds the actor's conversation for this role. For
// pre-upgrade bindings, the runner checks the actual sidecar role at resume.
func RetainedTaskSession(t Task, actor, role string) string {
	if id := t.RoleSessions[role][actor]; id != "" {
		return id
	}
	for _, actors := range t.RoleSessions {
		if actors[actor] != "" {
			return ""
		}
	}
	return t.Sessions[actor]
}

// Prior to role-indexed sessions, the last claim receipt recorded the role
// alongside the flat retained ID. Preserve it when this actor next claims.
func legacySessionRole(s Snapshot, r Request, receipts []receipt) string {
	if r.Action != "task.claim" && r.Action != "task.resume" {
		return ""
	}
	t := s.Tasks[s.ResolveTaskID(r.TaskID)]
	session := t.Sessions[r.ExecutionKey]
	if session == "" {
		return ""
	}
	for _, bindings := range t.RoleSessions {
		if bindings[r.ExecutionKey] != "" {
			return ""
		}
	}
	event := newDependencyAudit(s).actorEvent(t, r.ExecutionKey, "task.claim", "task.resume")
	result, ok := submissionResults(receipts)(event.OperationID)
	if !ok || !attestedTaskResult(s, event, result) || result.Task.Claim == nil {
		return ""
	}
	claim := result.Task.Claim
	if claim.ExecutionKey != r.ExecutionKey || claim.SessionID != session {
		return ""
	}
	return claim.Role
}

func rememberTaskSession(t *Task, role, actor, session string) {
	if t.RoleSessions == nil {
		t.RoleSessions = map[string]map[string]string{}
	}
	if t.RoleSessions[role] == nil {
		t.RoleSessions[role] = map[string]string{}
	}
	t.RoleSessions[role][actor] = session
}

func validateRoleSessions(roles map[string]map[string]string) error {
	for role, actors := range roles {
		if role != "implementer" && role != "verifier" {
			return fmt.Errorf("invalid session role %q", role)
		}
		for actor, id := range actors {
			if !validID(actor) || strings.TrimSpace(id) == "" {
				return fmt.Errorf("invalid %s session binding", role)
			}
		}
	}
	return nil
}
