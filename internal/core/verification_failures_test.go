package core

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestVerificationFailureCircuitBreaker(t *testing.T) {
	s, _ := newStore(t)
	id := "PROJ-000001"
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"codex", "claude"}, ExpectedRevision: revision(t, s)})
	newTask(t, s, id)
	ready(t, s, id)

	var oldGate string
	for attempt := 1; attempt <= 4; attempt++ {
		claim(t, s, id, "worker", "implementer")
		submit(t, s, id)
		claim(t, s, id, "checker", "verifier")
		failure := Request{
			OperationID: fmt.Sprintf("verification-failure-%d", attempt),
			Action:      "task.verify", ExecutionKey: "checker", TaskID: id, Outcome: "failed",
			Evidence: []Evidence{{Summary: "Independently reproduced the acceptance failure"}},
		}
		result := apply(t, s, failure)
		work := result.Task
		if work.Submitted || work.Claim == nil || !work.Claim.Yielded || work.Verification != "failed" || work.VerificationFailures != attempt {
			t.Fatalf("failed verdict did not record exactly one correction: %+v", work)
		}
		if again := apply(t, s, failure); again.Revision != result.Revision || again.Task.VerificationFailures != attempt {
			t.Fatalf("exact retry counted the same verification twice: %+v", again)
		}
		settleFixture(t, s, id)
		settled := snap(t, s).Tasks[id]
		work = &settled
		if attempt <= 2 {
			if work.State != "ready" || work.WaitGate != nil {
				t.Fatalf("correction %d should be ready: %+v", attempt, work)
			}
			continue
		}
		if work.State != "waiting" || work.WaitGate == nil || work.WaitGate.Kind != "question" ||
			work.WaitGate.ID != failure.OperationID {
			t.Fatalf("failure %d did not require a Supervisor review: %+v", attempt, work)
		}
		action := Request{Action: "task.answer", TaskID: id, GateID: work.WaitGate.ID, Reason: "Authorize one reviewed correction"}
		rejects(t, s, Request{Action: "task.claim", ExecutionKey: "worker", TaskID: id, Role: "implementer", SessionID: "another-session"})
		unidentified := action
		unidentified.GateID = "unobserved"
		rejects(t, s, unidentified)
		if oldGate != "" {
			stale := action
			stale.GateID = oldGate
			rejects(t, s, stale)
		}
		oldGate = action.GateID
		updated := *work
		updated.VerificationFailures = 0
		updated.Scope = "Apply the proposed bounded correction"
		afterEdit := apply(t, s, Request{Action: "task.update", Task: &updated, ExpectedRevision: revision(t, s)}).Task
		if afterEdit.VerificationFailures != attempt || afterEdit.WaitGate == nil || afterEdit.WaitGate.ID != oldGate {
			t.Fatalf("authored update reset the counter or bypassed review: %+v", afterEdit)
		}
		afterAnswer := apply(t, s, action).Task
		if afterAnswer.State != "ready" || afterAnswer.VerificationFailures != attempt {
			t.Fatalf("Supervisor answer did not preserve the counter: %+v", afterAnswer)
		}
	}

	claim(t, s, id, "worker", "implementer")
	submit(t, s, id)
	claim(t, s, id, "checker", "verifier")
	passed := apply(t, s, Request{Action: "task.verify", TaskID: id, ExecutionKey: "checker", Outcome: "passed", Evidence: []Evidence{{Summary: "Independent check passed"}}}).Task
	if passed.VerificationFailures != 4 {
		t.Fatal("passing erased the correction count")
	}
	settleFixture(t, s, id)
	apply(t, s, Request{Action: "task.complete", TaskID: id})
	reopened := apply(t, s, Request{Action: "task.reopen", TaskID: id, Reason: "Explicit Supervisor review of new evidence"}).Task
	if reopened.VerificationFailures != 4 {
		t.Fatal("explicit reopening erased the correction count")
	}
}

func TestVerificationFailureCountImportedAndRetained(t *testing.T) {
	path := filepath.Join(t.TempDir(), "authority")
	s, err := OpenProduct(path, "PROJ")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"codex", "claude"}, ExpectedRevision: revision(t, s)})
	task := Task{ID: "PROJ-000001", Project: "PROJ", Title: "Historical correction", State: "ready",
		Scope: "Correct the recorded finding", Steps: []string{"Correct"}, AcceptanceCriteria: []string{"Re-run independently"},
		VerificationFailures: 2}
	imported := &Snapshot{
		SchemaVersion: SchemaVersion,
		Tasks:         map[string]Task{task.ID: task},
	}
	apply(t, s, Request{Action: "import", Snapshot: imported, ExpectedRevision: revision(t, s)})
	forged := task
	forged.ID = "PROJ-000002"
	rejects(t, s, Request{Action: "task.create", Task: &forged})
	claim(t, s, task.ID, "worker", "implementer")
	submit(t, s, task.ID)
	claim(t, s, task.ID, "checker", "verifier")
	waited := apply(t, s, Request{Action: "task.wait", TaskID: task.ID, ExecutionKey: "checker",
		WaitGate: &WaitGate{Kind: "question", Value: "Which acceptance criterion applies here?"}}).Task
	if waited.VerificationFailures != 2 || !waited.Submitted || waited.Verification != "pending" {
		t.Fatalf("a question consumed a definitive verification failure: %+v", waited)
	}
	settleFixture(t, s, task.ID)
	apply(t, s, Request{Action: "task.answer", TaskID: task.ID, GateID: waited.WaitGate.ID, Reason: "Use the recorded criterion"})
	claim(t, s, task.ID, "checker", "verifier")
	failed := apply(t, s, Request{Action: "task.verify", TaskID: task.ID, ExecutionKey: "checker", Outcome: "failed",
		Evidence: []Evidence{{Summary: "Reproduced the recorded acceptance failure"}}}).Task
	if failed.VerificationFailures != 3 || failed.Claim == nil || !failed.Claim.Yielded || failed.WaitGate == nil {
		t.Fatalf("the first native failure ignored two imported failures: %+v", failed)
	}
	backup := filepath.Join(t.TempDir(), "backup.json")
	if err := Backup(path, backup); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	restored := filepath.Join(t.TempDir(), "restored")
	if err := Restore(restored, f); err != nil {
		t.Fatal(err)
	}
	snapshot, err := ReadSnapshot(restored)
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshot.Tasks[task.ID]; got.VerificationFailures != 3 || got.WaitGate == nil || got.WaitGate.ID != failed.WaitGate.ID {
		t.Fatalf("restore did not retain the exact disputed failure: %+v", got)
	}
}
