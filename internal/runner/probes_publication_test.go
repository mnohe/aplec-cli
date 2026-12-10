package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func productProbeFixture(t *testing.T, mode string) (string, string, Config, string) {
	t.Helper()
	path, cfg := productFixture(t, false, "PROD")
	defineProbeFixtureResource(t, path)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	snapshot, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	task := snapshot.Tasks["PROD-000001"]
	task.RequiredResources = []string{"test-device"}
	apply(t, store, core.Request{Action: "task.update", ExecutionKey: "operator", Task: &task,
		ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit})
	apply(t, store, core.Request{Action: "task.wait", ExecutionKey: "operator", TaskID: task.ID,
		WaitGate: &core.WaitGate{Kind: "resource", Value: "test-device"}})
	upstream := filepath.Join(t.TempDir(), "authority.git")
	probeTestGit(t, "init", "--bare", upstream)
	probeTestGit(t, "-C", path, "remote", "add", "origin", upstream)
	if err := store.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	marker := filepath.Join(directory, "started")
	cfg.Interval = 200 * time.Millisecond
	cfg.CoordinatorKey = "operator"
	cfg.ResourceDirectory = filepath.Join(directory, "shared-leases")
	cfg.ResourceProbes = []ResourceProbe{{
		Name: "test-device", Executable: executable, Directory: directory, Args: []string{"-test.run=^TestResourceProbeHelper$"},
		Env:            map[string]string{"APLEC_TEST_PROBE_MODE": mode, "APLEC_TEST_PROBE_MARKER": marker},
		TimeoutSeconds: 180, ValidSeconds: 300,
	}}
	return path, upstream, cfg, marker
}

func probeTestGit(t *testing.T, args ...string) {
	t.Helper()
	_ = probeTestGitOutput(t, args...)
}

func probeTestGitOutput(t *testing.T, args ...string) string {
	t.Helper()
	if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("fixture git %v: %v: %s", args, err, output)
		return ""
	} else {
		return strings.TrimSpace(string(output))
	}
}

func waitProbeFixture(t *testing.T, ctx context.Context, condition func() bool) {
	t.Helper()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for !condition() {
		select {
		case <-ctx.Done():
			t.Fatal("probe fixture did not reach expected authority state")
		case <-tick.C:
		}
	}
}

