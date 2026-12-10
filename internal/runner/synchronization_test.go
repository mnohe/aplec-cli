package runner

import (
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type writeFunc func([]byte) (int, error)

func (f writeFunc) Write(p []byte) (int, error) { return f(p) }

func TestSynchronizationFailureDoesNotAdvanceHeartbeat(t *testing.T) {
	git := func(args ...string) {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	// A declared product requires real Git publication.
	productPath, _ := productFixture(t, false, "DEMO")
	git("-C", productPath, "remote", "add", "origin", filepath.Join(t.TempDir(), "missing.git"))
	scans := 0
	cfg := Config{Stores: []string{productPath}, RegisteredStores: func() ([]string, error) { return []string{productPath}, nil }, ScanCompleted: func() error { scans++; return nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := Synchronize(ctx, cfg, true); err == nil || !strings.Contains(err.Error(), "synchronization pending") {
		t.Fatalf("unpublished authority reported success: %v", err)
	}
	if scans != 0 {
		t.Fatal("failed synchronization advanced heartbeat")
	}
}

func TestSynchronizationRetriesAndDiscoversNewRegistrations(t *testing.T) {
	first, _ := productFixture(t, false, "FIRST")
	second, _ := productFixture(t, false, "SECOND")
	dir := t.TempDir()
	remote := filepath.Join(dir, "authority.git")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--bare", remote)
	git("-C", first, "remote", "add", "origin", filepath.Join(dir, "missing.git"))
	secondRemote := filepath.Join(dir, "second.git")
	git("init", "--bare", secondRemote)
	git("-C", second, "remote", "add", "origin", secondRemote)
	firstTip := git("-C", first, "rev-parse", "HEAD")
	secondTip := git("-C", second, "rev-parse", "HEAD")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	scans, retries := 0, 0
	paths := []string{first}
	cfg := Config{Stores: paths, RegisteredStores: func() ([]string, error) { return paths, nil }, Interval: time.Millisecond}
	cfg.Output = writeFunc(func(p []byte) (int, error) {
		if strings.Contains(string(p), "synchronization pending") {
			retries++
			if scans != 0 {
				t.Error("failed first scan advanced heartbeat")
			}
			git("-C", first, "remote", "set-url", "origin", remote)
		}
		return io.Discard.Write(p)
	})
	cfg.ScanCompleted = func() error {
		scans++
		if scans == 1 {
			paths = []string{first, second}
		} else {
			cancel()
		}
		return nil
	}
	if err := Synchronize(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	if scans != 2 || retries != 1 || ctx.Err() != context.Canceled {
		t.Fatalf("retry/registration scans = %d, retries = %d, context = %v", scans, retries, ctx.Err())
	}
	if git("-C", remote, "rev-parse", "refs/heads/aplec") != firstTip || git("-C", secondRemote, "rev-parse", "refs/heads/aplec") != secondTip {
		t.Fatal("watch mode failed to publish existing or newly registered authority")
	}
	if git("-C", first, "rev-parse", "HEAD") != firstTip || git("-C", second, "rev-parse", "HEAD") != secondTip {
		t.Fatal("synchronization authored task changes")
	}
}
