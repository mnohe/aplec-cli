package runner

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func TestAcceptanceEmptyWorkflowQueueAcrossRestart(t *testing.T) {
	path, cfg := workflowFixture(t, false)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	apply(t, store, core.Request{Action: "queue.remove", ExecutionKey: "operator", TaskID: "DEMO-000001"})
	for i := 0; i < 2; i++ {
		runOnce(t, cfg)
		observed, err := store.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		task := observed.Tasks["DEMO-000001"]
		if len(core.QueueTaskIDs(observed)) != 0 || task.Claim != nil || task.Outcome != "" || len(sessionFiles(t, path)) != 0 {
			t.Fatal("an idle/restarted coordinator selected planned but unqueued work")
		}
	}
}

func TestAcceptanceBlockedWorkflowHeadDoesNotStarve(t *testing.T) {
	path, cfg := workflowFixture(t, false)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	question := apply(t, store, core.Request{Action: "task.wait", ExecutionKey: "operator", TaskID: "DEMO-000001",
		WaitGate: &core.WaitGate{Kind: "question", Value: "Which result?"}})
	apply(t, store, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{ID: "DEMO-000002", Project: "DEMO",
		Title: "Independent queued work", Scope: "Produce the independent result", AcceptanceCriteria: []string{"Checked result"}}})
	apply(t, store, core.Request{Action: "task.planned", ExecutionKey: "operator", TaskID: "DEMO-000002"})
	apply(t, store, core.Request{Action: "queue.add", ExecutionKey: "operator", TaskID: "DEMO-000002"})
	runOnce(t, cfg)
	observed, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	head, completed := observed.Tasks["DEMO-000001"], observed.Tasks["DEMO-000002"]
	if head.Claim != nil || head.WaitGate == nil || head.WaitGate.ID != question.OperationID || head.Outcome != "" || core.QueuePosition(observed, head.ID) != 1 || completed.Outcome != "done" {
		t.Fatal("blocked priority lost its question/rank or starved independent execution")
	}
	if sessions := sessionFiles(t, path); len(sessions) != 1 || sessions[0].TaskID != completed.ID {
		t.Fatal("the unanswered head launched work or duplicated the independent attempt")
	}
}

