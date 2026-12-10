package runner

import (
	"errors"
	"slices"

	"github.com/mnohe/aplec/internal/core"
)

func dispatchQueueChanged(current core.Snapshot, observedCommit string, ids []string) bool {
	return current.AuthorityCommit != observedCommit || !slices.Equal(core.QueueTaskIDs(current), ids)
}

func queueActor(c Config, st *storeRun) string {
	if c.CoordinatorKey != "" {
		return c.CoordinatorKey
	}
	for _, cmd := range c.Commands {
		if cmd.Store == st.path {
			return cmd.ExecutionKey
		}
	}
	return ""
}

func refillQueue(c Config, st *storeRun, snap core.Snapshot) (changed, pending bool, err error) {
	if len(core.QueueRefillCandidates(snap)) == 0 {
		return false, false, nil
	}
	actor := queueActor(c, st)
	if actor == "" {
		return false, false, nil
	}
	result, err := st.store.Apply(core.Request{Schedule: true, Action: "queue.refill", OperationID: id(), ExecutionKey: actor,
		ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit,
		Reason: "Discover unblocked ready work after the queue drained"})
	if errors.Is(err, core.ErrStale) || errors.Is(err, core.ErrInvalid) {
		return true, false, nil // Reobserve; never dispatch from the rejected proposal.
	}
	return err == nil, result.PushPending, err
}

func waitOutsideQueue(c Config, st *storeRun, snap core.Snapshot, task core.Task) error {
	{
		return nil
	}

}
