//go:build windows

package runner

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/mnohe/aplec/internal/core"
	"golang.org/x/sys/windows"
)

const operationTestResource = "synthetic-operation-device"

func TestOperationProcessHelper(t *testing.T) {
	separator := slices.Index(os.Args, "--")
	if separator < 0 || separator+1 == len(os.Args) {
		return
	}
	args := os.Args[separator+1:]
	switch args[0] {
	case "once":
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(args[1], []byte(cwd+"\n"+strings.Join(args[2:], "\n")), 0600); err != nil {
			t.Fatal(err)
		}
	case "tree":
		argv := operationHelperArgs(t, "descendant", args[1]+".child")
		child := exec.Command(argv[0], argv[1:]...)
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		defer child.Process.Kill()
		writeOperationPID(t, args[1])
		if err := child.Wait(); err != nil {
			t.Fatal(err)
		}
	case "descendant":
		writeOperationPID(t, args[1])
		time.Sleep(90 * time.Second)
	case "wrapper":
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		argv := operationHelperArgs(t, "tree", args[2])
		if err := RunResourceOperation(ctx, args[1], operationTestResource, argv, nil, io.Discard, os.Stderr); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("unexpected operation helper mode")
	}
	os.Exit(0)
}

func operationHelperArgs(t *testing.T, args ...string) []string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return append([]string{executable, "-test.run=^TestOperationProcessHelper$", "--"}, args...)
}

func writeOperationPID(t *testing.T, file string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
}

type operationTestWorker struct {
	store   *core.Store
	context string
	worker  WorkerContext
}

func newOperationWorker(t *testing.T, pool string) operationTestWorker {
	t.Helper()
	path, cfg := fixture(t, false)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	before, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "resource.define", ExecutionKey: "operator", Reason: "Synthetic operation resource",
		ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit,
		Resource: &core.Resource{Name: operationTestResource, Capacity: 1}})
	const sessionID = "synthetic-operation-session"
	claim := apply(t, store, core.Request{Action: "task.claim", ExecutionKey: "worker-a", TaskID: "DEMO-000001", Role: "implementer", SessionID: sessionID})
	worker := WorkerContext{OperationProtocol: resourceOperationProtocol, Store: path, StoreID: before.StoreID, Task: *claim.Task, ExecutionKey: "worker-a",
		Role: "implementer", SessionID: sessionID, Directory: cfg.Commands[0].Directory, ResourceDirectory: pool}
	stateDir := path + ".runtime"
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	contextPath := filepath.Join(stateDir, sessionID+".context.json")
	session := &Session{OperationProtocol: worker.OperationProtocol, StoreID: worker.StoreID, TaskID: worker.Task.ID, Project: worker.Task.Project, ExecutionKey: worker.ExecutionKey,
		Role: worker.Role, SessionID: sessionID, Directory: worker.Directory, ContextPath: contextPath, ResourceDirectory: pool,
		Status: "running", ClaimOperationID: claim.Task.Claim.OperationID, ClaimRevision: claim.Revision,
		PID: os.Getpid(), ProcessIdentity: processIdentity(os.Getpid())}
	if err := save(&storeRun{stateDir: stateDir}, session); err != nil {
		t.Fatal(err)
	}
	if err := atomicJSON(contextPath, worker); err != nil {
		t.Fatal(err)
	}
	if len(core.TaskResourceChecks(worker.Task)) != 0 {
		t.Fatal("fixture catalog operation unexpectedly depends on admission or claim leases")
	}
	return operationTestWorker{store, contextPath, worker}
}

func operationTestPID(t *testing.T, marker string) int {
	t.Helper()
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(marker); err == nil {
			if pid, err := strconv.Atoi(string(raw)); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("operation helper did not mark %s", marker)
	return 0
}

func operationTestResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(25 * time.Second):
		t.Fatal("resource operation did not stop")
		return nil
	}
}

// Pin the original process object while testing its exit. Under concurrent test
// load, Windows may recycle a released PID for an unrelated Git/helper process.
func holdOperationTestProcess(t *testing.T, pid int) {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatalf("retain operation process %d: %v", pid, err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(handle) })
}