func TestCompetingProductRunnersPublishOneProbeObservation(t *testing.T) {
	path, upstream, first, firstMarker := productProbeFixture(t, "await")
	clone := filepath.Join(t.TempDir(), "other-clone")
	probeTestGit(t, "clone", "--branch", "aplec", upstream, clone)
	release := filepath.Join(first.ResourceProbes[0].Directory, "release")
	first.ResourceProbes[0].Env["APLEC_TEST_PROBE_RELEASE"] = release
	second := first
	second.Stores = []string{clone}
	second.Commands = append([]Command(nil), first.Commands...)
	second.Commands[0].Store, second.Commands[0].Directory, second.Commands[0].ExecutionKey = clone, t.TempDir(), "worker-b"
	secondMarker := filepath.Join(t.TempDir(), "second-started")
	second.ResourceProbes = append([]ResourceProbe(nil), first.ResourceProbes...)
	second.ResourceProbes[0].Env = map[string]string{"APLEC_TEST_PROBE_MODE": "await", "APLEC_TEST_PROBE_MARKER": secondMarker, "APLEC_TEST_PROBE_RELEASE": release}
	secondScan := make(chan struct{}, 1)
	second.ScanCompleted = func() error {
		select {
		case secondScan <- struct{}{}:
		default:
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	defer func() {
		if t.Failed() {
			for _, storePath := range []string{path, clone} {
				if snapshot, err := core.ReadSnapshot(storePath); err == nil {
					t.Logf("probe authority %s: tasks=%+v resource=%+v", storePath, snapshot.Tasks, snapshot.Resources["test-device"])
				}
				for _, session := range sessionFiles(t, storePath) {
					data, _ := os.ReadFile(session.LogPath)
					t.Logf("probe worker %s / %s: status=%s detail=%s log=%s", session.TaskID, session.Role, session.Status, session.Detail, data)
				}
			}
		}
	}()
	var monitors []chan error
	defer func() {
		cancel()
		for _, done := range monitors {
			if err := <-done; err != nil {
				t.Errorf("monitor: %v", err)
			}
		}
	}()
	start := func(cfg Config) {
		done := make(chan error, 1)
		monitors = append(monitors, done)
		go func() { done <- Run(ctx, cfg, false) }()
	}
	start(first)
	waitProbeFixture(t, ctx, func() bool { _, err := os.Stat(firstMarker); return err == nil })
	start(second)
	select {
	case <-secondScan:
	case <-ctx.Done():
		t.Fatal("other clone did not scan while the first held the probe controller")
	}
	if _, err := os.Stat(secondMarker); !os.IsNotExist(err) {
		t.Fatal("second clone executed a duplicate resource probe")
	}
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	apply(t, store, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{
		ID: "PROD-000002", Project: "DEMO", Title: "Independent fixture", Scope: "Fixture only",
		Steps: []string{"Run the fixture"}, AcceptanceCriteria: []string{"Record completion"},
	}})
	apply(t, store, core.Request{Action: "task.planned", ExecutionKey: "operator", TaskID: "PROD-000002"})
	apply(t, store, core.Request{Action: "queue.add", ExecutionKey: "operator", TaskID: "PROD-000002"})
	// Read semantic state from a non-bare clone, and independently compare
	// the commit to its upstream. The production API rejects bare datastores.
	published := func() (core.Snapshot, bool) {
		snapshot, err := store.Snapshot()
		if err != nil {
			return core.Snapshot{}, false
		}
		return snapshot, snapshot.AuthorityCommit == probeTestGitOutput(t, "-C", upstream, "rev-parse", "refs/heads/aplec")
	}
	waitProbeFixture(t, ctx, func() bool {
		snapshot, confirmed := published()
		return confirmed && snapshot.Tasks["PROD-000002"].State == "done" && snapshot.Tasks["PROD-000001"].State == "waiting" && snapshot.Resources["test-device"].Observation == nil
	})
	if err := os.WriteFile(release, []byte("release"), 0600); err != nil {
		t.Fatal(err)
	}
	waitProbeFixture(t, ctx, func() bool {
		snapshot, confirmed := published()
		return confirmed && snapshot.Tasks["PROD-000001"].State == "done"
	})
	cancel()
	for _, done := range monitors {
		if err := <-done; err != nil {
			t.Errorf("monitor: %v", err)
		}
	}
	monitors = nil
	snapshot, confirmed := published()
	if !confirmed {
		t.Fatal("final local state did not match the upstream authority")
	}
	observations, claims := 0, map[string]int{}
	for _, event := range snapshot.History {
		switch event.Action {
		case "resource.observe":
			observations++
		case "task.claim":
			claims[event.TaskID]++
		}
	}
	if observations != 1 || claims["PROD-000001"] != 1 || claims["PROD-000002"] != 1 || snapshot.Resources["test-device"].Observation == nil {
		t.Fatalf("authority observations=%d claims=%v", observations, claims)
	}
	if _, err := os.Stat(secondMarker); !os.IsNotExist(err) {
		t.Fatal("waiting clone repeated a published probe")
	}
	launched := map[string]int{}
	for _, session := range append(sessionFiles(t, path), sessionFiles(t, clone)...) {
		// A losing claim proposal may keep an unclaimed session record for
		// audit, but it never owns a PID or makes a worker attempt.
		if session.PID != 0 {
			launched[session.TaskID]++
		}
	}
	if launched["PROD-000001"] != 1 || launched["PROD-000002"] != 1 || len(launched) != 2 {
		t.Fatalf("an unpublished claim spawned a worker: %v", launched)
	}
}

func TestProductProbePendingPublicationBlocksWorker(t *testing.T) {
	path, upstream, cfg, _ := productProbeFixture(t, "pass")
	base, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(upstream, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	err = Run(ctx, cfg, true)
	if err == nil || !strings.Contains(err.Error(), "publication is pending") {
		t.Fatalf("publication failure did not block the runner: %v", err)
	}
	if len(sessionFiles(t, path)) != 0 {
		t.Fatal("unpublished resource observation started a worker")
	}
	local, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if local.Resources["test-device"].Observation == nil || base.Resources["test-device"].Observation != nil || base.Tasks["PROD-000001"].State != "waiting" || base.AuthorityCommit != probeTestGitOutput(t, "-C", upstream, "rev-parse", "refs/heads/aplec") {
		t.Fatal("unpublished observation changed authoritative resource admission")
	}
}
