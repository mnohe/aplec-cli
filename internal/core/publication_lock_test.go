package core

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPublicationLockProcessHelper(t *testing.T) {
	root := os.Getenv("APLEC_TEST_PUBLICATION_LOCK_ROOT")
	if root == "" {
		return
	}
	lock, err := lockPublication(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := os.WriteFile(os.Getenv("APLEC_TEST_PUBLICATION_LOCK_READY"), []byte("locked"), 0600); err != nil {
		t.Fatal(err)
	}
	// The parent kills this process to verify that no stale lock survives death.
	for {
		time.Sleep(time.Second)
	}
}

func TestPublicationLockSerializesProcessesAndReleasesOnDeath(t *testing.T) {
	_, path := newStore(t)
	before, files, _ := authorityFiles(t, path)
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestPublicationLockProcessHelper$")
	cmd.Env = append(os.Environ(), "APLEC_TEST_PUBLICATION_LOCK_ROOT="+path, "APLEC_TEST_PUBLICATION_LOCK_READY="+ready)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("helper failed to acquire publication lock: %s", output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if lock, err := migrationLock(filepath.Join(path, ".git", "aplec-publication.lock")); err == nil {
		lock.Close()
		t.Fatal("another process acquired the held publication lock")
	} else if !publicationLockBusy(err) {
		t.Fatalf("held lock was not classified as OS contention: %v", err)
	}
	if _, err := lockPublicationWithin(path, 30*time.Millisecond); err == nil || errors.Is(err, ErrStale) || !strings.Contains(err.Error(), "lock timeout") {
		t.Fatalf("held-lock deadline must terminate without CAS retry: %v", err)
	}
	file := files[projectRecordPath(before.Snapshot.Projects["PROJ"])]
	file.Data = append(file.Data, []byte("\n== Process-safe notes\n\nPreserve these bytes.\n")...)
	files[projectRecordPath(before.Snapshot.Projects["PROJ"])] = file
	type publication struct {
		commit string
		err    error
	}
	done := make(chan publication, 1)
	go func() {
		commit, err := publishTree(path, before.Commit, files, "docs(store): cross-process lock regression", "human")
		done <- publication{commit, err}
	}()
	select {
	case result := <-done:
		t.Fatalf("publication bypassed held process lock: %+v", result)
	case <-time.After(100 * time.Millisecond):
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	select {
	case result := <-done:
		if result.err != nil || result.commit == before.Commit {
			t.Fatalf("publication did not recover after holder death: %+v", result)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("dead process retained publication lock")
	}
	after, afterFiles, _ := authorityFiles(t, path)
	if after.Snapshot.StoreID != before.Snapshot.StoreID || !bytes.Contains(afterFiles[projectRecordPath(before.Snapshot.Projects["PROJ"])].Data, []byte("Preserve these bytes.")) {
		t.Fatal("serialized publication lost store identity or content")
	}
}

func TestPublicationFailureRequiresProvenAuthorityChange(t *testing.T) {
	store, path := newStore(t)
	before, files, _ := authorityFiles(t, path)
	cause := &os.PathError{Op: "write", Path: ".git/objects/denied", Err: os.ErrPermission}
	if got := publicationFailure(path, before.Commit, cause); got != cause || errors.Is(got, ErrStale) {
		t.Fatalf("stable permission error was hidden as contention: %v", got)
	}
	// A genuine Git command refusal at an unchanged ref is terminal too.
	refLock := filepath.Join(path, ".git", "refs", "heads", "aplec.lock")
	if err := os.WriteFile(refLock, []byte("another Git ref writer"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := publishTree(path, before.Commit, files, "chore(store): must fail at locked ref", "human")
	if err == nil || errors.Is(err, ErrStale) || !strings.Contains(err.Error(), "update-ref") {
		t.Fatalf("stable-ref Git failure was hidden as stale: %v", err)
	}
	if err := os.Remove(refLock); err != nil {
		t.Fatal(err)
	}
	if current, err := authorityRefValue(path); err != nil || current != before.Commit {
		t.Fatalf("failed publication changed authority: %s %v", current, err)
	}
	apply(t, store, Request{Action: "task.create", Task: &Task{ID: "PROJ-0001", ProjectID: "PROJ", Title: "New committed task"}})
	if err := publicationFailure(path, before.Commit, cause); !errors.Is(err, ErrStale) {
		t.Fatalf("changed authority was not recognized: %v", err)
	}
	// An obsolete candidate must be refused before installing more objects.
	if _, err := publishTree(path, before.Commit, files, "chore(store): obsolete candidate", "human"); !errors.Is(err, ErrStale) {
		t.Fatalf("under-lock parent recheck accepted obsolete candidate: %v", err)
	}
}
