package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestPhysicalResourceLocksFollowTheTaskRole(t *testing.T) {
	config := Config{ResourceDirectory: filepath.Join(t.TempDir(), "leases")}
	store := &storeRun{}
	task := core.Task{RoleResources: map[string][]string{"implementer": {"host"}, "verifier": {"device"}}}
	implementation, busy, err := acquireTaskResources(config, store, task)
	if err != nil || busy != "" {
		t.Fatalf("implementation lease: %q, %v", busy, err)
	}
	defer closeResourceLocks(implementation)
	task.Submitted = true
	verification, busy, err := acquireTaskResources(config, store, task)
	if err != nil || busy != "" {
		t.Fatalf("verification incorrectly competed for implementation host: %q, %v", busy, err)
	}
	defer closeResourceLocks(verification)
	contender, busy, err := acquireTaskResources(config, store, task)
	closeResourceLocks(contender)
	if err != nil || busy != "device" {
		t.Fatalf("two verification owners acquired the device: %q, %v", busy, err)
	}
}

func TestRecoveryRejectsAmbiguousPhysicalSlotOwnership(t *testing.T) {
	config := Config{ResourceDirectory: filepath.Join(t.TempDir(), "resource-leases")}
	owner := func(id string) *storeRun {
		return &storeRun{path: id, sessions: map[string]*Session{id: {
			SessionID: id, Status: "uncertain", Resources: []string{"shared-pool"}, ResourceSlots: map[string]int{"shared-pool": 1},
		}}}
	}
	retained := map[string]*os.File{}
	err := retainRecoveredResources(config, []*storeRun{owner("first"), owner("second")}, nil, retained)
	if err == nil || !strings.Contains(err.Error(), "ambiguous ownership") || len(retained) != 0 {
		t.Fatalf("ambiguous slot acquired or silently accepted: %v, %v", retained, err)
	}
}

func TestRecoveryChecksCurrentPhysicalCapacityContract(t *testing.T) {
	config := Config{ResourceDirectory: t.TempDir()}
	session := &Session{SessionID: "previous", Status: "uncertain", Resources: []string{"fixture"}}
	runtime := &storeRun{sessions: map[string]*Session{session.SessionID: session}}
	acquire := func(capacity int) *os.File {
		t.Helper()
		lock, _, err := acquireResourceSlot(config, runtime, "fixture", capacity)
		if err != nil || lock == nil {
			t.Fatalf("acquire capacity %d: %v", capacity, err)
		}
		return lock
	}
	initial := acquire(2)
	initial.Close()
	current := acquire(1)
	defer current.Close()
	retained := map[string]*os.File{}
	for _, entry := range []struct {
		slot int
		want string
	}{{1, "outside physical pool capacity 1"}, {0, "cannot retain resource fixture slot 0"}} {
		session.ResourceSlots = map[string]int{"fixture": entry.slot}
		err := retainRecoveredResources(config, []*storeRun{runtime}, nil, retained)
		if err == nil || !strings.Contains(err.Error(), entry.want) || len(retained) != 0 {
			t.Fatalf("unsafe recovery slot %d accepted: %v, %v", entry.slot, retained, err)
		}
	}
	current.Close()
	if err := retainRecoveredResources(config, []*storeRun{runtime}, nil, retained); err != nil {
		t.Fatalf("valid exact slot was not retained: %v", err)
	}
	for _, lock := range retained {
		lock.Close()
	}
}

func TestNewlyRegisteredStoreResourcesAreRecoveredBeforeDispatch(t *testing.T) {
	path, cfg := fixture(t, false)
	const resource = "fixture-device"
	cfg.ResourceDirectory = filepath.Join(t.TempDir(), "resource-leases")
	updateResourceTask(t, path, func(task *core.Task) { task.RequiredResources = []string{resource} })
	added, extra := fixture(t, false)
	store, err := core.Open(added)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	snapshot, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "task.cancel", ExecutionKey: "operator", TaskID: "DEMO-000001", Reason: "Stop the disposable retained worker"})
	rt := &storeRun{stateDir: added + ".runtime"}
	if err := os.MkdirAll(rt.stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	s := &Session{
		SessionID: "uncertain", TaskID: "DEMO-000001", StoreID: snapshot.StoreID, Status: "uncertain",
		Directory: extra.Commands[0].Directory, Resources: []string{resource}, ResourceSlots: map[string]int{resource: 0},
		ResourceDirectory: cfg.ResourceDirectory,
	}
	if err := save(rt, s); err != nil {
		t.Fatal(err)
	}
	cfg.RegisteredStores = func() ([]string, error) { return []string{path, added}, nil }
	runOnce(t, cfg)
	task := taskState(t, path)
	if task.State != "waiting" || task.WaitGate == nil || task.WaitGate.Value != resource || len(sessionFiles(t, path)) != 0 {
		t.Fatalf("dispatch bypassed the newly registered store's retained resource: %#v", task)
	}
}

