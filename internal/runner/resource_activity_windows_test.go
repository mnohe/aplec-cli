//go:build windows

package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func TestResourceActivityReadsOccupiedRoleSlotWithoutChangingIt(t *testing.T) {
	pool := t.TempDir()
	storePath := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(storePath+".runtime", 0700); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	const name = "observed-resource"
	base := resourceSlotPath(Config{ResourceDirectory: pool}, nil, name, 0)
	lock, err := acquireLock(base)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	sess := Session{StoreID: "example", TaskID: "TEST-0001", SessionID: "original", ExecutionKey: "implementer", Role: "implementer", Status: "running", ClaimOperationID: "claim", PID: os.Getpid(), ProcessIdentity: processIdentity(os.Getpid()), ResourceDirectory: pool, Resources: []string{name}, ResourceSlots: map[string]int{name: 0}, StartedAt: at.Add(-3 * time.Minute).Format(time.RFC3339Nano)}
	task := core.Task{ID: sess.TaskID, RequiredResources: []string{name}, Claim: &core.Claim{SessionID: sess.SessionID, OperationID: sess.ClaimOperationID, ExecutionKey: sess.ExecutionKey, Role: sess.Role}}
	catalog := core.Resource{Name: name, Capacity: 1, RequiresObservation: true, ActivityProof: &core.ResourceActivityProof{IdleWhenProbeAvailable: true, GraceSeconds: 180}}
	s := core.Snapshot{StoreID: sess.StoreID, Tasks: map[string]core.Task{task.ID: task}, Resources: map[string]core.Resource{name: catalog}}
	sessions := map[string]Session{sess.SessionID: sess}
	read := func(obs *core.ResourceObservation) ResourceActivity {
		t.Helper()
		catalog.Observation = obs
		s.Resources[name] = catalog
		rows := InspectResourceActivity(storePath, pool, s, sessions, at)
		if len(rows) != 1 {
			t.Fatalf("rows: %+v", rows)
		}
		return rows[0]
	}
	fact := func(sample, expiry time.Time, available bool) *core.ResourceObservation {
		return &core.ResourceObservation{Available: available, At: sample.Format(time.RFC3339Nano), ExpiresAt: expiry.Format(time.RFC3339Nano)}
	}
	for _, obs := range []*core.ResourceObservation{nil, fact(at.Add(-time.Millisecond), at.Add(time.Minute), true), fact(at, at, true), fact(at.Add(time.Second), at.Add(time.Minute), true), fact(at, at.Add(time.Minute), false)} {
		row := read(obs)
		if row.State != "held" || row.FreeSlots != 0 || len(row.Holders) != 1 || row.Holders[0].ActivityContradiction {
			t.Fatalf("unsupported idle conclusion: %+v", row)
		}
	}
	positive := fact(at, at.Add(time.Minute), true)
	row := read(positive)
	if row.State != "attention" || row.FreeSlots != 0 || len(row.Holders) != 1 || !row.Holders[0].ActivityContradiction || row.Holders[0].Kind != "role" || row.Holders[0].SessionID != sess.SessionID {
		t.Fatalf("idle proof lost occupied role: %+v", row)
	}
	if next, e := acquireLock(base); e == nil {
		next.Close()
		t.Fatal("inspection released original lock")
	} else if !lockContended(e) {
		t.Fatal(e)
	}
	g := operationResidency{ID: id(), Machine: fmt.Sprintf("%064x", 1), PID: sess.PID, ProcessIdentity: sess.ProcessIdentity, Domain: directOperationDomain, StoreID: sess.StoreID, TaskID: sess.TaskID, SessionID: sess.SessionID, ClaimOperation: sess.ClaimOperationID, Resource: name, AcquiredAt: at.Format(time.RFC3339Nano)}
	if err := atomicJSON(operationGuardPath(base), g); err != nil {
		t.Fatal(err)
	}
	for _, protocol := range []int{0, resourceOperationProtocol} {
		sess.OperationProtocol = protocol
		sessions[sess.SessionID] = sess
		mutex := retainedOperationMutex(base, storePath+".runtime", name, sess.SessionID, sess.OperationProtocol)
		handle, err := acquireLock(mutex)
		if err != nil {
			t.Fatal(err)
		}
		mixed := read(positive)
		handle.Close()
		if len(mixed.Holders) != 1 || mixed.Holders[0].Kind != "operation" || mixed.Holders[0].AcquiredAt != sess.StartedAt || !mixed.Holders[0].ActivityContradiction || mixed.FreeSlots != 0 {
			t.Fatalf("protocol %d reset or duplicated role lease: %+v", protocol, mixed)
		}
		stopped := read(positive)
		if stopped.State != "attention" || stopped.FreeSlots != 0 || stopped.Holders[0].ActivityContradiction {
			t.Fatalf("protocol %d reported an unowned retained operation: %+v", protocol, stopped)
		}
		if err := os.Remove(mutex); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(operationGuardPath(base)); err != nil {
		t.Fatal(err)
	}
	sess.StartedAt = ""
	sessions[sess.SessionID] = sess
	row = read(positive)
	if row.State != "attention" || row.FreeSlots != 0 || row.Holders[0].ActivityContradiction {
		t.Fatal(row)
	}
	task.RequiredResources = nil
	task.AdmissionResources = map[string][]string{"implementer": {name}}
	s.Tasks[task.ID] = task
	row = read(positive)
	if row.Holders[0].Kind != "unknown" || row.Holders[0].ActivityContradiction {
		t.Fatal(row)
	}
	lock.Close()
	row = read(positive)
	if row.State != "free" || row.FreeSlots != 1 || len(row.Holders) != 0 {
		t.Fatalf("admission declaration claimed capacity: %+v", row)
	}
	files, err := os.ReadDir(pool)
	if err != nil || len(files) != 1 || files[0].Name() != filepath.Base(base) {
		t.Fatalf("inspection changed the pool: %v %v", files, err)
	}
}

func TestResourceActivityJoinsRealGuardAndLeavesQuarantineOccupied(t *testing.T) {
	pool := t.TempDir()
	w := newOperationWorker(t, pool)
	read := func() core.Snapshot {
		t.Helper()
		s, e := w.store.Snapshot()
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	s := read()
	apply(t, w.store, core.Request{Action: "resource.define", ExecutionKey: "operator", ExpectedRevision: &s.Revision, ExpectedCommit: s.AuthorityCommit, Reason: "Bind synthetic idle observation", Resource: &core.Resource{Name: operationTestResource, Capacity: 1, RequiresObservation: true, ActivityProof: &core.ResourceActivityProof{IdleWhenProbeAvailable: true}}})
	observe := func() {
		s := read()
		at := time.Now().UTC()
		apply(t, w.store, core.Request{Action: "resource.observe", ExecutionKey: "operator", ExpectedRevision: &s.Revision, ExpectedCommit: s.AuthorityCommit, Reason: "Observe private idle fixture", Resource: &core.Resource{Name: operationTestResource, Observation: &core.ResourceObservation{Available: true, At: at.Format(time.RFC3339Nano), ExpiresAt: at.Add(time.Hour).Format(time.RFC3339Nano), Evidence: []core.Evidence{{Summary: "Private synthetic idle observation"}}}}})
	}
	observe()
	var session Session
	if err := readOperationJSON(filepath.Join(w.worker.Store+".runtime", w.worker.SessionID+".session.json"), &session); err != nil {
		t.Fatal(err)
	}
	sessions := map[string]Session{session.SessionID: session}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	marker := filepath.Join(t.TempDir(), "operation.pid")
	done := make(chan error, 1)
	go func() {
		done <- RunResourceOperation(ctx, w.context, operationTestResource, operationHelperArgs(t, "tree", marker), nil, io.Discard, io.Discard)
	}()
	operationTestPID(t, marker)
	defer func() {
		cancel()
		if done != nil {
			<-done
		}
	}()
	observe()
	s = read()
	guard := operationGuardPath(resourceSlotPath(Config{ResourceDirectory: pool}, nil, operationTestResource, 0))
	before, err := os.ReadFile(guard)
	if err != nil {
		t.Fatal(err)
	}
	row := InspectResourceActivity(w.worker.Store, pool, s, sessions, time.Now())[0]
	after, err := os.ReadFile(guard)
	if err != nil || !slices.Equal(before, after) || row.State != "attention" || row.FreeSlots != 0 || len(row.Holders) != 1 || !row.Holders[0].ActivityContradiction || row.Holders[0].Kind != "operation" || row.Holders[0].ClaimOperation != session.ClaimOperationID {
		t.Fatalf("native operation observation: %+v %v", row, err)
	}
	if same := read(); same.AuthorityCommit != s.AuthorityCommit || same.Tasks[session.TaskID].Claim.OperationID != session.ClaimOperationID {
		t.Fatal("inspection modified claim authority")
	}
	cancel()
	err = operationTestResult(t, done)
	done = nil
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stop synthetic tree: %v", err)
	}
	if err := os.WriteFile(guard, before, 0600); err != nil {
		t.Fatal(err)
	} // Model a retained guard after a wrapper exit.
	row = InspectResourceActivity(w.worker.Store, pool, s, sessions, time.Now())[0]
	if row.State != "attention" || row.FreeSlots != 0 || len(row.Holders) != 1 || row.Holders[0].ActivityContradiction || row.Holders[0].Reason == "" {
		t.Fatalf("quarantine reported active or free: %+v", row)
	}
	if data, err := os.ReadFile(guard); err != nil || !slices.Equal(data, before) {
		t.Fatal("inspection reclaimed or rewrote quarantine")
	}
}
