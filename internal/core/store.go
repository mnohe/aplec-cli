package core

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrStale = errors.New("stale revision")
var ErrConflict = errors.New("operation conflict")
var ErrInvalid = errors.New("invalid operation")

type Store struct {
	path              string
	storeID           string
	taskIDRandom      io.Reader
	beforePublish     func()
	beforeMaterialize func()
}

func sha256Bytes(data []byte) [32]byte { return sha256.Sum256(data) }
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

// Open opens a dedicated canonical Git store, initializing an absent/empty root.
// Existing SQLite files are never opened, modified, or treated as a cache.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("store path is required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	absolute = filepath.Clean(absolute)
	info, err := os.Lstat(absolute)
	if err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return nil, fmt.Errorf("store must be a dedicated Git directory; convert legacy stores explicitly from a portable backup")
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if os.IsNotExist(err) {
		if err = os.MkdirAll(absolute, 0700); err != nil {
			return nil, err
		}
	}
	gitPath := filepath.Join(absolute, ".git")
	if _, err = os.Lstat(gitPath); os.IsNotExist(err) {
		entries, e := os.ReadDir(absolute)
		if e != nil {
			return nil, e
		}
		if len(entries) > 0 {
			return nil, fmt.Errorf("nonempty non-Git directory cannot be initialized implicitly")
		}
		if _, err = gitRun(absolute, nil, nil, "init", "-q", "--initial-branch=aplec"); err != nil {
			return nil, err
		}
	}
	root, err := dedicatedRoot(absolute)
	if err != nil {
		return nil, err
	}
	s := &Store{path: root, taskIDRandom: rand.Reader}
	if _, err = gitText(root, "rev-parse", "--verify", AuthorityRef+"^{commit}"); err == nil {
		authority, _, _, loadErr := loadAuthority(root)
		if loadErr != nil {
			return nil, loadErr
		}
		s.storeID = authority.Snapshot.StoreID
		return s, nil
	}
	if _, err := os.Stat(filepath.Join(root, ".git", "aplec-initialized")); err == nil {
		return nil, fmt.Errorf("designated authority ref is missing from an initialized store; inspect Git history before recovery")
	}
	if _, err := os.Stat(filepath.Join(root, markerPath)); err == nil {
		return nil, fmt.Errorf("canonical declaration exists but authority ref is missing")
	}
	parent, _ := gitText(root, "rev-parse", "--verify", "HEAD^{commit}")
	existing := map[string]canonicalFile{}
	if parent != "" {
		existing, err = readTree(root, parent)
		if err != nil {
			return nil, err
		}
	}
	for name := range existing {
		if name == markerPath || name == "history.yaml" {
			return nil, fmt.Errorf("managed canonical namespace collides with existing repository files")
		}
	}
	snapshot := fresh()
	s.storeID = snapshot.StoreID
	files, err := renderFiles(snapshot, nil, existing)
	if err != nil {
		return nil, err
	}
	if _, _, err = decodeFiles(files); err != nil {
		return nil, err
	}
	if err := writeInitializationGuard(root); err != nil {
		return nil, err
	}
	// Bootstrap is explicitly tool-attributed initialization, never a fabricated human action.
	commit, err := publishTree(root, parent, files, "chore: initialize Aplec canonical store", "Aplec store initialization", true)
	if err != nil {
		return nil, err
	}
	_ = materialize(root, parent, commit)
	return s, nil
}
func (s *Store) Close() error { return nil }
func (s *Store) Snapshot() (Snapshot, error) {
	snapshot, err := ReadSnapshot(s.path)
	if err == nil && snapshot.StoreID != s.storeID {
		return Snapshot{}, fmt.Errorf("store identity changed: expected %s, found %s", s.storeID, snapshot.StoreID)
	}
	return snapshot, err
}
func ReadSnapshot(path string) (Snapshot, error) {
	authority, _, _, err := loadAuthority(path)
	return authority.Snapshot, err
}
func (s *Store) Export(w io.Writer) error {
	snapshot, err := s.Snapshot()
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(snapshot)
}

