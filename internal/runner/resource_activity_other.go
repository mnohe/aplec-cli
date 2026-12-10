//go:build !windows

package runner

import (
	"fmt"
	"os"
)

// flock owners cannot be identified portably without taking a competing
// lock. Preserve unknown occupancy on systems without a read-only inspector.
func observeSlotLock(path string) (bool, error) {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("read-only physical lock inspection is unavailable")
}
