//go:build windows

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Exercise the installed executable boundary, including the typed retry result,
// literal child arguments and refusal to launch after its context disappears.
func TestResourceOperationAdapterExecutesAndReportsContention(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	binary := filepath.Join(t.TempDir(), "aplec-resource-operation.exe")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "../../cmd/aplec-resource-operation")
	build.WaitDelay = 5 * time.Second
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build resource adapter: %v: %s", err, output)
	}
	pool := t.TempDir()
	worker := newOperationWorker(t, pool)
	snapshot, err := worker.store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{ResourceDirectory: pool}
	if err := ensureResourceAuthority(cfg, worker.worker.Store, snapshot, operationTestResource); err != nil {
		t.Fatal(err)
	}
	lock, _, err := acquireResourceSlot(cfg, nil, operationTestResource, 1)
	if err != nil || lock == nil {
		t.Fatalf("hold resource capacity: %v", err)
	}
	defer lock.Close()
	marker := filepath.Join(t.TempDir(), "child")
	literal := []string{"--help", "a b", "--", "--resource"}
	argv := append([]string{"--context", worker.context, "--resource", operationTestResource, "--"}, operationHelperArgs(t, append([]string{"once", marker}, literal...)...)...)
	invoke := func() ([]byte, error) {
		t.Helper()
		command := exec.CommandContext(ctx, binary, argv...)
		command.WaitDelay = 5 * time.Second
		return command.CombinedOutput()
	}
	output, err := invoke()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 75 {
		t.Fatalf("busy adapter result: %v: %s", err, output)
	}
	var result struct {
		OK       bool `json:"ok"`
		WaitGate struct {
			Kind      string `json:"kind"`
			Value     string `json:"value"`
			Operation bool   `json:"operation"`
		} `json:"wait_gate"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("decode busy adapter result: %v: %s", err, output)
	}
	if result.OK || result.WaitGate.Kind != "resource" || result.WaitGate.Value != operationTestResource || !result.WaitGate.Operation {
		t.Fatalf("unexpected operation wait: %s", output)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("adapter started child while capacity was held")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if output, err := invoke(); err != nil {
		t.Fatalf("execute adapter: %v: %s", err, output)
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	if !sameOperationPath(lines[0], worker.worker.Directory) || !slices.Equal(lines[1:], literal) {
		t.Fatalf("adapter changed workdir or child arguments: %q", raw)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(worker.context); err != nil {
		t.Fatal(err)
	}
	output, err = invoke()
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("missing context adapter result: %v: %s", err, output)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("adapter started child without its retained context")
	}
}
