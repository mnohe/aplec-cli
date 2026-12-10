package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var serial atomic.Int64

func apply(t *testing.T, s *Store, r Request) Result {
	t.Helper()
	if r.OperationID == "" {
		r.OperationID = fmt.Sprintf("op-%d", serial.Add(1))
	}
	if r.ExecutionKey == "" {
		r.ExecutionKey = "human"
	}
	if r.ExpectedClaim == "" {
		switch r.Action {
		case "task.submit", "task.verify", "task.wait", "task.pause", "task.park", "task.release", "task.step", "task.steps":
			if v := snap(t, s); v.Tasks[r.TaskID].Claim != nil {
				r.ExpectedClaim = v.Tasks[r.TaskID].Claim.OperationID
			}
		}
	}
	if r.ExpectedCommit == "" {
		switch r.Action {
		case "task.update", "project.update", "stage.update", "policy.set", "import", "ids.migrate":
			r.ExpectedCommit = snap(t, s).AuthorityCommit
		}
	}
	result, err := s.Apply(r)
	if err != nil {
		t.Fatalf("%s: %v", r.Action, err)
	}
	return result
}
func snap(t *testing.T, s *Store) Snapshot {
	t.Helper()
	v, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func revision(t *testing.T, s *Store) *int64 { v := snap(t, s).Revision; return &v }
func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := OpenProduct(path, "PROJ")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	apply(t, s, Request{Action: "policy.set", ExpectedRevision: revision(t, s), Policy: &Policy{Verification: Bool(false)}})
	return s, path
}
func newTask(t *testing.T, s *Store, id string, deps ...string) {
	t.Helper()
	apply(t, s, Request{Action: "task.create", Task: &Task{ID: id, Project: "PROJ", Title: id, Scope: "Deliver a checked result", Steps: []string{"Implement", "Check"}, AcceptanceCriteria: []string{"Checks pass"}, Dependencies: deps}})
}
func ready(t *testing.T, s *Store, id string) {
	t.Helper()
	if current := snap(t, s); SpecificationStatus(current, current.Tasks[id]) != "planned" {
		apply(t, s, Request{Action: "task.planned", TaskID: id})
	}
	if QueuePosition(snap(t, s), id) == 0 {
		apply(t, s, Request{Action: "queue.add", TaskID: id})
	}
}
func claim(t *testing.T, s *Store, id, actor, role string) {
	t.Helper()
	current := snap(t, s)
	if SpecificationStatus(current, current.Tasks[id]) != "planned" {
		apply(t, s, Request{Action: "task.planned", TaskID: id})
		current = snap(t, s)
	}
	if role == "verifier" && !VerificationEnabled(current, current.Tasks[id]) {
		apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, ExpectedRevision: &current.Revision, ExpectedCommit: current.AuthorityCommit})
		current = snap(t, s)
	}
	// These domain fixtures launch no processes. Finish their previous simulated
	// outcome explicitly before acquiring another fixture attempt.
	if old := current.Tasks[id].Claim; old != nil && (old.Retired || old.Yielded) {
		apply(t, s, Request{Action: "task.settle", TaskID: id, ExpectedClaim: old.OperationID, Reason: "Previous simulated fixture execution has stopped"})
	}
	if QueuePosition(snap(t, s), id) == 0 {
		apply(t, s, Request{Action: "queue.add", TaskID: id})
	}
	apply(t, s, Request{Action: "task.claim", TaskID: id, ExecutionKey: actor, Role: role, SessionID: actor + "-session"})
}
func submit(t *testing.T, s *Store, id string) {
	apply(t, s, Request{Action: "task.submit", TaskID: id, ExecutionKey: "worker", Evidence: []Evidence{{Summary: "Checked the result", Reference: "disposable/worktree"}}})
	settleFixture(t, s, id)
}
func settleFixture(t *testing.T, s *Store, id string) {
	t.Helper()
	if attempt := snap(t, s).Tasks[id].Claim; attempt != nil {
		apply(t, s, Request{Action: "task.settle", TaskID: id, ExpectedClaim: attempt.OperationID, Reason: "Simulated domain fixture execution and cleanup have stopped"})
	}
}
func rejects(t *testing.T, s *Store, r Request) {
	t.Helper()
	before := snap(t, s).Revision
	if r.OperationID == "" {
		r.OperationID = fmt.Sprintf("reject-%d", serial.Add(1))
	}
	if r.ExpectedCommit == "" {
		switch r.Action {
		case "task.update", "project.update", "stage.update", "policy.set", "import", "ids.migrate":
			r.ExpectedCommit = snap(t, s).AuthorityCommit
		}
	}
	if _, err := s.Apply(r); err == nil {
		t.Fatalf("%s unexpectedly succeeded", r.Action)
	}
	if after := snap(t, s).Revision; after != before {
		t.Fatalf("rejected operation changed revision: %d -> %d", before, after)
	}
}

