package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/pathutil"
)

// ResourceRetryError asks a worker to yield a resource wait and retry later.
type ResourceRetryError struct {
	Resource  string
	Reason    string
	Operation bool // Catalog resources support a typed operation wait.
}

func (e *ResourceRetryError) Error() string {
	return fmt.Sprintf("resource %s: %s", e.Resource, e.Reason)
}
func (e *ResourceRetryError) ExitCode() int { return 75 }

// ErrOperationClaimLost means the exact attempt can no longer run operations.
var ErrOperationClaimLost = errors.New("resource operation lost its worker claim")

// Version 2 locates the mutex for an operation on a retained slot in the
// physical pool. Both runtime records pin it so callers cannot mix mutexes.
const resourceOperationProtocol = 2

type operationBinding struct {
	worker      WorkerContext
	session     Session
	stateDir    string
	attested    bool
	attestation *operationAttestationDescriptor
}

// RunResourceOperation executes one argv vector in the current worker's bound
// directory. Shared capacity is held through termination of the command tree.
func RunResourceOperation(ctx context.Context, contextPath, resource string, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("resource operations require Windows nested Job Objects")
	}
	if resource == "" || len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return fmt.Errorf("resource operation needs a resource and a command")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	binding, err := loadOperationBinding(ctx, contextPath)
	if err != nil {
		return err
	}
	snapshot, task, err := binding.current(ctx)
	if err != nil {
		return err
	}
	cmd, err := operationCommand(binding.worker.Directory, argv)
	if err != nil {
		return err
	}
	lock, slotPath, err := binding.acquire(snapshot, task, resource)
	if err != nil {
		return err
	}
	defer lock.Close()
	acquired := time.Now().UTC()
	// Close the interval between observing the claim and acquiring capacity.
	snapshot, _, err = binding.current(ctx)
	if err != nil {
		return err
	}
	if reason := core.ResourceAvailability(snapshot, resource, time.Now()); reason != "" {
		return resourceOperationRetry(snapshot, resource, reason)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	definition, catalog := snapshot.Resources[resource]
	acquiredAt := ""
	if definition.ActivityProof != nil {
		acquiredAt = acquired.Format(time.RFC3339Nano)
	}
	return binding.execute(ctx, cmd, resource, slotPath, catalog, acquiredAt, stderr)
}

func resourceOperationRetry(snapshot core.Snapshot, resource, reason string) *ResourceRetryError {
	_, catalog := snapshot.Resources[resource]
	return &ResourceRetryError{Resource: resource, Reason: reason, Operation: catalog}
}

func loadOperationBinding(ctx context.Context, path string) (operationBinding, error) {
	b, err := readOperationBinding(ctx, path)
	if err != nil {
		return b, err
	}
	b.attested, err = b.hasOperationAttestation()
	if err != nil {
		return b, fmt.Errorf("%w: %w", ErrOperationClaimLost, err)
	}
	return b, b.verifySession(ctx)
}

