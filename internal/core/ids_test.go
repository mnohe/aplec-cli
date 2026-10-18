package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type zeroRandom struct{}

func (zeroRandom) Read(b []byte) (int, error) { clear(b); return len(b), nil }

func TestNativeIDsAndAtomicReceiptAllocation(t *testing.T) {
	s, _ := newStore(t)
	for _, id := range []string{"ABC", "ABCDE", "abcD", "AB1D", "\u00C5BCD"} {
		rejects(t, s, Request{ActorID: "human", Action: "project.create", Project: &Project{ID: id, Title: "invalid"}})
	}
	for _, id := range []string{"PROJ-1", "PROJ-abcd", "PROJ-12345", "NOPE-ABCD", "PROJ-G000"} {
		rejects(t, s, Request{ActorID: "human", Action: "task.create", Task: &Task{ID: id, ProjectID: "PROJ", Title: "invalid"}})
	}
	first := apply(t, s, Request{Action: "task.create", Task: &Task{ID: "PROJ-0000", ProjectID: "PROJ", Title: "Reserved"}})
	apply(t, s, Request{Action: "task.cancel", TaskID: first.Task.ID, Reason: "retained ID"})
	s.taskIDRandom = bytes.NewReader([]byte{0, 0, 0, 1})
	req := Request{OperationID: "allocated-retry", ActorID: "human", Action: "task.create", Task: &Task{ProjectID: "PROJ", Title: "Allocated"}}
	got := apply(t, s, req)
	if got.Task.ID != "PROJ-0001" || req.Task.ID != "" {
		t.Fatalf("collision or caller mutation: %+v %+v", got.Task, req.Task)
	}
	apply(t, s, Request{Action: "task.note", TaskID: got.Task.ID, Reason: "later change"})
	again := apply(t, s, req)
	if !reflect.DeepEqual(got, again) {
		t.Fatal("allocation retry changed committed receipt")
	}
	// The ledger remains authoritative even if a future deletion removes a record.
	snapshot := snap(t, s)
	delete(snapshot.Tasks, first.Task.ID)
	s.taskIDRandom = zeroRandom{}
	id, err := allocateTaskID(snapshot, "PROJ", s.taskIDRandom)
	if err != nil || id != "PROJ-0002" {
		t.Fatalf("tombstone/fallback allocation %s %v", id, err)
	}
	apply(t, s, Request{Action: "task.create", Task: &Task{ID: "PROJ-ABCDEF", ProjectID: "PROJ", Title: "Six digits"}})
}

func TestFourDigitExhaustionExpandsToSix(t *testing.T) {
	state := fresh()
	state.Projects["PROJ"] = Project{ID: "PROJ", Title: "Project"}
	reserveIDs(&state)
	for i := 0; i < 1<<16; i++ {
		state.IssuedTaskIDs[fmt.Sprintf("PROJ-%04X", i)] = true
	}
	id, err := allocateTaskID(state, "PROJ", zeroRandom{})
	if err != nil || id != "PROJ-000000" {
		t.Fatalf("%s %v", id, err)
	}
	state.IssuedTaskIDs[id] = true
	id, err = allocateTaskID(state, "PROJ", zeroRandom{})
	if err != nil || id != "PROJ-000001" {
		t.Fatalf("%s %v", id, err)
	}
	_, err = allocateTaskID(state, "PROJ", strings.NewReader(""))
	if err == nil || err == io.EOF {
		t.Fatalf("randomness failure not explained: %v", err)
	}
}