func TestDefaultLifecycleAndRestart(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-000001")
	ready(t, s, "PROJ-000001")
	claim(t, s, "PROJ-000001", "worker", "implementer")
	apply(t, s, Request{Action: "task.pause", ExecutionKey: "worker", TaskID: "PROJ-000001", Reason: "Question: which output format?"})
	paused := snap(t, s).Tasks["PROJ-000001"]
	if paused.Claim == nil || !paused.Claim.Yielded || paused.SessionID != "worker-session" {
		t.Fatal("pause lost retained custody or conversation context")
	}
	settleFixture(t, s, "PROJ-000001")
	apply(t, s, Request{Action: "task.answer", TaskID: "PROJ-000001", GateID: paused.WaitGate.ID, Reason: "Use JSON"})
	apply(t, s, Request{Action: "task.resume", TaskID: "PROJ-000001", ExecutionKey: "worker"})
	submit(t, s, "PROJ-000001")
	state := snap(t, s)
	if state.Tasks["PROJ-000001"].Verification != "skipped" {
		t.Fatal("default introduced an additional check phase")
	}
	apply(t, s, Request{Action: "task.complete", TaskID: "PROJ-000001", ExecutionKey: "worker"})
	storeID := state.StoreID
	s.Close()
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	state = snap(t, reopened)
	if state.StoreID != storeID || state.Tasks["PROJ-000001"].State != "done" || len(state.Tasks["PROJ-000001"].History) < 7 {
		t.Fatal("state or history failed to persist")
	}
}

func TestAtomicCompetingClaims(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-000001")
	ready(t, s, "PROJ-000001")
	const count = 12
	stores := make([]*Store, count)
	for i := range stores {
		var err error
		stores[i], err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer stores[i].Close()
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var wins atomic.Int32
	for i, store := range stores {
		wg.Add(1)
		go func(i int, store *Store) {
			defer wg.Done()
			<-start
			_, err := store.Apply(Request{OperationID: fmt.Sprintf("claim-%d", i), Action: "task.claim", ExecutionKey: "worker", TaskID: "PROJ-000001", Role: "implementer", SessionID: fmt.Sprintf("session-%d", i)})
			if err == nil {
				wins.Add(1)
			} else if !errors.Is(err, ErrInvalid) {
				t.Errorf("unexpected claim error: %v", err)
			}
		}(i, store)
	}
	close(start)
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("got %d claim winners", wins.Load())
	}
	state := snap(t, s)
	if state.Tasks["PROJ-000001"].Claim == nil {
		t.Fatal("winning claim missing")
	}
}

func TestReceiptRetryAndStaleReplacement(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-000001")
	r := Request{OperationID: "retry-stable", Action: "task.planned", TaskID: "PROJ-000001", ExecutionKey: "worker", ExpectedRevision: revision(t, s)}
	first, err := s.Apply(r)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, s, Request{Action: "task.note", TaskID: "PROJ-000001", Reason: "later event"})
	again, err := s.Apply(r)
	if err != nil || again.Revision != first.Revision {
		t.Fatalf("retry outcome changed: %+v %v", again, err)
	}
	r.Reason = "different input"
	if _, err = s.Apply(r); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected id conflict, got %v", err)
	}
	observed := snap(t, s)
	task := observed.Tasks["PROJ-000001"]
	stale := int64(1)
	if _, err = s.Apply(Request{OperationID: "stale", Action: "task.update", ExecutionKey: "human", Task: &task, ExpectedRevision: &stale, ExpectedCommit: observed.AuthorityCommit}); !errors.Is(err, ErrStale) {
		t.Fatalf("expected stale rejection, got %v", err)
	}
}