// readOperationBinding checks the canonical files and exact claim. The caller
// supplies the trusted evidence that the worker process is still alive.
func readOperationBinding(ctx context.Context, path string) (operationBinding, error) {
	var b operationBinding
	if !filepath.IsAbs(path) {
		return b, fmt.Errorf("resource operation needs an absolute worker context path")
	}
	if err := readOperationJSON(path, &b.worker); err != nil {
		return b, fmt.Errorf("worker context: %w", err)
	}
	w := b.worker
	if !filepath.IsAbs(w.Store) || !filepath.IsAbs(w.Directory) || w.StoreID == "" || w.ExecutionKey == "" ||
		w.Task.ID == "" || w.claimOperation() == "" || !validOperationSessionID(w.SessionID) ||
		(w.Role != "implementer" && w.Role != "verifier") {
		return b, fmt.Errorf("worker context needs the exact store, task, claim, role, session and directory")
	}
	b.stateDir = filepath.Clean(w.Store) + ".runtime"
	expected := filepath.Join(b.stateDir, w.SessionID+".context.json")
	if !sameOperationPath(path, expected) {
		return b, fmt.Errorf("worker context is outside its exact session path")
	}
	if err := operationPhysicalPath(expected); err != nil {
		return b, fmt.Errorf("worker context path: %w", err)
	}
	sessionPath := filepath.Join(b.stateDir, w.SessionID+".session.json")
	if err := operationPhysicalPath(sessionPath); err != nil {
		return b, fmt.Errorf("worker session path: %w", err)
	}
	// The monitor resumes the process just before publishing its running PID.
	// A direct custom worker can ask for its first operation in that interval.
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		var s Session
		if err := readOperationJSON(sessionPath, &s); err != nil {
			return b, fmt.Errorf("worker session: %w", err)
		}
		b.session = s
		if s.SessionID != w.SessionID || s.StoreID != w.StoreID || s.TaskID != w.Task.ID ||
			s.ExecutionKey != w.ExecutionKey || s.Role != w.Role || !sameOperationPath(s.ContextPath, expected) ||
			!sameOperationPath(s.Directory, w.Directory) {
			return b, fmt.Errorf("worker context does not match the retained session binding")
		}
		if s.Status != "starting" {
			break
		}
		select {
		case <-ctx.Done():
			return b, ctx.Err()
		case <-deadline.C:
			return b, fmt.Errorf("monitor has not published the running worker session")
		case <-time.After(25 * time.Millisecond):
		}
	}
	s := b.session
	if s.Status != "running" || s.ClaimOperationID != w.claimOperation() || !matching(w.Task, &s) {
		return b, fmt.Errorf("%w: session does not match the running worker attempt", ErrOperationClaimLost)
	}
	if s.OperationProtocol != w.OperationProtocol || (s.OperationProtocol != 0 && s.OperationProtocol != resourceOperationProtocol) {
		return b, fmt.Errorf("%w: worker context and session disagree on the supported resource operation protocol", ErrOperationClaimLost)
	}
	if !filepath.IsAbs(s.ResourceDirectory) {
		return b, fmt.Errorf("running worker session has no absolute shared resource directory")
	}
	if s.OperationProtocol == resourceOperationProtocol && (!filepath.IsAbs(w.ResourceDirectory) || !sameOperationPath(s.ResourceDirectory, w.ResourceDirectory)) {
		return b, fmt.Errorf("%w: worker resource directory does not match the retained session binding", ErrOperationClaimLost)
	}
	if err := operationPhysicalPath(s.Directory); err != nil {
		return b, fmt.Errorf("worker directory: %w", err)
	}
	return b, nil
}

func validOperationSessionID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, `/\:`) && strings.TrimSpace(id) == id
}

