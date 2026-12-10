package runner

import (
	"context"
	"fmt"
	"github.com/mnohe/aplec/internal/core"
	"sort"
	"strings"
	"time"
)

// Recover resolves one retained session only after checking process absence.
// It records an audit note and releases a matching
// claim. Existing question gates still need an explicit answer. It never launches work.
func Recover(ctx context.Context, c Config, sessionID, reason string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(reason) == "" {
		return fmt.Errorf("recovery requires session and reason")
	}
	if len(c.Stores) == 0 {
		return fmt.Errorf("at least one explicitly configured datastore is required")
	}
	unique := map[string]bool{}
	paths := []string{}
	for _, p := range c.Stores {
		a, e := canonical(p)
		if e != nil {
			return e
		}
		if !unique[a] {
			unique[a] = true
			paths = append(paths, a)
		}
	}
	sort.Strings(paths)
	c.Stores = paths
	// Recovery never launches; a missing/removed adapter must not disable it.
	c.Commands = nil
	stores, err := openStores(c)
	if err != nil {
		return err
	}
	defer func() {
		for _, s := range stores {
			s.store.Close()
			s.lock.Close()
		}
	}()
	var chosen *storeRun
	var session *Session
	for _, st := range stores {
		if found := st.sessions[sessionID]; found != nil {
			if chosen != nil {
				return fmt.Errorf("session is ambiguous across configured stores")
			}
			chosen = st
			session = found
		}
	}
	if chosen == nil {
		return fmt.Errorf("unknown retained session %q", sessionID)
	}
	snap, err := chosen.store.Snapshot()
	if err != nil {
		return err
	}
	task, ok := snap.Tasks[session.TaskID]
	if !ok {
		return fmt.Errorf("retained session task no longer exists")
	}

	if sessionAlive(session) {
		return fmt.Errorf("worker PID %d is still alive; refusing recovery", session.PID)
	}
	if session.PID == 0 {
		if err = unknownRecoverySafe(session); err != nil {
			return err
		}
	} else if err = cleanupRecovered(session); err != nil {
		return err
	}
	if matching(task, session) && !runningAttemptReplaced(task, session) {
		action, claim := "task.release", ""
		{
			action, claim = "task.settle", task.Claim.OperationID
		}
		if _, err = chosen.store.Apply(core.Request{OperationID: id(), ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit, ExpectedClaim: claim, Action: action, TaskID: task.ID, Reason: "Retained session recovery: " + reason}); err != nil {
			return err
		}
	}
	if _, err = chosen.store.Apply(core.Request{OperationID: id(), Action: "task.note", TaskID: task.ID, Reason: "Resolved retained session " + sessionID + ": " + reason, Evidence: []core.Evidence{{Kind: "recovery", Summary: "process absence checked; session released for explicit resume", Reference: session.ContextPath}}}); err != nil {
		return err
	}
	session.Status = "recovered"
	session.Detail = "Retained session recovery: " + reason
	session.EndedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err = save(chosen, session); err != nil {
		return err
	}
	c.say("%s / %s / %s: session %s recovered; explicit resume required", chosen.path, task.Project, task.ID, sessionID)
	return nil
}