func TestDependenciesRejectUnknownCyclesAndBlockUntilDone(t *testing.T) {
	s, _ := newStore(t)
	rejects(t, s, Request{Action: "task.create", ExecutionKey: "worker", Task: &Task{ID: "bad", Project: "PROJ", Title: "Bad", Dependencies: []string{"missing"}}})
	newTask(t, s, "PROJ-000001")
	newTask(t, s, "PROJ-000002", "PROJ-000001")
	task := snap(t, s).Tasks["PROJ-000001"]
	task.Dependencies = []string{"PROJ-000002"}
	rejects(t, s, Request{Action: "task.update", ExecutionKey: "worker", Task: &task, ExpectedRevision: revision(t, s)})
	ready(t, s, "PROJ-000002")
	rejects(t, s, Request{Action: "task.claim", ExecutionKey: "worker", TaskID: "PROJ-000002", SessionID: "blocked"})
	ready(t, s, "PROJ-000001")
	claim(t, s, "PROJ-000001", "worker", "implementer")
	submit(t, s, "PROJ-000001")
	apply(t, s, Request{Action: "task.complete", TaskID: "PROJ-000001", ExecutionKey: "worker"})
	claim(t, s, "PROJ-000002", "other", "implementer")
}

func TestSharedStageReviewAndEditsInvalidateChecks(t *testing.T) {
	s, _ := newStore(t)
	apply(t, s, Request{Action: "stage.create", Stage: &Stage{ID: "S", Title: "Shared review", Policy: &Policy{Review: Bool(true), Environment: Bool(true)}}})
	for _, id := range []string{"PROJ-000001", "PROJ-000002"} {
		newTask(t, s, id)
		task := snap(t, s).Tasks[id]
		task.StageID = "S"
		apply(t, s, Request{Action: "task.update", Task: &task, ExpectedRevision: revision(t, s)})
		ready(t, s, id)
		claim(t, s, id, "worker", "implementer")
		submit(t, s, id)
	}
	rejects(t, s, Request{Action: "task.complete", ExecutionKey: "worker", TaskID: "PROJ-000001"})
	apply(t, s, Request{Action: "stage.environment", StageID: "S", Reason: "Shared disposable environment ready"})
	apply(t, s, Request{Action: "stage.review", StageID: "S", Outcome: "passed", Reason: "Reviewed both results"})
	task := snap(t, s).Tasks["PROJ-000001"]
	task.Scope = "Changed acceptance target"
	apply(t, s, Request{Action: "task.update", Task: &task, ExpectedRevision: revision(t, s)})
	state := snap(t, s)
	if state.Tasks["PROJ-000001"].Submitted || state.Tasks["PROJ-000001"].Review != "" || state.Tasks["PROJ-000002"].Review != "passed" {
		t.Fatal("editing did not invalidate only the changed result")
	}
	apply(t, s, Request{Action: "task.complete", ExecutionKey: "worker", TaskID: "PROJ-000002"})
}

