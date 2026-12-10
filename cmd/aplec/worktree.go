package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/mnohe/aplec/internal/worktree"
)

func worktreeCommand(words []string, opts options, out io.Writer) error {
	if len(words) != 1 || opts.get("source") == "" {
		return fmt.Errorf("worktree list|create|diff|remove requires --source REPOSITORY; create/remove also require --output DIRECTORY")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	switch words[0] {
	case "list":
		entries, err := worktree.List(ctx, opts.get("source"))
		if err != nil {
			return err
		}
		return encode(out, entries)
	case "create":
		if opts.get("output") == "" {
			return fmt.Errorf("create requires --output DIRECTORY")
		}
		entry, err := worktree.Create(ctx, opts.get("source"), opts.get("output"), opts.get("branch"), opts.get("base"))
		if err != nil {
			return err
		}
		return encode(out, entry)
	case "diff":
		diff, err := worktree.Diff(ctx, opts.get("source"), opts.get("base"))
		if err != nil {
			return err
		}
		if opts.get("format") == "json" {
			return encode(out, map[string]string{"diff": diff})
		}
		_, err = io.WriteString(out, diff)
		return err
	case "remove":
		if opts.get("output") == "" {
			return fmt.Errorf("remove requires --output DIRECTORY")
		}
		if err := worktree.Remove(ctx, opts.get("source"), opts.get("output")); err != nil {
			return err
		}
		return encode(out, map[string]string{"removed": opts.get("output")})
	}
	return fmt.Errorf("unknown worktree operation %q", words[0])
}
