package runner

import (
	"context"
	"fmt"
	"os/exec"
	"time"
)

// RunLocalCommand runs a configured one-shot tool in the same process-tree
// containment used by workers. It waits for the entire tree to stop before
// returning, including descendants left behind by a successful parent.
func RunLocalCommand(ctx context.Context, command *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tree, err := prepareProcess(command)
	if err != nil {
		return err
	}
	defer func() {
		// Unknown containment is retained, not reported as a successful cleanup.
		for tree.stop() != nil {
			time.Sleep(time.Second)
		}
	}()
	command.WaitDelay = 5 * time.Second
	if err := command.Start(); err != nil {
		return err
	}
	if err := tree.started(command); err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		return fmt.Errorf("tool containment: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		for tree.stop() != nil {
			time.Sleep(time.Second)
		}
		<-done
		return ctx.Err()
	}
}
