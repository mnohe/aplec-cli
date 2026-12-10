//go:build windows

package runner

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

type operationAttestationDescriptor struct {
	Version         int    `json:"version"`
	PoolUnavailable bool   `json:"external_pool_unavailable,omitempty"`
	Epoch           string `json:"epoch"`
	Binding         string `json:"binding"`
	Key             []byte `json:"key"`
}

type operationAttestationReply struct {
	Nonce     []byte `json:"nonce"`
	Signature []byte `json:"signature"`
}

const operationAttestationWait = 5 * time.Second
const operationAttestationPoll = 40 * time.Millisecond

func (b operationBinding) descriptorPath() string {
	claim := sha256.Sum256([]byte(b.worker.claimOperation()))
	return filepath.Join(b.stateDir, fmt.Sprintf("%s.%x.attestation.json", b.worker.SessionID, claim))
}

// Include the complete dispatched context and stable fields of the running
// session. Status and live claim checks are repeated for each new challenge.
func (b operationBinding) attestationDigest() (string, error) {
	record := struct {
		Context                  WorkerContext
		PID, Attempt             int
		Birth, ContextPath, Pool string
		ClaimRevision            int64
	}{b.worker, b.session.PID, b.session.Attempt, b.session.ProcessIdentity, b.session.ContextPath, b.session.ResourceDirectory, b.session.ClaimRevision}
	raw, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func (b operationBinding) challengePath(d operationAttestationDescriptor) string {
	return filepath.Join(b.session.ResourceDirectory, "aplec-attestation-"+d.Epoch+".request")
}

func (b operationBinding) replyPath(d operationAttestationDescriptor) string {
	return filepath.Join(b.stateDir, "aplec-attestation-"+d.Epoch+".reply.json")
}

func (b *operationBinding) hasOperationAttestation() (bool, error) {
	path := b.descriptorPath()
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if err := operationPhysicalPath(path); err != nil {
		return false, err
	}
	var d operationAttestationDescriptor
	if err := readAttestationJSON(path, &d); err != nil {
		return false, err
	}
	expected, err := b.attestationDigest()
	if err != nil {
		return false, err
	}
	if b.session.OperationProtocol != resourceOperationProtocol || b.worker.OperationProtocol != resourceOperationProtocol || d.Version != 1 || d.Binding != expected {
		return false, fmt.Errorf("%w: host attestation descriptor differs from the original running attempt", ErrOperationClaimLost)
	}
	if d.PoolUnavailable {
		return false, fmt.Errorf("MXC resource operations require a configured external private resource directory and a protected coordination store and runtime")
	}
	if !operationHash(d.Epoch, 16) || len(d.Key) != ed25519.PublicKeySize {
		return false, fmt.Errorf("%w: invalid host operation attestation key or epoch", ErrOperationClaimLost)
	}
	b.attestation = &d
	return true, nil
}

// The signed fields have fixed lengths. Domain separation also prevents a key
// or challenge from being reused for another type of statement.
func (d operationAttestationDescriptor) message(nonce []byte) []byte {
	return append([]byte("aplec-operation-liveness-v1\x00"+d.Epoch+d.Binding), nonce...)
}

func readAttestationJSON(path string, value any) error {
	const limit = 2048
	file, err := openAttestationRead(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return fmt.Errorf("invalid operation attestation file")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return fmt.Errorf("oversized operation attestation")
	}
	return json.Unmarshal(data, value)
}

// Keep the opened version readable while the publisher replaces its name.
func openAttestationRead(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

func attestationFileBusy(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

func attestationPublishBusy(path string, err error) bool {
	if attestationFileBusy(err) {
		return true
	}
	// MoveFileEx can also report access denied while a reader has the old
	// destination open. Only retry this exact rename, with the same access.
	var link *os.LinkError
	return errors.As(err, &link) && link.Op == "rename" && link.New == path && errors.Is(link.Err, windows.ERROR_ACCESS_DENIED)
}

// StartOperationAttestation serves only the host worker's own running claim.
// Without a separate private pool, it marks operations unavailable and returns
// a nil stop function so the provider can continue ordinary work.
// The request file contains a 32-byte nonce. All paths, identities and the
// authoritative store are selected on the host before the provider starts.
func StartOperationAttestation(ctx context.Context, contextPath string) (func(), error) {
	b, err := readOperationBinding(ctx, contextPath)
	if err != nil {
		return nil, err
	}
	if b.session.PID != os.Getpid() || b.session.OperationProtocol != resourceOperationProtocol || b.worker.OperationProtocol != resourceOperationProtocol || !sameOperationPath(b.worker.ResourceDirectory, b.session.ResourceDirectory) {
		return nil, fmt.Errorf("operation attestation requires the original host worker and current operation protocol")
	}
	if _, _, err := b.current(ctx); err != nil {
		return nil, err
	}
	binding, err := b.attestationDigest()
	if err != nil {
		return nil, err
	}
	for _, writable := range []string{b.worker.Directory, b.session.ResourceDirectory} {
		for _, protected := range []string{b.worker.Store, b.stateDir} {
			if operationPathWithin(writable, protected) || operationPathWithin(protected, writable) {
				return nil, atomicJSON(b.descriptorPath(), operationAttestationDescriptor{Version: 1, Binding: binding, PoolUnavailable: true})
			}
		}
	}
	if err := os.MkdirAll(b.session.ResourceDirectory, 0700); err != nil {
		return nil, err
	}
	if err := operationPhysicalPath(b.session.ResourceDirectory); err != nil {
		return nil, err
	}
	key, secret, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	d := operationAttestationDescriptor{Version: 1, Epoch: id(), Binding: binding, Key: key}
	mailbox, err := openAttestationMailbox(b.challengePath(d), true)
	if err != nil {
		return nil, fmt.Errorf("create fixed operation liveness mailbox: %w", err)
	}
	if err := atomicJSON(b.descriptorPath(), d); err != nil {
		mailbox.Close()
		return nil, err
	}
	service, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer mailbox.Close()
		defer os.Remove(b.replyPath(d))
		tick := time.NewTicker(operationAttestationPoll)
		defer tick.Stop()
		var previous []byte
		var publishUntil time.Time
		// Read one fixed handle and one bounded message per poll. A malformed
		// or overwritten challenge cannot redirect a read, write or command.
		for {
			select {
			case <-service.Done():
				return
			case <-tick.C:
			}
			var data [33]byte
			n, err := mailbox.ReadAt(data[:], 0)
			if n != 32 || !errors.Is(err, io.EOF) {
				continue
			}
			if !bytes.Equal(data[:n], previous) {
				previous = bytes.Clone(data[:n])
				publishUntil = time.Now().Add(operationAttestationWait)
			}
			if !time.Now().Before(publishUntil) {
				continue
			}
			live, err := readOperationBinding(service, contextPath)
			if err != nil {
				return
			}
			digest, err := live.attestationDigest()
			if err != nil || digest != binding || live.session.PID != os.Getpid() {
				return
			}
			if _, _, err := live.current(service); err != nil {
				return
			}
			if service.Err() != nil {
				return
			}
			if !time.Now().Before(publishUntil) {
				continue
			}
			reply := operationAttestationReply{Nonce: previous, Signature: ed25519.Sign(secret, d.message(previous))}
			if err := atomicJSON(b.replyPath(d), reply); err != nil {
				if attestationPublishBusy(b.replyPath(d), err) {
					continue // Recheck the nonce, host identity and live claim on the next poll.
				}
				return
			}
			publishUntil = time.Time{}
		}
	}()
	return func() { cancel(); <-done }, nil
}

// A retained host handle prevents deletion or replacement while the service
// is live. Windows removes that exact file on final close, including crashes.
func openAttestationMailbox(path string, host bool) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	access, share, create, flags := uint32(windows.GENERIC_WRITE), uint32(windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE), uint32(windows.OPEN_EXISTING), uint32(windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if host {
		access = windows.GENERIC_READ | windows.DELETE
		share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
		create = windows.CREATE_NEW
		flags |= windows.FILE_FLAG_DELETE_ON_CLOSE
	}
	h, err := windows.CreateFile(name, access, share, nil, create, flags, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), path)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("operation liveness mailbox must be a regular file")
	}
	return f, nil
}