// Apply reads and validates one immutable authority commit, then publishes the
// state, journal and retry receipt in one conditional Git ref update.
func (s *Store) Apply(req Request) (Result, error) {
	var zero Result
	digest, err := requestDigest(req)
	if err != nil {
		return zero, err
	}
	// Competing creators may observe the same candidate on each round. Allow a
	// bounded group of writers to publish in turn without imposing a numeric
	// ceiling smaller than ordinary monitor concurrency. Explicit observations
	// still fail on their first lost CAS below.
	for attempt := 0; attempt < 64; attempt++ {
		authority, files, receipts, err := loadAuthority(s.path)
		if err != nil {
			return zero, err
		}
		if authority.Snapshot.StoreID != s.storeID {
			return zero, fmt.Errorf("store identity changed: expected %s, found %s", s.storeID, authority.Snapshot.StoreID)
		}
		if result, found, replayErr := replayReceipt(receipts, req.OperationID, digest); found || replayErr != nil {
			if found && replayErr == nil {
				if warning := checkoutWarning(s.path, authority.Commit); warning != "" {
					result.Warnings = []string{warning}
				}
			}
			return result, replayErr
		}
		switch req.Action {
		case "task.update", "project.update", "stage.update", "policy.set", "import", "ids.migrate":
			if req.ExpectedCommit == "" {
				return zero, fmt.Errorf("%w: expected_commit from the original observation is required for replacement", ErrInvalid)
			}
		}
		if req.ExpectedCommit != "" && req.ExpectedCommit != authority.Commit {
			return zero, fmt.Errorf("%w: expected committed observation %s, found %s", ErrStale, req.ExpectedCommit, authority.Commit)
		}
		snapshot := authority.Snapshot
		if err := submissionFreshness(snapshot, receipts, req); err != nil {
			return zero, err
		}
		var retired map[string][]string
		release := func() {}
		if req.Action == "ids.migrate" {
			release, retired, err = s.guardIDMigration(req, snapshot)
			if err != nil {
				return zero, err
			}
		}
		result, err := evaluate(&snapshot, req, s.taskIDRandom, retired)
		if err != nil {
			release()
			return zero, err
		}
		resultRaw, err := json.Marshal(result)
		if err != nil {
			release()
			return zero, err
		}
		receipts = append(receipts, receipt{ID: req.OperationID, Digest: digest, Result: resultRaw})
		rendered, err := renderFiles(snapshot, receipts, files)
		if err != nil {
			release()
			return zero, fmt.Errorf("%w: render canonical state: %s", ErrInvalid, err)
		}
		decoded, decodedReceipts, err := decodeFiles(rendered)
		if err != nil || !sameSemantic(snapshot, decoded) || !sameSemantic(sortedReceipts(receipts), decodedReceipts) {
			release()
			return zero, fmt.Errorf("%w: canonical render round trip: %v", ErrInvalid, err)
		}
		if s.beforePublish != nil {
			s.beforePublish()
		}
		actor := req.ActorID
		if req.Action == "actor.register" && actor == "" && req.Actor != nil {
			actor = req.Actor.ID
		}
		if actor == "" {
			release()
			return zero, fmt.Errorf("commit actor is required")
		}
		commit, err := publishTree(s.path, authority.Commit, rendered, "chore(store): "+req.Action+"\n\nOperation-ID: "+req.OperationID, actor)
		release()
		if errors.Is(err, ErrStale) {
			if req.ExpectedRevision != nil || req.ExpectedCommit != "" {
				return zero, err
			}
			continue
		}
		if err != nil {
			return zero, err
		}
		if s.beforeMaterialize != nil {
			s.beforeMaterialize()
		}
		if warning := materialize(s.path, authority.Commit, commit); warning != "" {
			result.Warnings = []string{warning}
		}
		return result, nil
	}
	return zero, fmt.Errorf("%w: concurrent authority publications did not settle", ErrStale)
}

func requestDigest(req Request) (string, error) {
	if strings.TrimSpace(req.OperationID) == "" {
		return "", fmt.Errorf("%w: operation_id is required", ErrInvalid)
	}
	original, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(original)
	return hex.EncodeToString(sum[:]), nil
}

func replayReceipt(receipts []receipt, operationID, digest string) (Result, bool, error) {
	for _, r := range receipts {
		if r.ID != operationID {
			continue
		}
		if r.Digest != digest {
			return Result{}, true, fmt.Errorf("%w: operation_id already used with different input", ErrConflict)
		}
		var result Result
		err := json.Unmarshal(r.Result, &result)
		return result, true, err
	}
	return Result{}, false, nil
}

