package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func TestSchedulerWaitsForCurrentTransitiveDependency(t *testing.T) {
	recompleted := core.Event{TaskID: "UPSTREAM", OperationID: "finish-upstream", Revision: 3, Action: "task.complete", ExecutionKey: "operator"}
	snapshot := core.Snapshot{
		Revision: 3,
		History:  []core.Event{recompleted},
		Tasks: map[string]core.Task{
			"UPSTREAM": {ID: "UPSTREAM", State: "done", History: []core.Event{recompleted}},
			"MIDDLE":   {ID: "MIDDLE", State: "done", Dependencies: []string{"UPSTREAM"}},
		},
	}
	downstream := core.Task{ID: "DOWNSTREAM", State: "ready", Dependencies: []string{"MIDDLE"}}
	if resource := unresolvedDispatchResource(snapshot, downstream); resource != "dependency:MIDDLE" {
		t.Fatalf("dependency wait = %q", resource)
	}
	if question := readyQuestion(snapshot, downstream); question != "" {
		t.Fatalf("typed dependency wait became a question: %q", question)
	}
	downstream.WaitGate = &core.WaitGate{Kind: "resource", Value: "dependency:MIDDLE"}
	for _, role := range []string{"implementer", "verifier"} {
		if dispatchableWait(snapshot, downstream, Command{Role: role}) {
			t.Fatalf("%s could resume through stale transitive dependency", role)
		}
	}
}

func TestSchedulerDependencyGateWaitsForAllRoleInputs(t *testing.T) {
	early := core.Task{ID: "EARLY", State: "ready", Submitted: true, Verification: "pending"}
	ordinary := core.Task{ID: "ORDINARY", State: "ready"}
	snapshot := core.Snapshot{Revision: 10, Tasks: map[string]core.Task{early.ID: early, ordinary.ID: ordinary}}
	child := core.Task{
		ID: "CHILD", State: "ready", Dependencies: []string{early.ID, ordinary.ID},
		DependencyMilestones: map[string]string{early.ID: "implementation_finished"},
	}
	first := unresolvedDispatchResource(snapshot, child)
	if first != "dependency:EARLY" {
		t.Fatalf("initial gate = %q", first)
	}
	child.State = "waiting"
	child.WaitGate = &core.WaitGate{ID: "original-dependency-gate", Kind: "resource", Value: first}
	implementer := Command{Role: "implementer"}
	if dispatchableWait(snapshot, child, implementer) {
		t.Fatal("released wait before the early artifact existed")
	}
	early.SubmissionOrigin = "first-early-submission"
	early.Output = &core.OutputReference{Kind: "git_commit", Value: strings.Repeat("a", 40)}
	snapshot.Tasks[early.ID] = early
	snapshot.Revision++
	if dispatchableWait(snapshot, child, implementer) || child.WaitGate.ID != "original-dependency-gate" {
		t.Fatal("opening edge released or replaced the gate while an ordinary prerequisite stayed open")
	}
	ordinary.State = "done"
	snapshot.Tasks[ordinary.ID] = ordinary
	snapshot.Revision++
	if !dispatchableWait(snapshot, child, implementer) {
		t.Fatal("usable early artifact and completed ordinary dependency did not release implementation")
	}
	child.Submitted, child.Verification = true, "pending"
	verifier := Command{Role: "verifier"}
	if dispatchableWait(snapshot, child, verifier) {
		t.Fatal("verification released while the early prerequisite remained unverified")
	}
	early.State, early.Verification = "done", "passed"
	snapshot.Tasks[early.ID] = early
	if !dispatchableWait(snapshot, child, verifier) || child.WaitGate.ID != "original-dependency-gate" {
		t.Fatal("full completion did not release the original gate for verification")
	}
}

func updateResourceTask(t *testing.T, path string, update func(*core.Task)) {
	t.Helper()
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	snapshot, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	task := snapshot.Tasks["DEMO-000001"]
	update(&task)
	apply(t, store, core.Request{Action: "task.update", ExecutionKey: "operator", TaskID: task.ID, Task: &task, ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit})
}

