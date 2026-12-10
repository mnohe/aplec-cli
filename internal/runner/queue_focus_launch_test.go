package runner

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestFocusActivatedAfterClaimPreservesAdoptionAndReleasesUnstartedAttempt(t *testing.T) {
	path, _ := fixture(t, false)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const taskID = "DEMO-000001"
	apply(t, store, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{ID: "DEMO-000002", Project: "DEMO", Title: "Milestone"}})
	claim := apply(t, store, core.Request{Action: "task.claim", ExecutionKey: "worker-a", TaskID: taskID, Role: "implementer", SessionID: "retained"})
	apply(t, store, core.Request{Action: "queue.remove", ExecutionKey: "operator", TaskID: taskID})
	before, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "queue.focus.set", ExecutionKey: "operator", ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit,
		Reason: "Limit starts after dispatch claim", QueueFocus: &core.QueueFocus{Milestone: "DEMO-000002", ReleaseCriteria: []string{"external-decision"}},
		Evidence: []core.Evidence{{Summary: "Exclusive queue", Reference: "fixture:focus"}}})
	observed, err := store.Snapshot()
	if err != nil || core.QueueFocusReason(observed, observed.Tasks[taskID]) == "" {
		t.Fatalf("final observation did not exclude the claimed worker: %v", err)
	}
	session := &Session{SessionID: "retained", StoreID: observed.StoreID, Project: "DEMO", TaskID: taskID, ExecutionKey: "worker-a", Role: "implementer",
		ClaimOperationID: claim.OperationID, ClaimRevision: claim.Revision, Status: "starting"}
	st := &storeRun{store: store, stateDir: t.TempDir(), sessions: map[string]*Session{session.SessionID: session}}
	sidecar := filepath.Join(st.stateDir, session.SessionID+".session.json")
	for _, status := range []string{"pending-push", "exited"} {
		previous := *session
		previous.Status, previous.Detail = status, "original worker custody"
		st.sessions[session.SessionID] = session
		if err := save(st, &previous); err != nil {
			t.Fatal(err)
		}
		original, err := os.ReadFile(sidecar)
		if err != nil {
			t.Fatal(err)
		}
		if err := save(st, session); err != nil {
			t.Fatal(err)
		}
		if err := deferUnstartedFocusClaim(st, observed, "adopt", session, &previous); err != nil {
			t.Fatal(err)
		}
		after, err := os.ReadFile(sidecar)
		if err != nil || !bytes.Equal(original, after) || st.sessions[session.SessionID] != &previous {
			t.Fatalf("adoption changed the original %s session: %v", status, err)
		}
	}
	// A similarly named attempt may have taken custody of this same SID.
	wrong := *session
	wrong.ClaimOperationID = "different-attempt"
	st.sessions[session.SessionID] = &wrong
	if err := deferUnstartedFocusClaim(st, observed, "task.resume", &wrong, nil); err != nil {
		t.Fatal(err)
	}
	still, err := store.Snapshot()
	if err != nil || still.Revision != observed.Revision || still.Tasks[taskID].Claim.OperationID != session.ClaimOperationID {
		t.Fatalf("focus release changed another attempt or adopted custody: %v", err)
	}
	// An unrelated write invalidates the first release CAS. The same exact
	// claim remains current and the bounded retry returns it to ready.
	apply(t, store, core.Request{Action: "task.note", ExecutionKey: "operator", TaskID: taskID, Reason: "Independent observation"})
	st.sessions[session.SessionID] = session
	if err := deferUnstartedFocusClaim(st, observed, "task.claim", session, nil); err != nil {
		t.Fatal(err)
	}
	final, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	task := final.Tasks[taskID]
	if task.State != "ready" || task.SpecificationState != "planned" || task.ExecutionState != "" || core.QueuePosition(final, task.ID) != 0 || task.Claim != nil || core.RetainedTaskSession(task, "worker-a", "implementer") != session.SessionID ||
		final.Revision != observed.Revision+2 || session.PID != 0 || session.Status != "unclaimed" {
		t.Fatal("fresh unstarted claim did not release its own attempt exactly once")
	}
}
