package runner

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

type operationResidency struct {
	ID              string `json:"id"`
	Machine         string `json:"machine"`
	PID             int    `json:"pid"`
	ProcessIdentity string `json:"process_identity"`
	Domain          string `json:"domain,omitempty"`
	StoreID         string `json:"store_id,omitempty"`
	TaskID          string `json:"task_id,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
	ClaimOperation  string `json:"claim_operation_id,omitempty"`
	Resource        string `json:"resource,omitempty"`
	AcquiredAt      string `json:"acquired_at,omitempty"`
}

const (
	directOperationDomain  = "direct"
	sandboxOperationDomain = "sandbox"
)

func operationGuardPath(slotPath string) string { return slotPath + ".operation.json" }

// operationSlotReady is called under the physical slot lock, or under the
// operation mutex while the monitor itself holds that slot. Only the original
// wrapper has the job handle that can prove the contained tree stopped.
func operationSlotReady(slotPath string) (bool, error) {
	if _, err := os.Lstat(reservationPath(slotPath)); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, fmt.Errorf("inspect reservation custody: %w", err)
	}
	path := operationGuardPath(slotPath)
	var guard operationResidency
	if err := readOperationJSON(path, &guard); os.IsNotExist(err) {
		return true, nil
	} else if err != nil {
		return false, fmt.Errorf("read operation residency for %s: %w", slotPath, err)
	}
	if !operationHash(guard.ID, 16) || !operationHash(guard.Machine, 32) || guard.PID <= 0 || guard.ProcessIdentity == "" {
		return false, fmt.Errorf("invalid operation residency for %s", slotPath)
	}
	if guard.Domain != "" && guard.Domain != directOperationDomain && guard.Domain != sandboxOperationDomain {
		return false, fmt.Errorf("unknown operation residency domain for %s", slotPath)
	}
	// A named job lookup can miss a live job in another Windows sandbox
	// namespace, even on the same machine. Surviving legacy and new guards
	// quarantine their slots for other wrappers and for capacity changes.
	return false, nil
}

func operationHash(value string, length int) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == length && strings.ToLower(value) == value
}

func removeOperationGuard(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stopped operation residency: %w", err)
	}
	return nil
}

func (b operationBinding) execute(ctx context.Context, cmd *exec.Cmd, resource, slotPath string, catalog bool, acquiredAt string, stderr io.Writer) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	ready, err := operationSlotReady(slotPath)
	if err != nil {
		return err
	}
	if !ready {
		return &ResourceRetryError{Resource: resource, Reason: "the previous operation still owns the slot or is quarantined", Operation: catalog}
	}
	machine, err := operationMachineID()
	if err != nil {
		return err
	}
	pid := os.Getpid()
	guard := operationResidency{
		ID: id(), Machine: machine, PID: pid, ProcessIdentity: processIdentity(pid), Domain: directOperationDomain,
		StoreID: b.worker.StoreID, TaskID: b.worker.Task.ID, SessionID: b.worker.SessionID, ClaimOperation: b.worker.claimOperation(), Resource: resource,
		AcquiredAt: acquiredAt,
	}
	if b.attested {
		guard.Domain = sandboxOperationDomain
	}
	if guard.ProcessIdentity == "" {
		return fmt.Errorf("cannot identify the operation wrapper process")
	}
	tree, err := prepareOperationJob(cmd, guard.ID)
	if err != nil {
		return err
	}
	registered := false
	var watchCancel context.CancelFunc
	var watchDone <-chan struct{}
	guardPath := operationGuardPath(slotPath)
	defer func() {
		if watchCancel != nil {
			watchCancel()
		}
		stopOperationTree(tree, stderr)
		if watchDone != nil {
			<-watchDone
		}
		if registered {
			result = errors.Join(result, removeOperationGuard(guardPath))
		}
	}()
	if err := atomicJSON(guardPath, guard); err != nil {
		return fmt.Errorf("persist operation residency: %w", err)
	}
	registered = true
	if err := ctx.Err(); err != nil {
		return err
	}
	// Close path redirection before starting the suspended command.
	if err := operationPhysicalPath(cmd.Dir); err != nil {
		return fmt.Errorf("worker directory: %w", err)
	}
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := tree.started(cmd); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("operation process containment: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	watch, cancel := context.WithCancel(ctx)
	claims := make(chan error, 1)
	finished := make(chan struct{})
	watchCancel, watchDone = cancel, finished
	go func() {
		defer close(finished)
		b.watchClaim(watch, claims)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		err = ctx.Err()
	case err = <-claims:
	}
	stopOperationTree(tree, stderr)
	<-done
	return err
}

func (b operationBinding) watchClaim(ctx context.Context, claims chan<- error) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, _, err := b.current(ctx); err != nil {
				claims <- err
				return
			}
		}
	}
}

// The lease owner stays alive through an uncertain stop. An abrupt wrapper
// exit leaves the residency record in quarantine.
func stopOperationTree(tree *processTree, stderr io.Writer) {
	for warned := false; ; warned = true {
		err := tree.stop()
		if err == nil {
			return
		}
		if !warned && stderr != nil {
			fmt.Fprintf(stderr, "resource lease retained while containment cleanup is uncertain: %v\n", err)
		}
		time.Sleep(time.Second)
	}
}