// Replay reads an exact retained receipt without evaluating or publishing a new
// operation. In particular, legacy unbound requests can recover committed results
// without gaining permission to publish against a newer authored observation.
func (s *Store) Replay(req Request) (Result, bool, error) {
	digest, err := requestDigest(req)
	if err != nil {
		return Result{}, false, err
	}
	authority, _, receipts, err := loadAuthority(s.path)
	if err != nil {
		return Result{}, false, err
	}
	if authority.Snapshot.StoreID != s.storeID {
		return Result{}, false, fmt.Errorf("store identity changed: expected %s, found %s", s.storeID, authority.Snapshot.StoreID)
	}
	result, found, err := replayReceipt(receipts, req.OperationID, digest)
	if found && err == nil {
		if warning := checkoutWarning(s.path, authority.Commit); warning != "" {
			result.Warnings = []string{warning}
		}
	}
	return result, found, err
}
func sameSemantic(a, b any) bool {
	left, err := genericJSON(a)
	if err != nil {
		return false
	}
	right, err := genericJSON(b)
	if err != nil {
		return false
	}
	encodedLeft, err := json.Marshal(left)
	if err != nil {
		return false
	}
	encodedRight, err := json.Marshal(right)
	return err == nil && bytes.Equal(encodedLeft, encodedRight)
}
func evaluate(snapshot *Snapshot, req Request, random io.Reader, retired map[string][]string) (Result, error) {
	var zero Result
	if req.ExpectedRevision != nil && *req.ExpectedRevision != snapshot.Revision {
		return zero, fmt.Errorf("%w: expected %d, found %d", ErrStale, *req.ExpectedRevision, snapshot.Revision)
	}
	switch req.Action {
	case "task.update", "project.update", "stage.update", "policy.set", "import", "ids.migrate":
		if req.ExpectedRevision == nil {
			return zero, fmt.Errorf("%w: expected_revision is required for replacement", ErrInvalid)
		}
	}
	reserveIDs(snapshot)
	if req.Action == "task.create" && req.Task != nil {
		cloned := *req.Task
		req.Task = &cloned
		if req.Task.ID == "" {
			id, err := allocateTaskID(*snapshot, req.Task.ProjectID, random)
			if err != nil {
				return zero, fmt.Errorf("%w: %s", ErrInvalid, err)
			}
			req.Task.ID = id
		}
	}
	if err := transition(snapshot, req); err != nil {
		return zero, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	if req.Action == "ids.migrate" {
		snapshot.IDMigrations[len(snapshot.IDMigrations)-1].RetiredRuntimeSessions = retired
	}
	reserveIDs(snapshot)
	reconcileVerification(snapshot)
	snapshot.Revision++
	event := Event{StageID: req.StageID, OperationID: req.OperationID, Action: req.Action, ActorID: req.ActorID, TaskID: req.TaskID, At: time.Now().UTC().Format(time.RFC3339Nano), Reason: req.Reason, Evidence: req.Evidence, Revision: snapshot.Revision}
	if !strings.HasPrefix(req.Action, "task.") {
		event.TaskID = ""
	} else if req.Task != nil {
		event.TaskID = req.Task.ID
	}
	snapshot.History = append(snapshot.History, event)
	if task, ok := snapshot.Tasks[event.TaskID]; ok {
		task.History = append(task.History, event)
		snapshot.Tasks[task.ID] = task
	}
	if err := ValidateSnapshot(*snapshot); err != nil {
		return zero, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	result := Result{OperationID: req.OperationID, StoreID: snapshot.StoreID, Revision: snapshot.Revision, Action: req.Action}
	if task, ok := snapshot.Tasks[event.TaskID]; ok {
		result.Task = &task
	}
	return result, nil
}

type receipt struct {
	ID     string          `json:"id"`
	Digest string          `json:"digest"`
	Result json.RawMessage `json:"result"`
}
type backup struct {
	Format   string                   `json:"format"`
	Snapshot Snapshot                 `json:"snapshot"`
	Receipts []receipt                `json:"receipts"`
	Files    map[string]canonicalFile `json:"files,omitempty"`
}

func validateReceipts(snapshot Snapshot, receipts []receipt) error {
	seen := map[string]bool{}
	for _, r := range receipts {
		var result Result
		if !utf8.Valid(r.Result) {
			return fmt.Errorf("invalid receipt JSON encoding")
		}
		if err := json.Unmarshal(r.Result, &result); err != nil {
			return err
		}
		digest, err := hex.DecodeString(r.Digest)
		if err != nil || len(digest) != sha256.Size || r.ID == "" || seen[r.ID] || result.OperationID != r.ID || result.StoreID != snapshot.StoreID || result.Revision < 1 || result.Revision > snapshot.Revision {
			return fmt.Errorf("invalid backup receipt")
		}
		seen[r.ID] = true
	}
	return nil
}

// Backup reads committed authority only and preserves all committed opaque files,
// modes and exact AsciiDoc body bytes. Existing destinations are never replaced.
func Backup(source, path string) error {
	authority, files, receipts, err := loadAuthority(source)
	if err != nil {
		return err
	}
	return writeBackup(path, backup{Format: "aplec-backup/2", Snapshot: authority.Snapshot, Receipts: receipts, Files: files})
}
func (s *Store) Backup(path string) error {
	authority, files, receipts, err := loadAuthority(s.path)
	if err != nil {
		return err
	}
	if authority.Snapshot.StoreID != s.storeID {
		return fmt.Errorf("store identity changed: expected %s, found %s", s.storeID, authority.Snapshot.StoreID)
	}
	return writeBackup(path, backup{Format: "aplec-backup/2", Snapshot: authority.Snapshot, Receipts: receipts, Files: files})
}
func writeBackup(path string, b backup) error {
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
	encoder := json.NewEncoder(&backupBoundWriter{Writer: f, remaining: maxPortableBackupBytes})
	encoder.SetIndent("", "  ")
	if err = encoder.Encode(b); err != nil {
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
func Restore(path string, r io.Reader) error { return restore(path, r, nil) }
func restore(path string, r io.Reader, checkpoint func(string)) error {
	var b backup
	limited := &io.LimitedReader{R: r, N: maxPortableBackupBytes + 1}
	decoder := json.NewDecoder(limited)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&b); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("unexpected trailing backup data")
	}
	if limited.N <= 0 {
		return fmt.Errorf("portable backup size bound exceeded")
	}
	if b.Format != "aplec-backup/1" && b.Format != "aplec-backup/2" {
		return fmt.Errorf("unsupported backup format %q", b.Format)
	}
	if err := ValidateSnapshot(b.Snapshot); err != nil {
		return err
	}
	if err := validateReceipts(b.Snapshot, b.Receipts); err != nil {
		return err
	}
	var files map[string]canonicalFile
	var err error
	if b.Format == "aplec-backup/1" {
		for _, task := range b.Snapshot.Tasks {
			if task.Claim != nil || task.SessionID != "" || len(task.Sessions) > 0 {
				return fmt.Errorf("legacy backup retains execution continuations; explicit reviewed retirement migration is required")
			}
		}
		b.Snapshot.SchemaVersion = SchemaVersion
		reserveIDs(&b.Snapshot)
		files, err = renderFiles(b.Snapshot, b.Receipts, nil)
		if err != nil {
			return err
		}
	} else {
		files = b.Files
		snapshot, receipts, err := decodeFiles(files)
		if err != nil {
			return err
		}
		if !sameSemantic(snapshot, b.Snapshot) || !sameSemantic(sortedReceipts(receipts), sortedReceipts(b.Receipts)) {
			return fmt.Errorf("backup canonical files disagree with snapshot/receipts")
		}
	}
	decoded, decodedReceipts, roundTripErr := decodeFiles(files)
	if roundTripErr != nil || !sameSemantic(decoded, b.Snapshot) || !sameSemantic(sortedReceipts(decodedReceipts), sortedReceipts(b.Receipts)) {
		return fmt.Errorf("backup render round trip failed: %v", roundTripErr)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err = os.Lstat(absolute); err == nil {
		return fmt.Errorf("restore destination already exists: %s", absolute)
	} else if !os.IsNotExist(err) {
		return err
	}
	parent := filepath.Dir(absolute)
	if err = os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	temporary, err := os.MkdirTemp(parent, ".aplec-restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temporary)
	if _, err = gitRun(temporary, nil, nil, "init", "-q", "--initial-branch=aplec"); err != nil {
		return err
	}
	if checkpoint != nil {
		checkpoint("initialized")
	}
	if err := writeInitializationGuard(temporary); err != nil {
		return err
	}
	commit, err := publishTree(temporary, "", files, "chore: restore canonical Aplec backup", "Aplec backup restoration")
	if err != nil {
		return err
	}
	if warning := materialize(temporary, "", commit); warning != "" {
		return fmt.Errorf("restored checkout could not be materialized: %s", warning)
	}
	if _, _, _, err = loadAuthority(temporary); err != nil {
		return err
	}
	if checkpoint != nil {
		checkpoint("committed")
		checkpoint("before_publish")
	}
	if err = publishDirectory(temporary, absolute); err != nil {
		return err
	}
	if checkpoint != nil {
		checkpoint("published")
	}
	return nil
}
func sortedReceipts(receipts []receipt) []receipt {
	out := append([]receipt(nil), receipts...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func writeInitializationGuard(root string) error {
	file, err := os.OpenFile(filepath.Join(root, ".git", "aplec-initialized"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("store initialization already started: %w", err)
	}
	_, err = file.WriteString(AuthorityRef + "\n")
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	return closeErr
}

type backupBoundWriter struct {
	io.Writer
	remaining int
}

func (w *backupBoundWriter) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		return 0, fmt.Errorf("portable backup size bound exceeded")
	}
	n, err := w.Writer.Write(p)
	w.remaining -= n
	return n, err
}
