package runner

import (
	"context"
	"github.com/mnohe/aplec/internal/core"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestDispatchWaitsForPublishedClaim(t *testing.T) {
	testDispatchWaitsForPublishedClaim(t, "PROD")
}

func testDispatchWaitsForPublishedClaim(t *testing.T, product string) {
	repo, cfg := productFixture(t, false, product)
	upstream := filepath.Join(t.TempDir(), "authority.git")
	git := func(args ...string) {
		t.Helper()
		if b, e := exec.Command("git", args...).CombinedOutput(); e != nil {
			t.Fatalf("%v: %s", e, b)
		}
	}
	git("init", "--bare", upstream)
	git("-C", repo, "remote", "add", "origin", upstream)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	store, e := core.Open(repo)
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	if e = store.Sync(ctx); e != nil {
		t.Fatal(e)
	}
	hook := filepath.Join(upstream, "hooks", "pre-receive")
	if e = os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0700); e != nil {
		t.Fatal(e)
	}
	if e = Run(ctx, cfg, true); e != nil {
		t.Fatal(e)
	}
	// An unchanged rejected push must remain inert across monitor restarts,
	// without counting rejected publication as a launched attempt.
	if e = Run(ctx, cfg, true); e != nil {
		t.Fatal(e)
	}
	sessions := sessionFiles(t, repo)
	if len(sessions) != 1 || sessions[0].Status != "pending-push" || sessions[0].PID != 0 {
		t.Fatalf("unpublished claim launched: %+v", sessions)
	}
	if e = os.Remove(hook); e != nil {
		t.Fatal(e)
	}
	if e = Run(ctx, cfg, true); e != nil {
		t.Fatal(e)
	}
	snap, e := store.Snapshot()
	if e != nil {
		t.Fatal(e)
	}
	taskID := "DEMO-000001"
	if product != "" {
		taskID = product + "-000001"
	}
	if task := snap.Tasks[taskID]; task.Outcome != "done" {
		t.Fatalf("published work did not finish: %+v", task)
	}
	sessions = sessionFiles(t, repo)
	if len(sessions) != 1 || sessions[0].Attempt != 1 {
		t.Fatalf("unstarted process consumed an attempt: %+v", sessions)
	}
}
