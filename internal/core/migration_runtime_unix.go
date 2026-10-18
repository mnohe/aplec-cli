//go:build !windows

package core

import (
	"fmt"
	"os"
	"strings"
	"syscall"
)

func migrationLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("resource locked %s: %w", path, err)
	}
	return f, nil
}

func migrationProcessAlive(pid int, identity string) bool {
	if pid <= 0 {
		return false
	}
	if syscall.Kill(pid, 0) == syscall.ESRCH {
		return false
	}
	if identity != "" {
		if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
			text := string(data)
			end := strings.LastIndex(text, ")")
			if end >= 0 {
				fields := strings.Fields(text[end+1:])
				if len(fields) > 19 && fields[19] != identity {
					return false
				}
			}
		}
	}
	return true
}