// TestAcceptanceActiveWorkflowAmendment retains a real process while authored
// requirements change, and permits withdrawal only after observed settlement.
func TestAcceptanceActiveWorkflowAmendment(t *testing.T) {
	path, cfg := workflowFixture(t, false)
	marker := filepath.Join(t.TempDir(), "running")
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "cancel-hold"
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = marker
	var drained atomic.Bool
	cfg.DrainRequested = drained.Load
	cfg.StopRequested = func() (bool, bool) { return drained.Load(), false }
	cfg.SessionStarted = func(context.Context, Session) func(Session) {
		return func(session Session) {
			if processAlive(session.PID) {
				t.Error("settlement notification preceded process disposition")
			}
			drained.Store(true)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	cleanupStarted, allowCleanup := make(chan struct{}), make(chan struct{})
	var announce, release sync.Once
	releaseCleanup := func() { release.Do(func() { close(allowCleanup) }) }
	defer releaseCleanup()
	cfg.stopProcessTree = func(tree *processTree) error {
		announce.Do(func() { close(cleanupStarted) })
		select {
		case <-allowCleanup:
		case <-ctx.Done():
		}
		return tree.stop()
	}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, false) }()
	deadline := time.Now().Add(time.Minute)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("coordinator exited before owned work started: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("owned implementation did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	before, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	const id = "DEMO-000001"
	claim := before.Tasks[id].Claim
	if claim == nil {
		t.Fatal("running fixture had no claim")
	}
	backup := filepath.Join(t.TempDir(), "owned.json")
	if err := store.Backup(backup); err != nil {
		t.Fatal(err)
	}
	retained, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	recovery := filepath.Join(t.TempDir(), "restored")
	if err := core.Restore(recovery, bytes.NewReader(retained)); err != nil {
		t.Fatal(err)
	}
	restored, err := core.Open(recovery)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	recovered, err := restored.Snapshot()
	if err != nil {
		restored.Close()
		t.Fatal(err)
	}
	if recovered.Tasks[id].Claim == nil || recovered.Tasks[id].Claim.OperationID != claim.OperationID {
		restored.Close()
		t.Fatal("coordination recovery inferred the retained attempt had stopped")
	}
	_, replacement := restored.Apply(core.Request{Action: "task.claim", ExecutionKey: "operator", TaskID: id,
		OperationID: "unsafe-recovery-replacement", Role: "implementer", SessionID: "replacement"})
	sessions := sessionFiles(t, path)
	if replacement == nil || len(sessions) != 1 || !processAlive(sessions[0].PID) {
		t.Fatal("backup/restore authorised replacement or disposed the separately owned running process")
	}
	recoveryConfig := cfg
	recoveryConfig.Stores = []string{recovery}
	recoveryConfig.Commands = append([]Command(nil), cfg.Commands...)
	for i := range recoveryConfig.Commands {
		recoveryConfig.Commands[i].Store = recovery
	}
	recoveryConfig.SessionStarted, recoveryConfig.stopProcessTree = nil, nil
	recoveryConfig.DrainRequested, recoveryConfig.StopRequested = nil, nil
	_ = Run(ctx, recoveryConfig, true)
	observedRestore, err := restored.Snapshot()
	if err != nil || len(sessionFiles(t, recovery)) != 0 || observedRestore.Tasks[id].Claim == nil || observedRestore.Tasks[id].Claim.OperationID != claim.OperationID || !processAlive(sessions[0].PID) {
		t.Fatal("restored dispatcher acquired missing runtime custody or stopped the original process", err)
	}
	file := filepath.Join(path, core.TaskRecordPath(before.Tasks[id]))
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(data, []byte("disposable work"), []byte("revised acceptance contract"), 1)
	if bytes.Equal(data, changed) {
		t.Fatal("authored contract fixture was not changed")
	}
	if err := os.WriteFile(file, changed, 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cleanupStarted:
	case <-ctx.Done():
		t.Fatal("amended active contract did not request coordinated cleanup")
	}
	owned, err := store.Snapshot()
	if err != nil || owned.Tasks[id].Claim == nil || owned.Tasks[id].Claim.OperationID != claim.OperationID || len(sessionFiles(t, path)) != 1 {
		t.Fatal("amendment erased ownership or started replacement work before cleanup", err)
	}
	withdrawn, err := store.Apply(core.Request{Action: "task.defer", ExecutionKey: "operator", TaskID: id,
		OperationID: "coordinated-withdrawal", ExpectedRevision: &owned.Revision, ExpectedCommit: owned.AuthorityCommit,
		Reason: "Withdraw while retaining the stopping attempt's custody"})
	if err != nil || withdrawn.Task == nil || withdrawn.Task.Claim == nil || withdrawn.Task.Claim.OperationID != claim.OperationID || !withdrawn.Task.Claim.Retired {
		t.Fatal("withdrawal failed to retain the retired attempt until cleanup", err)
	}
	drained.Store(true)
	releaseCleanup()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("amended attempt did not settle without replacement execution")
	}
	after, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	task := after.Tasks[id]
	if task.Claim != nil || task.Outcome != "" || task.Scope != "revised acceptance contract" || len(sessionFiles(t, path)) != 1 {
		t.Fatal("amendment lost authored content, invented an outcome or started a replacement")
	}
	for _, session := range sessionFiles(t, path) {
		if processAlive(session.PID) {
			t.Fatal("withdrawal observed a live provider after settlement")
		}
	}
	apply(t, store, core.Request{Action: "task.defer", ExecutionKey: "operator", TaskID: id,
		ExpectedRevision: &after.Revision, ExpectedCommit: after.AuthorityCommit, Reason: "Owned execution has settled"})
	final, err := store.Snapshot()
	if err != nil || final.Tasks[id].SpecificationState != "planning" || core.QueuePosition(final, id) != 0 {
		t.Fatal("settled withdrawal did not preserve the planning hold", err)
	}
	// Settlement in the original authority is not silently projected into a
	// restored authority with no retained runtime disposition evidence.
	_ = Run(ctx, recoveryConfig, true)
	stillUnresolved, err := restored.Snapshot()
	if err != nil || stillUnresolved.Tasks[id].Claim == nil || stillUnresolved.Tasks[id].Claim.OperationID != claim.OperationID || len(sessionFiles(t, recovery)) != 0 {
		t.Fatal("original cleanup or missing runtime records silently freed restored custody", err)
	}
}
