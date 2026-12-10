package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAcceptanceCoordinatorProcess(t *testing.T) {
	path := os.Getenv("APLEC_ACCEPTANCE_COORDINATOR_CONFIG")
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if gate := os.Getenv("APLEC_ACCEPTANCE_COORDINATOR_GATE"); gate != "" {
		if err := os.WriteFile(fmt.Sprintf("%s.%d", gate, os.Getpid()), nil, 0600); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(time.Minute)
		for {
			if _, err := os.Stat(gate); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("coordinator race barrier was not released")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if os.Getenv("APLEC_ACCEPTANCE_COORDINATOR_CRASH") == "1" {
		cfg.SessionStarted = func(context.Context, Session) func(Session) { os.Exit(77); return nil }
	}
	if os.Getenv("APLEC_ACCEPTANCE_CLEANUP_FAILURE") == "1" {
		cfg.stopProcessTree = func(tree *processTree) error {
			if err := tree.stop(); err != nil {
				return err
			}
			return errors.New("acceptance: cleanup accounting remains uncertain")
		}
	}
	if os.Getenv("APLEC_ACCEPTANCE_IMMEDIATE_STOP") == "1" {
		var started atomic.Bool
		cfg.SessionStarted = func(context.Context, Session) func(Session) { started.Store(true); return nil }
		cfg.StopRequested = func() (bool, bool) { return started.Load(), true }
		cfg.ClearQueueOnStop = func() bool { return true }
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if err := Run(ctx, cfg, true); err != nil {
		t.Fatal(err)
	}
}

// TestAcceptanceCompetingCoordinatorProcesses crosses actual OS process and
// store-lock boundaries. Each worker independently checks its published claim.
func TestAcceptanceCompetingCoordinatorProcesses(t *testing.T) {
	path, cfg := workflowFixture(t, false)
	file := filepath.Join(t.TempDir(), "coordinator.json")
	if err := atomicJSON(file, cfg); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	gate := filepath.Join(t.TempDir(), "admit")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestAcceptanceCoordinatorProcess$")
			cmd.Env = environment(map[string]string{"APLEC_ACCEPTANCE_COORDINATOR_CONFIG": file, "APLEC_ACCEPTANCE_COORDINATOR_GATE": gate})
			data, err := cmd.CombinedOutput()
			done <- result{data, err}
		}()
	}
	deadline := time.Now().Add(time.Minute)
	for {
		ready, err := filepath.Glob(gate + ".*")
		if err != nil {
			t.Fatal(err)
		}
		if len(ready) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("both real coordinators did not reach admission barrier")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := os.WriteFile(gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	winners, refused := 0, 0
	for i := 0; i < 2; i++ {
		observed := <-done
		if observed.err == nil {
			winners++
		} else if strings.Contains(string(observed.data), "already has a daemon") {
			refused++
		} else {
			t.Fatalf("coordinator failed outside admission: %v\n%s", observed.err, observed.data)
		}
	}
	if winners != 1 || refused != 1 || len(sessionFiles(t, path)) != 1 || taskState(t, path).Outcome != "done" {
		t.Fatal("concurrent admission did not produce exactly one published attempt and one refusal")
	}
}

func TestAcceptanceCoordinatorCrashAfterLaunchDoesNotDuplicate(t *testing.T) {
	path, cfg := workflowFixture(t, false)
	cfg.Commands[0].Env["APLEC_TEST_MODE"] = "cancel-hold"
	cfg.Commands[0].Env["APLEC_TEST_MARKER"] = filepath.Join(t.TempDir(), "started")
	file := filepath.Join(t.TempDir(), "coordinator.json")
	if err := atomicJSON(file, cfg); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, executable, "-test.run=^TestAcceptanceCoordinatorProcess$")
	command.Env = environment(map[string]string{"APLEC_ACCEPTANCE_COORDINATOR_CONFIG": file, "APLEC_ACCEPTANCE_COORDINATOR_CRASH": "1"})
	output, err := command.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 77 {
		t.Fatalf("did not crash at actual OS-launch boundary: %v\n%s", err, output)
	}
	before := sessionFiles(t, path)
	if len(before) != 1 || before[0].PID == 0 {
		t.Fatal("interrupted launch did not retain its exact process and claim identity")
	}
	runOnce(t, cfg)
	after := sessionFiles(t, path)
	if len(after) != 1 || after[0].Attempt != 1 || after[0].SessionID != before[0].SessionID || taskState(t, path).Outcome != "" {
		t.Fatal("restart invented success or duplicate execution after interrupted launch")
	}
}

func TestAcceptanceInvalidDispatchConfigurationIsInert(t *testing.T) {
	path, cfg := workflowFixture(t, false)
	before := taskState(t, path)
	file := filepath.Join(t.TempDir(), "not-directory")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Command){
		func(command *Command) { command.Executable = filepath.Join(t.TempDir(), "missing-provider") },
		func(command *Command) { command.Directory = filepath.Join(t.TempDir(), "missing-workspace") },
		func(command *Command) { command.Directory = file },
		func(command *Command) { command.Directory = "relative-workspace" },
		func(command *Command) { command.OwnerInstructions = []string{" "} },
		func(command *Command) { command.ContactProbe = &ContactProbe{Executable: ""} },
	} {
		candidate := cfg
		candidate.Commands = append([]Command(nil), cfg.Commands...)
		change(&candidate.Commands[0])
		if err := Run(context.Background(), candidate, true); err == nil {
			t.Fatal("invalid dispatch binding was accepted")
		}
		if after := taskState(t, path); after.Claim != nil || len(after.History) != len(before.History) || len(sessionFiles(t, path)) != 0 {
			t.Fatal("invalid provider/workspace binding acquired execution or changed work")
		}
	}
}
