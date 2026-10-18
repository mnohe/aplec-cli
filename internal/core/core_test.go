package core

import (
	"bytes"
	"database/sql"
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
	if r.ActorID == "" {
		r.ActorID = "human"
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
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	apply(t, s, Request{Action: "actor.register", Actor: &Actor{ID: "human", Kind: "human"}})
	for _, id := range []string{"worker", "checker", "other"} {
		apply(t, s, Request{Action: "actor.register", Actor: &Actor{ID: id, Kind: "agent"}})
	}
	apply(t, s, Request{Action: "project.create", Project: &Project{ID: "PROJ", Title: "Project"}})
	return s, path
}
func newTask(t *testing.T, s *Store, id string, deps ...string) {
	t.Helper()
	apply(t, s, Request{Action: "task.create", Task: &Task{ID: id, ProjectID: "PROJ", Title: id, Scope: "Deliver a checked result", Steps: []string{"Implement", "Check"}, AcceptanceCriteria: []string{"Checks pass"}, Dependencies: deps}})
}
func ready(t *testing.T, s *Store, id string) { apply(t, s, Request{Action: "task.ready", TaskID: id}) }
func claim(t *testing.T, s *Store, id, actor, role string) {
	apply(t, s, Request{Action: "task.claim", TaskID: id, ActorID: actor, Role: role, SessionID: actor + "-session"})
}
func submit(t *testing.T, s *Store, id string) {
	apply(t, s, Request{Action: "task.submit", TaskID: id, ActorID: "worker", Evidence: []Evidence{{Summary: "Checked the result", Reference: "disposable/worktree"}}})
}
func rejects(t *testing.T, s *Store, r Request) {
	t.Helper()
	before := snap(t, s).Revision
	if r.OperationID == "" {
		r.OperationID = fmt.Sprintf("reject-%d", serial.Add(1))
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
	newTask(t, s, "PROJ-0001")
	ready(t, s, "PROJ-0001")
	claim(t, s, "PROJ-0001", "worker", "implementer")
	apply(t, s, Request{Action: "task.pause", ActorID: "worker", TaskID: "PROJ-0001", Reason: "Question: which output format?"})
	paused := snap(t, s).Tasks["PROJ-0001"]
	if paused.Claim != nil || paused.SessionID != "worker-session" {
		t.Fatal("pause lost context or retained active claim")
	}
	apply(t, s, Request{Action: "task.note", TaskID: "PROJ-0001", Reason: "Use JSON"})
	apply(t, s, Request{Action: "task.resume", TaskID: "PROJ-0001", ActorID: "worker"})
	submit(t, s, "PROJ-0001")
	state := snap(t, s)
	if state.Tasks["PROJ-0001"].Verification != "unavailable" {
		t.Fatal("default must record unavailable verification")
	}
	apply(t, s, Request{Action: "task.complete", TaskID: "PROJ-0001", ActorID: "worker"})
	storeID := state.StoreID
	s.Close()
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	state = snap(t, reopened)
	if state.StoreID != storeID || state.Tasks["PROJ-0001"].State != "done" || len(state.Tasks["PROJ-0001"].History) < 7 {
		t.Fatal("state or history failed to persist")
	}
}

func TestAtomicCompetingClaims(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-0001")
	ready(t, s, "PROJ-0001")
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
			_, err := store.Apply(Request{OperationID: fmt.Sprintf("claim-%d", i), Action: "task.claim", ActorID: "worker", TaskID: "PROJ-0001", Role: "implementer", SessionID: fmt.Sprintf("session-%d", i)})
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
	if state.Tasks["PROJ-0001"].Claim == nil {
		t.Fatal("winning claim missing")
	}
}

func TestReceiptRetryAndStaleReplacement(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-0001")
	r := Request{OperationID: "retry-stable", Action: "task.ready", TaskID: "PROJ-0001", ActorID: "worker", ExpectedRevision: revision(t, s)}
	first, err := s.Apply(r)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, s, Request{Action: "task.note", TaskID: "PROJ-0001", Reason: "later event"})
	again, err := s.Apply(r)
	if err != nil || again.Revision != first.Revision {
		t.Fatalf("retry outcome changed: %+v %v", again, err)
	}
	r.Reason = "different input"
	if _, err = s.Apply(r); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected id conflict, got %v", err)
	}
	task := snap(t, s).Tasks["PROJ-0001"]
	stale := int64(1)
	if _, err = s.Apply(Request{OperationID: "stale", Action: "task.update", ActorID: "human", Task: &task, ExpectedRevision: &stale}); !errors.Is(err, ErrStale) {
		t.Fatalf("expected stale rejection, got %v", err)
	}
}

