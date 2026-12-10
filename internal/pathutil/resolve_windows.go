package pathutil

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// Resolve follows both symbolic links and directory junctions through a native
// handle. Recent Go versions classify junctions as irregular reparse points,
// which filepath.EvalSymlinks deliberately leaves unresolved.
func Resolve(path string) (string, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	handle, err := windows.CreateFile(name, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", &os.PathError{Op: "resolve", Path: path, Err: err}
	}
	defer windows.CloseHandle(handle)
	buffer := make([]uint16, 260)
	for {
		n, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], uint32(len(buffer)), 0)
		if err != nil {
			return "", &os.PathError{Op: "resolve", Path: path, Err: err}
		}
		if n >= uint32(len(buffer)) {
			buffer = make([]uint16, n+1)
			continue
		}
		resolved := windows.UTF16ToString(buffer[:n])
		if suffix, ok := strings.CutPrefix(resolved, `\\?\UNC\`); ok {
			return `\\` + suffix, nil
		}
		if suffix, ok := strings.CutPrefix(resolved, `\\?\`); ok {
			return suffix, nil
		}
		return "", fmt.Errorf("unexpected final path %q", resolved)
	}
}
