package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var ErrStale = errors.New("stale revision")
var ErrConflict = errors.New("operation conflict")
var ErrInvalid = errors.New("invalid operation")

type Store struct {
	db           *sql.DB
	path         string
	taskIDRandom io.Reader
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
func Bool(v bool) *bool { return &v }
func fresh() Snapshot {
	return Snapshot{SchemaVersion: SchemaVersion, StoreID: newID(), Projects: map[string]Project{}, Stages: map[string]Stage{}, Tasks: map[string]Task{}, Actors: map[string]Actor{}, Policy: Policy{Verification: Bool(true), Environment: Bool(false), Review: Bool(false), PR: Bool(false), Merge: Bool(false)}}
}

// Open opens a local datastore. It never supplies identity or authority from Git or the OS.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("store path is required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	path = absolute
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path, taskIDRandom: rand.Reader}
	fail := func(err error) (*Store, error) { db.Close(); return nil, err }
	for _, q := range []string{"PRAGMA busy_timeout=10000", "PRAGMA journal_mode=WAL", "PRAGMA synchronous=FULL"} {
		if _, err = db.Exec(q); err != nil {
			return fail(err)
		}
	}
	conn, err := db.Conn(context.Background())
	if err != nil {
		return fail(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		return fail(err)
	}
	defer conn.ExecContext(context.Background(), "ROLLBACK")
	var version int
	if err = conn.QueryRowContext(context.Background(), "PRAGMA user_version").Scan(&version); err != nil {
		return fail(err)
	}
	if version != 0 && version != 1 && version != SchemaVersion {
		return fail(fmt.Errorf("unsupported database schema %d", version))
	}
	if version == 0 {
		var tables int
		if err = conn.QueryRowContext(context.Background(), "SELECT count(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&tables); err != nil {
			return fail(err)
		}
		if tables != 0 {
			return fail(fmt.Errorf("unrecognized database; refusing initialization"))
		}
		for _, q := range []string{"CREATE TABLE state (id INTEGER PRIMARY KEY CHECK(id=1), payload BLOB NOT NULL)", "CREATE TABLE receipts (id TEXT PRIMARY KEY, digest TEXT NOT NULL, result BLOB NOT NULL)", "PRAGMA user_version=2"} {
			if _, err = conn.ExecContext(context.Background(), q); err != nil {
				return fail(err)
			}
		}
		data, _ := json.Marshal(fresh())
		if _, err = conn.ExecContext(context.Background(), "INSERT INTO state VALUES(1,?)", data); err != nil {
			return fail(err)
		}
	}
	var data []byte
	if err = conn.QueryRowContext(context.Background(), "SELECT payload FROM state WHERE id=1").Scan(&data); err != nil {
		return fail(err)
	}
	var snap Snapshot
	if err = json.Unmarshal(data, &snap); err != nil {
		return fail(err)
	}
	if err = ValidateSnapshot(snap); err != nil {
		return fail(err)
	}
	if version == 1 {
		snap.SchemaVersion = SchemaVersion
		reserveIDs(&snap)
		data, err = json.Marshal(snap)
		if err != nil {
			return fail(err)
		}
		if _, err = conn.ExecContext(context.Background(), "UPDATE state SET payload=? WHERE id=1", data); err != nil {
			return fail(err)
		}
		if _, err = conn.ExecContext(context.Background(), "PRAGMA user_version=2"); err != nil {
			return fail(err)
		}
	}
	if _, err = conn.ExecContext(context.Background(), "COMMIT"); err != nil {
		return fail(err)
	}
	// On platforms with POSIX modes this limits new store access. Windows ACLs remain the local boundary.
	_ = os.Chmod(path, 0600)
	return s, nil
}
func (s *Store) Close() error { return s.db.Close() }
func (s *Store) Snapshot() (Snapshot, error) {
	var data []byte
	var snap Snapshot
	err := s.db.QueryRow("SELECT payload FROM state WHERE id=1").Scan(&data)
	if err != nil {
		return snap, err
	}
	err = json.Unmarshal(data, &snap)
	if err == nil {
		err = ValidateSnapshot(snap)
	}
	return snap, err
}

