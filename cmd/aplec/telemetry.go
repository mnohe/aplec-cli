package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/mnohe/aplec/internal/runner"
	"github.com/mnohe/aplec/internal/telemetry"
)

// runObservedDaemon leaves the runner untouched when telemetry is disabled.
// Collection owns its own cancellation and is joined before exporter shutdown.
func runObservedDaemon(ctx context.Context, cfg runner.Config, once bool, runStores func(context.Context, runner.Config, bool) error, stores func() ([]telemetry.Store, error), planner string) error {
	if !telemetry.Enabled() {
		return runStores(ctx, cfg, once)
	}
	publisher, err := telemetry.New(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "telemetry:", err)
	}
	if publisher == nil {
		return runStores(ctx, cfg, once)
	}
	defer func() {
		if publisher.Close() != nil {
			fmt.Fprintln(os.Stderr, "telemetry: exporter shutdown was incomplete")
		}
	}()
	finish := publisher.Operation(ctx, "aplec.daemon")
	cfg.SessionStarted = publisher.SessionStarted
	collectCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	publish := func() {
		items, err := stores()
		if err == nil {
			err = publisher.Publish(collectCtx, items, planner)
		}
		if err != nil && collectCtx.Err() == nil {
			fmt.Fprintln(os.Stderr, "telemetry: collection/export failed; check exporter and datastore availability")
		}
	}
	if once {
		err := runStores(ctx, cfg, true)
		finish(err)
		if publisher.MetricsEnabled() && ctx.Err() == nil {
			publish()
		}
		return err
	}
	var done chan struct{}
	if publisher.MetricsEnabled() {
		done = make(chan struct{})
		go func() {
			defer close(done)
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				publish()
				select {
				case <-collectCtx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	}
	err = runStores(ctx, cfg, false)
	cancel()
	if done != nil {
		<-done
	}
	finish(err)
	return err
}

func runObservedCLI(args []string, in io.Reader, out io.Writer) error {
	// Daemons own their providers and collection lifetime. Help/version and
	// internal execution adapters need no extra short-lived publisher.
	if len(args) == 0 || !telemetry.Enabled() {
		return run(args, in, out)
	}
	var operation string
	switch args[0] {
	case "task", "queue", "state", "status", "store", "init", "backup", "restore":
		operation = "aplec.cli." + args[0]
	default:
		return run(args, in, out)
	}
	ctx := context.Background()
	p, err := telemetry.NewService(ctx, "aplec-cli")
	if err != nil {
		fmt.Fprintln(os.Stderr, "telemetry:", err)
	}
	if p == nil {
		return run(args, in, out)
	}
	finish := p.Operation(ctx, operation)
	err = run(args, in, out)
	finish(err)
	if p.Close() != nil {
		fmt.Fprintln(os.Stderr, "telemetry: exporter shutdown was incomplete")
	}
	return err
}