func TestBackupRestorePreservesReceiptsAndRefusesOverwrite(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-000001")
	apply(t, s, Request{Action: "task.planned", TaskID: "PROJ-000001"})
	req := Request{OperationID: "backed-op", Action: "queue.add", ExecutionKey: "worker", TaskID: "PROJ-000001"}
	result, err := s.Apply(req)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "backup.json")
	if err = s.Backup(path); err != nil {
		t.Fatal(err)
	}
	if err = s.Backup(path); err == nil {
		t.Fatal("backup overwrote an existing file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(t.TempDir(), "restored.db")
	if err = Restore(restored, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if err = Restore(restored, bytes.NewReader(raw)); err == nil {
		t.Fatal("restore overwrote live state")
	}
	other, err := Open(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	got, err := other.Apply(req)
	if err != nil || !sameSemantic(got, result) || result.Queue == nil || len(result.Queue.Tasks) != 1 || result.Queue.Tasks[0] != "PROJ-000001" {
		t.Fatalf("restored receipt mismatch: %+v %v", got, err)
	}
	if snap(t, other).Revision != result.Revision {
		t.Fatal("retry changed restored store")
	}
	var exported bytes.Buffer
	if err = other.Export(&exported); err != nil {
		t.Fatal(err)
	}
	var state Snapshot
	if err = json.Unmarshal(exported.Bytes(), &state); err != nil || state.StoreID != result.StoreID {
		t.Fatal("export not valid snapshot")
	}
}

func TestUnsupportedSchemaIsRejected(t *testing.T) {
	s, path := newStore(t)
	publishTestFiles(t, path, func(files map[string]canonicalFile) {
		f := files[markerPath]
		f.Data = bytes.Replace(f.Data, []byte(fmt.Sprintf("schema_version: %d", SchemaVersion)), []byte("schema_version: 99"), 1)
		files[markerPath] = f
	})
	s.Close()
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("unsupported schema accepted: %v", err)
	}
}

func TestCrashHelper(t *testing.T) {
	mode := os.Getenv("APLEC_CRASH_HELPER")
	if mode == "" {
		return
	}
	s, err := Open(os.Getenv("APLEC_CRASH_DB"))
	if err != nil {
		os.Exit(81)
	}
	if mode == "before" {
		s.beforePublish = func() { os.Exit(73) }
	}
	_, err = s.Apply(Request{OperationID: "crash-committed", Action: "task.note", ExecutionKey: "worker", TaskID: "PROJ-000001", Reason: "committed before client disappeared"})
	if err != nil {
		os.Exit(84)
	}
	os.Exit(73)
}
func TestProcessInterruptionBeforeAndAfterCommit(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-000001")
	before := snap(t, s).Revision
	for _, mode := range []string{"before", "after"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelper$")
		cmd.Env = append(os.Environ(), "APLEC_CRASH_HELPER="+mode, "APLEC_CRASH_DB="+path)
		if err := cmd.Run(); err == nil {
			t.Fatal("crash helper did not exit")
		} else {
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != 73 {
				t.Fatalf("helper failed unexpectedly: %v", err)
			}
		}
		if mode == "before" && snap(t, s).Revision != before {
			t.Fatal("uncommitted interrupted mutation persisted")
		}
	}
	if snap(t, s).Revision != before+1 {
		t.Fatal("committed interrupted mutation missing")
	}
	result, err := s.Apply(Request{OperationID: "crash-committed", Action: "task.note", ExecutionKey: "worker", TaskID: "PROJ-000001", Reason: "committed before client disappeared"})
	if err != nil || result.Revision != before+1 || snap(t, s).Revision != before+1 {
		t.Fatalf("unknown-outcome retry duplicated or lost mutation: %v", err)
	}
}

func TestImportPreservesQuarantineAndProvenance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "import.db")
	s, err := OpenProduct(path, "PROJ")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	imported := Snapshot{SchemaVersion: SchemaVersion, Tasks: map[string]Task{"PROJ-000001": {ID: "PROJ-000001", Project: "PROJ", Title: "Unresolved", State: "paused", Dependencies: []string{"missing"}, Unresolved: []string{"unknown dependency"}, History: []Event{{Action: "source.claim", Reason: "historical evidence"}}, Provenance: json.RawMessage("{\"source\":\"fixture\"}")}}}
	apply(t, s, Request{Action: "import", Snapshot: &imported, ExpectedRevision: revision(t, s)})
	state := snap(t, s)
	task := state.Tasks["PROJ-000001"]
	if len(task.History) != 1 || len(task.Provenance) == 0 || len(Eligibility(state, task)) == 0 {
		t.Fatal("import lost evidence or allowed unsafe dispatch")
	}
	rejects(t, s, Request{Action: "task.planned", ExecutionKey: "human", TaskID: "PROJ-000001"})
}

func TestVerificationPolicyChangeAndExplicitSkip(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-000001")
	ready(t, s, "PROJ-000001")
	claim(t, s, "PROJ-000001", "worker", "implementer")
	submit(t, s, "PROJ-000001")
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"codex"}, ExpectedRevision: revision(t, s)})
	if got := snap(t, s).Tasks["PROJ-000001"].Verification; got != "pending" {
		t.Fatalf("newly available verification is %s", got)
	}
	rejects(t, s, Request{Action: "task.verification.skip", TaskID: "PROJ-000001"})
	apply(t, s, Request{Action: "task.verification.skip", TaskID: "PROJ-000001", Reason: "Supervisor accepts documented exception"})
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(false)}, ExpectedRevision: revision(t, s)})
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, ExpectedRevision: revision(t, s)})
	task := snap(t, s).Tasks["PROJ-000001"]
	if !task.VerificationWaived || task.Verification != "skipped" {
		t.Fatal("configuration change erased authorized skip")
	}
	apply(t, s, Request{Action: "task.complete", ExecutionKey: "worker", TaskID: "PROJ-000001"})
}

