package runner

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestMonitoredUnixProviderFailsBeforeLaunch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses nested Job Objects")
	}
	t.Setenv("APLEC_CONTEXT_PATH", "monitor-owned-context")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestWorkerHelper$")
	err = ExecuteContained(context.Background(), cmd)
	if err == nil || !strings.Contains(err.Error(), "nested Unix process-group") || cmd.Process != nil {
		t.Fatalf("unsafe nested process launched: %v", err)
	}
}

type slowOutput struct {
	delay  time.Duration
	buffer bytes.Buffer
}

func (w *slowOutput) String() string              { return w.buffer.String() }
func (w *slowOutput) Write(p []byte) (int, error) { time.Sleep(w.delay); return w.buffer.Write(p) }

func TestContainedOutputHelper(t *testing.T) {
	if os.Getenv("APLEC_OUTPUT_HELPER") != "1" {
		return
	}
	_, _ = os.Stdout.Write([]byte("durable provider output\n"))
	os.Exit(0)
}

func containedOutputCommand(t *testing.T, output *slowOutput) *exec.Cmd {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-test.run=^TestContainedOutputHelper$")
	command.Env = append(os.Environ(), "APLEC_OUTPUT_HELPER=1")
	command.Stdout = output
	return command
}

func TestExecuteContainedAllowsDurableOutputDrain(t *testing.T) {
	t.Setenv("APLEC_CONTEXT_PATH", "")
	output := &slowOutput{delay: 750 * time.Millisecond}
	command := containedOutputCommand(t, output)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ExecuteContained(ctx, command); err != nil {
		t.Fatalf("valid completed process lost its slow output: %v", err)
	}
	if output.String() != "durable provider output\n" {
		t.Fatalf("output not drained: %q", output.String())
	}
}

func TestExecuteContainedHonorsExplicitOutputDrainLimit(t *testing.T) {
	t.Setenv("APLEC_CONTEXT_PATH", "")
	output := &slowOutput{delay: 750 * time.Millisecond}
	command := containedOutputCommand(t, output)
	command.WaitDelay = 50 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ExecuteContained(ctx, command); !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("explicit drain limit not enforced: %v", err)
	}
	if command.WaitDelay != 50*time.Millisecond {
		t.Fatal("caller drain limit overwritten")
	}
}
