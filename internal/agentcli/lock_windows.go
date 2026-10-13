//go:build windows

package agentcli

import (
	"fmt"
	"os"
	"syscall"
)

func sessionLock(path string) (*os.File, error) {
	p, e := syscall.UTF16PtrFromString(path)
	if e != nil {
		return nil, e
	}
	h, e := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if e != nil {
		return nil, fmt.Errorf("worker session locked: %w", e)
	}
	return os.NewFile(uintptr(h), path), nil
}