func TestIncompleteTaskCannotBecomeReady(t *testing.T) {
	s, _ := newStore(t)
	apply(t, s, Request{Action: "task.create", Task: &Task{ID: "PROJ-000001", Project: "PROJ", Title: "Incomplete"}})
	rejects(t, s, Request{Action: "task.planned", TaskID: "PROJ-000001", ExecutionKey: "worker"})
	task := snap(t, s).Tasks["PROJ-000001"]
	task.Scope = "Scope"
	task.Steps = []string{"Do work"}
	task.AcceptanceCriteria = []string{" "}
	apply(t, s, Request{Action: "task.update", ExecutionKey: "worker", Task: &task, ExpectedRevision: revision(t, s)})
	rejects(t, s, Request{Action: "task.planned", TaskID: "PROJ-000001", ExecutionKey: "worker"})
}

func TestReadSnapshotDoesNotInitializeOrChangeFiles(t *testing.T) {
	s, path := newStore(t)
	expected := snap(t, s)
	before, files, _ := authorityFiles(t, path)
	indexBefore, _ := os.ReadFile(filepath.Join(path, ".git", "index"))
	got, err := ReadSnapshot(path)
	if err != nil || got.StoreID != expected.StoreID || got.Revision != expected.Revision {
		t.Fatalf("read snapshot: %+v %v", got, err)
	}
	after, afterFiles, _ := authorityFiles(t, path)
	indexAfter, _ := os.ReadFile(filepath.Join(path, ".git", "index"))
	if before.Commit != after.Commit || !sameSemantic(files, afterFiles) || !bytes.Equal(indexBefore, indexAfter) {
		t.Fatal("read changed committed files or index")
	}
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty # store")
	if err = os.Mkdir(empty, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = ReadSnapshot(empty); err == nil {
		t.Fatal("empty directory accepted")
	}
	missing := filepath.Join(dir, "missing")
	if _, err = ReadSnapshot(missing); err == nil {
		t.Fatal("missing store accepted")
	}
	if _, err = os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("read created missing store")
	}
}
func TestOpenRefusesUnknownExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "historical.db")
	original := []byte("SQLite format 3\x00Historical evidence")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("legacy binary file accepted")
	}
	if _, err := ReadSnapshot(path); err == nil {
		t.Fatal("legacy binary file read as canonical")
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(original, after) {
		t.Fatal("historical file changed")
	}
}

func TestTerminalTaskCannotBypassExplicitReopen(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-000001")
	ready(t, s, "PROJ-000001")
	claim(t, s, "PROJ-000001", "worker", "implementer")
	submit(t, s, "PROJ-000001")
	apply(t, s, Request{Action: "task.complete", ExecutionKey: "worker", TaskID: "PROJ-000001"})
	for _, action := range []string{"task.review", "task.verification.skip", "task.environment", "task.pr", "task.merge", "task.pause", "task.resume", "task.planned", "task.claim", "task.submit", "task.verify", "task.complete", "task.cancel"} {
		rejects(t, s, Request{Action: action, ExecutionKey: "human", TaskID: "PROJ-000001", Outcome: "changes-requested", Reason: "must reopen explicitly", Evidence: []Evidence{{Summary: "evidence"}}, SessionID: "session"})
	}
	apply(t, s, Request{Action: "task.note", TaskID: "PROJ-000001", Reason: "Annotation after completion"})
	if snap(t, s).Tasks["PROJ-000001"].State != "done" {
		t.Fatal("annotation reopened completed task")
	}
	apply(t, s, Request{Action: "task.reopen", TaskID: "PROJ-000001", Reason: "Explicit new work"})
	apply(t, s, Request{Action: "task.cancel", TaskID: "PROJ-000001", Reason: "No longer needed"})
	rejects(t, s, Request{Action: "task.verification.skip", ExecutionKey: "human", TaskID: "PROJ-000001", Reason: "not a reopen"})
}

