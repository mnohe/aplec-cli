package core

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestCompetingSchedulerWaitRetainsCommitAndFollowsWinner(t *testing.T) {
	local, path := newStore(t)
	const taskID = "PROJ-008001"
	newTask(t, local, taskID)
	ready(t, local, taskID)
	base := snap(t, local)
	dir := t.TempDir()
	upstream := filepath.Join(dir, "remote.git")
	other := filepath.Join(dir, "other")
	run := func(where string, args ...string) string {
		t.Helper()
		out, err := gitText(context.Background(), where, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run(dir, "clone", "--bare", "--no-hardlinks", path, upstream)
	run(dir, "clone", "--no-hardlinks", "--branch", "aplec", upstream, other)
	edited := filepath.Join(dir, "edited")
	run(dir, "clone", "--no-hardlinks", "--branch", "aplec", upstream, edited)
	winner, err := Open(other)
	if err != nil {
		t.Fatal(err)
	}
	defer winner.Close()
	ctx := context.Background()
	req := Request{Action: "task.wait", OperationID: "authored", ExecutionKey: "worker", TaskID: taskID, Role: "implementer",
		ExpectedRevision: &base.Revision, ExpectedCommit: base.AuthorityCommit, WaitGate: &WaitGate{Kind: "resource", Value: "implementer"}}
	apply(t, winner, req)
	winnerTip := snap(t, winner).AuthorityCommit
	if exactDispatchWait(ctx, other, winnerTip) {
		t.Fatal("an ordinary resource handoff was treated as a replaceable scheduler proposal")
	}
	req.Schedule, req.OperationID = true, "scheduled"
	apply(t, local, req)
	loserTip := snap(t, local).AuthorityCommit
	if !exactDispatchWait(ctx, path, loserTip) {
		t.Fatal("scheduler wait did not reproduce from its parent and receipt")
	}
	run(path, "remote", "add", "origin", upstream)
	if err := local.Sync(ctx); !errors.Is(err, ErrStale) {
		t.Fatalf("expected superseded proposal, got %v", err)
	}
	if got := snap(t, local); got.AuthorityCommit != winnerTip || got.Tasks[taskID].WaitGate.ID != "authored" {
		t.Fatal("losing scheduler did not follow upstream")
	}
	if run(path, "rev-parse", "refs/aplec/rejected-schedules/"+loserTip) != loserTip {
		t.Fatal("losing scheduling commit was not retained")
	}
	// Authored changes in either managed prose or opaque files must defeat the
	// tree comparison even when the genuine receipt and commit subject survive.
	files, err := readTree(context.Background(), path, loserTip)
	if err != nil {
		t.Fatal(err)
	}
	files["operator-note.txt"] = canonicalFile{Mode: "100644", Data: []byte("preserve me")}
	foreign, err := publishTree(edited, base.AuthorityCommit, files, "task.wait(APLEC-000001): foreign", "test")
	if err != nil {
		t.Fatal(err)
	}
	if exactDispatchWait(ctx, edited, foreign) {
		t.Fatal("same subject and receipt discarded unrelated authored data")
	}
}
