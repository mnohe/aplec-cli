package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecoverRetainedSubmissionFromStoppedOriginalAttempt(t *testing.T) {
	s, path := newStore(t)
	const id = "PROJ-000001"
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"implementer", "verifier"}, ExpectedRevision: revision(t, s)})
	newTask(t, s, id)
	ready(t, s, id)
	claim(t, s, id, "worker", "implementer")
	c := snap(t, s).Tasks[id].Claim
	wait := apply(t, s, Request{Action: "task.release", TaskID: id, ExpectedClaim: c.OperationID, ExecutionKey: "worker", Reason: "Closeout integration failed after work finished", RetryAt: "2099-01-01T00:00:00Z"})
	settleFixture(t, s, id)
	now := snap(t, s)
	r := Request{Action: "task.submit", OperationID: "recover-original", ExecutionKey: "human", TaskID: id, ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit, GateID: wait.OperationID, Reason: "Integrate the stopped worker's saved closeout", Evidence: []Evidence{{Summary: "Reviewed original worker closeout"}}, Recovery: &SubmissionRecovery{ClaimID: c.OperationID, SessionID: c.SessionID, ExecutionKey: c.ExecutionKey, Artifact: OutputReference{Kind: "git_commit", Value: strings.Repeat("a", 40)}}}
	auth, _, receipts, err := loadAuthority(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	obs := auth.Snapshot
	for _, modify := range []func(*Request){
		func(q *Request) { q.GateID = "other" }, func(q *Request) { q.Recovery.Artifact.Value = "mutable" },
		func(q *Request) { q.Recovery.ClaimID = "missing" }, func(q *Request) { q.Recovery.SessionID = "another-session" }, func(q *Request) { q.ExpectedRevision = nil },
	} {
		q := r
		p := *r.Recovery
		q.Recovery = &p
		modify(&q)
		if err := submissionFreshness(obs, receipts, q); err == nil {
			t.Fatalf("invalid recovery %+v", q)
		}
	}
	target := obs.Tasks[id]
	for _, edit := range []func(*Task){
		func(t *Task) { t.Scope = "different criterion" }, func(t *Task) { t.State = "ongoing"; t.Claim = c },
		func(t *Task) { g := *t.WaitGate; g.Kind = "question"; t.WaitGate = &g }, func(t *Task) { g := *t.WaitGate; g.Value = "lab"; t.WaitGate = &g },
		func(t *Task) { t.Dependencies = []string{"PROJ-000002"} },
	} {
		changed := target
		edit(&changed)
		obs.Tasks[id] = changed
		if err := submissionFreshness(obs, receipts, r); err == nil {
			t.Fatal("recovered against a different task or gate")
		}
	}
	obs.Tasks[id] = target
	// The child contract stays identical while a declared parent publishes
	// another generation. Only the original claim's input witness changes.
	const parentID = "PROJ-000002"
	dependent := target
	dependent.Dependencies = []string{parentID}
	dependent.DependencyMilestones = map[string]string{parentID: "submitted"}
	obs.Tasks[id] = dependent
	obs.Tasks[parentID] = Task{ID: parentID, State: "ready", Submitted: true, SubmissionOrigin: "replacement"}
	find := submissionResults(receipts)
	withInputs := func(op string) (Result, bool) {
		fact, ok := find(op)
		if !ok || fact.Task == nil {
			return fact, ok
		}
		copy := *fact.Task
		copy.Dependencies, copy.DependencyMilestones = dependent.Dependencies, dependent.DependencyMilestones
		if copy.Claim != nil {
			original := *copy.Claim
			original.ContractDigest = AuthoredTaskDigest(copy)
			original.DependencyInputs = map[string]DependencyInput{parentID: {Origin: "original"}}
			copy.Claim = &original
		}
		fact.Task = &copy
		return fact, ok
	}
	if err := checkRecoveryReceipts(obs, dependent, r, withInputs); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatal("recovered against a replacement input", err)
	}
	obs.Tasks[id] = target
	delete(obs.Tasks, parentID)
	copyHistory := append([]Event(nil), obs.History...)
	obs.Revision++
	obs.History = append(copyHistory, Event{TaskID: id, OperationID: "newer-claim", Action: "task.claim", Revision: obs.Revision, ExecutionKey: "worker"})
	if err := submissionFreshness(obs, receipts, r); err == nil {
		t.Fatal("recovered across newer claim")
	}
	dir := path + ".runtime"
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, c.SessionID+".session.json")
	sidecar := func(status string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(fmt.Sprintf(`{"store_id":%q,"task_id":%q,"session_id":%q,"status":%q}`, now.StoreID, id, c.SessionID, status)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	sidecar("uncertain")
	rejects(t, s, r)
	sidecar("exited")
	result := apply(t, s, r)
	got := result.Task
	if !got.Submitted || got.SubmissionOrigin != r.OperationID || got.WaitGate != nil || got.Claim != nil || got.RetryAt != "" || got.Verification != "pending" || got.VerificationFailures != 0 || got.Output != nil || result.Recovery == nil || *result.Recovery != *r.Recovery || RetainedTaskSession(*got, c.ExecutionKey, "implementer") != c.SessionID {
		t.Fatal("recovery lost original custody or asserted a different outcome", result)
	}
	recovered, _, history, err := loadAuthority(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	proofs := submissionResults(history)
	for _, missing := range []string{wait.OperationID, c.OperationID} {
		source := func(op string) (Result, bool) {
			if op == missing {
				return Result{}, false
			}
			return proofs(op)
		}
		if reason := newDependencyAudit(recovered.Snapshot).receiptProblem(*got, source); reason == "" {
			t.Fatal("accepted recovery lost its original evidence", missing)
		}
	}
	sidecar("uncertain")
	if replay := apply(t, s, r); replay.Revision != result.Revision {
		t.Fatal("retry changed accepted result")
	}
	claim(t, s, id, "checker", "verifier")
	apply(t, s, Request{Action: "task.verify", ExecutionKey: "checker", TaskID: id, Outcome: "passed", Evidence: []Evidence{{Summary: "Actual independent verification"}}})
}
