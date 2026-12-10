//go:build windows

package runner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"golang.org/x/sys/windows"
)

func TestOperationAttestationReaderSharesDeleteAccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reply.json")
	if err := atomicJSON(path, "old"); err != nil {
		t.Fatal(err)
	}
	reader, err := openAttestationRead(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatalf("read-only handle denied delete sharing: %v", err)
	}
	windows.CloseHandle(h)
	old, err := io.ReadAll(reader)
	if err != nil || string(old) != "\"old\"\n" {
		t.Fatalf("existing reader returned %q: %v", old, err)
	}
}

func TestOperationAttestationBindsHostAndFreshChallenges(t *testing.T) {
	pool := t.TempDir()
	w := newOperationWorker(t, pool)
	b, err := readOperationBinding(context.Background(), w.context)
	if err != nil {
		t.Fatal(err)
	}
	b.worker.Directory = t.TempDir()
	b.session.Directory = b.worker.Directory
	b.worker.ResourceDirectory = pool
	b.worker.OperationProtocol = resourceOperationProtocol
	b.session.OperationProtocol = resourceOperationProtocol
	if err := atomicJSON(w.context, b.worker); err != nil {
		t.Fatal(err)
	}
	sessionPath := filepath.Join(b.stateDir, b.worker.SessionID+".session.json")
	// A conventional private runtime needs no mailbox for ordinary provider
	// work. An attempted operation receives its configuration error explicitly.
	defaultPool := b
	defaultPool.session.ResourceDirectory = filepath.Join(b.stateDir, "resources")
	defaultPool.worker.ResourceDirectory = defaultPool.session.ResourceDirectory
	if err := atomicJSON(w.context, defaultPool.worker); err != nil {
		t.Fatal(err)
	}
	if err := atomicJSON(sessionPath, defaultPool.session); err != nil {
		t.Fatal(err)
	}
	if stop, err := StartOperationAttestation(t.Context(), w.context); err != nil || stop != nil {
		t.Fatalf("default pool started a service or blocked provider: %v", err)
	}
	if active, err := defaultPool.hasOperationAttestation(); err == nil || active {
		t.Fatal("default runtime became an MXC operation pool")
	}
	if _, err := os.Stat(defaultPool.session.ResourceDirectory); !os.IsNotExist(err) {
		t.Fatalf("default runtime acquired a guest mailbox: %v", err)
	}
	if err := atomicJSON(w.context, b.worker); err != nil {
		t.Fatal(err)
	}
	other := b.session
	other.PID++
	if err := atomicJSON(sessionPath, other); err != nil {
		t.Fatal(err)
	}
	if stop, err := StartOperationAttestation(t.Context(), w.context); err == nil {
		stop()
		t.Fatal("different host worker PID authorized")
	}
	other = b.session
	other.ProcessIdentity += "0"
	if err := atomicJSON(sessionPath, other); err != nil {
		t.Fatal(err)
	}
	if stop, err := StartOperationAttestation(t.Context(), w.context); err == nil {
		stop()
		t.Fatal("different host worker creation identity authorized")
	}
	if err := atomicJSON(sessionPath, b.session); err != nil {
		t.Fatal(err)
	}
	stop, err := StartOperationAttestation(t.Context(), w.context)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	yes, err := b.hasOperationAttestation()
	if err != nil || !yes {
		t.Fatalf("missing protected descriptor: %v", err)
	}
	altered := b
	altered.worker.ExecutionKey = "different-worker"
	if ok, err := altered.hasOperationAttestation(); err == nil || ok {
		t.Fatal("descriptor accepted for another binding")
	}
	mb := b.challengePath(*b.attestation)
	if err := os.Rename(mb, mb+".redirected"); err == nil {
		t.Fatal("host mailbox could be replaced")
	}
	// Malformed requests are ignored before any authority read or signature.
	f, err := openAttestationMailbox(mb, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt(make([]byte, 33), 0); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * operationAttestationPoll)
	if _, err := os.Stat(b.replyPath(*b.attestation)); !os.IsNotExist(err) {
		t.Fatalf("oversized challenge produced a response: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() { results <- b.attestSession(t.Context()) })
	}
	wg.Wait()
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	var reply operationAttestationReply
	if err := readAttestationJSON(b.replyPath(*b.attestation), &reply); err != nil {
		t.Fatal(err)
	}
	d := *b.attestation
	if !ed25519.Verify(d.Key, d.message(reply.Nonce), reply.Signature) {
		t.Fatal("unverifiable host attestation")
	}
	t.Run("temporary exclusive reply handle", func(t *testing.T) {
		path := b.replyPath(d)
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			t.Fatal(err)
		}
		h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		held := os.NewFile(uintptr(h), path)
		defer held.Close()
		if err := readAttestationJSON(path, &reply); !attestationFileBusy(err) {
			t.Fatalf("exclusive handle did not block the protected read: %v", err)
		}
		if err := atomicJSON(path, reply); !attestationPublishBusy(path, err) {
			t.Fatalf("exclusive handle did not block atomic publication: %v", err)
		}
		if attestationFileBusy(windows.ERROR_ACCESS_DENIED) ||
			attestationPublishBusy(path, &os.PathError{Op: "open", Path: path, Err: windows.ERROR_ACCESS_DENIED}) ||
			attestationPublishBusy(path, &os.LinkError{Op: "rename", New: path + ".other", Err: windows.ERROR_ACCESS_DENIED}) {
			t.Fatal("access denial outside the exact publication rename classified as busy")
		}
		result := make(chan error, 1)
		go func() { result <- b.attestSession(t.Context()) }()
		select {
		case err := <-result:
			t.Fatalf("challenge finished before exclusive reader released the file: %v", err)
		case <-time.After(time.Second):
		}
		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-result; err != nil {
			t.Fatalf("challenge did not recover after the file became accessible: %v", err)
		}
	})
	wrong := append([]byte(nil), reply.Nonce...)
	wrong[0] ^= 1
	if ed25519.Verify(d.Key, d.message(wrong), reply.Signature) {
		t.Fatal("prior response validated for a new nonce")
	}
	d.Key, _, err = ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	altered = b
	altered.attestation = &d
	if err := altered.attestSession(t.Context()); !errors.Is(err, ErrOperationClaimLost) {
		t.Fatalf("unexpected result with wrong key: %v", err)
	}
	// Invalidating the actual logical claim stops fresh signatures while the
	// same operating-system process and mailbox are still present.
	apply(t, w.store, core.Request{Action: "task.release", TaskID: b.worker.Task.ID, ExecutionKey: b.session.ExecutionKey, ExpectedClaim: b.worker.claimOperation(), Reason: "Stopped original attempt"})
	check, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := b.attestSession(check); !errors.Is(err, ErrOperationClaimLost) {
		t.Fatalf("ended claim accepted: %v", err)
	}
	stop()
	if ok, err := b.hasOperationAttestation(); !ok || err != nil {
		t.Fatalf("stopped mode marker lost: %v", err)
	}
	if err := b.attestSession(t.Context()); !errors.Is(err, ErrOperationClaimLost) {
		t.Fatalf("stopped host continued signing: %v", err)
	}
	if _, err := os.Stat(mb); !os.IsNotExist(err) {
		t.Fatalf("closed mailbox remains: %v", err)
	}
}
