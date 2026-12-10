//go:build windows

package runner

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// The lease owner opens the slot without sharing. Open an existing regular
// file for inspection with all sharing enabled; never create or lock it.
func observeSlotLock(path string) (bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("nonregular slot")
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if lockContended(err) {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return false, windows.CloseHandle(h)
}