func TestTaskResourceGateDoesNotLaunchUntilPhysicalLeaseAvailable(t *testing.T) {
	path, cfg := fixture(t, false)
	cfg.ResourceDirectory = filepath.Join(t.TempDir(), "resource-leases")
	updateResourceTask(t, path, func(task *core.Task) { task.RequiredResources = []string{"BV4800"} })
	st := &storeRun{stateDir: path + ".runtime"}
	lockPath := resourceLockPath(cfg, st, "BV4800")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0700); err != nil {
		t.Fatal(err)
	}
	lease, err := acquireLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	runOnce(t, cfg)
	task := taskState(t, path)
	if task.State != "waiting" || task.WaitGate == nil || task.WaitGate.Kind != "resource" || task.WaitGate.Value != "BV4800" || len(sessionFiles(t, path)) != 0 {
		t.Fatalf("resource wait launched work: %+v", task)
	}
	lease.Close()
	runOnce(t, cfg)
	if taskState(t, path).State != "done" {
		t.Fatal("released task resource was not dispatched")
	}
}

func TestStepResourceWaitResumesPreviousSession(t *testing.T) {
	path, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "step"
	cfg.ResourceDirectory = filepath.Join(t.TempDir(), "resource-leases")
	updateResourceTask(t, path, func(task *core.Task) {
		task.Steps = []string{"prepare without lab", "run in lab"}
		task.StepResources = map[string][]string{"1": {"BV4800"}}
	})
	lockPath := resourceLockPath(cfg, &storeRun{stateDir: path + ".runtime"}, "BV4800")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0700); err != nil {
		t.Fatal(err)
	}
	lease, err := acquireLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	runOnce(t, cfg)
	before := taskState(t, path)
	if before.CurrentStep != 1 || before.State != "waiting" || before.WaitGate == nil || before.WaitGate.Value != "BV4800" || len(sessionFiles(t, path)) != 1 {
		t.Fatalf("preparation did not reach resource step: %+v", before)
	}
	lease.Close()
	runOnce(t, cfg)
	after := taskState(t, path)
	if after.State != "done" || after.SessionID != before.SessionID {
		t.Fatalf("resource handoff lost continuation: %+v", after)
	}
	if sessions := sessionFiles(t, path); len(sessions) != 1 || sessions[0].Attempt != 2 {
		t.Fatalf("step started a new conversation: %+v", sessions)
	}
}

func TestWorkerSlotGateAndDrainPreventQueuedLaunch(t *testing.T) {
	path, cfg := fixture(t, false)
	cfg.MaxWorkers = 1
	marker := filepath.Join(cfg.Commands[0].Directory, "worker-started")
	release := filepath.Join(cfg.Commands[0].Directory, "worker-release")
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "controlled"
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = marker
	cfg.Commands[0].Env["APLEC_TEST_RELEASE"] = release
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{ID: "DEMO-000002", Project: "DEMO", Title: "Queued task", Scope: "test slot admission", Steps: []string{"work"}, AcceptanceCriteria: []string{"done"}, SpecificationState: "planned"}})
	apply(t, store, core.Request{Action: "queue.add", ExecutionKey: "operator", TaskID: "DEMO-000002"})
	store.Close()
	var drain atomic.Bool
	cfg.DrainRequested = drain.Load
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, false) }()
	joined := false
	defer func() {
		cancel()
		if !joined {
			select {
			case <-done:
			case <-time.After(fixtureStopWatchdog):
				t.Error("slot fixture monitor did not settle after cancellation")
			}
		}
	}()
	t.Cleanup(func() { cleanupFailedCancellationFixture(t, path, "") })
	startup := time.NewTimer(fixtureStartWatchdog)
	defer startup.Stop()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for {
		if info, err := os.Stat(marker); err == nil && info.Size() > 0 {
			break
		}
		select {
		case err := <-done:
			joined = true
			t.Fatalf("slot fixture exited before worker readiness: %v", err)
		case <-startup.C:
			t.Fatal("slot fixture worker did not publish its startup marker")
		case <-poll.C:
		}
	}
	waitFor := func(test func(core.Snapshot) bool) {
		t.Helper()
		deadline := time.Now().Add(25 * time.Second)
		for time.Now().Before(deadline) {
			snap, e := core.ReadSnapshot(path)
			if e == nil && test(snap) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		cancel()
		t.Fatal("scheduler state did not settle")
	}
	waitFor(func(s core.Snapshot) bool {
		task := s.Tasks["DEMO-000002"]
		return task.State == "waiting" && task.WaitGate != nil && task.WaitGate.Value == "implementer"
	})
	drain.Store(true)
	if err = os.WriteFile(release, []byte("release"), 0600); err != nil {
		t.Fatal(err)
	}
	waitFor(func(s core.Snapshot) bool { return s.Tasks["DEMO-000001"].State == "done" })
	snapshot, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Tasks["DEMO-000002"].State != "waiting" || len(sessionFiles(t, path)) != 1 {
		t.Fatal("drain launched queued work")
	}
	cancel()
	select {
	case err := <-done:
		joined = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(fixtureStopWatchdog):
		t.Fatal("drained slot fixture monitor did not finish custody settlement")
	}
	cfg.DrainRequested = nil
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "submit"
	runOnce(t, cfg)
	snapshot, err = core.ReadSnapshot(path)
	if err != nil || snapshot.Tasks["DEMO-000002"].State != "done" {
		t.Fatal("resumed slot did not run queued task", err)
	}
}