func TestEmptyEvidenceCannotSatisfySubmissionVerificationOrClosure(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-000001")
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"codex", "claude"}, ExpectedRevision: revision(t, s)})
	ready(t, s, "PROJ-000001")
	claim(t, s, "PROJ-000001", "worker", "implementer")
	rejects(t, s, Request{Action: "task.submit", ExecutionKey: "worker", TaskID: "PROJ-000001", Evidence: []Evidence{{Summary: " \t\n", Reference: "a pointer alone is not a result"}}})
	submit(t, s, "PROJ-000001")
	claim(t, s, "PROJ-000001", "checker", "verifier")
	rejects(t, s, Request{Action: "task.verify", ExecutionKey: "checker", TaskID: "PROJ-000001", Outcome: "passed", Evidence: []Evidence{{Summary: ""}}})
	apply(t, s, Request{Action: "task.verify", ExecutionKey: "checker", TaskID: "PROJ-000001", Outcome: "passed", Evidence: []Evidence{{Summary: "Independent checks pass"}}})
	settleFixture(t, s, "PROJ-000001")
	for _, action := range []string{"task.review", "task.environment", "task.pr", "task.merge"} {
		rejects(t, s, Request{Action: action, ExecutionKey: "human", TaskID: "PROJ-000001", Outcome: "passed", Reason: "nonblank reason does not make empty evidence valid", Evidence: []Evidence{{Summary: "  "}}})
	}
}

func TestRestoreCrashHelper(t *testing.T) {
	stage := os.Getenv("APLEC_RESTORE_CRASH_STAGE")
	if stage == "" {
		return
	}
	f, err := os.Open(os.Getenv("APLEC_RESTORE_SOURCE"))
	if err != nil {
		os.Exit(85)
	}
	defer f.Close()
	err = restore(os.Getenv("APLEC_RESTORE_TARGET"), f, func(at string) {
		if at == stage {
			os.Exit(74)
		}
	})
	if err != nil {
		os.Exit(86)
	}
	os.Exit(87)
}

func TestRestoreInterruptionNeverExposesPartialDestination(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-000001")
	ready(t, s, "PROJ-000001")
	expected := snap(t, s)
	backupPath := filepath.Join(t.TempDir(), "backup.json")
	if err := s.Backup(backupPath); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"initialized", "committed", "before_publish", "published"} {
		t.Run(stage, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "restore.db")
			cmd := exec.Command(os.Args[0], "-test.run=^TestRestoreCrashHelper$")
			cmd.Env = append(os.Environ(), "APLEC_RESTORE_CRASH_STAGE="+stage, "APLEC_RESTORE_SOURCE="+backupPath, "APLEC_RESTORE_TARGET="+target)
			err := cmd.Run()
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != 74 {
				t.Fatalf("helper did not reach crash point: %v", err)
			}
			if stage != "published" {
				if _, err = os.Stat(target); !os.IsNotExist(err) {
					t.Fatalf("partial destination became visible at %s: %v", stage, err)
				}
				if err = Restore(target, bytes.NewReader(data)); err != nil {
					t.Fatalf("retry after interrupted restore: %v", err)
				}
			}
			got, err := ReadSnapshot(target)
			if err != nil || got.StoreID != expected.StoreID || got.Revision != expected.Revision || got.Tasks["PROJ-000001"].State != "ready" {
				t.Fatalf("incomplete restored destination: %+v %v", got, err)
			}
		})
	}
}

