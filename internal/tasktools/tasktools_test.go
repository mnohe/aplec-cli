package tasktools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
)

func TestTaskToolProcess(t *testing.T) {
	if len(os.Args) < 3 {
		return
	}
	separator := -1
	for i, arg := range os.Args {
		if arg == "--task-tool-helper" {
			separator = i
			break
		}
	}
	if separator < 0 {
		return
	}
	args := os.Args[separator+1:]
	switch args[0] {
	case "mutate":
		_ = os.WriteFile("source.txt", []byte("changed"), 0600)
	case "fail":
		os.Exit(7)
	case "sleep":
		time.Sleep(30 * time.Second)
	default:
		cwd, _ := os.Getwd()
		data, _ := json.Marshal([]any{cwd, args})
		fmt.Println(string(data))
	}
	os.Exit(0)
}

func TestToolAdaptersBindArtifactReadinessAndRetainFailure(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	repo := filepath.Join(root, "product")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "Synthetic test"}, {"config", "user.email", "test@example.invalid"}} {
		if _, err := git(ctx, repo, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "source.txt"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := git(ctx, repo, "add", "source.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := git(ctx, repo, "commit", "-qm", "Initial fixture"); err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := func(mode string, args ...string) Command {
		return Command{Executable: program, Args: append([]string{"-test.run=^TestTaskToolProcess$", "--", "--task-tool-helper", mode}, args...)}
	}
	observation := Observation{StoreID: "synthetic", Commit: "observed-authority", Revision: 3, Directory: repo, Task: core.Task{ID: "DEMO-000001"}}
	evidence := filepath.Join(root, "evidence")
	ready := command("readiness")
	spec := Spec{Name: "test preparation", Kind: "prepare", Command: command("prepare", "a b", "{task}", "{worktree}"), Readiness: &ready}
	result, err := Run(ctx, spec, observation, evidence, runner.RunLocalCommand)
	if err != nil || result.Status != "passed" {
		t.Fatalf("prepare: %+v, %v", result, err)
	}
	data, err := os.ReadFile(result.Log)
	if err != nil || !strings.Contains(string(data), "readiness") || !strings.Contains(string(data), "a b") || !strings.Contains(string(data), "DEMO-000001") {
		t.Fatalf("tool argv/readiness log: %s, %v", data, err)
	}
	if _, err := os.Stat(result.Receipt); err != nil {
		t.Fatal(err)
	}
	literal := spec
	literal.Command = command("inspect", "user wrote {task} and {{model}} literally")
	result, err = RunLiteral(ctx, literal, observation, evidence, runner.RunLocalCommand)
	if err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(result.Log)
	if err != nil || !strings.Contains(string(data), "user wrote {task} and {{model}} literally") {
		t.Fatalf("expanded command text was interpreted again: %s, %v", data, err)
	}
	for _, mode := range []string{"fail", "sleep", "mutate"} {
		spec := Spec{Name: mode, Kind: "check", Command: command(mode), TimeoutSeconds: 1}
		result, err := Run(ctx, spec, observation, evidence, runner.RunLocalCommand)
		if err == nil || result.Status != "failed" {
			t.Fatalf("%s fabricated success: %+v, %v", mode, result, err)
		}
		data, readErr := os.ReadFile(result.Receipt)
		if readErr != nil || !strings.Contains(string(data), `"status": "failed"`) {
			t.Fatalf("failure receipt missing: %s, %v", data, readErr)
		}
	}
}
