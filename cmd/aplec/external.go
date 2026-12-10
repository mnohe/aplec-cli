package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/mnohe/aplec/internal/processutil"
)

type externalExitError struct{ code int }

func (e *externalExitError) Error() string { return fmt.Sprintf("external command exited %d", e.code) }
func (e *externalExitError) ExitCode() int { return e.code }

func externalPath(name, dir string) (string, error) {
	filename := "aplec-" + name
	if runtime.GOOS == "windows" {
		filename += ".exe"
	}
	sibling := filepath.Join(dir, filename)
	if info, err := os.Stat(sibling); err == nil && !info.IsDir() {
		return sibling, nil
	}
	path, err := exec.LookPath(filename)
	if err != nil {
		return "", fmt.Errorf("%s is not installed beside aplec or on PATH: %w", filename, err)
	}
	return path, nil
}

func runExternal(name string, args []string, in io.Reader, out, stderr io.Writer) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	return runExternalFrom(name, args, in, out, stderr, filepath.Dir(executable))
}

func runExternalFrom(name string, args []string, in io.Reader, out, stderr io.Writer, dir string) error {
	path, err := externalPath(name, dir)
	if err != nil {
		return err
	}
	command := exec.Command(path, args...)
	processutil.HideWindow(command)
	command.Stdin = in
	command.Stdout = out
	command.Stderr = stderr
	if err = command.Run(); err != nil {
		var status *exec.ExitError
		if errors.As(err, &status) {
			return &externalExitError{status.ExitCode()}
		}
		return err
	}
	return nil
}
