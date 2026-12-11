package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// Library writers serialize object installation, including private-index tree
// construction. Git ref CAS remains authoritative against non-library writers.
// The OS releases this handle lock on every return and on process death.
func lockPublication(root string) (*os.File, error) {
	return lockPublicationWithin(root, 30*time.Second)
}

func lockPublicationWithin(root string, timeout time.Duration) (*os.File, error) {
	deadline := time.Now().Add(timeout)
	for {
		file, err := migrationLock(filepath.Join(root, ".git", "aplec-publication.lock"))
		if err == nil {
			return file, nil
		}
		if !publicationLockBusy(err) {
			return nil, fmt.Errorf("publication lock: %w", err)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("publication lock timeout: another library publisher still owns the lock: %w", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Empty means an absent ref. Other lookup failures never prove contention.
func authorityRefValue(root string) (string, error) {
	value, err := gitText(context.Background(), root, "rev-parse", "--verify", "--quiet", AuthorityRef)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "", nil
		}
		return "", err
	}
	return value, nil
}

func publicationFailure(root, expected string, cause error) error {
	if current, err := authorityRefValue(root); err == nil && current != expected {
		return fmt.Errorf("%w: authority changed during publication: %v", ErrStale, cause)
	}
	return cause
}
