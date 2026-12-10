package core

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDependencyRecompletionRequiresFreshDependentVerification(t *testing.T) {
	s, _ := newStore(t)
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"implementer", "verifier"}, ExpectedRevision: revision(t, s)})
	const upstream, dependent, pending, descendant = "PROJ-001111", "PROJ-002222", "PROJ-003333", "PROJ-004444"
	evidence := []Evidence{{Summary: "Independently checked the current work and its prerequisites"}}
	finish := func(id, suffix string) {
		t.Helper()
		apply(t, s, Request{Action: "task.claim", TaskID: id, ExecutionKey: "checker", Role: "verifier", SessionID: "verifier-" + suffix})
		apply(t, s, Request{Action: "task.verify", TaskID: id, ExecutionKey: "checker", Outcome: "passed", Evidence: evidence})
		settleFixture(t, s, id)
		apply(t, s, Request{Action: "task.complete", TaskID: id})
	}
	start := func(id string) {
		t.Helper()
		ready(t, s, id)
		apply(t, s, Request{Action: "task.claim", TaskID: id, ExecutionKey: "worker", Role: "implementer", SessionID: "implementer-" + id})
		submit(t, s, id)
	}
	newTask(t, s, upstream)
	start(upstream)
	finish(upstream, "upstream-original")
	newTask(t, s, dependent, upstream)
	start(dependent)
	finish(dependent, "dependent-original")
	newTask(t, s, pending, upstream)
	start(pending)
	apply(t, s, Request{Action: "task.claim", TaskID: pending, ExecutionKey: "checker", Role: "verifier", SessionID: "verifier-pending-original"})
	newTask(t, s, descendant, dependent)
	ready(t, s, descendant)

	original := snap(t, s).Tasks[dependent]
	apply(t, s, Request{Action: "task.reopen", TaskID: upstream, Reason: "Correct the prerequisite artifact"})
	assertReject := func(r Request, wanted string) {
		t.Helper()
		before := snap(t, s)
		r.OperationID = t.Name() + "-reject-" + r.Action + "-" + r.ExecutionKey + "-" + r.TaskID
		if r.ExecutionKey == "" {
			r.ExecutionKey = "human"
		}
		if _, err := s.Apply(r); err == nil || !strings.Contains(err.Error(), wanted) {
			t.Fatalf("%s: expected %q, got %v", r.Action, wanted, err)
		}
		if snap(t, s).AuthorityCommit != before.AuthorityCommit {
			t.Fatalf("%s changed authority after rejection", r.Action)
		}
	}
	assertReject(Request{Action: "task.verify", TaskID: pending, ExecutionKey: "checker", Outcome: "passed", Evidence: evidence}, "dependency is not complete")
	assertReject(Request{Action: "task.claim", TaskID: descendant, ExecutionKey: "other", Role: "implementer", SessionID: "descendant"}, "unresolved prerequisites")
	start(upstream)
	finish(upstream, "upstream-recompleted")

	recompleted := snap(t, s)
	if !reflect.DeepEqual(recompleted.Tasks[dependent], original) || !strings.Contains(strings.Join(recompleted.TaskProblems[dependent], " "), "completed after") {
		t.Fatal("dependent history changed or its old verdict became trusted after prerequisite recompletion")
	}
	assertReject(Request{Action: "task.verify", TaskID: pending, ExecutionKey: "checker", Outcome: "passed", Evidence: evidence}, "new attempt")
	assertReject(Request{Action: "task.verify", TaskID: pending, ExecutionKey: "checker", Outcome: "failed", Evidence: evidence}, "new attempt")
	assertReject(Request{Action: "task.claim", TaskID: descendant, ExecutionKey: "other", Role: "implementer", SessionID: "descendant"}, "unresolved prerequisites")
	reverifyRequest := Request{Action: "task.reverify", TaskID: dependent, ExecutionKey: "human", Reason: "Review the retained implementation against the recompleted prerequisite", Evidence: evidence,
		ExpectedRevision: &recompleted.Revision, ExpectedCommit: recompleted.AuthorityCommit}
	unguarded := reverifyRequest
	unguarded.ExpectedRevision = nil
	assertReject(unguarded, "expected_revision")
	stale := reverifyRequest
	stale.OperationID = "stale-reverification"
	stale.ExpectedCommit = "different-observation"
	if _, err := s.Apply(stale); !errors.Is(err, ErrStale) {
		t.Fatalf("reverification ignored the observed commit: %v", err)
	}
	accepted := apply(t, s, reverifyRequest).Task
	if !accepted.Submitted || accepted.State != "ready" || accepted.Verification != "pending" ||
		AuthoredTaskDigest(*accepted) != AuthoredTaskDigest(original) ||
		!reflect.DeepEqual(accepted.History[:len(original.History)], original.History) {
		t.Fatalf("reverification lost the original implementation or historical outcomes: %+v", accepted)
	}
	if QueuePosition(snap(t, s), dependent) != 0 {
		t.Fatal("reverification implicitly queued completed work")
	}
	apply(t, s, Request{Action: "queue.add", TaskID: dependent})
	resumed := apply(t, s, Request{Action: "task.resume", TaskID: dependent, ExecutionKey: "checker", Role: "verifier", SessionID: "verifier-dependent-original"})
	if resumed.Task.Claim.SessionID != "verifier-dependent-original" {
		t.Fatal("fresh verification attempt did not retain the provider session")
	}
	apply(t, s, Request{Action: "task.verify", TaskID: dependent, ExecutionKey: "checker", Outcome: "passed", Evidence: evidence})
	settleFixture(t, s, dependent)
	apply(t, s, Request{Action: "task.complete", TaskID: dependent})
	verified := snap(t, s)
	if len(verified.TaskProblems[dependent]) != 0 || len(Eligibility(verified, verified.Tasks[descendant])) != 0 {
		t.Fatal("fresh independent reverification did not unblock the downstream task")
	}
}