func TestDependenciesRejectUnknownCyclesAndBlockUntilDone(t *testing.T) {
	s, _ := newStore(t)
	rejects(t, s, Request{Action: "task.create", ActorID: "worker", Task: &Task{ID: "bad", ProjectID: "PROJ", Title: "Bad", Dependencies: []string{"missing"}}})
	newTask(t, s, "PROJ-0001")
	newTask(t, s, "PROJ-0002", "PROJ-0001")
	task := snap(t, s).Tasks["PROJ-0001"]
	task.Dependencies = []string{"PROJ-0002"}
	rejects(t, s, Request{Action: "task.update", ActorID: "worker", Task: &task, ExpectedRevision: revision(t, s)})
	ready(t, s, "PROJ-0002")
	rejects(t, s, Request{Action: "task.claim", ActorID: "worker", TaskID: "PROJ-0002", SessionID: "blocked"})
	ready(t, s, "PROJ-0001")
	claim(t, s, "PROJ-0001", "worker", "implementer")
	submit(t, s, "PROJ-0001")
	apply(t, s, Request{Action: "task.complete", TaskID: "PROJ-0001", ActorID: "worker"})
	claim(t, s, "PROJ-0002", "other", "implementer")
}

func TestAuthorityAndIndependentVerification(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-0001")
	rejects(t, s, Request{Action: "grant.create", ActorID: "unknown", Grant: &Grant{ID: "fake", Recipient: "unknown", Role: "supervisor", Reason: "self grant"}})
	rejects(t, s, Request{Action: "grant.create", ActorID: "worker", Grant: &Grant{ID: "self", Recipient: "worker", Role: "supervisor", Reason: "self grant"}})
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{}, AgentCLIs: []string{"codex", "claude"}, ExpectedRevision: revision(t, s)})
	ready(t, s, "PROJ-0001")
	claim(t, s, "PROJ-0001", "worker", "implementer")
	submit(t, s, "PROJ-0001")
	rejects(t, s, Request{Action: "task.complete", ActorID: "worker", TaskID: "PROJ-0001"})
	rejects(t, s, Request{Action: "task.claim", ActorID: "worker", TaskID: "PROJ-0001", Role: "verifier", SessionID: "self-review"})
	claim(t, s, "PROJ-0001", "checker", "verifier")
	apply(t, s, Request{Action: "task.verify", ActorID: "checker", TaskID: "PROJ-0001", Outcome: "failed", Evidence: []Evidence{{Summary: "Correction needed"}}})
	apply(t, s, Request{Action: "task.resume", ActorID: "worker", TaskID: "PROJ-0001"})
	if got := snap(t, s).Tasks["PROJ-0001"].Claim.SessionID; got != "worker-session" {
		t.Fatalf("resumed wrong provider session: %s", got)
	}
	submit(t, s, "PROJ-0001")
	apply(t, s, Request{Action: "grant.create", Grant: &Grant{ID: "waiver", Recipient: "worker", TaskID: "PROJ-0001", Role: "same-task-verification", Reason: "Supervisor-approved exception"}})
	claim(t, s, "PROJ-0001", "worker", "verifier")
	apply(t, s, Request{Action: "task.verify", ActorID: "worker", TaskID: "PROJ-0001", Outcome: "passed", Evidence: []Evidence{{Summary: "Checks pass after correction"}}})
	apply(t, s, Request{Action: "task.complete", ActorID: "worker", TaskID: "PROJ-0001"})
	if len(snap(t, s).Tasks["PROJ-0001"].Evidence) != 4 {
		t.Fatal("earlier attempts/evidence were lost")
	}
}

