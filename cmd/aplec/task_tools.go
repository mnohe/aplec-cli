package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"github.com/mnohe/aplec/internal/tasktools"
)

func taskToolCommand(words []string, opts options, in io.Reader, out io.Writer) error {
	if len(words) != 2 || words[0] != "run" || opts.get("config") == "" || opts.get("task") == "" {
		return fmt.Errorf("tool run NAME requires --config FILE --store STORE --task TASK [--source WORKTREE]")
	}
	snapshot, err := core.ReadSnapshot(opts.get("store"))
	if err != nil {
		return err
	}
	task, ok := snapshot.Tasks[snapshot.ResolveTaskID(opts.get("task"))]
	if !ok {
		return fmt.Errorf("unknown task")
	}
	if err := validateExternalToolConfig(opts.get("config"), opts.get("store")); err != nil {
		return err
	}
	var config tasktools.Config
	if err := readJSON(opts.get("config"), in, &config); err != nil {
		return err
	}
	var selected *tasktools.Spec
	for i := range config.Tools {
		if config.Tools[i].Name == words[1] {
			if selected != nil {
				return fmt.Errorf("duplicate tool name %q", words[1])
			}
			selected = &config.Tools[i]
		}
	}
	if selected == nil {
		return fmt.Errorf("tool %q is not configured", words[1])
	}
	directory := opts.get("source")
	if directory == "" {
		directory = task.Worktree
	}
	if directory == "" {
		return fmt.Errorf("select the product worktree with --source or task metadata")
	}
	directory, err = filepath.Abs(directory)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	observed := tasktools.Observation{StoreID: snapshot.StoreID, Commit: snapshot.AuthorityCommit, Revision: snapshot.Revision, Task: task, Directory: directory}
	result, runErr := tasktools.Run(ctx, *selected, observed, opts.get("store")+".runtime/tool-runs", runner.RunLocalCommand)
	if result.Receipt == "" {
		_ = encode(out, result)
		return runErr
	}
	request, err := tasktools.Mutation(result, opts.get("actor"), newID())
	if err != nil {
		_ = encode(out, result)
		return err
	}
	current, err := core.ReadSnapshot(opts.get("store"))
	if err != nil || current.StoreID != snapshot.StoreID {
		_ = encode(out, result)
		return fmt.Errorf("selected datastore identity changed during tool execution: %v", err)
	}
	store, err := core.Open(opts.get("store"))
	if err != nil {
		_ = encode(out, result)
		return err
	}
	defer store.Close()
	if _, err := store.Apply(request); err != nil {
		_ = encode(out, result)
		return fmt.Errorf("tool effect retained in %s, but task state was not advanced: %w", result.Receipt, err)
	}
	if err := encode(out, result); err != nil {
		return err
	}
	return runErr
}