func TestReverifyAttestedImportedCompletion(t *testing.T) {
	s, err := OpenProduct(filepath.Join(t.TempDir(), "terminal-import"), "PROJ")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"implementer", "verifier"}, ExpectedRevision: revision(t, s)})
	const upstream, dependent = "PROJ-001111", "PROJ-002222"
	imported := Snapshot{SchemaVersion: SchemaVersion,
		Tasks: map[string]Task{
			upstream: {ID: upstream, Project: "PROJ", Title: "Archived prerequisite", State: "done", Verification: "passed",
				Scope: "Prepare the prerequisite", Steps: []string{"Prepare"}, AcceptanceCriteria: []string{"Prerequisite checked"}},
			dependent: {ID: dependent, Project: "PROJ", Title: "Archived dependent", State: "done", Verification: "passed",
				Scope: "Use the prerequisite", Steps: []string{"Integrate"}, AcceptanceCriteria: []string{"Integration checked"}, Dependencies: []string{upstream}},
		}}
	importReceipt := apply(t, s, Request{Action: "import", Snapshot: &imported, ExpectedRevision: revision(t, s)})
	before := snap(t, s)
	if before.Tasks[dependent].Submitted || before.Tasks[dependent].Verification != "passed" ||
		importReceipt.ImportedSubmissionBaselines[dependent].Scope != imported.Tasks[dependent].Scope {
		t.Fatal("terminal import changed the source verdict or failed to attest its authored handoff")
	}
	apply(t, s, Request{Action: "task.reopen", TaskID: upstream, Reason: "Correct the prerequisite artifact"})
	ready(t, s, upstream)
	apply(t, s, Request{Action: "task.claim", TaskID: upstream, Role: "implementer", SessionID: "new-upstream-implementation"})
	evidence := []Evidence{{Summary: "Independently checked the revised prerequisite"}}
	apply(t, s, Request{Action: "task.submit", TaskID: upstream, Evidence: evidence})
	settleFixture(t, s, upstream)
	apply(t, s, Request{Action: "task.claim", TaskID: upstream, ExecutionKey: "checker", Role: "verifier", SessionID: "upstream-check"})
	apply(t, s, Request{Action: "task.verify", TaskID: upstream, ExecutionKey: "checker", Outcome: "passed", Evidence: evidence})
	settleFixture(t, s, upstream)
	apply(t, s, Request{Action: "task.complete", TaskID: upstream})
	recompleted := snap(t, s)
	if StaleDependencyVerification(recompleted, recompleted.Tasks[dependent]) == "" {
		t.Fatal("terminal imported dependent still appears qualified after prerequisite recompletion")
	}
	reverified := apply(t, s, Request{Action: "task.reverify", TaskID: dependent, Reason: "Check the imported work against the corrected prerequisite",
		Evidence: evidence, ExpectedRevision: &recompleted.Revision, ExpectedCommit: recompleted.AuthorityCommit})
	if !reverified.Task.Submitted || reverified.Task.Verification != "pending" || reverified.Task.Outcome != "" ||
		QueuePosition(snap(t, s), dependent) != 0 || AuthoredTaskDigest(*reverified.Task) != AuthoredTaskDigest(before.Tasks[dependent]) {
		t.Fatalf("reverification did not preserve the attested imported handoff: %+v", reverified.Task)
	}
}

func TestDependencyProofUsesVerifierVerdictBeforeLaterCompletion(t *testing.T) {
	dependency := Task{ID: "DEP", State: "done"}
	dependent := Task{ID: "NEXT", State: "ready", Submitted: true, Verification: "passed", Dependencies: []string{dependency.ID}}
	verdict := Event{OperationID: "check", Revision: 2, Action: "task.verify", TaskID: dependent.ID}
	finished := Event{OperationID: "finish", Revision: 3, Action: "task.complete", TaskID: dependency.ID}
	dependency.History = []Event{finished}
	dependent.History = []Event{verdict}
	snapshot := Snapshot{Revision: 3, Tasks: map[string]Task{dependency.ID: dependency, dependent.ID: dependent}, History: []Event{verdict, finished}}
	if reasons := CompletionReasons(snapshot, dependent); len(reasons) == 0 || !strings.Contains(reasons[0], "completed after") {
		t.Fatalf("completion could cover a stale verifier verdict: %v", reasons)
	}
	if err := submissionFreshness(snapshot, nil, Request{Action: "task.reverify", TaskID: dependent.ID}); err == nil {
		t.Fatal("reverification accepted historical submission without retained authored receipt")
	}
}