func TestMissingUnclaimedRuntimeStartsFreshWithAnsweredContext(t *testing.T) {
	path, cfg := fixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "question"
	runOnce(t, cfg)
	before := taskState(t, path)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	answerQuestion(t, store, "DEMO-000001")
	store.Close()
	if err = os.Remove(filepath.Join(path+".runtime", before.SessionID+".session.json")); err != nil {
		t.Fatal(err)
	}
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "submit"
	runOnce(t, cfg)
	after := taskState(t, path)
	if after.State != "done" || after.SessionID == before.SessionID {
		t.Fatalf("missing continuation did not safely start fresh: %+v", after)
	}
	answered := false
	for _, event := range after.History {
		if event.Action == "task.answer" && event.WaitGate != nil && event.WaitGate.ID == before.WaitGate.ID {
			answered = true
		}
	}
	if !answered {
		t.Fatal("fresh session lost original question and answer history")
	}
}

func TestMissingRouteRecordsGateWithoutProvisionedActor(t *testing.T) {
	path, cfg := fixture(t, false)
	cfg.Commands = nil
	cfg.RegisteredStores = func() ([]string, error) { return []string{path}, nil }
	scanned := 0
	cfg.ScanCompleted = func() error { scanned++; return nil }
	if err := Run(context.Background(), cfg, true); err != nil {
		t.Fatal(err)
	}
	task := taskState(t, path)
	if task.State != "waiting" || task.WaitGate == nil || task.WaitGate.Kind != "resource" || task.WaitGate.Value != "implementer" || task.Claim != nil || scanned != 1 {
		t.Fatalf("scheduler did not record missing worker without actor provisioning: %+v scans=%d", task, scanned)
	}
	before, err := core.ReadSnapshot(path)
	if err != nil || core.QueuePosition(before, task.ID) == 0 {
		t.Fatal("missing route removed the explicit queue intent", err)
	}
	if err := Run(context.Background(), cfg, true); err != nil {
		t.Fatal(err)
	}
	after, err := core.ReadSnapshot(path)
	if err != nil || after.Revision != before.Revision || after.Tasks[task.ID].WaitGate == nil || after.Tasks[task.ID].WaitGate.ID != task.WaitGate.ID || scanned != 2 {
		t.Fatal("repeated route observation changed the gate or failed to complete a scan", err)
	}
	if len(sessionFiles(t, path)) != 0 {
		t.Fatal("missing route started a worker")
	}
}

func TestHumanCompletionEvidenceAndAnswerReleaseQuestion(t *testing.T) {
	path, cfg := fixture(t, false)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "policy.set", ExecutionKey: "operator", ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit, Policy: &core.Policy{Review: core.Bool(true)}})
	store.Close()
	runOnce(t, cfg)
	before := taskState(t, path)
	if before.State != "waiting" || before.WaitGate == nil || before.WaitGate.Kind != "question" || !before.Submitted {
		t.Fatalf("human review was not represented by question: %+v", before)
	}
	store, err = core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "task.review", ExecutionKey: "operator", TaskID: before.ID, GateID: before.WaitGate.ID, Outcome: "passed", Evidence: []core.Evidence{{Summary: "Operator reviewed the submitted result"}}})
	answerQuestion(t, store, before.ID)
	store.Close()
	runOnce(t, cfg)
	if task := taskState(t, path); task.State != "done" || task.Review != "passed" {
		t.Fatalf("recorded review and answer did not complete task: %+v", task)
	}
}

