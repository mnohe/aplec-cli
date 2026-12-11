package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"golang.org/x/term"

	"github.com/mnohe/aplec/internal/agentcli"
	"github.com/mnohe/aplec/internal/console"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/storepaths"
)

func workCommand(words []string, opts options, in io.Reader, out io.Writer) error {
	if len(words) != 0 || opts.get("context") == "" {
		return errors.New("work requires --context FILE; use --config FILE for operation overrides")
	}
	var cfg agentcli.Config
	if opts.get("config") != "" {
		if err := readJSON(opts.get("config"), in, &cfg); err != nil {
			return err
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	return agentcli.Run(ctx, cfg, opts.get("context"), out)
}

func board(opts options, out io.Writer) error {
	if opts.get("format") == "" && opts.get("watch") != "true" && len(opts["tui"]) == 0 {
		if terminal, ok := out.(*os.File); ok {
			if term.IsTerminal(int(terminal.Fd())) {
				opts["tui"] = []string{"true"}
			}
		}
	}
	if opts.get("config") != "" && opts.get("tui") != "true" {
		return errors.New("board --config requires --tui")
	}
	if opts.get("settings") != "" && opts.get("tui") != "true" {
		return errors.New("--settings requires --tui")
	}
	filters := console.Filters{Projects: opts["project"], States: opts["state"]}
	if err := filters.Validate(); err != nil {
		return err
	}
	sources := func() ([]string, error) { return storepaths.Resolve(opts["store"]) }
	paths, err := sources()
	if err != nil {
		return err
	}
	format := opts.get("format")
	if opts.get("tui") == "true" && (opts.get("watch") == "true" || len(opts["format"]) > 0) {
		return errors.New("--tui cannot be combined with --watch or --format")
	}
	if format != "" && format != "text" && format != "json" {
		return errors.New("board format must be text or json")
	}
	if opts.get("watch") == "true" || opts.get("tui") == "true" {
		if format == "json" {
			return errors.New("watch emits a terminal view; use separate JSON snapshots for automation")
		}
		interval := time.Second
		if v := opts.get("interval"); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d <= 0 {
				return errors.New("interval must be a positive duration")
			}
			interval = d
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		// The board and the watch view own the screen: a lock-wait report written
		// to the terminal would corrupt it. Their reads stay bounded by the lock
		// timeout, which fails visibly.
		core.SetLockWaitReporter(nil)
		if opts.get("tui") == "true" {
			tools, err := console.LoadBoardTools(opts.get("config"), paths)
			if err != nil {
				return err
			}
			settings := opts.get("settings")
			if settings == "" {
				dir, err := os.UserConfigDir()
				if err != nil {
					return err
				}
				settings = filepath.Join(dir, "aplec", "board.yaml")
			}
			return console.RunBoardSourcesWithTools(ctx, sources, interval, filters, settings, tools)
		}
		return console.WatchSources(ctx, sources, interval, out, filters)
	}
	v, err := console.SnapshotFiltered(paths, filters)
	if err != nil {
		return err
	}
	if len(filters.Projects)+len(filters.States) > 0 {
		return console.RenderFiltered(out, v, format == "json")
	}
	return console.Render(out, v, format == "json")
}
