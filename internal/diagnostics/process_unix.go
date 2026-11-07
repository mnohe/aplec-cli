//go:build !windows

package diagnostics

import (
	"fmt"
	"os"
	"runtime"
	"strings"
)

func observeProcess(pid int, savedIdentity, bootID string) string {
	if pid <= 0 || runtime.GOOS != "linux" {
		return "unknown"
	}
	if bootID != "" {
		data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		if err == nil && strings.TrimSpace(string(data)) != bootID {
			return "dead"
		}
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if os.IsNotExist(err) {
		return "dead"
	}
	if err != nil {
		return "unknown"
	}
	text := string(data)
	end := strings.LastIndex(text, ")")
	if end < 0 {
		return "unknown"
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) <= 19 {
		return "unknown"
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return "dead"
	}
	if savedIdentity == "" {
		return "unknown"
	}
	if fields[19] != savedIdentity {
		return "dead"
	}
	return "alive"
}
