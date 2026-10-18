package core

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func legacyBackupSource(t *testing.T) (string, Snapshot, Request, Result) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "schema1 # source.db")
	task := Task{ID: "OLD-1", ProjectID: "OLD", Title: "Historical", State: "planning", Provenance: json.RawMessage(`{"source_id":"OLD-1"}`)}
	req := Request{OperationID: "legacy-note", Action: "task.note", ActorID: "owner", TaskID: task.ID, Reason: "Retained original receipt"}
	event := Event{OperationID: req.OperationID, Action: req.Action, ActorID: req.ActorID, TaskID: task.ID, Reason: req.Reason, Revision: 1}
	task.History = []Event{event}
	state := Snapshot{SchemaVersion: 1, StoreID: "legacy-store", Revision: 1, Projects: map[string]Project{"OLD": {ID: "OLD", Title: "Legacy project"}}, Stages: map[string]Stage{}, Tasks: map[string]Task{task.ID: task}, Actors: map[string]Actor{"owner": {ID: "owner", Kind: "human"}}, History: []Event{event}}
	result := Result{OperationID: req.OperationID, StoreID: state.StoreID, Revision: state.Revision, Action: req.Action, Task: &task}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{"CREATE TABLE state (id INTEGER PRIMARY KEY CHECK(id=1), payload BLOB NOT NULL)", "CREATE TABLE receipts (id TEXT PRIMARY KEY, digest TEXT NOT NULL, result BLOB NOT NULL)", "PRAGMA user_version=1"} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(state)
	if _, err = db.Exec("INSERT INTO state VALUES(1,?)", raw); err != nil {
		t.Fatal(err)
	}
	requestRaw, _ := json.Marshal(req)
	sum := sha256.Sum256(requestRaw)
	resultRaw, _ := json.Marshal(result)
	if _, err = db.Exec("INSERT INTO receipts VALUES(?,?,?)", req.OperationID, hex.EncodeToString(sum[:]), resultRaw); err != nil {
		t.Fatal(err)
	}
	return path, state, req, result
}

