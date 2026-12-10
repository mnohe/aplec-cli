//go:build windows

package processutil

import (
	"os/exec"
	"syscall"
)

// HideWindow hides a background command's console without detaching it from
// console inheritance or replacing its existing process attributes.
func HideWindow(command *exec.Cmd) {
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.HideWindow = true
}
