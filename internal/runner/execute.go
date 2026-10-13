package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"
)

// ExecuteContained runs a configured command with the same process-tree controls
// as monitor workers. It also applies to standalone provider adapters.
func ExecuteContained(ctx context.Context, cmd *exec.Cmd) error {
	if runtime.GOOS != "windows" && os.Getenv("APLEC_CONTEXT_PATH") != "" {
		return fmt.Errorf("monitored built-in provider adapters require Windows Job Objects; nested Unix process-group ownership is not yet supported")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = 250 * time.Millisecond
	}
	tree, err := prepareProcess(cmd)
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		_ = tree.stop()
		return err
	}
	if err = tree.started(cmd); err != nil {
		_ = cmd.Process.Kill()
		_ = tree.stop()
		_ = cmd.Wait()
		return fmt.Errorf("process containment: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = tree.stop()
		_ = cmd.Process.Kill()
		<-done
		err = ctx.Err()
	}
	cleanup := tree.stop()
	if cleanup != nil {
		return fmt.Errorf("process tree cleanup: %w", cleanup)
	}
	return err
}
