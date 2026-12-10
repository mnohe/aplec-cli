package planner

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

func existingPath(path string) (string, error) {
	// Resolve through the directory handle. Windows can allow access to the
	// directory while refusing enumeration above it in another user profile.
	dir, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	name := make([]uint16, 260)
	for {
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(dir.Fd()), &name[0], uint32(len(name)), 0)
		if err != nil {
			return "", err
		}
		if n >= uint32(len(name)) {
			name = make([]uint16, n+1)
			continue
		}
		resolved := windows.UTF16ToString(name[:n])
		if suffix, ok := strings.CutPrefix(resolved, `\\?\UNC\`); ok {
			return `\\` + suffix, nil
		}
		if suffix, ok := strings.CutPrefix(resolved, `\\?\`); ok {
			return suffix, nil
		}
		return "", fmt.Errorf("unexpected final path %q", resolved)
	}
}