// Apply commits state, retained history, and the retry receipt together. A committed request
// retried with the same ID and payload returns its original result, even after later changes.
func (s *Store) Apply(req Request) (Result, error) {
	var zero Result
	if strings.TrimSpace(req.OperationID) == "" {
		return zero, fmt.Errorf("%w: operation_id is required", ErrInvalid)
	}
	data, err := json.Marshal(req)
	if err != nil {
		return zero, err
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return zero, err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return zero, err
	}
	defer conn.ExecContext(ctx, "ROLLBACK")
	var previousDigest string
	var previous []byte
	err = conn.QueryRowContext(ctx, "SELECT digest,result FROM receipts WHERE id=?", req.OperationID).Scan(&previousDigest, &previous)
	if err == nil {
		if previousDigest != digest {
			return zero, fmt.Errorf("%w: operation_id already used with different input", ErrConflict)
		}
		var result Result
		if err = json.Unmarshal(previous, &result); err != nil {
			return zero, err
		}
		return result, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return zero, err
	}
	var raw []byte
	if err = conn.QueryRowContext(ctx, "SELECT payload FROM state WHERE id=1").Scan(&raw); err != nil {
		return zero, err
	}
	var snap Snapshot
	if err = json.Unmarshal(raw, &snap); err != nil {
		return zero, err
	}
	if req.ExpectedRevision != nil && *req.ExpectedRevision != snap.Revision {
		return zero, fmt.Errorf("%w: expected %d, found %d", ErrStale, *req.ExpectedRevision, snap.Revision)
	}
	switch req.Action {
	case "task.update", "project.update", "stage.update", "policy.set", "import", "ids.migrate":
		if req.ExpectedRevision == nil {
			return zero, fmt.Errorf("%w: expected_revision is required for replacement", ErrInvalid)
		}
	}
	reserveIDs(&snap)
	var runtimeRetired map[string][]string
	if req.Action == "ids.migrate" {
		release, retired, guardErr := s.guardIDMigration(req, snap)
		runtimeRetired = retired
		if guardErr != nil {
			return zero, guardErr
		}
		defer release()
	}
	if req.Action == "task.create" && req.Task != nil {
		cloned := *req.Task
		req.Task = &cloned
		if req.Task.ID == "" {
			req.Task.ID, err = allocateTaskID(snap, req.Task.ProjectID, s.taskIDRandom)
			if err != nil {
				return zero, fmt.Errorf("%w: %s", ErrInvalid, err)
			}
		}
	}
	if err = transition(&snap, req); err != nil {
		return zero, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	if req.Action == "ids.migrate" {
		snap.IDMigrations[len(snap.IDMigrations)-1].RetiredRuntimeSessions = runtimeRetired
	}
	reserveIDs(&snap)
	reconcileVerification(&snap)
	snap.Revision++
	event := Event{StageID: req.StageID, OperationID: req.OperationID, Action: req.Action, ActorID: req.ActorID, TaskID: req.TaskID, At: time.Now().UTC().Format(time.RFC3339Nano), Reason: req.Reason, Evidence: req.Evidence, Revision: snap.Revision}
	if !strings.HasPrefix(req.Action, "task.") {
		event.TaskID = ""
	} else if req.Task != nil {
		event.TaskID = req.Task.ID
	}
	snap.History = append(snap.History, event)
	if t, ok := snap.Tasks[event.TaskID]; ok {
		t.History = append(t.History, event)
		snap.Tasks[t.ID] = t
	}
	if err = ValidateSnapshot(snap); err != nil {
		return zero, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	result := Result{OperationID: req.OperationID, StoreID: snap.StoreID, Revision: snap.Revision, Action: req.Action}
	if t, ok := snap.Tasks[event.TaskID]; ok {
		result.Task = &t
	}
	raw, err = json.Marshal(snap)
	if err != nil {
		return zero, err
	}
	resultRaw, err := json.Marshal(result)
	if err != nil {
		return zero, err
	}
	if _, err = conn.ExecContext(ctx, "UPDATE state SET payload=? WHERE id=1", raw); err != nil {
		return zero, err
	}
	if _, err = conn.ExecContext(ctx, "INSERT INTO receipts(id,digest,result) VALUES(?,?,?)", req.OperationID, digest, resultRaw); err != nil {
		return zero, err
	}
	if _, err = conn.ExecContext(ctx, "COMMIT"); err != nil {
		return zero, err
	}
	return result, nil
}
func (s *Store) Export(w io.Writer) error {
	snap, err := s.Snapshot()
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(snap)
}

type receipt struct {
	ID     string          `json:"id"`
	Digest string          `json:"digest"`
	Result json.RawMessage `json:"result"`
}
type backup struct {
	Format   string    `json:"format"`
	Snapshot Snapshot  `json:"snapshot"`
	Receipts []receipt `json:"receipts"`
}

// Backup reads an existing datastore without initialization, migration, or journal
// configuration changes. It preserves the source schema in the portable backup.
func Backup(source, path string) error {
	db, err := openReadOnlyDB(source)
	if err != nil {
		return err
	}
	defer db.Close()
	return backupDatabase(db, path)
}

// Backup creates a new portable backup, including idempotency receipts, from one read transaction.
// Existing files are never replaced. Restore refuses an existing destination.
func (s *Store) Backup(path string) error { return backupDatabase(s.db, path) }

func backupDatabase(db *sql.DB, path string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version != 1 && version != SchemaVersion {
		return fmt.Errorf("unsupported or uninitialized database schema %d", version)
	}
	var raw []byte
	if err = tx.QueryRow("SELECT payload FROM state WHERE id=1").Scan(&raw); err != nil {
		return err
	}
	b := backup{Format: "aplec-backup/1"}
	if err = json.Unmarshal(raw, &b.Snapshot); err != nil {
		return err
	}
	if err = ValidateSnapshot(b.Snapshot); err != nil {
		return err
	}
	if b.Snapshot.SchemaVersion != version {
		return fmt.Errorf("database and snapshot schema versions disagree")
	}
	rows, err := tx.Query("SELECT id,digest,result FROM receipts ORDER BY id")
	if err != nil {
		return err
	}
	for rows.Next() {
		var r receipt
		if err = rows.Scan(&r.ID, &r.Digest, &r.Result); err != nil {
			rows.Close()
			return err
		}
		b.Receipts = append(b.Receipts, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	success := false
	defer func() {
		f.Close()
		if !success {
			os.Remove(path)
		}
	}()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err = enc.Encode(b); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	success = true
	return nil
}

// Restore builds a complete replacement off to the side, then publishes one
// closed, checkpointed SQLite file without overwriting an existing destination.
// A crash before publication can leave an inert .aplec-restore temporary file,
// but can never expose an initialized empty or partly restored destination.
func Restore(path string, r io.Reader) error {
	return restore(path, r, nil)
}

// restore's hook is an internal fault-injection seam used by subprocess crash tests.
func restore(path string, r io.Reader, checkpoint func(string)) error {
	var b backup
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("unexpected trailing backup data")
	}
	if b.Format != "aplec-backup/1" {
		return fmt.Errorf("unsupported backup format %q", b.Format)
	}
	if err := ValidateSnapshot(b.Snapshot); err != nil {
		return err
	}
	b.Snapshot.SchemaVersion = SchemaVersion
	reserveIDs(&b.Snapshot)
	seen := map[string]bool{}
	for _, receipt := range b.Receipts {
		var result Result
		if err := json.Unmarshal(receipt.Result, &result); err != nil {
			return err
		}
		digest, err := hex.DecodeString(receipt.Digest)
		if err != nil || len(digest) != sha256.Size || receipt.ID == "" || seen[receipt.ID] || result.OperationID != receipt.ID || result.StoreID != b.Snapshot.StoreID || result.Revision < 1 || result.Revision > b.Snapshot.Revision {
			return fmt.Errorf("invalid backup receipt")
		}
		seen[receipt.ID] = true
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err = os.Lstat(absolute); err == nil {
		return fmt.Errorf("restore destination already exists: %s", absolute)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(absolute)
	if err = os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(parent, ".aplec-restore-*.db")
	if err != nil {
		return err
	}
	temporary := f.Name()
	if err = f.Close(); err != nil {
		os.Remove(temporary)
		return err
	}
	defer func() { os.Remove(temporary); os.Remove(temporary + "-wal"); os.Remove(temporary + "-shm") }()
	s, err := Open(temporary)
	if err != nil {
		return err
	}
	defer s.Close()
	if checkpoint != nil {
		checkpoint("initialized")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	raw, err := json.Marshal(b.Snapshot)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE state SET payload=? WHERE id=1", raw); err != nil {
		return err
	}
	for _, receipt := range b.Receipts {
		if _, err = tx.Exec("INSERT INTO receipts VALUES(?,?,?)", receipt.ID, receipt.Digest, []byte(receipt.Result)); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if checkpoint != nil {
		checkpoint("committed")
	}
	var busy, logFrames, checkpointed int
	if err = s.db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return err
	}
	if busy != 0 {
		return fmt.Errorf("restore checkpoint could not complete")
	}
	if err = s.Close(); err != nil {
		return err
	}
	verified, err := ReadSnapshot(temporary)
	if err != nil {
		return err
	}
	if verified.StoreID != b.Snapshot.StoreID || verified.Revision != b.Snapshot.Revision {
		return fmt.Errorf("restored store validation failed")
	}
	durable, err := os.OpenFile(temporary, os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	err = durable.Sync()
	closeErr := durable.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if checkpoint != nil {
		checkpoint("before_publish")
	}
	// Link is an atomic, same-filesystem, no-overwrite publication on Windows NTFS
	// and Unix filesystems. Unsupported filesystems fail without a visible target.
	if err = os.Link(temporary, absolute); err != nil {
		return fmt.Errorf("publish restored store without overwrite: %w", err)
	}
	if checkpoint != nil {
		checkpoint("published")
	}
	return nil
}

func openReadOnlyDB(path string) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uriPath := filepath.ToSlash(absolute)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	uri := url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// ReadSnapshot reads an initialized store through SQLite's read-only mode. It never
// initializes an empty file, changes journal settings, or creates an absent store.
func ReadSnapshot(path string) (Snapshot, error) {
	var state Snapshot
	db, err := openReadOnlyDB(path)
	if err != nil {
		return state, err
	}
	defer db.Close()
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return state, err
	}
	if version != 1 && version != SchemaVersion {
		return state, fmt.Errorf("unsupported or uninitialized database schema %d", version)
	}
	var data []byte
	if err = db.QueryRow("SELECT payload FROM state WHERE id=1").Scan(&data); err != nil {
		return state, err
	}
	if err = json.Unmarshal(data, &state); err != nil {
		return state, err
	}
	return state, ValidateSnapshot(state)
}