func TestResourceOperationsShareCapacityAndStopBeforeRelease(t *testing.T) {
	pool := t.TempDir()
	first, second := newOperationWorker(t, pool), newOperationWorker(t, pool)
	observed := map[string]string{}
	for _, worker := range []operationTestWorker{first, second} {
		// First use durably pins the physical admission pool. Observe the
		// authority after that one-time setup so this test can still prove
		// that executing and cancelling operations adds no coordination edits.
		snapshot, err := worker.store.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		if err := ensureResourceAuthority(Config{ResourceDirectory: pool}, worker.worker.Store, snapshot, operationTestResource); err != nil {
			t.Fatal(err)
		}
		authority, err := core.ReadAuthority(worker.worker.Store)
		if err != nil {
			t.Fatal(err)
		}
		observed[worker.worker.Store] = authority.Commit
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	marker := filepath.Join(t.TempDir(), "active")
	argv := operationHelperArgs(t, "tree", marker)
	done := make(chan error, 1)
	go func() {
		done <- RunResourceOperation(ctx, first.context, operationTestResource, argv, nil, io.Discard, io.Discard)
	}()
	parentPID, childPID := operationTestPID(t, marker), operationTestPID(t, marker+".child")
	holdOperationTestProcess(t, parentPID)
	holdOperationTestProcess(t, childPID)
	operationMarker := filepath.Join(t.TempDir(), "second")
	once := operationHelperArgs(t, "once", operationMarker, "--help", "a b", "--", "--resource")
	var busy *ResourceRetryError
	if err := RunResourceOperation(ctx, second.context, operationTestResource, once, nil, io.Discard, io.Discard); !errors.As(err, &busy) || busy.ExitCode() != 75 || busy.Resource != operationTestResource || !busy.Operation {
		t.Fatalf("another store did not get a typed capacity wait: %v", err)
	}
	if _, err := os.Stat(operationMarker); !os.IsNotExist(err) {
		t.Fatal("competing resource command executed while the slot was held")
	}
	cancel()
	if err := operationTestResult(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected cancellation result: %v", err)
	}
	if processAlive(parentPID) || processAlive(childPID) {
		t.Fatal("lease returned before the cancelled tree stopped")
	}
	if err := RunResourceOperation(context.Background(), second.context, operationTestResource, once, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(operationMarker)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	if !sameOperationPath(lines[0], second.worker.Directory) || !slices.Equal(lines[1:], []string{"--help", "a b", "--", "--resource"}) {
		t.Fatalf("operation changed workdir or argv: %q", raw)
	}
	for path, before := range observed {
		authority, err := core.ReadAuthority(path)
		if err != nil || authority.Commit != before {
			t.Fatalf("operation altered its coordination authority: %v", err)
		}
	}

	changed := filepath.Join(t.TempDir(), "claim-change")
	phase, stop := context.WithCancel(context.Background())
	defer stop()
	argv = operationHelperArgs(t, "tree", changed)
	go func() {
		done <- RunResourceOperation(phase, first.context, operationTestResource, argv, nil, io.Discard, io.Discard)
	}()
	parentPID, childPID = operationTestPID(t, changed), operationTestPID(t, changed+".child")
	holdOperationTestProcess(t, parentPID)
	holdOperationTestProcess(t, childPID)
	apply(t, first.store, core.Request{Action: "task.release", ExecutionKey: first.worker.ExecutionKey, TaskID: first.worker.Task.ID,
		ExpectedClaim: first.worker.claimOperation(), Reason: "replace the synthetic attempt"})
	if err := operationTestResult(t, done); !errors.Is(err, ErrOperationClaimLost) || processAlive(parentPID) || processAlive(childPID) {
		t.Fatalf("claim retirement did not fence the old tree: %v", err)
	}
	apply(t, first.store, core.Request{Action: "task.settle", TaskID: first.worker.Task.ID,
		ExpectedClaim: first.worker.claimOperation(), Reason: "Synthetic provider and operation tree have stopped"})
	resumed := apply(t, first.store, core.Request{Action: "task.resume", ExecutionKey: first.worker.ExecutionKey, TaskID: first.worker.Task.ID, Role: first.worker.Role})
	if resumed.Task.Claim.SessionID != first.worker.SessionID || resumed.Task.Claim.OperationID == first.worker.claimOperation() {
		t.Fatal("fixture did not replace the exact claim within the same session")
	}
	if err := RunResourceOperation(context.Background(), first.context, operationTestResource, once, nil, io.Discard, io.Discard); !errors.Is(err, ErrOperationClaimLost) {
		t.Fatalf("stale context launched another operation: %v", err)
	}
}

func TestResourceOperationGuardKeepsUncertainResidency(t *testing.T) {
	pool := Config{ResourceDirectory: t.TempDir()}
	const resource = "guarded-catalog"
	path := resourceSlotPath(pool, nil, resource, 0)
	first, _, err := acquireResourceSlot(pool, nil, resource, 2)
	if err != nil || first == nil {
		t.Fatalf("prepare pool: %v", err)
	}
	first.Close()
	machine, err := operationMachineID()
	if err != nil {
		t.Fatal(err)
	}
	legacy := operationResidency{ID: id(), Machine: machine, PID: os.Getpid(), ProcessIdentity: processIdentity(os.Getpid())}
	for _, domain := range []string{"", directOperationDomain, sandboxOperationDomain} {
		guard := legacy
		guard.Domain = domain
		if err := atomicJSON(operationGuardPath(path), guard); err != nil {
			t.Fatal(err)
		}
		if ready, err := operationSlotReady(path); ready || err != nil {
			t.Fatalf("guard for domain %q made a slot available: %t %v", domain, ready, err)
		}
		lock, slot, err := acquireResourceSlot(pool, nil, resource, 2)
		if err != nil || lock == nil || slot != 1 {
			t.Fatalf("guard for domain %q did not let contender take the other slot: %d %v", domain, slot, err)
		}
		lock.Close()
		if lock, _, err := acquireResourceSlot(pool, nil, resource, 1); lock != nil || err != nil {
			t.Fatalf("guard for domain %q did not fence the capacity change: %v", domain, err)
		}
		if _, err := os.Stat(operationGuardPath(path)); err != nil {
			t.Fatalf("uncertain operation residency was deleted for domain %q: %v", domain, err)
		}
	}
	// A reader with the old strict wire format cannot treat a new guard as
	// absent while an older coordinator is still using the same pool.
	var oldWire struct {
		ID, Machine     string
		PID             int
		ProcessIdentity string `json:"process_identity"`
	}
	if err := readOperationJSON(operationGuardPath(path), &oldWire); err == nil || !strings.Contains(err.Error(), `unknown field "domain"`) {
		t.Fatalf("previous guard reader accepted a versioned guard: %v", err)
	}
}

func TestResourceOperationReusesOwnedSlotWithOneOperationAtATime(t *testing.T) {
	pool := t.TempDir()
	const resource = "legacy-owned"
	binding := operationBinding{stateDir: t.TempDir(), worker: WorkerContext{SessionID: "legacy-session", Role: "implementer"},
		session: Session{ResourceDirectory: pool, ResourceSlots: map[string]int{resource: 0}, Resources: []string{resource}}}
	task := core.Task{RequiredResources: []string{resource}}
	path := resourceSlotPath(Config{ResourceDirectory: pool}, nil, resource, 0)
	physical, err := acquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer physical.Close()
	first, slotPath, err := binding.acquire(core.Snapshot{}, task, resource)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if slotPath != path {
		t.Fatal("operation obtained a different slot from the monitor")
	}
	var busy *ResourceRetryError
	if second, _, err := binding.acquire(core.Snapshot{}, task, resource); second != nil || !errors.As(err, &busy) || busy.Operation {
		t.Fatalf("parallel operation did not wait on the owned legacy slot: %v", err)
	}
	oldMutex := filepath.Join(binding.stateDir, fmt.Sprintf("%s.operation-%x.lock", binding.worker.SessionID, sha256.Sum256([]byte(resource))))
	if second, err := acquireLock(oldMutex); !lockContended(err) {
		if second != nil {
			second.Close()
		}
		t.Fatalf("legacy binding did not share its original mutex: %v", err)
	}
	_ = first.Close()
	binding.session.OperationProtocol = resourceOperationProtocol
	binding.worker.OperationProtocol = resourceOperationProtocol
	binding.stateDir = filepath.Join(binding.stateDir, "absent-runtime")
	binding.attested = true
	first, slotPath, err = binding.acquire(core.Snapshot{}, task, resource)
	if err != nil || slotPath != path {
		t.Fatalf("operation did not reuse the versioned pool slot: %s %v", slotPath, err)
	}
	defer first.Close()
	if second, err := acquireLock(path + ".operation-lock"); !lockContended(err) {
		if second != nil {
			second.Close()
		}
		t.Fatalf("versioned binding did not acquire the pool mutex: %v", err)
	}
	_ = first.Close()
	if second, _, err := binding.acquire(core.Snapshot{}, task, resource); err != nil {
		t.Fatal(err)
	} else {
		second.Close()
	}
}

func TestResourceOperationGuardSurvivesAbruptWrapperExit(t *testing.T) {
	pool := t.TempDir()
	worker, contender := newOperationWorker(t, pool), newOperationWorker(t, pool)
	marker := filepath.Join(t.TempDir(), "abrupt")
	argv := operationHelperArgs(t, "wrapper", worker.context, marker)
	command := exec.Command(argv[0], argv[1:]...)
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
	pid := operationTestPID(t, marker+".child")
	slotPath := resourceSlotPath(Config{ResourceDirectory: pool}, nil, operationTestResource, 0)
	var guard operationResidency
	if err := readOperationJSON(operationGuardPath(slotPath), &guard); err != nil || guard.PID != command.Process.Pid {
		t.Fatalf("operation did not persist its wrapper identity: %v", err)
	}
	// Retain a query handle to reproduce the interval in which the raw file
	// lock disappeared yet the contained command tree is still resident.
	job, err := queryOperationJobForTest(guard.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if job != 0 {
			windows.CloseHandle(job)
		}
	}()
	if err := command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = command.Wait()
	if !processAlive(pid) {
		t.Fatal("fixture did not retain the old nested job after wrapper exit")
	}
	probe, err := acquireLock(slotPath)
	if err != nil {
		t.Fatalf("file lease did not release on wrapper exit: %v", err)
	}
	probe.Close()
	once := operationHelperArgs(t, "once", marker+".other")
	var busy *ResourceRetryError
	if err := RunResourceOperation(context.Background(), contender.context, operationTestResource, once, nil, io.Discard, io.Discard); !errors.As(err, &busy) {
		t.Fatalf("another store entered a slot with an unclosed job: %v", err)
	}
	if lock, _, err := acquireResourceSlot(Config{ResourceDirectory: pool}, nil, operationTestResource, 2); lock != nil || err != nil {
		if lock != nil {
			lock.Close()
		}
		t.Fatalf("capacity transition ignored the previous resident job: %v", err)
	}
	if err := windows.CloseHandle(job); err != nil {
		t.Fatal(err)
	}
	job = 0
	deadline := time.Now().Add(10 * time.Second)
	for processAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if processAlive(pid) {
		t.Fatal("closing the final job handle left its descendant running")
	}
	if err := RunResourceOperation(context.Background(), contender.context, operationTestResource, once, nil, io.Discard, io.Discard); !errors.As(err, &busy) || !busy.Operation || busy.Resource != operationTestResource {
		t.Fatalf("a surviving guard was reclaimed by another wrapper: %v", err)
	}
	if _, err := os.Stat(operationGuardPath(slotPath)); err != nil {
		t.Fatalf("abrupt wrapper loss removed the guard: %v", err)
	}
	if _, err := os.Stat(marker + ".other"); !os.IsNotExist(err) {
		t.Fatalf("a quarantined slot executed a competing command: %v", err)
	}
}

func queryOperationJobForTest(id string) (windows.Handle, error) {
	query := windows.NewLazySystemDLL("kernel32.dll").NewProc("OpenJobObjectW")
	const jobObjectQuery = 0x0004
	handle, _, err := query.Call(jobObjectQuery, 0, uintptr(unsafe.Pointer(operationJobName(id))))
	if handle == 0 {
		return 0, err
	}
	return windows.Handle(handle), nil
}

func TestResourceOperationRejectsContextAndDirectoryEscape(t *testing.T) {
	worker := newOperationWorker(t, t.TempDir())
	dir := t.TempDir()
	executed := filepath.Join(dir, "unexpected")
	argv := operationHelperArgs(t, "once", executed)
	copied := filepath.Join(dir, filepath.Base(worker.context))
	if err := atomicJSON(copied, worker.worker); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		context, resource, want string
		argv                    []string
	}{
		{copied, operationTestResource, "exact session path", argv},
		{worker.context, "uncatalogued-resource", "canonical catalog definition", argv},
		{worker.context, strings.ToUpper(operationTestResource), "canonical catalog definition", argv},
		{worker.context, operationTestResource, "escapes the bound worker directory", []string{`..\elsewhere.exe`}},
	}
	for _, tc := range cases {
		if err := RunResourceOperation(context.Background(), tc.context, tc.resource, tc.argv, nil, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("expected %q for rejected operation: %v", tc.want, err)
		}
	}
	changed := worker.worker
	changed.Directory = dir
	if err := atomicJSON(worker.context, changed); err != nil {
		t.Fatal(err)
	}
	if err := RunResourceOperation(context.Background(), worker.context, operationTestResource, argv, nil, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "retained session binding") {
		t.Fatalf("tampered execution directory did not fail closed: %v", err)
	}
	changed = worker.worker
	changed.OperationProtocol = 0
	if err := atomicJSON(worker.context, changed); err != nil {
		t.Fatal(err)
	}
	if err := RunResourceOperation(context.Background(), worker.context, operationTestResource, argv, nil, io.Discard, io.Discard); !errors.Is(err, ErrOperationClaimLost) || !strings.Contains(err.Error(), "supported resource operation protocol") {
		t.Fatalf("mixed protocol context did not fail closed: %v", err)
	}
	if _, err := os.Stat(executed); !os.IsNotExist(err) {
		t.Fatalf("rejected operation executed its command: %v", err)
	}
}