func TestTaskCancellationStopsWorkerBeforeReleasingResourceLease(t *testing.T) {
	assertSupervisorStopsWorker(t, "task.cancel", "cancelled")
}

func TestTaskParkingStopsWorkerBeforeReleasingResourceLease(t *testing.T) {
	assertSupervisorStopsWorker(t, "task.park", "waiting")
}

func assertSupervisorStopsWorker(t *testing.T, action, state string) {
	t.Helper()
	path, cfg := fixture(t, false)
	cfg.ResourceDirectory = filepath.Join(t.TempDir(), "resource-leases")
	updateResourceTask(t, path, func(task *core.Task) { task.RequiredResources = []string{"BV4800"} })
	marker := filepath.Join(cfg.Commands[0].Directory, "worker-started")
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "controlled"
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = marker
	cfg.Commands[0].Env["APLEC_TEST_RELEASE"] = marker + "-never-release"
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, false) }()
	deadline := time.Now().Add(time.Minute)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("worker never started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	sessions := sessionFiles(t, path)
	if len(sessions) != 1 {
		t.Fatal("missing launched session")
	}
	pid := sessions[0].PID
	leasePath := resourceLockPath(cfg, &storeRun{stateDir: path + ".runtime"}, "BV4800")
	if lock, err := acquireLock(leasePath); err == nil {
		lock.Close()
		t.Fatal("running worker did not retain resource lease")
	}
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	request := core.Request{Action: action, ExecutionKey: "operator", TaskID: "DEMO-000001", Reason: "Operator stopped running rehearsal"}
	if action == "task.park" {
		// Parking is a yield from the exact running worker context. The
		// coordinator must still stop that process before releasing its lease.
		snapshot, err := store.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		claim := snapshot.Tasks[request.TaskID].Claim
		if claim == nil || claim.SessionID != sessions[0].SessionID {
			t.Fatal("parking fixture lost its original running claim")
		}
		request.ExecutionKey, request.ExpectedClaim = claim.ExecutionKey, claim.OperationID
		request.Reason = "Running worker parked the rehearsal"
	}
	apply(t, store, request)
	store.Close()
	deadline = time.Now().Add(30 * time.Second)
	for {
		sessions = sessionFiles(t, path)
		if len(sessions) == 1 && sessions[0].Status == "exited" {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("cancelled worker did not stop")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if processAlive(pid) {
		t.Fatal("cancelled process still running")
	}
	if task := taskState(t, path); task.State != state || (action == "task.park" && (task.WaitGate == nil || task.WaitGate.Kind != "parked")) {
		t.Fatal("worker cleanup overwrote Supervisor transition")
	}
	lease, err := acquireLock(leasePath)
	if err != nil {
		t.Fatal("stopped process still retained resource", err)
	}
	lease.Close()
	cancel()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

func TestOnceModeContinuesDependencyAfterPrerequisiteCompletion(t *testing.T) {
	path, cfg := fixture(t, false)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{ID: "DEMO-000002", Project: "DEMO", Title: "Dependent continuation", SpecificationState: "planned", Scope: "run after recorded prerequisite completion", Steps: []string{"work"}, AcceptanceCriteria: []string{"checked"}, Dependencies: []string{"DEMO-000001"}}})
	apply(t, store, core.Request{Action: "queue.add", ExecutionKey: "operator", TaskID: "DEMO-000002"})
	store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err = Run(ctx, cfg, true); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("monitor did not drain dependency chain")
	}
	snapshot, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	a, b := snapshot.Tasks["DEMO-000001"], snapshot.Tasks["DEMO-000002"]
	if a.State != "done" || b.State != "done" {
		t.Fatalf("once-mode returned before dependency work ran: %s %s", a.State, b.State)
	}
	var completed, claimed int64
	for _, event := range a.History {
		if event.Action == "task.complete" {
			completed = event.Revision
		}
	}
	for _, event := range b.History {
		if event.Action == "task.claim" {
			claimed = event.Revision
		}
	}
	if completed == 0 || claimed <= completed {
		t.Fatalf("dependent claimed before prerequisite completed: %d %d", completed, claimed)
	}
}