func TestScopedGrantCannotExpandItself(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-0001")
	apply(t, s, Request{Action: "grant.create", Grant: &Grant{ID: "scoped", Recipient: "worker", TaskID: "PROJ-0001", Role: "supervisor", Reason: "Manage this task"}})
	rejects(t, s, Request{Action: "grant.create", ActorID: "worker", Grant: &Grant{ID: "expanded", Recipient: "worker", Role: "supervisor", Reason: "become global"}})
	rejects(t, s, Request{Action: "actor.register", ActorID: "worker", Actor: &Actor{ID: "new-human", Kind: "human"}})
	rejects(t, s, Request{Action: "policy.set", ActorID: "worker", Policy: &Policy{Verification: Bool(false)}, ExpectedRevision: revision(t, s)})
}

func TestSharedStageReviewAndEditsInvalidateChecks(t *testing.T) {
	s, _ := newStore(t)
	apply(t, s, Request{Action: "stage.create", Stage: &Stage{ID: "S", ProjectID: "PROJ", Title: "Shared review", Policy: &Policy{Review: Bool(true), Environment: Bool(true)}}})
	for _, id := range []string{"PROJ-0001", "PROJ-0002"} {
		newTask(t, s, id)
		task := snap(t, s).Tasks[id]
		task.StageID = "S"
		apply(t, s, Request{Action: "task.update", Task: &task, ExpectedRevision: revision(t, s)})
		ready(t, s, id)
		claim(t, s, id, "worker", "implementer")
		submit(t, s, id)
	}
	rejects(t, s, Request{Action: "task.complete", ActorID: "worker", TaskID: "PROJ-0001"})
	apply(t, s, Request{Action: "stage.environment", StageID: "S", Reason: "Shared disposable environment ready"})
	apply(t, s, Request{Action: "stage.review", StageID: "S", Outcome: "passed", Reason: "Reviewed both results"})
	task := snap(t, s).Tasks["PROJ-0001"]
	task.Scope = "Changed acceptance target"
	apply(t, s, Request{Action: "task.update", Task: &task, ExpectedRevision: revision(t, s)})
	state := snap(t, s)
	if state.Tasks["PROJ-0001"].Submitted || state.Tasks["PROJ-0001"].Review != "" || state.Tasks["PROJ-0002"].Review != "passed" {
		t.Fatal("editing did not invalidate only the changed result")
	}
	apply(t, s, Request{Action: "task.complete", ActorID: "worker", TaskID: "PROJ-0002"})
}

func TestBackupRestorePreservesReceiptsAndRefusesOverwrite(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-0001")
	req := Request{OperationID: "backed-op", Action: "task.ready", ActorID: "worker", TaskID: "PROJ-0001"}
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
	if err != nil || got != (Result{OperationID: result.OperationID, StoreID: result.StoreID, Revision: result.Revision, Action: result.Action, Task: got.Task}) {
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
	if _, err := s.db.Exec("PRAGMA user_version=99"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("unsupported database schema accepted: %v", err)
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
		tx, err := s.db.Begin()
		if err != nil {
			os.Exit(82)
		}
		if _, err = tx.Exec("UPDATE state SET payload='incomplete mutation' WHERE id=1"); err != nil {
			os.Exit(83)
		}
		os.Exit(73)
	}
	_, err = s.Apply(Request{OperationID: "crash-committed", Action: "task.note", ActorID: "worker", TaskID: "PROJ-0001", Reason: "committed before client disappeared"})
	if err != nil {
		os.Exit(84)
	}
	os.Exit(73)
}
func TestProcessInterruptionBeforeAndAfterCommit(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-0001")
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
	result, err := s.Apply(Request{OperationID: "crash-committed", Action: "task.note", ActorID: "worker", TaskID: "PROJ-0001", Reason: "committed before client disappeared"})
	if err != nil || result.Revision != before+1 || snap(t, s).Revision != before+1 {
		t.Fatalf("unknown-outcome retry duplicated or lost mutation: %v", err)
	}
}

func TestImportPreservesQuarantineAndProvenance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "import.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	apply(t, s, Request{Action: "actor.register", Actor: &Actor{ID: "human", Kind: "human"}})
	imported := Snapshot{SchemaVersion: SchemaVersion, Projects: map[string]Project{"PROJ": {ID: "PROJ", Title: "Imported"}}, Tasks: map[string]Task{"PROJ-0001": {ID: "PROJ-0001", ProjectID: "PROJ", Title: "Unresolved", State: "paused", Dependencies: []string{"missing"}, Unresolved: []string{"unknown dependency"}, History: []Event{{Action: "source.claim", Reason: "historical evidence"}}, Provenance: json.RawMessage("{\"source\":\"fixture\"}")}}}
	apply(t, s, Request{Action: "import", Snapshot: &imported, ExpectedRevision: revision(t, s)})
	state := snap(t, s)
	task := state.Tasks["PROJ-0001"]
	if len(task.History) != 1 || len(task.Provenance) == 0 || len(Eligibility(state, task)) == 0 {
		t.Fatal("import lost evidence or allowed unsafe dispatch")
	}
	rejects(t, s, Request{Action: "task.ready", ActorID: "human", TaskID: "PROJ-0001"})
}

