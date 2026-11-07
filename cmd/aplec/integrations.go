package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"time"

	"aplec/internal/agentcli"
	"aplec/internal/console"
	"aplec/internal/core"
	"aplec/internal/importer"
	"aplec/internal/runner"
)

func workerCommand(words []string, opts options, in io.Reader, out io.Writer) error {
	if len(words) != 0 || opts.get("context") == "" {
		return errors.New("worker requires --config FILE and --context FILE")
	}
	var cfg agentcli.Config
	if err := readJSON(opts.get("config"), in, &cfg); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	return agentcli.Run(ctx, cfg, opts.get("context"), out)
}

func board(opts options, out io.Writer) error {
	if opts.get("settings") != "" && opts.get("tui") != "true" {
		return errors.New("--settings requires --tui")
	}
	filters := console.Filters{Projects: opts["project"], States: opts["state"]}
	if err := filters.Validate(); err != nil {
		return err
	}
	paths := opts["store"]
	if len(paths) == 0 {
		return errors.New("board requires explicit --store datastore repositories")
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
		if opts.get("tui") == "true" {
			return console.RunBoardWithSettings(ctx, paths, interval, filters, opts.get("settings"))
		}
		return console.WatchFiltered(ctx, paths, interval, out, filters)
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

func convertCommand(command string, opts options, in io.Reader, out io.Writer, storePath string) error {
	root, kind := opts.get("source"), opts.get("kind")
	if root == "" || kind == "" {
		return errors.New("conversion requires --source and --kind")
	}
	id := opts.get("id")
	if id == "" {
		id = "snapshot-" + kind
	}
	var store *core.Store
	var revision int64
	if command == "import" {
		if opts.get("actor") == "" || opts.get("expected-revision") == "" || opts.get("expected-commit") == "" {
			return errors.New("import requires --actor, --expected-revision and --expected-commit")
		}
		var err error
		revision, err = strconv.ParseInt(opts.get("expected-revision"), 10, 64)
		if err != nil {
			return err
		}
		if _, err = core.ReadSnapshot(storePath); err != nil {
			return fmt.Errorf("initialize an empty destination first: %w", err)
		}
		store, err = core.Open(storePath)
		if err != nil {
			return err
		}
		defer store.Close()
		s, err := store.Snapshot()
		if err != nil {
			return err
		}
		id = s.StoreID
	}
	report, err := importer.Import(root, kind, id)
	if err != nil {
		return err
	}
	if command == "convert" {
		if target := opts.get("output"); target != "" {
			f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return err
			}
			writeErr := encode(f, report)
			closeErr := f.Close()
			if writeErr != nil {
				return writeErr
			}
			if closeErr != nil {
				return closeErr
			}
			return encode(out, map[string]any{"report": target, "counts": report.Counts, "issues": len(report.Issues)})
		}
		return encode(out, report)
	}
	op := opts.get("operation-id")
	if op == "" {
		op = newID()
	}
	result, err := store.Apply(core.Request{OperationID: op, ExpectedRevision: &revision, ExpectedCommit: opts.get("expected-commit"), Action: "import", ActorID: opts.get("actor"), Snapshot: &report.Snapshot})
	if err != nil {
		return err
	}
	return encode(out, map[string]any{"result": result, "counts": report.Counts, "issues": report.Issues})
}

func monitorCommand(words []string, opts options, in io.Reader, out io.Writer, storePath string) error {
	if len(words) > 1 || (len(words) == 1 && words[0] != "recover") {
		return errors.New("monitor accepts --config FILE, optional --once, or recover --session ID --actor SUPERVISOR --reason TEXT")
	}
	if len(words) == 1 && (opts.get("session") == "" || opts.get("actor") == "" || opts.get("reason") == "") {
		return errors.New("monitor recover requires --session, --actor and --reason")
	}
	var cfg runner.Config
	if err := readJSON(opts.get("config"), in, &cfg); err != nil {
		return err
	}
	if len(opts["store"]) > 0 {
		cfg.Stores = opts["store"]
	}
	cfg.Output = out
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if len(words) == 1 {
		if err := runner.Recover(ctx, cfg, opts.get("session"), opts.get("actor"), opts.get("reason")); err != nil {
			return err
		}
		return encode(out, map[string]string{"recovered_session": opts.get("session"), "next": "explicitly resume the paused task when it is ready"})
	}
	return runner.Run(ctx, cfg, opts.get("once") == "true")
}
