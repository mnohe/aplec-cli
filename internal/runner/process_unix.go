//go:build !windows

package runner

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

type processTree struct{ pgid int }

func prepareProcess(cmd *exec.Cmd) (*processTree, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return &processTree{}, nil
}
func (tree *processTree) started(cmd *exec.Cmd) error { tree.pgid = cmd.Process.Pid; return nil }
func (tree *processTree) stop() error {
	if tree == nil || tree.pgid <= 0 {
		return nil
	}
	if err := syscall.Kill(-tree.pgid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
		return err
	}
	// A killed group may retain zombies briefly. Signal delivery prevents further
	// execution before a new worker receives the directory lock.
	time.Sleep(10 * time.Millisecond)
	return nil
}
func cleanupRecovered(s *Session) error {
	current := processIdentity(s.PID)
	if s.ProcessIdentity != "" && current != "" && current != s.ProcessIdentity {
		return nil
	}
	return (&processTree{pgid: s.PID}).stop()
}
func processIdentity(pid int) string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	text := string(data)
	end := strings.LastIndex(text, ")")
	if end < 0 {
		return ""
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) <= 19 {
		return ""
	}
	return fields[19]
}

func hostBootID() string {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
func unknownRecoverySafe(s *Session) error {
	boot := hostBootID()
	if boot != "" && s.BootID != "" && boot != s.BootID {
		return nil
	}
	return fmt.Errorf("launch PID was not persisted; cannot prove process group absence on this host before a reboot")
}