func TestVerificationPolicyChangeAndExplicitSkip(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-0001")
	ready(t, s, "PROJ-0001")
	claim(t, s, "PROJ-0001", "worker", "implementer")
	submit(t, s, "PROJ-0001")
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{}, AgentCLIs: []string{"codex", "claude"}, ExpectedRevision: revision(t, s)})
	if got := snap(t, s).Tasks["PROJ-0001"].Verification; got != "pending" {
		t.Fatalf("newly available verification is %s", got)
	}
	rejects(t, s, Request{Action: "task.verification.skip", ActorID: "worker", TaskID: "PROJ-0001", Reason: "skip my checks"})
	apply(t, s, Request{Action: "task.verification.skip", TaskID: "PROJ-0001", Reason: "Supervisor accepts documented exception"})
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(false)}, ExpectedRevision: revision(t, s)})
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, ExpectedRevision: revision(t, s)})
	task := snap(t, s).Tasks["PROJ-0001"]
	if !task.VerificationWaived || task.Verification != "skipped" {
		t.Fatal("configuration change erased authorized skip")
	}
	apply(t, s, Request{Action: "task.complete", ActorID: "worker", TaskID: "PROJ-0001"})
}

func TestIncompleteTaskCannotBecomeReady(t *testing.T) {
	s, _ := newStore(t)
	apply(t, s, Request{Action: "task.create", Task: &Task{ID: "PROJ-0001", ProjectID: "PROJ", Title: "Incomplete"}})
	rejects(t, s, Request{Action: "task.ready", TaskID: "PROJ-0001", ActorID: "worker"})
	task := snap(t, s).Tasks["PROJ-0001"]
	task.Scope = "Scope"
	task.Steps = []string{"Do work"}
	task.AcceptanceCriteria = []string{" "}
	apply(t, s, Request{Action: "task.update", ActorID: "worker", Task: &task, ExpectedRevision: revision(t, s)})
	rejects(t, s, Request{Action: "task.ready", TaskID: "PROJ-0001", ActorID: "worker"})
}

func TestIsSupervisorRespectsTaskAndProjectScopes(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-0001")
	newTask(t, s, "PROJ-0002")
	apply(t, s, Request{Action: "grant.create", Grant: &Grant{ID: "task-scope", Recipient: "worker", Role: "supervisor", TaskID: "PROJ-0001", Reason: "one task"}})
	apply(t, s, Request{Action: "grant.create", Grant: &Grant{ID: "project-scope", Recipient: "checker", Role: "supervisor", ProjectID: "PROJ", Reason: "one project"}})
	state := snap(t, s)
	if !IsSupervisor(state, "human", "", "") || IsSupervisor(state, "unknown", "PROJ", "PROJ-0001") {
		t.Fatal("identity boundary failed")
	}
	if !IsSupervisor(state, "worker", "PROJ", "PROJ-0001") || IsSupervisor(state, "worker", "PROJ", "PROJ-0002") || IsSupervisor(state, "worker", "PROJ", "") {
		t.Fatal("task grant expanded")
	}
	if !IsSupervisor(state, "checker", "PROJ", "PROJ-0002") || IsSupervisor(state, "checker", "Q", "") || IsSupervisor(state, "checker", "", "") {
		t.Fatal("project grant expanded")
	}
}