func TestRestoreRejectsReceiptsBeforeCreatingFilesAndNeverOverwritesRace(t *testing.T) {
	s, _ := newStore(t)
	path := filepath.Join(t.TempDir(), "backup.json")
	if err := s.Backup(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var b backup
	if err = json.Unmarshal(data, &b); err != nil {
		t.Fatal(err)
	}
	b.BundleSHA256 = "not a SHA-256 digest"
	bad, _ := json.Marshal(b)
	dir := t.TempDir()
	target := filepath.Join(dir, "destination.db")
	if err = Restore(target, bytes.NewReader(bad)); err == nil {
		t.Fatal("corrupt receipts accepted")
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 0 {
		t.Fatal("invalid backup created destination artifacts")
	}
	sentinel := []byte("another creator owns this destination")
	err = restore(target, bytes.NewReader(data), func(stage string) {
		if stage == "before_publish" {
			if err := os.WriteFile(target, sentinel, 0600); err != nil {
				t.Fatal(err)
			}
		}
	})
	if err == nil {
		t.Fatal("concurrent destination was overwritten")
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, sentinel) {
		t.Fatal("concurrent destination changed")
	}
}

func TestVerifierQuestionOrBlockResumesExplicitRoleAndSession(t *testing.T) {
	for _, reason := range []string{"Question: choose the expected output", "Blocked: temporary review dependency"} {
		for _, verdict := range []string{"passed", "failed"} {
			t.Run(reason+"/"+verdict, func(t *testing.T) {
				s, _ := newStore(t)
				apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"cli-a", "cli-b"}, ExpectedRevision: revision(t, s)})
				newTask(t, s, "PROJ-000001")
				ready(t, s, "PROJ-000001")
				claim(t, s, "PROJ-000001", "worker", "implementer")
				submit(t, s, "PROJ-000001")
				claim(t, s, "PROJ-000001", "checker", "verifier")
				apply(t, s, Request{Action: "task.pause", ExecutionKey: "checker", TaskID: "PROJ-000001", Reason: reason})
				rejects(t, s, Request{Action: "task.resume", ExecutionKey: "checker", TaskID: "PROJ-000001"})
				rejects(t, s, Request{Action: "task.resume", ExecutionKey: "worker", TaskID: "PROJ-000001", Role: "verifier"})
				settleFixture(t, s, "PROJ-000001")
				apply(t, s, Request{Action: "task.answer", TaskID: "PROJ-000001", GateID: snap(t, s).Tasks["PROJ-000001"].WaitGate.ID, Reason: "human supplied the missing answer or cleared the dependency"})
				resumed := apply(t, s, Request{Action: "task.resume", ExecutionKey: "checker", TaskID: "PROJ-000001", Role: "verifier"}).Task
				if !resumed.Submitted || resumed.Verification != "pending" || resumed.Claim == nil || resumed.Claim.Role != "verifier" || resumed.Claim.SessionID != "checker-session" || len(resumed.Implementers) != 1 || resumed.Implementers[0] != "worker" {
					t.Fatalf("verification context lost: %+v", resumed)
				}
				reviewed := apply(t, s, Request{Action: "task.verify", ExecutionKey: "checker", TaskID: "PROJ-000001", Outcome: verdict, Evidence: []Evidence{{Summary: "independent result checked"}}}).Task
				if reviewed.Claim == nil || !reviewed.Claim.Yielded || reviewed.Verification != verdict {
					t.Fatalf("verdict not retained: %+v", reviewed)
				}
				settleFixture(t, s, "PROJ-000001")
				settled := snap(t, s).Tasks["PROJ-000001"]
				reviewed = &settled
				if verdict == "passed" {
					apply(t, s, Request{Action: "task.complete", ExecutionKey: "worker", TaskID: "PROJ-000001"})
				} else if reviewed.Submitted || reviewed.State != "ready" {
					t.Fatal("rejected verification did not request correction")
				}
			})
		}
	}
}
func TestVerifierTimedWaitBlocksEarlyClaimAndResume(t *testing.T) {
	for _, action := range []string{"task.claim", "task.resume"} {
		for _, future := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/future=%v", action, future), func(t *testing.T) {
				s, _ := newStore(t)
				apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"cli-a", "cli-b"}, ExpectedRevision: revision(t, s)})
				newTask(t, s, "PROJ-000001")
				ready(t, s, "PROJ-000001")
				claim(t, s, "PROJ-000001", "worker", "implementer")
				submit(t, s, "PROJ-000001")
				claim(t, s, "PROJ-000001", "checker", "verifier")
				delta := -time.Minute
				if future {
					delta = time.Hour
				}
				when := time.Now().Add(delta).UTC().Format(time.RFC3339Nano)
				apply(t, s, Request{Action: "task.pause", ExecutionKey: "checker", TaskID: "PROJ-000001", Reason: "waiting for review dependency", RetryAt: when})
				settleFixture(t, s, "PROJ-000001")
				request := Request{Action: action, ExecutionKey: "checker", TaskID: "PROJ-000001", GateID: snap(t, s).Tasks["PROJ-000001"].WaitGate.ID, Role: "verifier", SessionID: "checker-session"}
				if future {
					rejects(t, s, request)
					task := snap(t, s).Tasks["PROJ-000001"]
					if task.Claim != nil || task.RetryAt != when || !task.Submitted || task.Verification != "pending" {
						t.Fatal("early verifier dispatch changed wait")
					}
				} else {
					apply(t, s, request)
					task := snap(t, s).Tasks["PROJ-000001"]
					if task.Claim == nil || task.Claim.Role != "verifier" || task.RetryAt != "" {
						t.Fatal("due verifier did not resume")
					}
				}
			})
		}
	}
}
