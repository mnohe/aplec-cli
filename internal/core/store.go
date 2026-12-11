package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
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
	productID         string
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
	return Snapshot{SchemaVersion: SchemaVersion, StoreID: newID(), Queue: &TaskQueue{Tasks: []string{}}, Stages: map[string]Stage{}, Tasks: map[string]Task{}, Policy: Policy{Verification: Bool(false), Environment: Bool(false), Review: Bool(false), PR: Bool(false), Merge: Bool(false)}}
}

// Open opens a dedicated canonical Git store, initializing an absent/empty root.
// Existing SQLite files are never opened, modified, or treated as a cache.
func Open(path string) (*Store, error) { return OpenProduct(path, "") }
func OpenProduct(path, product string) (*Store, error) {
	if product != "" && !ValidProductID(product) {
		return nil, fmt.Errorf("product ID must begin with an uppercase letter and contain only uppercase letters or digits")
	}
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("store path is required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	absolute = filepath.Clean(absolute)
	if product == "" {
		if _, err := os.Stat(filepath.Join(absolute, ".git")); os.IsNotExist(err) {
			return nil, fmt.Errorf("a product identifier is required to initialise a datastore")
		}
	}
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
		if _, err = gitRun(context.Background(), absolute, gitOptions{}, "init", "-q", "--initial-branch=aplec"); err != nil {
			return nil, err
		}
	}
	root, err := dedicatedRoot(context.Background(), absolute)
	if err != nil {
		return nil, err
	}
	s := &Store{path: root, taskIDRandom: rand.Reader}
	if _, err = gitText(context.Background(), root, "rev-parse", "--verify", AuthorityRef+"^{commit}"); err == nil {
		authority, _, _, loadErr := loadAuthority(context.Background(), root)
		if loadErr != nil {
			return nil, loadErr
		}
		if product != "" && authority.Snapshot.ProductID != product {
			return nil, fmt.Errorf("product declaration differs from existing repository")
		}
		s.productID = authority.Snapshot.ProductID
		s.storeID = authority.Snapshot.StoreID
		return s, nil
	}
	if _, err := os.Stat(filepath.Join(root, ".git", "aplec-initialized")); err == nil {
		return nil, fmt.Errorf("designated authority ref is missing from an initialized store; inspect Git history before recovery")
	}
	if _, err := os.Stat(filepath.Join(root, markerPath)); err == nil {
		return nil, fmt.Errorf("canonical declaration exists but authority ref is missing")
	}
	if product == "" {
		return nil, fmt.Errorf("a product identifier is required to initialise a datastore")
	}
	parent, _ := gitText(context.Background(), root, "rev-parse", "--verify", "HEAD^{commit}")
	existing := map[string]canonicalFile{}
	if parent != "" {
		existing, err = readTree(context.Background(), root, parent)
		if err != nil {
			return nil, err
		}
	}
	for name := range existing {
		if name == markerPath || managedRecordPath(name) || name == "history.yaml" {
			return nil, fmt.Errorf("managed canonical namespace collides with existing repository files")
		}
	}
	snapshot := fresh()
	snapshot.Queue = &TaskQueue{Tasks: []string{}}
	snapshot.SchemaVersion = SchemaVersion
	if product != "" {
		snapshot.SchemaVersion = SchemaVersion
	}
	snapshot.ProductID = product
	s.productID = product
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

// LookupReceipt checks an exact durable request before a frontend evaluates
// new-effect preconditions. A receipt is read from one immutable authority tree.
func (s *Store) LookupReceipt(req Request) (Result, bool, error) {
	digest, err := requestDigest(req)
	if err != nil {
		return Result{}, false, err
	}
	authority, _, receipts, err := loadAuthority(context.Background(), s.path)
	if err != nil {
		return Result{}, false, err
	}
	if authority.Snapshot.StoreID != s.storeID || authority.Snapshot.ProductID != s.productID {
		return Result{}, false, fmt.Errorf("store identity changed")
	}
	return replayReceipt(receipts, req.OperationID, digest)
}
func (s *Store) Snapshot() (Snapshot, error) {
	snapshot, err := ReadSnapshot(s.path)
	if err == nil && snapshot.ProductID != s.productID {
		return Snapshot{}, fmt.Errorf("product identity changed")
	}
	if err == nil && snapshot.StoreID != s.storeID {
		return Snapshot{}, fmt.Errorf("store identity changed: expected %s, found %s", s.storeID, snapshot.StoreID)
	}
	return snapshot, err
}

// ReadSnapshot returns the store's committed authority overlaid with authored
// edits in its checkout.
//
// The committed records are read without a lock: a commit never changes. The
// editable checkout lock is held only to confirm that no publication moved the
// authority meanwhile and to observe the checkout, because a publisher
// materializes its files under that lock. Other readers and publishers
// therefore wait for that observation rather than for a full load. When the
// authority has moved, the snapshot is loaded again under the lock.
func ReadSnapshot(path string) (Snapshot, error) {
	authority, files, receipts, err := loadAuthority(context.Background(), path)
	if err != nil {
		return Snapshot{}, err
	}
	lock, err := lockEditableCheckout(authority.Path)
	if err != nil {
		return Snapshot{}, err
	}
	defer lock.Close()
	unchanged, err := authorityUnchanged(authority.Path, authority.Snapshot)
	if err != nil {
		return Snapshot{}, err
	}
	if !unchanged {
		if authority, files, receipts, err = loadAuthority(context.Background(), path); err != nil {
			return Snapshot{}, err
		}
	}
	err = observeEditableTasks(authority.Path, &authority.Snapshot, files, receipts)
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
	var checkoutLock *os.File
	defer func() {
		if checkoutLock != nil {
			checkoutLock.Close()
		}
	}()
	publishResult := func(result Result, product string) (Result, error) {
		if checkoutLock != nil {
			checkoutLock.Close()
			checkoutLock = nil
		}
		return s.publishResult(result, product)
	}
	digest, err := requestDigest(req)
	if err != nil {
		return zero, err
	}
	var reservedSpecID string
	// Competing creators may observe the same candidate on each round. Allow a
	// bounded group of writers to publish in turn without imposing a numeric
	// ceiling smaller than ordinary monitor concurrency. Explicit observations
	// still fail on their first lost CAS below.
	for attempt := 0; attempt < 64; attempt++ {
		authority, files, receipts, err := loadAuthority(context.Background(), s.path)
		if err != nil {
			return zero, err
		}
		if authority.Snapshot.StoreID != s.storeID || authority.Snapshot.ProductID != s.productID {
			return zero, fmt.Errorf("store identity changed: expected %s, found %s", s.storeID, authority.Snapshot.StoreID)
		}
		if checkoutLock == nil {
			checkoutLock, err = lockEditableCheckout(authority.Path)
			if err != nil {
				return zero, err
			}
			// A publisher that finished while this operation waited has moved
			// the authority and materialized its files; observe its result.
			unchanged, err := authorityUnchanged(authority.Path, authority.Snapshot)
			if err != nil {
				return zero, err
			}
			if !unchanged {
				continue
			}
		}
		if result, found, replayErr := replayReceipt(receipts, req.OperationID, digest); found || replayErr != nil {
			if found && replayErr == nil {
				if warning := checkoutWarning(context.Background(), s.path, authority.Commit); warning != "" {
					result.Warnings = []string{warning}
				}
			}
			if found && replayErr == nil {
				return publishResult(result, authority.Snapshot.ProductID)
			}
			return result, replayErr
		}
		switch req.Action {
		case "task.update", "task.steps", "task.admit", "task.reverify", "task.rework", "project.update", "stage.update", "policy.set", "store.configure", "import", "ids.migrate":
			if req.ExpectedCommit == "" {
				return zero, fmt.Errorf("%w: expected_commit from the original observation is required for replacement", ErrInvalid)
			}
		}
		if req.ExpectedCommit != "" && req.ExpectedCommit != authority.Commit {
			return zero, fmt.Errorf("%w: expected committed observation %s, found %s", ErrStale, req.ExpectedCommit, authority.Commit)
		}
		snapshot := authority.Snapshot
		assessmentGuardSnapshot := snapshot
		assessmentGuardSnapshot.RemediationPlans = maps.Clone(snapshot.RemediationPlans)
		if strings.HasPrefix(req.Action, "assessment.") || len(req.CompletionAssessments) > 0 {
			if err := guardAssessmentRequest(s.path, snapshot, req); err != nil {
				return zero, err
			}
		}
		if err := observeEditableTasks(authority.Path, &snapshot, files, receipts); err != nil {
			return zero, err
		}
		observed := observeCheckout(authority.Path, files, snapshot)
		var authoredSpecs map[string]canonicalFile
		if req.Action == "spec.commit" {
			if req.SpecCommit == nil || req.SpecCommit.ExpectedContent == "" {
				return zero, fmt.Errorf("spec commit requires the original working-content token")
			}
			authoredSpecs, err = readWorkingSpecFiles(authority.Path)
			if err != nil {
				return zero, err
			}
			if specFilesToken(authoredSpecs) != req.SpecCommit.ExpectedContent {
				return zero, fmt.Errorf("%w: specification files changed after the observation", ErrStale)
			}
			if specFilesToken(specificationFiles(files)) == req.SpecCommit.ExpectedContent {
				return zero, fmt.Errorf("no specification changes to commit")
			}
			if err := evaluateSpecFiles(&snapshot, authoredSpecs); err != nil {
				return zero, err
			}
			for name, file := range authoredSpecs {
				observed[name] = file.Data
			}
			for name := range specificationFiles(files) {
				if _, exists := authoredSpecs[name]; !exists {
					observed[name] = nil
				}
			}
		}
		newSpecRevision, err := prepareDurableSpecReference(&snapshot, &req, &reservedSpecID)
		if err != nil {
			return zero, err
		}
		{
			if problems := snapshot.TaskProblems[snapshot.ResolveTaskID(req.TaskID)]; len(problems) > 0 && (req.Action == "task.claim" || req.Action == "task.resume" || req.Action == "task.submit" || req.Action == "task.verify") {
				return zero, fmt.Errorf("%w: %s", ErrInvalid, strings.Join(problems, "; "))
			}
			if req.ExpectedTaskDigest != "" && req.ExpectedTaskDigest != AuthoredTaskDigest(snapshot.Tasks[snapshot.ResolveTaskID(req.TaskID)]) {
				return zero, fmt.Errorf("%w: authored task changed", ErrStale)
			}
		}
		snapshot.legacySessionRole = legacySessionRole(snapshot, req, receipts)
		if err := submissionFreshness(snapshot, receipts, req); err != nil {
			return zero, err
		}
		var retired map[string][]string
		release := func() {}
		if req.Action == "ids.migrate" {
			release, retired, err = s.guardStoppedRuntime(req, snapshot)
			if err != nil {
				return zero, err
			}
		}
		var result Result
		if req.TaskSelector != "" || req.TaskIDs != nil || req.Destination != "" || req.Tags != nil || req.Action == "task.tag" || req.Action == "task.state" {
			result, err = evaluateSelection(&snapshot, req, s.taskIDRandom, receipts)
		} else {
			result, err = evaluate(&snapshot, req, s.taskIDRandom, retired)
		}
		if err != nil {
			release()
			return zero, err
		}
		advanceTag := req.Action == "spec.reconcile" && specChangesAccounted(snapshot)
		result.SpecRevisionID = newSpecRevision
		result.ReconciliationTagAdvanced = advanceTag
		if req.Action == "ids.reconcile" || req.Recovery != nil {
			release, _, err = s.guardStoppedRuntime(req, snapshot)
			if err != nil {
				return zero, err
			}
		}
		resultRaw, err := json.Marshal(result)
		if err != nil {
			release()
			return zero, err
		}
		receipts = append(receipts, receipt{ID: req.OperationID, Digest: digest, Result: resultRaw})
		renderInputs := files
		{
			renderInputs = maps.Clone(files)
			for _, task := range snapshot.Tasks {
				name := taskRecordPath(task)
				if data, ok := observed[name]; ok {
					file := renderInputs[name]
					file.Data = data
					renderInputs[name] = file
				}
			}
		}
		if authoredSpecs != nil {
			renderInputs = replaceSpecFiles(renderInputs, authoredSpecs)
		}
		if req.Action == "store.skill.update" {
			for _, name := range []string{trackingSkillPath, trackingBundlePath, "AGENTS.md"} {
				if prior, exists := files[name]; exists {
					data, readErr := readValidationFile(authority.Path, name)
					if readErr != nil || !bytes.Equal(data, prior.Data) {
						return zero, fmt.Errorf("skill update preserves local changes to %s; review and commit them first", name)
					}
				}
			}
			if err := installTrackingBundle(renderInputs, true); err != nil {
				return zero, err
			}
		}
		rendered, err := renderFiles(snapshot, receipts, renderInputs)
		if err != nil {
			release()
			return zero, fmt.Errorf("%w: render canonical state: %s", ErrInvalid, err)
		}
		if req.Action == "ids.reconcile" {
			rendered = recoveryIDFiles(files, rendered, req.OperationID)
		}
		decoded, decodedReceipts, err := decodeFiles(rendered, evaluatedSpecLoader(snapshot, rendered))
		if err != nil || !sameSemantic(snapshot, decoded) || !sameSemantic(sortedReceipts(receipts), decodedReceipts) {
			release()
			return zero, fmt.Errorf("%w: canonical render round trip: %v", ErrInvalid, err)
		}
		if s.beforePublish != nil {
			s.beforePublish()
		}
		if strings.HasPrefix(req.Action, "assessment.") || len(req.CompletionAssessments) > 0 {
			if err := guardAssessmentRequest(s.path, assessmentGuardSnapshot, req); err != nil {
				release()
				return zero, err
			}
		}
		publication := gitPublication{SpecRevisionID: newSpecRevision}
		if advanceTag {
			publication.Reconciled = req.ExpectedReconciled
		}
		commit, err := publishGitTree(s.path, authority.Commit, rendered, storeCommitMessage(req.Action, result), publication)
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
		warning := ""
		{
			warning = materializeObserved(s.path, authority.Commit, commit, files, rendered, observed)
		}

		if warning != "" {
			result.Warnings = []string{warning}
		}
		return publishResult(result, snapshot.ProductID)
	}
	return zero, fmt.Errorf("%w: concurrent authority publications did not settle", ErrStale)
}

func requestDigest(req Request) (string, error) {
	if strings.TrimSpace(req.OperationID) == "" {
		return "", fmt.Errorf("%w: operation_id is required", ErrInvalid)
	}
	var input any = req
	if req.Action == "queue.focus.amend" {
		// Validate shape before receipt lookup: omitempty can otherwise make
		// omitted and explicitly empty forbidden fields hash identically.
		if err := validateFocusAmendmentRequest(req); err != nil {
			return "", fmt.Errorf("%w: %s", ErrInvalid, err)
		}
	}
	if req.Action == "task.update" && req.ExpectedFocusID != "" && (req.Task == nil || req.Task.Dependencies == nil) {
		// With the new focus marker, [] clears a source fallback. Reject
		// omission before looking up a receipt: omitempty encodes them alike.
		return "", fmt.Errorf("%w: expected_focus_id on task.update requires an explicit dependencies list", ErrInvalid)
	}
	if req.Action == "task.resources" {
		if req.RoleResources == nil && req.AdmissionResources == nil {
			return "", fmt.Errorf("%w: task.resources needs explicit resource declarations", ErrInvalid)
		}
		// Before admission_resources existed, role_resources:{} was the only
		// valid empty-map request and its original receipts remain replayable.
		// For new shapes, omission retains a declaration and {} clears it.
		clearRole := req.RoleResources != nil && len(req.RoleResources) == 0
		clearAdmission := req.AdmissionResources != nil && len(req.AdmissionResources) == 0
		if clearAdmission || (clearRole && req.AdmissionResources != nil) {
			input = struct {
				Request        Request `json:"request"`
				ClearRole      bool    `json:"clear_role,omitempty"`
				ClearAdmission bool    `json:"clear_admission,omitempty"`
			}{req, clearRole, clearAdmission}
		}
	}
	original, err := json.Marshal(input)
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
	authority, _, receipts, err := loadAuthority(context.Background(), s.path)
	if err != nil {
		return Result{}, false, err
	}
	if authority.Snapshot.StoreID != s.storeID || authority.Snapshot.ProductID != s.productID {
		return Result{}, false, fmt.Errorf("store identity changed: expected %s, found %s", s.storeID, authority.Snapshot.StoreID)
	}
	result, found, err := replayReceipt(receipts, req.OperationID, digest)
	if found && err == nil {
		if warning := checkoutWarning(context.Background(), s.path, authority.Commit); warning != "" {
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
	return evaluateAt(snapshot, req, random, retired, time.Now().UTC().Format(time.RFC3339Nano))
}

// evaluateAt also lets upstream reconciliation reproduce an isolated scheduling
// proposal byte for byte, using its original event timestamp.
func evaluateAt(snapshot *Snapshot, req Request, random io.Reader, retired map[string][]string, timestamp string) (Result, error) {
	if req.ExecutionKey == "" {
		req.ExecutionKey = "local"
		if task := snapshot.Tasks[snapshot.ResolveTaskID(req.TaskID)]; task.Claim != nil && req.ExpectedClaim == task.Claim.OperationID {
			req.ExecutionKey = task.Claim.ExecutionKey
		}
		if req.Action == "task.claim" || req.Action == "task.resume" {
			req.ExecutionKey = req.SessionID
			if req.Action == "task.resume" {
				task := snapshot.Tasks[snapshot.ResolveTaskID(req.TaskID)]
				role := req.Role
				if role == "" {
					role = "implementer"
				}
				matches := 0
				for key, session := range task.RoleSessions[role] {
					if req.SessionID == "" || req.SessionID == session {
						matches++
						req.ExecutionKey = key
					}
				}
				if matches != 1 {
					return Result{}, fmt.Errorf("resume requires one unambiguous retained session; supply --session explicitly")
				}
			}
		}
	}
	at, clockErr := time.Parse(time.RFC3339Nano, timestamp)
	if clockErr != nil {
		return Result{}, fmt.Errorf("invalid operation timestamp: %w", clockErr)
	}
	snapshot.evaluationAt = at
	defer func() { snapshot.evaluationAt = time.Time{} }()
	var zero Result
	if req.Probe && req.Action != "resource.observe" {
		return zero, fmt.Errorf("%w: probe proposals must be resource observations", ErrInvalid)
	}
	if req.Schedule && req.Action == "queue.refill" {
		if req.ExpectedRevision == nil || req.ExpectedCommit == "" || req.TaskID != "" || req.Role != "" || req.WaitGate != nil {
			return zero, fmt.Errorf("%w: scheduler refill requires an observed store and an empty queue", ErrInvalid)
		}
	} else if req.Schedule {
		t := snapshot.Tasks[req.TaskID]
		if req.Action != "task.wait" || t.State != "ready" || t.Claim != nil || req.WaitGate == nil || req.WaitGate.Kind != "resource" ||
			req.ExpectedRevision == nil || req.ExpectedCommit == "" || (req.Role != "implementer" && req.Role != "verifier") {
			return zero, fmt.Errorf("%w: scheduling requires an observed ready task and a resource handoff", ErrInvalid)
		}
	}
	if req.ExpectedRevision != nil && *req.ExpectedRevision != snapshot.Revision {
		return zero, fmt.Errorf("%w: expected %d, found %d", ErrStale, *req.ExpectedRevision, snapshot.Revision)
	}
	switch req.Action {
	case "task.update", "task.steps", "task.admit", "task.reverify", "task.rework", "project.update", "stage.update", "policy.set", "store.configure", "import", "ids.migrate":
		if req.ExpectedRevision == nil {
			return zero, fmt.Errorf("%w: expected_revision is required for replacement", ErrInvalid)
		}
	}
	if snapshot.ProductID != "" {
		resolve := snapshot.ResolveTaskID
		req.TaskID = resolve(req.TaskID)
		req.Before, req.After = resolve(req.Before), resolve(req.After)
		if req.Task != nil {
			copied := *req.Task
			req.Task = &copied
			copied.ID = resolve(copied.ID)
			copied.Dependencies = slices.Clone(copied.Dependencies)
			copied.DependencyMilestones = remapDependencyKeys(copied.DependencyMilestones, resolve)
			copied.Decision = remapDecision(copied.Decision, resolve)
			copied.VerificationDependencies = remapWaitIDs(copied.VerificationDependencies, resolve)
			for i, id := range copied.Dependencies {
				copied.Dependencies[i] = resolve(id)
			}
		}
	}
	reserveIDs(snapshot)
	if req.Action == "task.create" && req.Task != nil {
		cloned := *req.Task
		req.Task = &cloned
		if req.Task.ID == "" {
			id, err := allocateTaskID(*snapshot, random)
			if err != nil {
				return zero, fmt.Errorf("%w: %s", ErrInvalid, err)
			}
			req.Task.ID = id
		}
	}
	if req.Action == "task.plan" && req.TaskID == "" && req.Task != nil {
		req.TaskID = req.Task.ID
	}
	previousFocus := snapshot.QueueFocus
	previousQueue := snapshot.Queue
	priorState := snapshot.Tasks[req.TaskID].State
	if req.Task != nil {
		priorState = snapshot.Tasks[req.Task.ID].State
	}
	if selectsReadyTask(req) ||
		req.Action == "task.claim" || req.Action == "task.resume" {
		materializeQueue(snapshot)
	}
	previousGate := snapshot.Tasks[req.TaskID].WaitGate
	if req.GateID != "" {
		t := snapshot.Tasks[req.TaskID]
		for _, b := range t.Blockers {
			if b.ID == req.GateID {
				t.WaitGate = blockerGate(b)
				snapshot.Tasks[t.ID] = t
				previousGate = t.WaitGate
				break
			}
		}
	}
	var decisionCancelled []string
	if req.Action == "task.decide.close" {
		t := snapshot.Tasks[req.TaskID]
		choice := req.Outcome
		if choice == "" && t.Decision != nil {
			choice = t.Decision.Selected
		}
		for _, id := range decisionRuledOut(t, choice) {
			if branch := snapshot.Tasks[id]; branch.State != "done" && branch.State != "cancelled" {
				decisionCancelled = append(decisionCancelled, id)
			}
		}
	}
	previousClaim := snapshot.Tasks[req.TaskID].Claim
	var previousTask Task
	if req.Action == "task.update" && req.Task != nil {
		previousTask = snapshot.Tasks[req.Task.ID]
		previousGate = previousTask.WaitGate
	}
	if req.GateID != "" {
		switch req.Action {
		case "task.answer", "task.withdraw", "task.rework", "task.unpark", "task.resolve", "task.claim", "task.resume", "task.review", "task.verification.skip", "task.environment", "task.pr", "task.merge":
			if previousGate == nil || previousGate.ID != req.GateID {
				return zero, fmt.Errorf("%w: gate %q is no longer current on task %s", ErrStale, req.GateID, req.TaskID)
			}
		}
	}
	if err := validateCompletionAssessments(*snapshot, req); err != nil {
		return zero, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	if err := transition(snapshot, req); err != nil {
		return zero, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	if len(req.CompletionAssessments) > 0 {
		if snapshot.Assessments == nil {
			snapshot.Assessments = map[string]AssessmentRecord{}
		}
		for _, a := range req.CompletionAssessments {
			snapshot.Assessments[a.ID] = a
		}
	}
	retainWorkflowGate(snapshot, req, previousGate)
	if previousClaim != nil && snapshot.Tasks[req.TaskID].Claim == nil {
		switch req.Action {
		case "task.submit", "task.verify", "task.wait", "task.pause", "task.park", "task.release", "task.step":
			t := snapshot.Tasks[req.TaskID]
			claim := *previousClaim
			claim.Yielded = true
			t.Claim = &claim
			t.State = "ongoing"
			snapshot.Tasks[t.ID] = t
		}
	}
	if err := updateQueueAfterTransition(snapshot, req, previousFocus, priorState); err != nil {
		return zero, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	finishWorkflowTasks(snapshot)
	if previousClaim != nil && previousClaim.Role == "verifier" && len(previousClaim.VerificationPasses) > 0 {
		t := snapshot.Tasks[req.TaskID]
		if t.Claim == nil && t.Submitted && t.Verification == "pending" && (t.State == "ready" || t.State == "waiting") {
			// A paused verification has not delivered its verdict. Its next
			// admission must observe the passes again before resuming the session.
			var ids []string
			for id := range previousClaim.VerificationPasses {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids {
				t.VerificationDependencies = appendUnique(t.VerificationDependencies, id)
			}
			snapshot.Tasks[t.ID] = t
		}
	}
	if req.Action == "ids.migrate" {
		snapshot.IDMigrations[len(snapshot.IDMigrations)-1].RetiredRuntimeSessions = retired
	}
	reserveIDs(snapshot)
	switch req.Action {
	case "ids.reconcile", "task.plan", "task.steps":
	case "task.update":
		if replacementChangesContract(previousTask, snapshot.Tasks[req.Task.ID]) {
			reconcileVerification(snapshot)
		}
	default:
		reconcileVerification(snapshot)
	}
	snapshot.Revision++
	event := Event{Recovery: req.Recovery, StageID: req.StageID, OperationID: req.OperationID, Action: req.Action, ExecutionKey: req.ExecutionKey, TaskID: req.TaskID, At: timestamp, Reason: req.Reason, Evidence: req.Evidence, Revision: snapshot.Revision}
	if req.Action == "task.decide" || req.Action == "task.decide.close" {
		event.DecisionOutcome = snapshot.Tasks[req.TaskID].Decision.Selected
		event.RelatedTasks = decisionCancelled
	}
	event.QueueChanged = !sameTaskQueue(previousQueue, snapshot.Queue) || strings.HasPrefix(req.Action, "queue.") && snapshot.Queue != nil
	if isFocusDecision(*snapshot, req) {
		event.MilestoneDecisionFocusID = snapshot.QueueFocus.ActivationOperationID
	}
	if previousFocus != snapshot.QueueFocus {
		if snapshot.QueueFocus != nil {
			event.QueueFocusID = snapshot.QueueFocus.ActivationOperationID
		} else {
			event.QueueFocusID = previousFocus.ActivationOperationID
		}
	}
	if req.Action == "task.verify" && previousClaim != nil {
		event.VerificationPasses = previousClaim.VerificationPasses
	}
	if req.Action == "task.claim" || req.Action == "task.resume" {
		if claim := snapshot.Tasks[req.TaskID].Claim; claim != nil {
			event.VerificationPasses = claim.VerificationPasses
		}
	}
	if req.Action == "ids.reconcile" {
		event.StageID = ""
		event.Evidence = append([]Evidence{recoveryIDSourceEvidence(*req.IDReconciliation)}, event.Evidence...)
	}
	if !strings.HasPrefix(req.Action, "task.") && req.Action != "queue.place" && req.Action != "queue.remove" {
		event.TaskID = ""
	} else if req.Task != nil {
		event.TaskID = req.Task.ID
	}
	if task, ok := snapshot.Tasks[event.TaskID]; ok {
		// Record only an opening or a closing gate. Notes during the wait
		// must not look like additional handoffs.
		if previousGate != nil && task.WaitGate == nil {
			event.WaitGate = previousGate
		} else if previousGate != nil && task.WaitGate != nil && previousGate.ID != task.WaitGate.ID {
			event.ReplacedGate = previousGate
			event.WaitGate = task.WaitGate
		} else if previousGate == nil {
			event.WaitGate = task.WaitGate
		}
	}
	snapshot.History = append(snapshot.History, event)
	if task, ok := snapshot.Tasks[event.TaskID]; ok {
		task.History = append(task.History, event)
		snapshot.Tasks[task.ID] = task
	}
	result := Result{Recovery: req.Recovery, OperationID: req.OperationID, StoreID: snapshot.StoreID, Revision: snapshot.Revision, Action: req.Action}
	if req.Assessment != nil {
		value := snapshot.Assessments[req.Assessment.ID]
		result.Assessment = &value
	}
	if req.Disposition != nil {
		value := snapshot.FindingDispositions[req.Disposition.ID]
		result.Disposition = &value
	}
	if req.RemediationPlan != nil {
		value := snapshot.RemediationPlans[req.RemediationPlan.ID]
		result.RemediationPlan = &value
	}
	if req.Action == "assessment.materialize" {
		value := snapshot.RemediationPlans[req.PlanID]
		result.RemediationPlan = &value
		result.RelatedTasks = map[string]Task{}
		for _, task := range value.Tasks {
			result.RelatedTasks[task.ID] = snapshot.Tasks[task.ID]
		}
	}
	if len(decisionCancelled) > 0 {
		result.RelatedTasks = map[string]Task{}
		for _, id := range decisionCancelled {
			branch := snapshot.Tasks[id]
			derived := Event{OperationID: event.OperationID, Revision: event.Revision, At: event.At, ExecutionKey: event.ExecutionKey, TaskID: id, Action: "task.cancel", Reason: decisionCancellationReason(event)}
			branch.History = append(branch.History, derived)
			snapshot.Tasks[id] = branch
			result.RelatedTasks[id] = branch
		}
	}
	if event.QueueChanged {
		result.Queue = snapshot.Queue
	}
	if event.QueueFocusID != "" {
		result.QueueFocus = snapshot.QueueFocus
		if result.QueueFocus == nil {
			result.ReleasedFocusID = event.QueueFocusID
		}
	}
	if req.Resource != nil {
		resource := snapshot.Resources[req.Resource.Name]
		result.Resource = &resource
	}
	if req.Action == "spec.reconcile" {
		plan := snapshot.Reconciliations[req.OperationID]
		result.Reconciliation = &plan
		result.RelatedTasks = map[string]Task{}
		for id, task := range snapshot.Tasks {
			for _, h := range task.History {
				if h.Action == "spec.reconcile" && h.OperationID == req.OperationID {
					result.RelatedTasks[id] = task
					break
				}
			}
		}
	}
	switch req.Action {
	case "import":
		result.ImportedSubmissionBaselines = recordImportedSubmissions(snapshot, event)
	case "task.admit":
		result.Admission = req.Admission
	case "ids.migrate":
		result.IDMigration = req.IDMigration
	}
	if err := ValidateSnapshot(*snapshot); err != nil {
		return zero, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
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
	Format       string `json:"format"`
	ObjectFormat string `json:"object_format"`
	GitBundle    []byte `json:"git_bundle"`
	BundleSHA256 string `json:"bundle_sha256"`
}

func validateReceipts(snapshot Snapshot, receipts []receipt) error {
	seen := map[string]bool{}
	var focus, queue Result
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
		if result.Queue != nil && result.Revision > queue.Revision {
			queue = result
		}
		if (result.QueueFocus != nil || result.ReleasedFocusID != "") && result.Revision > focus.Revision {
			focus = result
		}
	}
	if err := validateQueueReceipt(snapshot, queue); err != nil {
		return err
	}
	return validateFocusReceipt(snapshot, focus)
}

// Backup reads committed authority only and preserves all committed opaque files,
// modes and exact AsciiDoc body bytes. Existing destinations are never replaced.
func Backup(source, path string) error {
	return backupGit(source, path, "", "")
}
func (s *Store) Backup(path string) error {
	return backupGit(s.path, path, s.storeID, s.productID)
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
func decodeBackup(r io.Reader) (backup, error) {
	var b backup
	limited := &io.LimitedReader{R: r, N: maxPortableBackupBytes + 1}
	decoder := json.NewDecoder(limited)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&b); err != nil {
		return backup{}, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return backup{}, fmt.Errorf("unexpected trailing backup data")
	}
	if limited.N <= 0 {
		return backup{}, fmt.Errorf("portable backup size bound exceeded")
	}
	if b.Format != "aplec-backup/1" {
		return backup{}, fmt.Errorf("unsupported backup format %q", b.Format)
	}
	sum := sha256.Sum256(b.GitBundle)
	if len(b.GitBundle) == 0 || hex.EncodeToString(sum[:]) != b.BundleSHA256 {
		return backup{}, fmt.Errorf("backup bundle checksum differs")
	}
	if b.ObjectFormat != "sha1" && b.ObjectFormat != "sha256" {
		return backup{}, fmt.Errorf("unsupported Git object format")
	}
	return b, nil
}

func canonicalBackupSnapshot(b backup) (Snapshot, error) {
	return inspectGitBackup(b)
}

func Restore(path string, r io.Reader) error { return restore(path, r, nil) }
func restore(path string, r io.Reader, checkpoint func(string)) error {
	b, err := decodeBackup(r)
	if err != nil {
		return err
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
	if err = unpackBackup(temporary, b); err != nil {
		return err
	}
	if checkpoint != nil {
		checkpoint("initialized")
	}
	authority, files, _, err := loadAuthority(context.Background(), temporary)
	if err != nil {
		return err
	}
	before := make(map[string]canonicalFile, len(files))
	for name, file := range files {
		before[name] = file
	}
	if err := installTrackingBundle(files, false); err != nil {
		return err
	}
	commit := authority.Commit
	if !sameSemantic(before, files) {
		commit, err = publishGitTree(temporary, commit, files, "chore: install database tracking guidance", gitPublication{})
		if err != nil {
			return err
		}
	}
	if warning := materialize(temporary, "", commit); warning != "" {
		return fmt.Errorf("restored checkout could not be materialized: %s", warning)
	}
	if _, _, _, err = loadAuthority(context.Background(), temporary); err != nil {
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