func readOperationJSON(path string, value any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	const limit = 8 << 20
	if !info.Mode().IsRegular() || info.Size() > limit {
		return fmt.Errorf("expected a regular JSON file up to 8 MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	decoder := json.NewDecoder(io.LimitReader(f, limit+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return fmt.Errorf("expected exactly one JSON value")
	}
	return nil
}

func sameOperationPath(left, right string) bool {
	left, right = filepath.Clean(left), filepath.Clean(right)
	return left == right || runtime.GOOS == "windows" && strings.EqualFold(left, right)
}

func operationPhysicalPath(path string) error {
	real, err := pathutil.Resolve(path)
	if err != nil {
		return err
	}
	if !sameOperationPath(path, real) {
		return fmt.Errorf("binding must name its physical path")
	}
	return nil
}

func (w WorkerContext) claimOperation() string {
	if w.Task.Claim == nil {
		return ""
	}
	return w.Task.Claim.OperationID
}

func (b operationBinding) sessionAlive() bool {
	return b.session.PID > 0 && b.session.ProcessIdentity != "" && processIdentity(b.session.PID) == b.session.ProcessIdentity && processAlive(b.session.PID)
}

func (b operationBinding) verifySession(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.attested {
		if err := b.attestSession(ctx); err != nil {
			return fmt.Errorf("%w: worker liveness attestation: %w", ErrOperationClaimLost, err)
		}
		return nil
	}
	if !b.sessionAlive() {
		return fmt.Errorf("%w: cannot verify the running worker process identity", ErrOperationClaimLost)
	}
	return nil
}

func (b operationBinding) current(ctx context.Context) (core.Snapshot, core.Task, error) {
	w := b.worker
	if err := b.verifySession(ctx); err != nil {
		return core.Snapshot{}, core.Task{}, err
	}
	var authority core.Authority
	var err error
	if b.attested {
		authority, err = core.ReadCommittedAuthorityFrom(ctx, w.Store, w.Directory)
	} else {
		authority, err = core.ReadAuthorityContext(ctx, w.Store)
	}
	snapshot := authority.Snapshot
	if err != nil {
		return snapshot, core.Task{}, err
	}
	task := snapshot.Tasks[w.Task.ID]
	if snapshot.StoreID != w.StoreID || task.State != "ongoing" ||
		!matching(task, &b.session) || task.Claim.Retired || task.Claim.Yielded || task.Claim.OperationID != w.claimOperation() || runningAttemptReplaced(task, &b.session) {
		return snapshot, task, fmt.Errorf("%w: authoritative task or attempt changed", ErrOperationClaimLost)
	}
	if core.AuthoredTaskDigest(task) != core.AuthoredTaskDigest(w.Task) {
		return snapshot, task, fmt.Errorf("%w: task contract changed", ErrOperationClaimLost)
	}
	if reason := core.ClaimDependencyProblem(snapshot, task); reason != "" {
		return snapshot, task, fmt.Errorf("%w: %s", ErrOperationClaimLost, reason)
	}
	return snapshot, task, nil
}

func (b operationBinding) acquire(snapshot core.Snapshot, task core.Task, resource string) (*os.File, string, error) {
	slot, owned := b.session.ResourceSlots[resource]
	if catalog, known := snapshot.Resources[resource]; !owned && (!known || catalog.Name != resource) {
		return nil, "", fmt.Errorf("resource %q has no canonical catalog definition or retained lease", resource)
	}
	if reason := core.ResourceAvailability(snapshot, resource, time.Now()); reason != "" {
		return nil, "", resourceOperationRetry(snapshot, resource, reason)
	}
	cfg, store := Config{ResourceDirectory: b.session.ResourceDirectory}, &storeRun{stateDir: b.stateDir}
	if err := ensureResourceAuthority(cfg, b.worker.Store, snapshot, resource); err != nil {
		return nil, "", err
	}
	if owned {
		// The controller already owns the physical slot. Serialize commands
		// inside the session without reserving any additional pool capacity.
		if !slices.Contains(core.TaskResources(task), resource) || !slices.Contains(b.session.Resources, resource) {
			return nil, "", fmt.Errorf("recorded resource slot is outside the current claim requirements")
		}
		capacity, _, err := readResourceCapacity(resourceLockPath(cfg, store, resource), resource)
		if err != nil || slot < 0 || slot >= capacity {
			return nil, "", fmt.Errorf("resource %q has no valid retained physical slot", resource)
		}
		slotPath := resourceSlotPath(cfg, store, resource, slot)
		probe, err := acquireLock(slotPath)
		if err == nil {
			probe.Close()
			return nil, "", fmt.Errorf("resource %q recorded slot is physically unheld", resource)
		}
		if !lockContended(err) {
			return nil, "", err
		}
		mutex := retainedOperationMutex(slotPath, b.stateDir, resource, b.worker.SessionID, b.session.OperationProtocol)
		lock, err := acquireLock(mutex)
		if lockContended(err) {
			return nil, "", resourceOperationRetry(snapshot, resource, "another operation is using the retained slot")
		}
		return lock, slotPath, err
	}
	if err := os.MkdirAll(cfg.ResourceDirectory, 0700); err != nil {
		return nil, "", err
	}
	lock, acquiredSlot, err := acquireResourceSlot(cfg, store, resource, core.ResourceCapacity(snapshot, resource))
	if err != nil {
		return nil, "", err
	}
	if lock == nil {
		return nil, "", resourceOperationRetry(snapshot, resource, "all physical slots are busy or quarantined")
	}
	return lock, resourceSlotPath(cfg, store, resource, acquiredSlot), nil
}

func retainedOperationMutex(slotPath, stateDir, resource, sessionID string, protocol int) string {
	if protocol == 0 {
		return filepath.Join(stateDir, fmt.Sprintf("%s.operation-%x.lock", sessionID, sha256.Sum256([]byte(resource))))
	}
	return slotPath + ".operation-lock"
}

func operationCommand(directory string, argv []string) (*exec.Cmd, error) {
	program := argv[0]
	if !filepath.IsAbs(program) && strings.ContainsAny(program, `/\:`) {
		if filepath.VolumeName(program) != "" || strings.HasPrefix(program, `\`) || strings.HasPrefix(program, "/") {
			return nil, fmt.Errorf("relative command must be inside the bound worker directory")
		}
		program = filepath.Join(directory, program)
		if !operationPathWithin(directory, program) {
			return nil, fmt.Errorf("relative command escapes the bound worker directory")
		}
		found, err := exec.LookPath(program)
		if err != nil {
			return nil, err
		}
		program, err = pathutil.Resolve(found)
		if err != nil {
			return nil, err
		}
		if !operationPathWithin(directory, program) {
			return nil, fmt.Errorf("relative command escapes the bound worker directory")
		}
	}
	cmd := exec.Command(program, argv[1:]...)
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	cmd.Dir = directory
	return cmd, nil
}

func operationPathWithin(directory, path string) bool {
	relative, err := filepath.Rel(directory, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}