func (b operationBinding) attestSession(ctx context.Context) error {
	d := b.attestation
	if d == nil {
		return fmt.Errorf("%w: missing protected host attestation", ErrOperationClaimLost)
	}
	wait, cancel := context.WithTimeout(ctx, operationAttestationWait)
	defer cancel()
	mailbox, err := openAttestationMailbox(b.challengePath(*d), false)
	if err != nil {
		return fmt.Errorf("%w: open operation liveness mailbox: %w", ErrOperationClaimLost, err)
	}
	defer mailbox.Close()
	tick := time.NewTicker(operationAttestationPoll)
	defer tick.Stop()
	next := func() error {
		select {
		case <-wait.Done():
			return fmt.Errorf("%w: host worker attestation: %w", ErrOperationClaimLost, wait.Err())
		case <-tick.C:
			return nil
		}
	}
	// Serialize simultaneous wrappers without creating additional guest files.
	// The range is outside the request bytes the host reads.
	lock := windows.Overlapped{Offset: 64}
	for {
		err = windows.LockFileEx(windows.Handle(mailbox.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &lock)
		if err == nil {
			break
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return fmt.Errorf("%w: serialize operation challenge: %w", ErrOperationClaimLost, err)
		}
		if err := next(); err != nil {
			return err
		}
	}
	defer windows.UnlockFileEx(windows.Handle(mailbox.Fd()), 0, 1, 0, &lock)
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	if _, err := mailbox.WriteAt(nonce[:], 0); err != nil {
		return fmt.Errorf("%w: write operation challenge: %w", ErrOperationClaimLost, err)
	}
	if err := mailbox.Truncate(int64(len(nonce))); err != nil {
		return fmt.Errorf("%w: set exact operation challenge size: %w", ErrOperationClaimLost, err)
	}
	for {
		if err := next(); err != nil {
			return err
		}
		var reply operationAttestationReply
		err := readAttestationJSON(b.replyPath(*d), &reply)
		if os.IsNotExist(err) || attestationFileBusy(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%w: read host attestation: %w", ErrOperationClaimLost, err)
		}
		if len(reply.Nonce) != len(nonce) || len(reply.Signature) != ed25519.SignatureSize {
			return fmt.Errorf("%w: malformed host attestation", ErrOperationClaimLost)
		}
		if !bytes.Equal(nonce[:], reply.Nonce) {
			continue
		}
		if !ed25519.Verify(d.Key, d.message(nonce[:]), reply.Signature) {
			return fmt.Errorf("%w: invalid host worker signature", ErrOperationClaimLost)
		}
		if err := wait.Err(); err != nil {
			return err
		}
		return nil
	}
}
