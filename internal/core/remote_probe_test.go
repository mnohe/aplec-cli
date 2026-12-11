package core

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestCompetingProbeObservationRetainsCommitAndFollowsClaim(t *testing.T) {
	local, path := newStore(t)
	const taskID = "PROJ-008001"
	newTask(t, local, taskID)
	ready(t, local, taskID)
	base := snap(t, local)
	apply(t, local, Request{Action: "resource.define", Resource: &Resource{Name: "test-lab", Capacity: 1, RequiresObservation: true},
		ExpectedRevision: &base.Revision, ExpectedCommit: base.AuthorityCommit, Reason: "Disposable probe fixture"})
	base = snap(t, local)
	dir := t.TempDir()
	upstream := filepath.Join(dir, "remote.git")
	winnerPath := filepath.Join(dir, "winner")
	manualPath := filepath.Join(dir, "manual")
	editedPath := filepath.Join(dir, "edited")
	run := func(where string, args ...string) string {
		t.Helper()
		out, err := gitText(context.Background(), where, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run(dir, "clone", "--bare", "--no-hardlinks", path, upstream)
	for _, clone := range []string{winnerPath, manualPath, editedPath} {
		run(dir, "clone", "--no-hardlinks", "--branch", "aplec", upstream, clone)
	}
	winner, err := Open(winnerPath)
	if err != nil {
		t.Fatal(err)
	}
	defer winner.Close()
	apply(t, winner, Request{Action: "task.claim", ExecutionKey: "worker", TaskID: taskID, Role: "implementer", SessionID: "winner"})
	winnerTip := snap(t, winner).AuthorityCommit
	observed := time.Now().UTC()
	request := Request{Action: "resource.observe", Probe: true, ExecutionKey: "human", OperationID: "probe-loser",
		ExpectedRevision: &base.Revision, ExpectedCommit: base.AuthorityCommit, Reason: "Configured availability probe completed",
		Resource: &Resource{Name: "test-lab", Capacity: 1, RequiresObservation: true, Observation: &ResourceObservation{
			Available: true, At: observed.Format(time.RFC3339Nano), ExpiresAt: observed.Add(10 * time.Minute).Format(time.RFC3339Nano),
			Evidence: []Evidence{{Kind: "resource-probe", Summary: "Fixture observation passed", Reference: "sha256:test"}},
		}}}
	// The native probe submits the complete definition it actually observed,
	// including its identity, rather than inventing a partial catalog entry.
	observation := request.Resource.Observation
	definition := base.Resources["test-lab"]
	definition.Observation = observation
	request.Resource = &definition
	ctx := context.Background()
	apply(t, local, request)
	loserTip := snap(t, local).AuthorityCommit
	if !exactProbeObservation(ctx, path, loserTip) {
		t.Fatal("renewable probe did not reproduce from its parent and receipt")
	}
	run(path, "remote", "add", "origin", upstream)
	if err := local.Sync(ctx); !errors.Is(err, ErrStale) {
		t.Fatalf("expected superseded proposal, got %v", err)
	}
	got := snap(t, local)
	if got.AuthorityCommit != winnerTip || got.Tasks[taskID].Claim == nil || got.Tasks[taskID].Claim.SessionID != "winner" || got.Resources["test-lab"].Observation != nil {
		t.Fatal("rejected observation was treated as available or the winning claim was lost")
	}
	if run(path, "rev-parse", "refs/aplec/rejected-observations/"+loserTip) != loserTip {
		t.Fatal("losing observation was not retained")
	}
	manual, err := Open(manualPath)
	if err != nil {
		t.Fatal(err)
	}
	defer manual.Close()
	request.Probe, request.OperationID = false, "manual-observation"
	if result := apply(t, manual, request); !result.PushPending {
		t.Fatal("ordinary observation lost its durable pending publication")
	}
	manualTip := snap(t, manual).AuthorityCommit
	if exactProbeObservation(ctx, manualPath, manualTip) {
		t.Fatal("manual observation was treated as a disposable probe")
	}
	if err := manual.Sync(ctx); err == nil || errors.Is(err, ErrStale) || snap(t, manual).AuthorityCommit != manualTip {
		t.Fatalf("manual observation was not retained: %v", err)
	}
	files, err := readTree(context.Background(), path, loserTip)
	if err != nil {
		t.Fatal(err)
	}
	files["operator-note.txt"] = canonicalFile{Mode: "100644", Data: []byte("preserve me")}
	foreign, err := publishTree(editedPath, base.AuthorityCommit, files, "resource.observe(foreign)", "test")
	if err != nil {
		t.Fatal(err)
	}
	if exactProbeObservation(ctx, editedPath, foreign) {
		t.Fatal("probe subject and receipt discarded unrelated authored data")
	}
	edited, err := Open(editedPath)
	if err != nil {
		t.Fatal(err)
	}
	defer edited.Close()
	if err := edited.Sync(ctx); err == nil || errors.Is(err, ErrStale) || snap(t, edited).AuthorityCommit != foreign {
		t.Fatalf("opaque local edit was not retained: %v", err)
	}
	request.Action = "resource.define"
	request.Probe = true
	request.OperationID = "invalid-probe-action"
	if _, err := evaluate(&base, request, nil, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("probe marker accepted on another action: %v", err)
	}
}