func TestConcurrentAutomaticCreates(t *testing.T) {
	s, path := newStore(t)
	const writers = 16
	stores := make([]*Store, writers)
	for i := range stores {
		var err error
		stores[i], err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer stores[i].Close()
		stores[i].taskIDRandom = zeroRandom{}
	}
	start := make(chan struct{})
	results := make(chan Result, writers)
	errs := make(chan error, writers)
	var wg sync.WaitGroup
	for i, store := range stores {
		wg.Add(1)
		go func(i int, store *Store) {
			defer wg.Done()
			<-start
			r, err := store.Apply(Request{OperationID: fmt.Sprintf("concurrent-auto-%d", i), ActorID: "human", Action: "task.create", Task: &Task{ProjectID: "PROJ", Title: "Concurrent"}})
			if err != nil {
				errs <- err
			} else {
				results <- r
			}
		}(i, store)
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	seen := map[string]bool{}
	for r := range results {
		if seen[r.Task.ID] {
			t.Fatalf("duplicate %s", r.Task.ID)
		}
		seen[r.Task.ID] = true
	}
	if len(seen) != writers || len(snap(t, s).Tasks) != writers {
		t.Fatalf("lost concurrent creates: %d", len(seen))
	}
}

func TestMigrationPreservesEvidenceAndRewritesCurrentReferences(t *testing.T) {
	s, _ := newStore(t)
	createReq := Request{OperationID: "original-create", Action: "task.create", ActorID: "human", Task: &Task{ID: "PROJ-0001", ProjectID: "PROJ", Title: "Historical task", Scope: "Deliver", Steps: []string{"Check"}, AcceptanceCriteria: []string{"Passed"}}}
	createReceipt := apply(t, s, createReq)
	newTask(t, s, "PROJ-0002", "PROJ-0001")
	apply(t, s, Request{Action: "stage.create", Stage: &Stage{ID: "phase", ProjectID: "PROJ", Title: "Phase", ReviewedTasks: []string{"PROJ-0001"}}})
	task := snap(t, s).Tasks["PROJ-0002"]
	task.StageID = "phase"
	apply(t, s, Request{Action: "task.update", Task: &task, ExpectedRevision: revision(t, s)})
	apply(t, s, Request{Action: "grant.create", Grant: &Grant{ID: "scope", Role: "supervisor", Recipient: "worker", ProjectID: "PROJ", TaskID: "PROJ-0001", Reason: "scope"}})
	ready(t, s, "PROJ-0001")
	claim(t, s, "PROJ-0001", "worker", "implementer")
	plan := &IDMigrationPlan{Projects: map[string]string{"PROJ": "NEXT"}, Tasks: map[string]string{"PROJ-0001": "NEXT-ABCD", "PROJ-0002": "NEXT-012345"}, RetireContinuations: true}
	rejects(t, s, Request{Action: "ids.migrate", ActorID: "human", IDMigration: plan, ExpectedRevision: revision(t, s), Reason: "quiescence refusal"})
	apply(t, s, Request{Action: "task.pause", ActorID: "worker", TaskID: "PROJ-0001", Reason: "prepare migration"})
	before := snap(t, s)
	history, _ := json.Marshal(before.History)
	taskHistory, _ := json.Marshal(before.Tasks["PROJ-0001"].History)
	var receiptBefore []byte
	if err := s.db.QueryRow("SELECT result FROM receipts WHERE id=?", before.History[0].OperationID).Scan(&receiptBefore); err != nil {
		t.Fatal(err)
	}
	req := Request{OperationID: "migration-1", Action: "ids.migrate", ActorID: "human", IDMigration: plan, ExpectedRevision: revision(t, s), Reason: "deliberate canonical migration"}
	withoutRetirement := *plan
	withoutRetirement.RetireContinuations = false
	rejects(t, s, Request{Action: req.Action, ActorID: req.ActorID, IDMigration: &withoutRetirement, ExpectedRevision: req.ExpectedRevision, Reason: req.Reason})
	rejects(t, s, Request{Action: req.Action, ActorID: "worker", IDMigration: plan, ExpectedRevision: req.ExpectedRevision, Reason: req.Reason})
	result := apply(t, s, req)
	after := snap(t, s)
	if after.Tasks["NEXT-012345"].Dependencies[0] != "NEXT-ABCD" || after.Tasks["NEXT-012345"].StageID != "phase" || after.Stages["phase"].ProjectID != "NEXT" || after.Stages["phase"].ReviewedTasks[0] != "NEXT-ABCD" || after.Grants[0].TaskID != "NEXT-ABCD" || after.Grants[0].ProjectID != "NEXT" {
		t.Fatal("current references lost")
	}
	afterHistory, _ := json.Marshal(after.History[:len(before.History)])
	afterTaskHistory, _ := json.Marshal(after.Tasks["NEXT-ABCD"].History)
	if !bytes.Equal(history, afterHistory) || !bytes.Equal(taskHistory, afterTaskHistory) {
		t.Fatal("migration rewrote immutable history")
	}
	var receiptAfter []byte
	s.db.QueryRow("SELECT result FROM receipts WHERE id=?", before.History[0].OperationID).Scan(&receiptAfter)
	if !bytes.Equal(receiptBefore, receiptAfter) {
		t.Fatal("migration rewrote receipt")
	}
	migrated := after.Tasks["NEXT-ABCD"]
	if migrated.SessionID != "" || len(migrated.Sessions) != 0 || after.IDMigrations[0].RetiredSessions["PROJ-0001"]["worker"] != "worker-session" {
		t.Fatal("continuation not explicitly retired")
	}
	rejects(t, s, Request{Action: "task.resume", ActorID: "worker", TaskID: "NEXT-ABCD", SessionID: "worker-session"})
	if retry := apply(t, s, createReq); !reflect.DeepEqual(createReceipt, retry) {
		t.Fatal("historical create receipt changed after migration")
	}
	if again := apply(t, s, req); !reflect.DeepEqual(result, again) {
		t.Fatal("migration receipt retry changed")
	}
	rejects(t, s, Request{Action: "project.create", ActorID: "human", Project: &Project{ID: "PROJ", Title: "reuse"}})
	rejects(t, s, Request{Action: "task.create", ActorID: "human", Task: &Task{ID: "PROJ-0001", ProjectID: "PROJ", Title: "reuse"}})
}

func TestLegacySchemaOneBackupAndImportIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	apply(t, s, Request{Action: "actor.register", Actor: &Actor{ID: "human", Kind: "human"}})
	source := Snapshot{SchemaVersion: 1, Projects: map[string]Project{"source project": {ID: "source project", Title: "Source"}}, Tasks: map[string]Task{"source-task-17": {ID: "source-task-17", ProjectID: "source project", Title: "Historical", State: "paused", History: []Event{{Action: "source.claim", TaskID: "source-task-17"}}, Provenance: json.RawMessage(`{"id":"source-task-17"}`)}}}
	importReq := Request{OperationID: "stable-import", Action: "import", ActorID: "human", Snapshot: &source, ExpectedRevision: revision(t, s)}
	beforeImport, _ := json.Marshal(importReq)
	firstImport := apply(t, s, importReq)
	afterImport, _ := json.Marshal(importReq)
	if !bytes.Equal(beforeImport, afterImport) {
		t.Fatal("import mutated original request")
	}
	if again := apply(t, s, importReq); !reflect.DeepEqual(firstImport, again) {
		t.Fatal("import retry changed receipt")
	}
	imported := snap(t, s)
	if imported.Tasks["source-task-17"].IDProfile != "imported-v1" || string(imported.Tasks["source-task-17"].Provenance) != `{"id":"source-task-17"}` {
		t.Fatal("source identity lost")
	}
	rejects(t, s, Request{Action: "task.create", ActorID: "human", Task: &Task{ID: "source-task-18", ProjectID: "source project", Title: "new noncanonical"}})
	// Exercise an actual v1 portable backup, with no new fields or profiles.
	imported.SchemaVersion = 1
	imported.IssuedTaskIDs = nil
	imported.IssuedProjectIDs = nil
	p := imported.Projects["source project"]
	p.IDProfile = ""
	imported.Projects[p.ID] = p
	task := imported.Tasks["source-task-17"]
	task.IDProfile = ""
	imported.Tasks[task.ID] = task
	portable := filepath.Join(t.TempDir(), "before-v1-backup.json")
	if err := s.Backup(portable); err != nil {
		t.Fatal(err)
	}
	backupRaw, err := os.ReadFile(portable)
	if err != nil {
		t.Fatal(err)
	}
	var oldBackup backup
	if err := json.Unmarshal(backupRaw, &oldBackup); err != nil {
		t.Fatal(err)
	}
	oldBackup.Snapshot = imported
	data, _ := json.Marshal(oldBackup)
	restored := filepath.Join(t.TempDir(), "restored.db")
	if err := Restore(restored, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSnapshot(restored)
	if err != nil || got.SchemaVersion != 2 || !got.IssuedTaskIDs[task.ID] || got.Tasks[task.ID].ID != task.ID {
		t.Fatalf("v1 recovery: %+v %v", got, err)
	}
	restoredStore, err := Open(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer restoredStore.Close()
	if retried := apply(t, restoredStore, importReq); !reflect.DeepEqual(firstImport, retried) {
		t.Fatal("schema-one restore lost original receipt")
	}
	// Opening an old SQLite v1 database upgrades its gate and payload atomically.
	raw, _ := json.Marshal(imported)
	if _, err = s.db.Exec("UPDATE state SET payload=?", raw); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("PRAGMA user_version=1"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	upgraded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var version int
	upgraded.db.QueryRow("PRAGMA user_version").Scan(&version)
	if version != 2 || snap(t, upgraded).Tasks[task.ID].ID != task.ID {
		t.Fatal("v1 upgrade changed historical identity")
	}
}

func TestRetirementDoesNotCollideWithActorNames(t *testing.T) {
	state := fresh()
	state.Actors["human"] = Actor{ID: "human", Kind: "human"}
	state.Projects["PROJ"] = Project{ID: "PROJ", Title: "Project"}
	state.Tasks["PROJ-0001"] = Task{ID: "PROJ-0001", ProjectID: "PROJ", Title: "Retire", State: "paused", Sessions: map[string]string{"$last": "older-session", "worker": "recent-session"}, SessionID: "recent-session"}
	reserveIDs(&state)
	rev := state.Revision
	err := migrateIDs(&state, Request{OperationID: "retire-named-actor", Action: "ids.migrate", ActorID: "human", ExpectedRevision: &rev, Reason: "Explicit retirement", IDMigration: &IDMigrationPlan{Projects: map[string]string{"PROJ": "NEXT"}, Tasks: map[string]string{"PROJ-0001": "NEXT-0001"}, RetireContinuations: true}})
	if err != nil || !retiredSession(state, "older-session") || !retiredSession(state, "recent-session") {
		t.Fatalf("actor name hid a retired session: %v", err)
	}
}

func TestMalformedIDLedgerAndMigrationAuditAreRejected(t *testing.T) {
	state := fresh()
	state.Revision = 1
	reserveIDs(&state)
	state.IssuedProjectIDs["OLD"] = true
	state.IssuedProjectIDs["NEXT"] = true
	state.IssuedTaskIDs["OLD-1"] = true
	state.IssuedTaskIDs["NEXT-0001"] = true
	state.IDMigrations = []IDMigration{{OperationID: "migrate", ActorID: "human", Reason: "Reviewed", Revision: 1, Projects: map[string]string{"OLD": "NEXT"}, Tasks: map[string]string{"OLD-1": "NEXT-0001"}}}
	if err := ValidateSnapshot(state); err != nil {
		t.Fatal(err)
	}
	for name, modify := range map[string]func(*Snapshot){
		"false tombstone":        func(s *Snapshot) { s.IssuedTaskIDs["OLD-1"] = false },
		"invalid tombstone":      func(s *Snapshot) { s.IssuedProjectIDs["../bad"] = true },
		"lost alias reservation": func(s *Snapshot) { delete(s.IssuedTaskIDs, "OLD-1") },
		"invalid native alias":   func(s *Snapshot) { s.IDMigrations[0].Tasks["OLD-1"] = "NEXT-abcD" },
		"future audit":           func(s *Snapshot) { s.IDMigrations[0].Revision = 2 },
		"blank retirement":       func(s *Snapshot) { s.IDMigrations[0].RetiredRuntimeSessions = map[string][]string{"OLD-1": {""}} },
	} {
		t.Run(name, func(t *testing.T) {
			raw, _ := json.Marshal(state)
			var altered Snapshot
			json.Unmarshal(raw, &altered)
			modify(&altered)
			if ValidateSnapshot(altered) == nil {
				t.Fatal("accepted corrupted ID bookkeeping")
			}
		})
	}
}
