//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

func detachDaemon(command *exec.Cmd) { command.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func daemonMetadataBusy(error) bool { return false }
