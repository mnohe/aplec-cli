//go:build windows

package core

import (
	"fmt"
	"os"
	"syscall"
)

func migrationLock(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, fmt.Errorf("resource locked or unavailable %s: %w", path, err)
	}
	return os.NewFile(uintptr(h), path), nil
}

func migrationProcessAlive(pid int, identity string) bool {
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(0x1000, false, uint32(pid))
	if err != nil {
		return err != syscall.Errno(87)
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if syscall.GetExitCodeProcess(h, &code) != nil {
		return true
	}
	if code != 259 {
		return false
	}
	if identity != "" {
		var creation, exit, kernel, user syscall.Filetime
		if syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user) == nil {
			current := fmt.Sprintf("%d:%d", creation.HighDateTime, creation.LowDateTime)
			if current != identity {
				return false
			}
		}
	}
	return true
}
