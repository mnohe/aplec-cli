package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

const fakeProbeOutput = "synthetic private output\n"

func TestResourceProbeHelper(t *testing.T) {
	mode := os.Getenv("APLEC_TEST_PROBE_MODE")
	if mode == "" {
		return
	}
	if marker := os.Getenv("APLEC_TEST_PROBE_MARKER"); marker != "" {
		if err := os.WriteFile(marker, []byte("started"), 0600); err != nil {
			os.Exit(4)
		}
	}
	fmt.Fprint(os.Stdout, fakeProbeOutput)
	switch mode {
	case "fail":
		os.Exit(3)
	case "hang":
		time.Sleep(time.Minute)
	case "await":
		for {
			if _, err := os.Stat(os.Getenv("APLEC_TEST_PROBE_RELEASE")); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	os.Exit(0)
}

func defineProbeFixtureResource(t *testing.T, path string) {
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
	apply(t, store, core.Request{
		Action: "resource.define", ExecutionKey: "operator", Reason: "Test fixture resource availability policy",
		ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit,
		Resource: &core.Resource{Name: "test-device", Capacity: 1, RequiresObservation: true},
	})
}

func probeFixture(t *testing.T, mode string) (string, Config, string) {
	t.Helper()
	path, cfg := fixture(t, false)
	defineProbeFixtureResource(t, path)
	updateResourceTask(t, path, func(task *core.Task) { task.RequiredResources = []string{"test-device"} })
	// Product probe observations must be refreshed and published through their
	// actual authority, even when this test exercises one local runner.
	upstream := filepath.Join(t.TempDir(), "authority.git")
	probeTestGit(t, "init", "--bare", upstream)
	probeTestGit(t, "-C", path, "remote", "add", "origin", upstream)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Sync(context.Background()); err != nil {
		store.Close()
		t.Fatal(err)
	}
	store.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	marker := filepath.Join(directory, "started")
	cfg.CoordinatorKey = "operator"
	cfg.ResourceDirectory = filepath.Join(directory, "shared-leases")
	cfg.ResourceProbes = []ResourceProbe{{
		Name: "test-device", Executable: executable, Directory: directory, Args: []string{"-test.run=^TestResourceProbeHelper$"},
		Env:            map[string]string{"APLEC_TEST_PROBE_MODE": mode, "APLEC_TEST_PROBE_MARKER": marker},
		TimeoutSeconds: 20, ValidSeconds: 40,
	}}
	return path, cfg, marker
}

func TestResourceProbeFailedObservationIsCachedAndPassingProbeResumes(t *testing.T) {
	path, cfg, marker := probeFixture(t, "fail")
	// This workflow tests cache reuse and explicit definition invalidation,
	// across separately bounded monitor incarnations. Expiry itself is checked
	// below at exact explicit instants, independently of Git publication time.
	cfg.ResourceProbes[0].ValidSeconds = 15 * 60
	var logs strings.Builder
	cfg.Output = &logs
	runOnce(t, cfg)
	snapshot, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	observation := snapshot.Resources["test-device"].Observation
	hash := sha256.Sum256([]byte(fakeProbeOutput))
	if observation == nil || observation.Available || len(observation.Evidence) != 1 || observation.Evidence[0].Reference != "sha256:"+hex.EncodeToString(hash[:]) {
		t.Fatalf("failed probe or output hash was not retained: %+v", observation)
	}
	if task := snapshot.Tasks["DEMO-000001"]; task.WaitGate == nil || task.WaitGate.Value != "test-device" || len(sessionFiles(t, path)) != 0 {
		t.Fatalf("failed probe dispatched a worker: %+v", task)
	}
	if strings.Contains(logs.String(), strings.TrimSpace(fakeProbeOutput)) {
		t.Fatal("probe output leaked to monitor logs")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	cfg.ResourceProbes[0].Env["APLEC_TEST_PROBE_MODE"] = "pass"
	if !freshProbeObservation(observation, time.Now()) {
		t.Fatal("negative observation expired before the cache-reuse phase")
	}
	runOnce(t, cfg)
	if _, err := os.Stat(marker); !os.IsNotExist(err) || len(sessionFiles(t, path)) != 0 {
		t.Fatal("fresh negative observation was not cached")
	}
	cached, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	retained := cached.Resources["test-device"].Observation
	if retained == nil || retained.Available || retained.At != observation.At || retained.ExpiresAt != observation.ExpiresAt {
		t.Fatal("cache reuse replaced the original negative observation")
	}
	defineProbeFixtureResource(t, path)
	runOnce(t, cfg)
	snapshot, err = core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	sessions := sessionFiles(t, path)
	launched := 0
	for _, session := range sessions {
		if session.PID > 0 {
			launched++
			continue
		}
		// Initial authority binding can invalidate the guarded claim before
		// process creation. Its retained unclaimed audit record is not a launch.
		if session.Status != "unclaimed" {
			t.Fatalf("passing probe left an unresolved prelaunch session: %+v", session)
		}
	}
	if task := snapshot.Tasks["DEMO-000001"]; task.State != "done" || launched != 1 {
		t.Fatalf("passing probe did not dispatch exactly one worker: task=%+v sessions=%+v", task, sessions)
	}
}

func TestResourceProbeTimeoutAndMissingMappingDoNotDispatch(t *testing.T) {
	t.Run("bounded timeout", func(t *testing.T) {
		path, cfg, _ := probeFixture(t, "hang")
		cfg.ResourceProbes[0].TimeoutSeconds = .5
		// This case checks execution timeout and no dispatch, not observation
		// expiry during Git publication; exact 40-second expiry has unit coverage.
		cfg.ResourceProbes[0].ValidSeconds = 15 * 60
		runOnce(t, cfg)
		snapshot, err := core.ReadSnapshot(path)
		if err != nil {
			t.Fatal(err)
		}
		observation := snapshot.Resources["test-device"].Observation
		if observation == nil || observation.Available || !strings.Contains(observation.Evidence[0].Summary, "timed out") || len(sessionFiles(t, path)) != 0 {
			t.Fatalf("timed-out probe did not prevent dispatch: %+v", observation)
		}
	})
	t.Run("missing mapping", func(t *testing.T) {
		path, cfg, marker := probeFixture(t, "pass")
		cfg.ResourceProbes = nil
		runOnce(t, cfg)
		if task := taskState(t, path); task.WaitGate == nil || task.WaitGate.Value != "test-device" || len(sessionFiles(t, path)) != 0 {
			t.Fatalf("unobserved resource dispatched a worker: %+v", task)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatal("a source-only definition executed a command")
		}
	})
	t.Run("drained", func(t *testing.T) {
		path, cfg, marker := probeFixture(t, "pass")
		cfg.DrainRequested = func() bool { return true }
		runOnce(t, cfg)
		if _, err := os.Stat(marker); !os.IsNotExist(err) || len(sessionFiles(t, path)) != 0 {
			t.Fatal("drained runner launched a probe or worker")
		}
	})
}

func TestResourceProbeDoesNotDelayIndependentTask(t *testing.T) {
	path, cfg, marker := probeFixture(t, "await")
	release := filepath.Join(cfg.ResourceProbes[0].Directory, "release")
	cfg.ResourceProbes[0].Env["APLEC_TEST_PROBE_RELEASE"] = release
	// This test checks execution order. Each phase performs real Git writes
	// and starts a worker while other packages may be doing the same.
	cfg.ResourceProbes[0].TimeoutSeconds = 150
	cfg.ResourceProbes[0].ValidSeconds = 120
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{ID: "DEMO-000002", Project: "DEMO", Title: "Independent fixture", Scope: "Fixture only", Steps: []string{"Run the fixture"}, AcceptanceCriteria: []string{"Record completion"}}})
	apply(t, store, core.Request{Action: "task.planned", ExecutionKey: "operator", TaskID: "DEMO-000002"})
	apply(t, store, core.Request{Action: "queue.add", ExecutionKey: "operator", TaskID: "DEMO-000002"})
	store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	done := make(chan error, 1)
	returned := false
	defer func() {
		cancel()
		if !returned {
			<-done
		}
	}()
	go func() { done <- Run(ctx, cfg, true) }()
	for ctx.Err() == nil {
		snapshot, err := core.ReadSnapshot(path)
		if err == nil && snapshot.Tasks["DEMO-000002"].State == "done" {
			if snapshot.Tasks["DEMO-000001"].State != "waiting" {
				t.Fatal("dependent task should wait while probe is still pending")
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("expected the resource probe to have started: %v", err)
			}
			if snapshot.Resources["test-device"].Observation != nil {
				t.Fatal("independent work completed after the probe had already reported")
			}
			if err := os.WriteFile(release, []byte("release"), 0600); err != nil {
				t.Fatal(err)
			}
			err := <-done
			returned = true
			if err != nil {
				t.Fatal(err)
			}
			if err := ctx.Err(); err != nil {
				t.Fatalf("monitor did not drain after releasing the probe: %v", err)
			}
			if task := taskState(t, path); task.State != "done" {
				t.Fatalf("run-once did not complete newly available work: state=%s submitted=%t", task.State, task.Submitted)
			}
			return
		}
		select {
		case err := <-done:
			returned = true
			t.Fatalf("runner returned before finishing independent work: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatal("independent work did not finish during the pending probe")
}
