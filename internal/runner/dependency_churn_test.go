package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

// Real subprocesses stay in disposable directories. Upstream verification must
// not disturb a live child; replacing its output must checkpoint and continue
// the same conversation without spending the process failure budget.
func TestDependencyReplacementCheckpointsAndResumesWorker(t *testing.T) {
	path, cfg := fixture(t, true)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const parent = "DEMO-000002"
	const child = "DEMO-000001"
	evidence := []core.Evidence{{Summary: "Fixture artifact checked independently"}}
	output := &core.OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}
	apply(t, store, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{ID: parent, Project: "DEMO", Title: "Prerequisite", SpecificationState: "planned", Scope: "Produce fixture", AcceptanceCriteria: []string{"Checked fixture"}}})
	queue, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "queue.place", ExecutionKey: "operator", TaskID: parent, Before: child, ExpectedRevision: &queue.Revision, ExpectedCommit: queue.AuthorityCommit})
	childTask := taskState(t, path)
	childTask.Dependencies = []string{parent}
	childTask.DependencyMilestones = map[string]string{parent: "implementation_finished"}
	observation, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "task.update", ExecutionKey: "operator", Task: &childTask, ExpectedRevision: &observation.Revision, ExpectedCommit: observation.AuthorityCommit})
	publishParent := func() {
		claimed := apply(t, store, core.Request{Action: "task.claim", ExecutionKey: "worker-a", Role: "implementer", SessionID: id(), TaskID: parent})
		apply(t, store, core.Request{Action: "task.submit", ExecutionKey: "worker-a", TaskID: parent, ExpectedClaim: claimed.Task.Claim.OperationID, Output: output, Evidence: evidence})
		apply(t, store, core.Request{Action: "task.settle", TaskID: parent, ExpectedClaim: claimed.Task.Claim.OperationID, Reason: "Synthetic upstream fixture has no running process"})
		apply(t, store, core.Request{Action: "task.wait", ExecutionKey: "operator", Role: "verifier", TaskID: parent, WaitGate: &core.WaitGate{Kind: "question", Value: "May verification proceed?"}})
	}
	publishParent()
	cfg.Commands = cfg.Commands[:1]
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "dependency-hold"
	marker := filepath.Join(cfg.Commands[0].Directory, "child-started")
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = marker
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	stage, inertScans := 0, 0
	var first Session
	var checkpoint []byte
	cfg.ScanCompleted = func() error {
		snapshot, e := store.Snapshot()
		if e != nil {
			return e
		}
		task := snapshot.Tasks[child]
		sessions := sessionFiles(t, path)
		if len(sessions) == 0 {
			return nil
		}
		session := sessions[0]
		switch stage {
		case 0:
			if _, e := os.Stat(marker); e != nil {
				return nil
			}
			if task.Claim == nil || task.Claim.DependencyInputs[parent].Origin == "" {
				t.Fatal("child lacks pinned input claim")
			}
			first = session
			answerQuestion(t, store, parent)
			claimed := apply(t, store, core.Request{Action: "task.claim", ExecutionKey: "worker-b", Role: "verifier", SessionID: id(), TaskID: parent})
			apply(t, store, core.Request{Action: "task.verify", ExecutionKey: "worker-b", TaskID: parent, ExpectedClaim: claimed.Task.Claim.OperationID, Outcome: "passed", Evidence: evidence})
			apply(t, store, core.Request{Action: "task.settle", TaskID: parent, ExpectedClaim: claimed.Task.Claim.OperationID, Reason: "Synthetic upstream verification has no running process"})
			apply(t, store, core.Request{Action: "task.complete", ExecutionKey: "operator", TaskID: parent})
			stage++
		case 1:
			if task.Claim == nil || task.Claim.SessionID != first.SessionID || session.PID != first.PID || session.Attempt != 1 || !sessionAlive(&session) {
				t.Fatal("normal parent completion churned child execution")
			}
			apply(t, store, core.Request{Action: "task.reopen", ExecutionKey: "operator", TaskID: parent, Reason: "Replace the fixture"})
			apply(t, store, core.Request{Action: "task.planned", ExecutionKey: "operator", TaskID: parent})
			apply(t, store, core.Request{Action: "queue.add", TaskID: parent})
			apply(t, store, core.Request{Action: "task.wait", ExecutionKey: "operator", Role: "implementer", TaskID: parent, WaitGate: &core.WaitGate{Kind: "question", Value: "Publish replacement fixture?"}})
			stage++
		case 2:
			if task.State != "waiting" || task.WaitGate == nil || task.WaitGate.Value != "dependency:"+parent {
				return nil
			}
			if task.Claim != nil || sessionAlive(&first) || session.Attempt != 1 || session.RecoveryFailures == nil || *session.RecoveryFailures != 0 {
				t.Fatalf("checkpoint did not stop the old tree or consumed recovery budget: claim=%+v original_alive=%v current=%+v", task.Claim, sessionAlive(&first), session)
			}
			if session.DependencyCheckpoint == "" {
				t.Fatal("checkpoint intent was not persisted")
			}
			checkpoint, e = os.ReadFile(session.DependencyCheckpoint)
			if e != nil {
				return e
			}
			var saved struct{ Context WorkerContext }
			if e = json.Unmarshal(checkpoint, &saved); e != nil {
				return e
			}
			if saved.Context.Task.Claim.OperationID != first.ClaimOperationID {
				t.Fatal("checkpoint lost original input attempt")
			}
			inertScans++
			if inertScans < 2 {
				return nil
			}
			answerQuestion(t, store, parent)
			output = &core.OutputReference{Kind: "sha256", Value: strings.Repeat("b", 64)}
			publishParent()
			stage++
		case 3:
			if session.Attempt < 2 || !sessionAlive(&session) {
				return nil
			}
			if session.SessionID != first.SessionID || session.PID == first.PID || session.Attempt != 2 || task.Claim == nil || task.Claim.OperationID == first.ClaimOperationID || *session.RecoveryFailures != 0 {
				t.Fatalf("replacement did not retain the conversation: %+v", session)
			}
			original, e := os.ReadFile(filepath.Join(path+".runtime", first.SessionID+".1.dependency-checkpoint.json"))
			if e != nil {
				return e
			}
			if string(original) != string(checkpoint) {
				t.Fatal("resumption rewrote checkpoint evidence")
			}
			stage++
			cancel()
		}
		return nil
	}
	if err = Run(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if stage != 4 {
		t.Fatalf("rehearsal stopped at stage %d: %v", stage, ctx.Err())
	}
}

func TestNewerSameSessionClaimFencesEveryOldSidecarStatus(t *testing.T) {
	for _, status := range []string{"starting", "uncertain", "running", "exited", "pending-push"} {
		session := &Session{SessionID: "same", ExecutionKey: "actor", Role: "implementer", Status: status, ClaimRevision: 10, ClaimOperationID: "old"}
		task := core.Task{Claim: &core.Claim{SessionID: "same", ExecutionKey: "actor", Role: "implementer", OperationID: "new"}, History: []core.Event{{Action: "task.resume", Revision: 11}}}
		if !runningAttemptReplaced(task, session) {
			t.Fatalf("%s sidecar may mutate replacement claim", status)
		}
	}
}
