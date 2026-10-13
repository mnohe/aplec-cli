package runner

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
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
