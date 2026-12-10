package diagnostics

import (
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"path/filepath"
)

// Retirement requires an authoritative audit entry for the original task and
// session. An alias alone never turns foreign runtime data into local history.
func retiredBinding(snapshot core.Snapshot, taskID, actorID, sessionID string) bool {
	if taskID == "" || sessionID == "" {
		return false
	}
	for _, migration := range snapshot.IDMigrations {
		if actorID != "" && migration.RetiredSessions[taskID][actorID] == sessionID {
			return true
		}
		if migration.RetiredLastSessions[taskID] == sessionID {
			return true
		}
		if includes(migration.RetiredRuntimeSessions[taskID], sessionID) {
			return true
		}
	}
	return false
}

func sessionActor(task core.Task, sessionID string) (string, string) {
	if task.Claim != nil && task.Claim.SessionID == sessionID {
		return task.Claim.ExecutionKey, task.Claim.Role
	}
	for actor, sid := range task.Sessions {
		if sid == sessionID {
			return actor, ""
		}
	}
	return "", ""
}

// Configuration alone cannot establish that a manual claim was monitored. A
// matching retained native binding or worker context is also required before a
// missing runner record is a broken configured continuation.
func intendedMonitoredContinuation(st inspected, task core.Task, actor, role, sessionID string) bool {
	if actor == "" || sessionID == "" {
		return false
	}
	for _, candidateRole := range []string{"implementer", "verifier"} {
		if role != "" && role != candidateRole {
			continue
		}
		for _, command := range scopeCommands(st.config, st.path, task.Project, candidateRole) {
			if command.ExecutionKey != actor {
				continue
			}
			var context runner.WorkerContext
			if readMetadata(filepath.Join(st.path+".runtime", sessionID+".context.json"), &context) == nil && context.StoreID == st.snap.StoreID && filepath.Clean(context.Store) == st.path && context.Task.ID == task.ID && context.ExecutionKey == actor && context.Role == candidateRole && context.SessionID == sessionID && filepath.Clean(context.Directory) == filepath.Clean(command.Directory) {
				return true
			}
			if len(command.Args) == 0 || command.Args[0] != "worker" {
				continue
			}
			var native nativeRecord
			if readMetadata(filepath.Join(st.path+".runtime", sessionID+".agent", "native.json"), &native) == nil && native.Version == 1 && oneOf(native.Provider, "codex", "claude") && validDigest(native.ConfigDigest) && native.StoreID == st.snap.StoreID && native.TaskID == task.ID && native.ExecutionKey == actor && native.Role == candidateRole && native.SessionID == sessionID && filepath.Clean(native.Directory) == filepath.Clean(command.Directory) {
				return true
			}
		}
	}
	return false
}
