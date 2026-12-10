//go:build !windows

package processutil

import "os/exec"

// HideWindow has no effect on platforms without Windows console windows.
func HideWindow(command *exec.Cmd) {}
