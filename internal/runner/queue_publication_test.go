package runner

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestRejectedResumeKeepsPreviousSessionForTheWinningClaim(t *testing.T) {
	path, cfg := fixture(t, false)
	s, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const taskID, sid = "DEMO-000001", "original"
	cmd := cfg.Commands[0]
	original := apply(t, s, core.Request{Action: "task.claim", ExecutionKey: cmd.ExecutionKey, TaskID: taskID, Role: cmd.Role, SessionID: sid})
	apply(t, s, core.Request{Action: "task.release", ExecutionKey: cmd.ExecutionKey, TaskID: taskID, ExpectedClaim: original.OperationID, Reason: "Stopped after checkpoint"})
	apply(t, s, core.Request{Action: "task.settle", TaskID: taskID, ExpectedClaim: original.OperationID, Reason: "Synthetic previous session has no running process"})
	observed, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	previous := &Session{SessionID: sid, StoreID: observed.StoreID, Project: "DEMO", TaskID: taskID, Role: cmd.Role, ExecutionKey: cmd.ExecutionKey,
		Directory: cmd.Directory, Executable: cmd.Executable, Attempt: 3, Status: "exited", Detail: "original stopped worker",
		ClaimRevision: original.Revision, ClaimOperationID: original.OperationID}
	st := &storeRun{store: s, path: path, stateDir: t.TempDir(), sessions: map[string]*Session{sid: previous}}
	if err := save(st, previous); err != nil {
		t.Fatal(err)
	}
	sidecar := filepath.Join(st.stateDir, sid+".session.json")
	before, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	winner := apply(t, s, core.Request{Action: "task.resume", ExecutionKey: cmd.ExecutionKey, TaskID: taskID, Role: cmd.Role, SessionID: sid})
	lock, err := acquireLock(filepath.Join(t.TempDir(), "workspace.lock"))
	if err != nil {
		t.Fatal(err)
	}
	started, err := launch(context.Background(), cfg, st, observed, observed.Tasks[taskID], cmd, "task.resume", lock)
	if err != nil || started != nil {
		t.Fatalf("stale dispatch started %v: %v", started, err)
	}
	after, err := os.ReadFile(sidecar)
	if err != nil || !bytes.Equal(before, after) || st.sessions[sid] != previous {
		t.Fatalf("rejected attempt replaced the original stopped session: %v", err)
	}
	if !approvedResume(*winner.Task, previous) {
		t.Fatal("the actual winning claim can no longer resume its recorded worker")
	}
}

func TestCompetingExplicitQueuePublicationPreservesIntentAndStartsNoWorker(t *testing.T) {
	path, cfg := fixture(t, false)
	local, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	const id = "DEMO-000001"
	apply(t, local, core.Request{Action: "queue.remove", ExecutionKey: "operator", TaskID: id})
	base, err := local.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	upstream, winnerPath := filepath.Join(dir, "receiver"), filepath.Join(dir, "winner")
	git := func(at string, args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = at
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(dir, "clone", "--no-hardlinks", "--branch", "aplec", path, upstream)
	git(dir, "clone", "--no-hardlinks", "--branch", "aplec", upstream, winnerPath)
	git(path, "remote", "add", "origin", upstream)
	// An up-to-date synchronization succeeds. The receiver refuses the actual
	// next ref update because its branch is checked out, regardless of timing.
	git(upstream, "config", "receive.denyCurrentBranch", "refuse")
	proposal := apply(t, local, core.Request{Action: "queue.add", ExecutionKey: "operator", TaskID: id,
		ExpectedRevision: &base.Revision, ExpectedCommit: base.AuthorityCommit, Reason: "Explicitly select local work"})
	if !proposal.PushPending {
		t.Fatal("rejected explicit queue publication was not retained as pending")
	}
	runOnce(t, cfg)
	pending, err := local.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if pending.Revision != base.Revision+1 || pending.History[len(pending.History)-1].Action != "queue.add" || core.QueuePosition(pending, id) != 1 ||
		pending.Tasks[id].Claim != nil || len(sessionFiles(t, path)) != 0 || git(upstream, "rev-parse", core.AuthorityRef) != base.AuthorityCommit {
		t.Fatal("unpublished explicit queue membership gained a claim, worker, or upstream publication")
	}
	git(upstream, "switch", "-c", "receiver-standby")
	winner, err := core.Open(winnerPath)
	if err != nil {
		t.Fatal(err)
	}
	defer winner.Close()
	selection := apply(t, winner, core.Request{Action: "queue.add", ExecutionKey: "operator", TaskID: id,
		ExpectedRevision: &base.Revision, ExpectedCommit: base.AuthorityCommit, Reason: "Explicitly select authoritative work"})
	claim := apply(t, winner, core.Request{Action: "task.claim", ExecutionKey: cfg.Commands[0].Name, Role: "implementer", TaskID: id, SessionID: "winner-sid"})
	if selection.PushPending || claim.PushPending {
		t.Fatal("winner failed to publish")
	}
	if err := local.Sync(context.Background()); err == nil || !strings.Contains(err.Error(), "push pending") {
		t.Fatalf("conflicting explicit membership was not retained for reconciliation: %v", err)
	}
	// An authored membership decision is not a disposable dispatch proposal.
	// The losing clone must retain it rather than silently overwrite it, while
	// refusing execution against an authority it could not publish.
	runOnce(t, cfg)
	after, err := local.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	authoritative, err := winner.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if after.AuthorityCommit != pending.AuthorityCommit || after.Revision != pending.Revision || core.QueuePosition(after, id) != 1 || after.Tasks[id].Claim != nil ||
		authoritative.AuthorityCommit != git(upstream, "rev-parse", core.AuthorityRef) || authoritative.Tasks[id].Claim == nil ||
		authoritative.Tasks[id].Claim.OperationID != claim.OperationID || len(sessionFiles(t, path)) != 0 ||
		git(path, "rev-parse", pending.AuthorityCommit) != pending.AuthorityCommit {
		t.Fatal("lost explicit local intent, changed the authoritative winning claim, or started a losing worker")
	}
}
