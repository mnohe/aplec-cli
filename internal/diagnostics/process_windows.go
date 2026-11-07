//go:build windows

package diagnostics

import (
	"fmt"
	"golang.org/x/sys/windows"
)

func observeProcess(pid int, savedIdentity, bootID string) string {
	if pid <= 0 {
		return "unknown"
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err == windows.ERROR_INVALID_PARAMETER {
		return "dead"
	}
	if err != nil {
		return "unknown"
	}
	defer windows.CloseHandle(h)
	var exitCode uint32
	if windows.GetExitCodeProcess(h, &exitCode) != nil {
		return "unknown"
	}
	if exitCode != 259 {
		return "dead"
	} // STILL_ACTIVE
	var creation, exit, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &creation, &exit, &kernel, &user) != nil || savedIdentity == "" {
		return "unknown"
	}
	current := fmt.Sprintf("%d:%d", creation.HighDateTime, creation.LowDateTime)
	if current != savedIdentity {
		return "dead"
	}
	return "alive"
}
