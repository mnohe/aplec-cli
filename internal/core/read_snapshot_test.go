package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// readSnapshotGitProcessLimit bounds the Git processes one ReadSnapshot may
// start when no publication intervenes. Each process costs tens of
// milliseconds, more on Windows, so an increase should be deliberate.
const readSnapshotGitProcessLimit = 8

func TestReadSnapshotBoundsGitProcesses(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-000001")
	newTask(t, s, "PROJ-000002")

	before := gitProcesses.Load()
	snapshot, err := ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	started := gitProcesses.Load() - before
	t.Logf("ReadSnapshot started %d Git processes", started)
	if len(snapshot.Tasks) != 2 {
		t.Fatalf("snapshot has %d tasks, want 2", len(snapshot.Tasks))
	}
	if started > readSnapshotGitProcessLimit {
		t.Fatalf("ReadSnapshot started %d Git processes, limit %d", started, readSnapshotGitProcessLimit)
	}
}

func TestAuthorityUnchangedDetectsPublication(t *testing.T) {
	s, path := newStore(t)
	observed := snap(t, s)
	unchanged, err := authorityUnchanged(path, observed)
	if err != nil || !unchanged {
		t.Fatalf("unchanged store reported as moved: %v %v", unchanged, err)
	}
	newTask(t, s, "PROJ-000001")
	unchanged, err = authorityUnchanged(path, observed)
	if err != nil || unchanged {
		t.Fatalf("publication not detected: %v %v", unchanged, err)
	}
	if current := snap(t, s); current.AuthorityCommit == observed.AuthorityCommit {
		t.Fatal("snapshot after publication still names the old authority commit")
	}
}

func TestReadSnapshotRefusesSymbolicAuthorityRef(t *testing.T) {
	s, path := newStore(t)
	commit := snap(t, s).AuthorityCommit
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", path}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("update-ref", "refs/heads/redirected", commit)
	git("symbolic-ref", AuthorityRef, "refs/heads/redirected")
	if _, err := ReadSnapshot(path); err == nil || !strings.Contains(err.Error(), "must be direct") {
		t.Fatalf("symbolic authority ref accepted: %v", err)
	}
}

func TestSnapshotStampTracksPublicationAndCheckoutEdits(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-000001")
	before := gitProcesses.Load()
	first, err := SnapshotStamp(path)
	if err != nil {
		t.Fatal(err)
	}
	if started := gitProcesses.Load() - before; started > 2 {
		t.Fatalf("SnapshotStamp started %d Git processes, want at most 2", started)
	}
	again, err := SnapshotStamp(path)
	if err != nil || again != first {
		t.Fatalf("stamp of an unchanged store changed: %q %q %v", first, again, err)
	}

	task := snap(t, s).Tasks["PROJ-000001"]
	record := filepath.Join(path, filepath.FromSlash(taskRecordPath(task)))
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	edited, err := SnapshotStamp(path)
	if err != nil || edited == first {
		t.Fatalf("checkout edit not reflected in stamp: %q %v", edited, err)
	}

	if err := os.WriteFile(record, data, 0o644); err != nil {
		t.Fatal(err)
	}
	newTask(t, s, "PROJ-000002")
	published, err := SnapshotStamp(path)
	if err != nil || published == first || published == edited {
		t.Fatalf("publication not reflected in stamp: %q %v", published, err)
	}
}

func TestLockWaitIsReportedOnceAfterTheNoticeDelay(t *testing.T) {
	_, path := newStore(t)
	held, err := lockEditableCheckout(path)
	if err != nil {
		t.Fatal(err)
	}
	var reports atomic.Int32
	reported := make(chan string, 4)
	SetLockWaitReporter(func(lock string, waited time.Duration) {
		reports.Add(1)
		reported <- lock
	})
	t.Cleanup(func() { SetLockWaitReporter(nil) })

	acquired := make(chan error, 1)
	go func() {
		lock, err := lockEditableCheckout(path)
		if err == nil {
			lock.Close()
		}
		acquired <- err
	}()
	select {
	case lock := <-reported:
		if !strings.HasSuffix(filepath.ToSlash(lock), ".git/aplec-checkout.lock") {
			t.Fatalf("report names %q, want the checkout lock", lock)
		}
	case <-time.After(lockWaitNotice + 5*time.Second):
		t.Fatal("a wait past the notice delay was not reported")
	}
	time.Sleep(200 * time.Millisecond)
	held.Close()
	if err := <-acquired; err != nil {
		t.Fatalf("waiter did not acquire the released lock: %v", err)
	}
	if n := reports.Load(); n != 1 {
		t.Fatalf("wait reported %d times, want once", n)
	}
}
