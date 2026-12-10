package runner

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

// runningAttemptReplaced distinguishes an authorized same-session resume from
// the older process that still owns its physical execution locks.
func runningAttemptReplaced(task core.Task, session *Session) bool {
	if task.Claim == nil || !matching(task, session) {
		return false
	}
	if session.ClaimOperationID != "" && task.Claim.OperationID != session.ClaimOperationID {
		return true
	}
	for i := len(task.History) - 1; i >= 0; i-- {
		event := task.History[i]
		if event.Action == "task.claim" || event.Action == "task.resume" {
			return event.Revision > session.ClaimRevision
		}
	}
	return false
}

func retainedCommands(commands []Command, task core.Task) []Command {
	result := make([]Command, 0, len(commands))
	for _, cmd := range commands {
		if core.RetainedTaskSession(task, cmd.ExecutionKey, cmd.Role) != "" {
			result = append(result, cmd)
		}
	}
	for _, cmd := range commands {
		if core.RetainedTaskSession(task, cmd.ExecutionKey, cmd.Role) == "" {
			result = append(result, cmd)
		}
	}
	return result
}

func dependencyCheckpointPath(st *storeRun, session *Session) string {
	return filepath.Join(st.stateDir, fmt.Sprintf("%s.%d.dependency-checkpoint.json", session.SessionID, session.Attempt))
}

func saveDependencyCheckpoint(w *worker, snapshot core.Snapshot, reason string) error {
	if w.dependencyChange != "" {
		return nil
	}
	parents := make(map[string]core.DependencyInput, len(w.context.Task.Dependencies))
	for _, id := range w.context.Task.Dependencies {
		parent := snapshot.Tasks[id]
		parents[id] = core.DependencyInput{Origin: parent.SubmissionOrigin, Output: parent.Output}
	}
	path := dependencyCheckpointPath(w.store, w.session)
	checkpoint := struct {
		At, Authority, Reason, Directory, ContextPath string
		ClaimRevision                                 int64
		Context                                       WorkerContext
		ObservedParents                               map[string]core.DependencyInput
	}{time.Now().UTC().Format(time.RFC3339Nano), snapshot.AuthorityCommit, reason, w.session.Directory, w.session.ContextPath,
		w.session.ClaimRevision, w.context, parents}
	if err := atomicJSON(path, checkpoint); err != nil {
		return err
	}
	w.dependencyChange = reason
	w.session.DependencyCheckpoint = path
	return save(w.store, w.session)
}

// Only stopped executions enter this path. Input invalidation is a checkpoint,
// not a failed implementation or a provider failure consuming recovery budget.
func reconcileDependencyCheckpoint(c Config, st *storeRun, session *Session, reason string, snapshot core.Snapshot) error {
	task, ok := snapshot.Tasks[session.TaskID]
	if !ok || !matching(task, session) || runningAttemptReplaced(task, session) {
		return nil
	}
	released, err := st.store.Apply(core.Request{OperationID: id(), ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit,
		ExpectedClaim: task.Claim.OperationID, Action: "task.release", ExecutionKey: session.ExecutionKey, TaskID: task.ID,
		Reason:   "Input checkpoint retained for the same conversation: " + reason,
		Evidence: []core.Evidence{{Kind: "dependency-checkpoint", Summary: "Owned process tree stopped; work and conversation retained", Reference: dependencyCheckpointPath(st, session)}}})
	if errors.Is(err, core.ErrStale) {
		return nil
	}
	if err != nil || released.PushPending {
		return err
	}
	snapshot, err = st.store.Snapshot()
	if err != nil {
		return err
	}
	task = snapshot.Tasks[session.TaskID]
	if task.State != "ready" || task.Claim != nil {
		return nil
	}
	for _, dep := range task.Dependencies {
		if core.DependencyReasonForRole(snapshot, task, dep, session.Role) != "" {
			return waitForResource(st, snapshot, task, Command{ExecutionKey: session.ExecutionKey, Role: session.Role}, "dependency:"+dep)
		}
	}
	c.say("%s / %s: replacement inputs available; retaining session %s", st.path, task.ID, session.SessionID)
	return nil
}