func TestReadSnapshotDoesNotInitializeOrChangeFiles(t *testing.T) {
	s, path := newStore(t)
	expected := snap(t, s)
	got, err := ReadSnapshot(path)
	if err != nil || got.StoreID != expected.StoreID || got.Revision != expected.Revision {
		t.Fatalf("read snapshot: %+v %v", got, err)
	}
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty # store.db")
	if err = os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = ReadSnapshot(empty); err == nil {
		t.Fatal("empty file accepted as initialized store")
	}
	info, _ := os.Stat(empty)
	if info.Size() != 0 {
		t.Fatal("read initialized empty store")
	}
	missing := filepath.Join(dir, "absent.db")
	if _, err = ReadSnapshot(missing); err == nil {
		t.Fatal("absent store accepted")
	}
	if _, err = os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("read created an absent store")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("read left unexpected files: %v %v", files, err)
	}
	s.Close()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ReadSnapshot(path); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("read changed persistent store bytes")
	}
}
func TestOpenRefusesUnknownExistingDatabase(t *testing.T) {
	s, path := newStore(t)
	before := snap(t, s).StoreID
	if _, err := s.db.Exec("PRAGMA user_version=99"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(path); err == nil {
		t.Fatal("unsupported store opened")
	}
	if _, err := ReadSnapshot(path); err == nil {
		t.Fatal("unsupported store read")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var payload []byte
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 99 {
		t.Fatal("unsupported version was overwritten")
	}
	if err = db.QueryRow("SELECT payload FROM state WHERE id=1").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var got Snapshot
	if err = json.Unmarshal(payload, &got); err != nil || got.StoreID != before {
		t.Fatal("existing state lost")
	}
}

func TestTerminalTaskCannotBypassExplicitReopen(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-0001")
	ready(t, s, "PROJ-0001")
	claim(t, s, "PROJ-0001", "worker", "implementer")
	submit(t, s, "PROJ-0001")
	apply(t, s, Request{Action: "task.complete", ActorID: "worker", TaskID: "PROJ-0001"})
	for _, action := range []string{"task.review", "task.verification.skip", "task.environment", "task.pr", "task.merge", "task.pause", "task.resume", "task.ready", "task.claim", "task.submit", "task.verify", "task.complete", "task.cancel"} {
		rejects(t, s, Request{Action: action, ActorID: "human", TaskID: "PROJ-0001", Outcome: "changes-requested", Reason: "must reopen explicitly", Evidence: []Evidence{{Summary: "evidence"}}, SessionID: "session"})
	}
	apply(t, s, Request{Action: "task.note", TaskID: "PROJ-0001", Reason: "Annotation after completion"})
	if snap(t, s).Tasks["PROJ-0001"].State != "done" {
		t.Fatal("annotation reopened completed task")
	}
	apply(t, s, Request{Action: "task.reopen", TaskID: "PROJ-0001", Reason: "Explicit new work"})
	apply(t, s, Request{Action: "task.cancel", TaskID: "PROJ-0001", Reason: "No longer needed"})
	rejects(t, s, Request{Action: "task.verification.skip", ActorID: "human", TaskID: "PROJ-0001", Reason: "not a reopen"})
}

func TestEmptyEvidenceCannotSatisfySubmissionVerificationOrClosure(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-0001")
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{}, AgentCLIs: []string{"codex", "claude"}, ExpectedRevision: revision(t, s)})
	ready(t, s, "PROJ-0001")
	claim(t, s, "PROJ-0001", "worker", "implementer")
	rejects(t, s, Request{Action: "task.submit", ActorID: "worker", TaskID: "PROJ-0001", Evidence: []Evidence{{Summary: " \t\n", Reference: "a pointer alone is not a result"}}})
	submit(t, s, "PROJ-0001")
	claim(t, s, "PROJ-0001", "checker", "verifier")
	rejects(t, s, Request{Action: "task.verify", ActorID: "checker", TaskID: "PROJ-0001", Outcome: "passed", Evidence: []Evidence{{Summary: ""}}})
	apply(t, s, Request{Action: "task.verify", ActorID: "checker", TaskID: "PROJ-0001", Outcome: "passed", Evidence: []Evidence{{Summary: "Independent checks pass"}}})
	for _, action := range []string{"task.review", "task.environment", "task.pr", "task.merge"} {
		rejects(t, s, Request{Action: action, ActorID: "human", TaskID: "PROJ-0001", Outcome: "passed", Reason: "nonblank reason does not make empty evidence valid", Evidence: []Evidence{{Summary: "  "}}})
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
	newTask(t, s, "PROJ-0001")
	ready(t, s, "PROJ-0001")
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
			if err != nil || got.StoreID != expected.StoreID || got.Revision != expected.Revision || got.Tasks["PROJ-0001"].State != "ready" {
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
	b.Receipts[0].Digest = "not a SHA-256 digest"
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
				apply(t, s, Request{Action: "policy.set", Policy: &Policy{}, AgentCLIs: []string{"cli-a", "cli-b"}, ExpectedRevision: revision(t, s)})
				newTask(t, s, "PROJ-0001")
				ready(t, s, "PROJ-0001")
				claim(t, s, "PROJ-0001", "worker", "implementer")
				submit(t, s, "PROJ-0001")
				claim(t, s, "PROJ-0001", "checker", "verifier")
				apply(t, s, Request{Action: "task.pause", ActorID: "checker", TaskID: "PROJ-0001", Reason: reason})
				rejects(t, s, Request{Action: "task.resume", ActorID: "checker", TaskID: "PROJ-0001"})
				rejects(t, s, Request{Action: "task.resume", ActorID: "worker", TaskID: "PROJ-0001", Role: "verifier"})
				apply(t, s, Request{Action: "task.note", TaskID: "PROJ-0001", Reason: "human supplied the missing answer or cleared the dependency"})
				resumed := apply(t, s, Request{Action: "task.resume", ActorID: "checker", TaskID: "PROJ-0001", Role: "verifier"}).Task
				if !resumed.Submitted || resumed.Verification != "pending" || resumed.Claim == nil || resumed.Claim.Role != "verifier" || resumed.Claim.SessionID != "checker-session" || len(resumed.Implementers) != 1 || resumed.Implementers[0] != "worker" {
					t.Fatalf("verification context lost: %+v", resumed)
				}
				reviewed := apply(t, s, Request{Action: "task.verify", ActorID: "checker", TaskID: "PROJ-0001", Outcome: verdict, Evidence: []Evidence{{Summary: "independent result checked"}}}).Task
				if reviewed.Claim != nil || reviewed.Verification != verdict {
					t.Fatalf("verdict not retained: %+v", reviewed)
				}
				if verdict == "passed" {
					apply(t, s, Request{Action: "task.complete", ActorID: "worker", TaskID: "PROJ-0001"})
				} else if reviewed.Submitted || reviewed.State != "paused" {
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
				apply(t, s, Request{Action: "policy.set", Policy: &Policy{}, AgentCLIs: []string{"cli-a", "cli-b"}, ExpectedRevision: revision(t, s)})
				newTask(t, s, "PROJ-0001")
				ready(t, s, "PROJ-0001")
				claim(t, s, "PROJ-0001", "worker", "implementer")
				submit(t, s, "PROJ-0001")
				claim(t, s, "PROJ-0001", "checker", "verifier")
				delta := -time.Minute
				if future {
					delta = time.Hour
				}
				when := time.Now().Add(delta).UTC().Format(time.RFC3339Nano)
				apply(t, s, Request{Action: "task.pause", ActorID: "checker", TaskID: "PROJ-0001", Reason: "waiting for review dependency", RetryAt: when})
				request := Request{Action: action, ActorID: "checker", TaskID: "PROJ-0001", Role: "verifier", SessionID: "checker-session"}
				if future {
					rejects(t, s, request)
					task := snap(t, s).Tasks["PROJ-0001"]
					if task.Claim != nil || task.RetryAt != when || !task.Submitted || task.Verification != "pending" {
						t.Fatal("early verifier dispatch changed wait")
					}
				} else {
					apply(t, s, request)
					task := snap(t, s).Tasks["PROJ-0001"]
					if task.Claim == nil || task.Claim.Role != "verifier" || task.RetryAt != "" {
						t.Fatal("due verifier did not resume")
					}
				}
			})
		}
	}
}
