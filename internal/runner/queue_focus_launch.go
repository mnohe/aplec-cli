package runner

import (
	"errors"
	"fmt"

	"github.com/mnohe/aplec/internal/core"
)

// The final authority read can observe changed queue admission after the dispatch
// claim. This attempt has not replaced the context or started a process.
func deferUnstartedFocusClaim(st *storeRun, current core.Snapshot, action string, session, previous *Session) error {
	if session.Status != "starting" || session.PID != 0 || session.ProcessIdentity != "" || st.sessions[session.SessionID] != session {
		return fmt.Errorf("cannot defer session %s without exact unstarted custody", session.SessionID)
	}
	if action == "adopt" {
		if previous == nil || previous.SessionID != session.SessionID {
			return fmt.Errorf("cannot restore original custody for adopted session %s", session.SessionID)
		}
		if err := save(st, previous); err != nil {
			return err
		}
		st.sessions[session.SessionID] = previous
		return nil
	}
	if (action != "task.claim" && action != "task.resume") || session.ClaimOperationID == "" {
		return fmt.Errorf("cannot release session %s without its original dispatch claim", session.SessionID)
	}
	session.Status = "unclaimed"
	session.Detail = "queue admission changed before worker launch; no process started"
	if err := save(st, session); err != nil {
		return err
	}
	for attempt := 0; attempt < 4; attempt++ {
		task := current.Tasks[session.TaskID]
		if current.StoreID != session.StoreID || !matching(task, session) || task.Claim.OperationID != session.ClaimOperationID {
			return nil
		}
		releaseAction := "task.release"
		if task.Claim.Retired || task.Claim.Yielded {
			// Admission can retire the claim before this final observation.
			// Exact unstarted custody above proves that no process needs stopping.
			releaseAction = "task.settle"
		}
		_, err := st.store.Apply(core.Request{Action: releaseAction, OperationID: id(), ExpectedRevision: &current.Revision,
			ExpectedCommit: current.AuthorityCommit, ExpectedClaim: session.ClaimOperationID,
			TaskID: task.ID, ExecutionKey: session.ExecutionKey, Reason: session.Detail})
		if !errors.Is(err, core.ErrStale) {
			return err
		}
		current, err = st.store.Snapshot()
		if err != nil {
			return err
		}
	}
	return fmt.Errorf("queue focus stopped session %s before launch; releasing original claim %s: %w", session.SessionID, session.ClaimOperationID, core.ErrStale)
}