func sameBackupJSON(first, second any) bool {
	a, errA := json.Marshal(first)
	b, errB := json.Marshal(second)
	return errA == nil && errB == nil && bytes.Equal(a, b)
}
func readPortableBackup(t *testing.T, path string) backup {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var b backup
	if err = json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func assertBackupCoherent(t *testing.T, b backup) {
	t.Helper()
	if err := ValidateSnapshot(b.Snapshot); err != nil {
		t.Fatal(err)
	}
	receipts := map[string]Result{}
	maxRevision := int64(0)
	for _, r := range b.Receipts {
		var result Result
		if err := json.Unmarshal(r.Result, &result); err != nil {
			t.Fatal(err)
		}
		if result.StoreID != b.Snapshot.StoreID || result.Revision > b.Snapshot.Revision {
			t.Fatal("receipt was captured from a different snapshot")
		}
		receipts[r.ID] = result
		if result.Revision > maxRevision {
			maxRevision = result.Revision
		}
	}
	if maxRevision != b.Snapshot.Revision {
		t.Fatalf("snapshot/receipt revisions disagree: %d/%d", b.Snapshot.Revision, maxRevision)
	}
	for _, event := range b.Snapshot.History {
		if _, ok := receipts[event.OperationID]; !ok {
			t.Fatalf("snapshot event lacks captured receipt: %s", event.OperationID)
		}
	}
}

func TestReadOnlyBackupPreservesSchemaOneBytesAndReceipts(t *testing.T) {
	source, state, req, result := legacyBackupSource(t)
	before, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "backup.json")
	if err = Backup(source, target); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(source)
	if !bytes.Equal(before, after) {
		t.Fatal("backup changed schema-one datastore bytes")
	}
	db, err := openReadOnlyDB(source)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 1 {
		t.Fatalf("backup upgraded schema: %d %v", version, err)
	}
	b := readPortableBackup(t, target)
	if b.Format != "aplec-backup/1" || !sameBackupJSON(b.Snapshot, state) {
		t.Fatal("backup normalized legacy snapshot")
	}
	assertBackupCoherent(t, b)
	requestRaw, _ := json.Marshal(req)
	sum := sha256.Sum256(requestRaw)
	if len(b.Receipts) != 1 || b.Receipts[0].ID != req.OperationID || b.Receipts[0].Digest != hex.EncodeToString(sum[:]) {
		t.Fatal("original receipt identity/digest lost")
	}
	var saved Result
	if err = json.Unmarshal(b.Receipts[0].Result, &saved); err != nil || !sameBackupJSON(saved, result) {
		t.Fatalf("original receipt result lost: %v", err)
	}
	raw, _ := os.ReadFile(target)
	restored := filepath.Join(t.TempDir(), "restored.db")
	if err = Restore(restored, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	store, err := Open(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	replay, err := store.Apply(req)
	if err != nil || !sameBackupJSON(replay, result) || snap(t, store).Revision != state.Revision {
		t.Fatalf("restored original receipt did not replay: %+v %v", replay, err)
	}
	after, _ = os.ReadFile(source)
	if !bytes.Equal(before, after) {
		t.Fatal("backup/recovery changed source bytes")
	}
}

func TestReadOnlyBackupRejectsInvalidSourcesWithoutWriting(t *testing.T) {
	for _, kind := range []string{"absent", "empty", "unsupported", "malformed", "invalid snapshot", "schema mismatch"} {
		t.Run(kind, func(t *testing.T) {
			var source string
			if kind == "absent" || kind == "empty" {
				source = filepath.Join(t.TempDir(), "source.db")
				if kind == "empty" {
					if err := os.WriteFile(source, nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				source, _, _, _ = legacyBackupSource(t)
				db, err := sql.Open("sqlite", source)
				if err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "unsupported":
					_, err = db.Exec("PRAGMA user_version=99")
				case "malformed":
					_, err = db.Exec("UPDATE state SET payload='broken JSON'")
				case "invalid snapshot":
					_, err = db.Exec(`UPDATE state SET payload='{"schema_version":1,"revision":0}'`)
				case "schema mismatch":
					_, err = db.Exec("PRAGMA user_version=2")
				}
				db.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			before, readErr := os.ReadFile(source)
			entriesBefore, _ := os.ReadDir(filepath.Dir(source))
			target := filepath.Join(filepath.Dir(source), "backup.json")
			if err := Backup(source, target); err == nil {
				t.Fatal("invalid source accepted")
			}
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Fatal("failed backup created output")
			}
			after, afterErr := os.ReadFile(source)
			if !bytes.Equal(before, after) || (os.IsNotExist(readErr) != os.IsNotExist(afterErr)) {
				t.Fatal("failed backup changed or initialized source")
			}
			entriesAfter, _ := os.ReadDir(filepath.Dir(source))
			if len(entriesBefore) != len(entriesAfter) {
				t.Fatal("failed backup left source artifacts")
			}
		})
	}
}

func TestReadOnlyBackupNeverOverwritesDestinationOrSource(t *testing.T) {
	source, _, _, _ := legacyBackupSource(t)
	before, _ := os.ReadFile(source)
	target := filepath.Join(filepath.Dir(source), "existing.json")
	sentinel := []byte("existing backup")
	if err := os.WriteFile(target, sentinel, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{target, source} {
		if err := Backup(source, path); err == nil {
			t.Fatal("backup overwrote existing path")
		}
	}
	after, _ := os.ReadFile(source)
	output, _ := os.ReadFile(target)
	if !bytes.Equal(before, after) || !bytes.Equal(output, sentinel) {
		t.Fatal("existing source or destination changed")
	}
}

func TestReadOnlyBackupIncludesCommittedWALAndCapturesCoherentReceipts(t *testing.T) {
	store, source := newStore(t)
	newTask(t, store, "PROJ-0001")
	if _, err := store.db.Exec("PRAGMA wal_autocheckpoint=0"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	req := Request{OperationID: "wal-committed", Action: "task.note", ActorID: "human", TaskID: "PROJ-0001", Reason: "Committed only in WAL"}
	result := apply(t, store, req)
	walBefore, err := os.ReadFile(source + "-wal")
	if err != nil || len(walBefore) == 0 {
		t.Fatalf("test has no WAL: %v", err)
	}
	before, _ := os.ReadFile(source)
	target := filepath.Join(t.TempDir(), "wal-backup.json")
	if err = Backup(source, target); err != nil {
		t.Fatal(err)
	}
	b := readPortableBackup(t, target)
	assertBackupCoherent(t, b)
	if b.Snapshot.Revision != result.Revision || b.Snapshot.History[len(b.Snapshot.History)-1].OperationID != req.OperationID {
		t.Fatal("backup ignored committed WAL state")
	}
	after, _ := os.ReadFile(source)
	walAfter, _ := os.ReadFile(source + "-wal")
	if !bytes.Equal(before, after) || !bytes.Equal(walBefore, walAfter) {
		t.Fatal("read-only backup changed database or WAL bytes")
	}
	stop := make(chan struct{})
	started := make(chan struct{})
	errs := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_, err := store.Apply(Request{OperationID: fmt.Sprintf("concurrent-backup-%d", i), Action: "task.note", ActorID: "human", TaskID: "PROJ-0001", Reason: "Concurrent writer"})
			if i == 0 {
				close(started)
			}
			if err != nil {
				errs <- err
				return
			}
		}
	}()
	defer func() { close(stop); wg.Wait() }()
	<-started
	for i := 0; i < 8; i++ {
		target := filepath.Join(t.TempDir(), "concurrent.json")
		if err := Backup(source, target); err != nil {
			t.Fatal(err)
		}
		assertBackupCoherent(t, readPortableBackup(t, target))
	}
	select {
	case err := <-errs:
		t.Fatal(err)
	default:
	}
}
