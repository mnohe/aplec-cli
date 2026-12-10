package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/processutil"
)

func acceptanceBinary(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("APLEC_ACCEPTANCE_BINARY")
	if binary == "" {
		t.Skip("requires an explicitly built APLEC_ACCEPTANCE_BINARY")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

func acceptanceCommand(t *testing.T, directory, body string, succeeds bool, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, acceptanceBinary(t), args...)
	processutil.HideWindow(command)
	command.Dir = directory
	command.Stdin = strings.NewReader(body)
	var output, diagnostics bytes.Buffer
	command.Stdout, command.Stderr = &output, &diagnostics
	err := command.Run()
	if (err == nil) != succeeds {
		t.Fatalf("%v: wanted success=%v; error=%v\nstdout=%s\nstderr=%s", args, succeeds, err, output.String(), diagnostics.String())
	}
	if succeeds {
		return output.String()
	}
	return diagnostics.String()
}

func acceptanceStore(t *testing.T, directory, store, product string) core.Snapshot {
	t.Helper()
	acceptanceCommand(t, directory, "", true, "store", "init", "--store", store, "--product", product)
	return acceptanceSnapshot(t, directory, store)
}

func acceptanceSnapshot(t *testing.T, directory, store string) core.Snapshot {
	t.Helper()
	var snapshot core.Snapshot
	raw := acceptanceCommand(t, directory, "", true, "store", "inspect", "--store", store)
	if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
		t.Fatal(err)
	}
	// Snapshot deliberately omits its transient Git observation from its
	// persistence shape. The public show response adds it separately.
	var observation struct {
		Commit string `json:"authority_commit"`
	}
	if err := json.Unmarshal([]byte(raw), &observation); err != nil {
		t.Fatal(err)
	}
	snapshot.AuthorityCommit = observation.Commit
	return snapshot
}