func TestCapacityLeasesRetainTheExactRecoverySlot(t *testing.T) {
	path, config := fixture(t, false)
	config.ResourceDirectory = filepath.Join(t.TempDir(), "leases")
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	snapshot, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "resource.define", ExecutionKey: "operator", Resource: &core.Resource{Name: "pool", Capacity: 2}, ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit, Reason: "Two disposable slots"})
	runtime := &storeRun{path: path, store: store, stateDir: path + ".runtime", sessions: map[string]*Session{"retained": {SessionID: "retained", Status: "uncertain", Resources: []string{"pool"}, ResourceSlots: map[string]int{"pool": 1}, ResourceDirectory: config.ResourceDirectory}}}
	initial, _, busy, err := acquireTaskLeases(config, runtime, core.Task{RequiredResources: []string{"pool"}})
	if err != nil || busy != "" {
		t.Fatalf("initialize capacity contract: %s %v", busy, err)
	}
	closeResourceLocks(initial)
	retained := map[string]*os.File{}
	if err := retainRecoveredResources(config, []*storeRun{runtime}, map[string]*worker{}, retained); err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, lock := range retained {
			lock.Close()
		}
	}()
	task := core.Task{RequiredResources: []string{"pool"}}
	locks, slots, busy, err := acquireTaskLeases(config, runtime, task)
	if err != nil || busy != "" || slots["pool"] != 0 {
		t.Fatalf("free slot unavailable: %v %v %v", slots, busy, err)
	}
	defer closeResourceLocks(locks)
	second, _, busy, err := acquireTaskLeases(config, runtime, task)
	closeResourceLocks(second)
	if err != nil || busy != "pool" {
		t.Fatalf("recovered slot was double-allocated: %v %v", busy, err)
	}
	if retained[resourceSlotPath(config, runtime, "pool", 1)] == nil {
		t.Fatal(fmt.Sprint("exact retained slot missing: ", retained))
	}
}

func TestCapacityChangeWaitsForEveryOldPhysicalSlot(t *testing.T) {
	config := Config{ResourceDirectory: filepath.Join(t.TempDir(), "leases")}
	if err := os.MkdirAll(config.ResourceDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	firstStore, secondStore := &storeRun{}, &storeRun{}
	zero, slot, err := acquireResourceSlot(config, firstStore, "pool", 2)
	if err != nil || zero == nil || slot != 0 {
		t.Fatalf("first slot: %d %v", slot, err)
	}
	one, slot, err := acquireResourceSlot(config, firstStore, "pool", 2)
	if err != nil || one == nil || slot != 1 {
		zero.Close()
		t.Fatalf("second slot: %d %v", slot, err)
	}
	defer one.Close()
	zero.Close()
	for _, capacity := range []int{1, 3} {
		lock, _, err := acquireResourceSlot(config, secondStore, "pool", capacity)
		if lock != nil {
			lock.Close()
			t.Fatal("capacity changed while an old high slot was held")
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	one.Close()
	lock, slot, err := acquireResourceSlot(config, secondStore, "pool", 1)
	if err != nil || lock == nil || slot != 0 {
		t.Fatalf("quiescent resize: %d %v", slot, err)
	}
	defer lock.Close()
	conflict, _, err := acquireResourceSlot(config, firstStore, "pool", 2)
	if conflict != nil {
		conflict.Close()
		t.Fatal("another store bypassed the active physical capacity contract")
	}
	if err != nil {
		t.Fatal(err)
	}
}
