package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"github.com/mnohe/aplec/internal/storepaths"
	"github.com/mnohe/aplec/internal/telemetry"
)

// Daemon identity is a process incarnation, not a Git commit or a reusable PID.
// Requests carry its token so a delayed stop cannot terminate a replacement.
type daemonOwner struct {
	ProcessIdentity string `json:"process_identity"`
	PID             int    `json:"pid"`
	Token           string `json:"token"`
	StoreID         string `json:"store_id"`
	Config          string `json:"config"`
}
type daemonControl struct {
	Token   string `json:"token"`
	Now     bool   `json:"now"`
	Restart bool   `json:"restart"`
}

func daemonConfiguration(o options, in io.Reader) (runner.Config, string, string, error) {
	var cfg runner.Config
	path := o.get("config")
	if path == "" || path == "-" {
		return cfg, "", "", fmt.Errorf("daemon requires --config FILE")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return cfg, "", "", err
	}
	if err = readJSON(absolute, in, &cfg); err != nil {
		return cfg, "", "", err
	}
	if len(cfg.Stores) != 1 {
		return cfg, "", "", fmt.Errorf("configure exactly one store per daemon")
	}
	stores, err := storepaths.ConfiguredPaths(absolute, cfg.Stores)
	if err != nil {
		return cfg, "", "", err
	}
	store := stores[0]
	cfg.Stores = []string{store}
	if cfg.ResourceDirectory != "" && !filepath.IsAbs(cfg.ResourceDirectory) {
		cfg.ResourceDirectory = filepath.Join(filepath.Dir(absolute), cfg.ResourceDirectory)
	}
	for i := range cfg.Commands {
		commandStores, err := storepaths.ConfiguredPaths(absolute, []string{cfg.Commands[i].Store})
		if err != nil {
			return cfg, "", "", err
		}
		resolved := commandStores[0]
		if resolved != store {
			return cfg, "", "", fmt.Errorf("worker command targets a different store")
		}
		cfg.Commands[i].Store = store
		if !filepath.IsAbs(cfg.Commands[i].Directory) {
			return cfg, "", "", fmt.Errorf("worker command requires an absolute repository directory")
		}
	}
	return cfg, absolute, store, nil
}

func writeDaemonJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".daemon-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func readDaemonOwner(path string) (daemonOwner, error) {
	var owner daemonOwner
	var data []byte
	var err error
	// Windows can briefly deny a read while the daemon removes or replaces its
	// metadata. Retry that sharing conflict without mistaking it for shutdown.
	for attempt := 0; attempt < 20; attempt++ {
		data, err = os.ReadFile(path)
		if !daemonMetadataBusy(err) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err == nil {
		err = json.Unmarshal(data, &owner)
	}
	return owner, err
}

func managedDaemonCommand(words []string, o options, in io.Reader, out io.Writer) error {
	if len(words) != 1 {
		return fmt.Errorf("daemon %s accepts no positional arguments", words[0])
	}
	cfg, config, store, err := daemonConfiguration(o, in)
	if err != nil {
		return err
	}
	if words[0] == "log" {
		o["store"] = []string{store}
		o["compose"] = []string{"true"}
		return logCommand(o, out)
	}
	if words[0] == "status" {
		snapshot, err := core.ReadSnapshot(store)
		if err != nil {
			return err
		}
		status := runner.ObserveDaemon(store, snapshot.StoreID)
		return encode(out, map[string]any{"store": store, "store_id": snapshot.StoreID, "daemon": status})
	}
	dir := store + ".runtime"
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	ownerPath := filepath.Join(dir, "daemon.json")
	if words[0] == "serve" {
		return serveDaemon(cfg, config, store, out, o.get("session"))
	}
	// Serialize lifecycle clients, independently of the daemon's execution lock.
	lock, err := runner.LockDaemon(filepath.Join(dir, "daemon-control.lock"))
	if err != nil {
		return fmt.Errorf("another daemon lifecycle request is in progress: %w", err)
	}
	defer lock.Close()
	if words[0] == "start" {
		return startDaemon(config, dir, out)
	}
	owner, err := readDaemonOwner(ownerPath)
	if err != nil {
		return fmt.Errorf("no managed daemon for store %s: %w", store, err)
	}
	probe, lockErr := runner.LockDaemon(filepath.Join(dir, "monitor.lock"))
	if lockErr == nil {
		probe.Close()
		return fmt.Errorf("daemon PID %d is no longer holding this store", owner.PID)
	}
	control := daemonControl{Token: owner.Token, Now: o.get("now") == "true", Restart: words[0] == "restart"}
	if control.Now && !control.Restart {
		if _, err := core.ReadSnapshot(store); err != nil {
			return err
		}
	}
	if err = writeDaemonJSON(filepath.Join(dir, "daemon-control.json"), control); err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, err := readDaemonOwner(ownerPath)
		if os.IsNotExist(err) || err == nil && current.Token != owner.Token {
			break
		}
		if err != nil {
			return err
		}
		probe, err := runner.LockDaemon(filepath.Join(dir, "monitor.lock"))
		if err == nil {
			probe.Close()
			// Runner custody ends before telemetry is flushed and the managed
			// owner record is removed. Reobserve that handoff instead of turning
			// an orderly shutdown into an intermittent failure.
			after, readErr := readDaemonOwner(ownerPath)
			if os.IsNotExist(readErr) || readErr == nil && after.Token != owner.Token {
				break
			}
			if readErr != nil {
				return readErr
			}
			status := runner.ObserveDaemon(store, owner.StoreID)
			if status != nil && status.Running != nil && !*status.Running {
				return fmt.Errorf("daemon PID %d exited without confirming shutdown; inspect daemon log", owner.PID)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("shutdown request remains pending: %w", ctx.Err())
		case <-ticker.C:
		}
	}
	if words[0] == "restart" {
		return startDaemon(config, dir, out)
	}
	return encode(out, map[string]any{"stopped": true, "pid": owner.PID})
}

func startDaemon(config, dir string, out io.Writer) error {
	probe, err := runner.LockDaemon(filepath.Join(dir, "monitor.lock"))
	if err != nil {
		owner, _ := readDaemonOwner(filepath.Join(dir, "daemon-lock.json"))
		return fmt.Errorf("store already has a daemon (PID %d): %w", owner.PID, err)
	}
	probe.Close()
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(dir, "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	token := newID()
	command := exec.Command(executable, "daemon", "serve", "--config", config, "--session", token)
	command.Stdout, command.Stderr = log, log
	detachDaemon(command)
	if err = command.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(90 * time.Second)
	defer deadline.Stop()
	for {
		owner, err := readDaemonOwner(filepath.Join(dir, "daemon.json"))
		if err == nil && owner.PID == command.Process.Pid && owner.Token == token {
			return encode(out, map[string]any{"started": true, "pid": owner.PID, "store_id": owner.StoreID})
		}
		select {
		case err := <-done:
			return fmt.Errorf("daemon startup failed: %v; inspect %s", err, filepath.Join(dir, "daemon.log"))
		case <-deadline.C:
			return fmt.Errorf("startup of PID %d is unconfirmed; inspect daemon log before retrying", command.Process.Pid)
		case <-ticker.C:
		}
	}
}

func serveDaemon(cfg runner.Config, config, store string, out io.Writer, tokens ...string) (runErr error) {
	dir := store + ".runtime"
	ownerPath := filepath.Join(dir, "daemon.json")
	controlPath := filepath.Join(dir, "daemon-control.json")
	owner := daemonOwner{PID: os.Getpid(), Token: newID(), Config: config, ProcessIdentity: runner.CurrentProcessIdentity()}
	if len(tokens) > 0 && tokens[0] != "" {
		owner.Token = tokens[0]
	}
	snapshot, err := core.ReadSnapshot(store)
	if err != nil {
		return err
	}
	owner.StoreID = snapshot.StoreID
	// All lifecycle controls use the provisioned scheduler identity. Refuse to
	// promise force-stop semantics that this actor cannot publish.

	cfg.Started = func() error {
		if err := storepaths.RememberDaemonConfig(config, []storepaths.Registration{{Path: store, Store: snapshot.StoreID, Product: snapshot.ProductID}}); err != nil {
			return err
		}
		return writeDaemonJSON(ownerPath, owner)
	}
	var control daemonControl
	readControl := func() (bool, bool) {
		data, err := os.ReadFile(controlPath)
		if err != nil {
			return false, false
		}
		var next daemonControl
		if json.Unmarshal(data, &next) != nil || next.Token != owner.Token {
			return false, false
		}
		control = next
		return true, next.Now
	}
	cfg.StopRequested = readControl
	cfg.DrainRequested = func() bool { stop, _ := readControl(); return stop }
	cfg.ClearQueueOnStop = func() bool { return control.Token == owner.Token && control.Now && !control.Restart }
	cfg.Output = &daemonLineWriter{out: out, pid: owner.PID}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	fmt.Fprintf(cfg.Output, "daemon started for %s\n", store)
	runErr = runObservedDaemon(ctx, cfg, false, runner.Run, func() ([]telemetry.Store, error) {
		return []telemetry.Store{{Product: snapshot.ProductID, Store: snapshot.StoreID, Path: store}}, nil
	}, cfg.PlannerExecutable)
	if runErr != nil {
		fmt.Fprintf(cfg.Output, "daemon stopped with error: %v\n", runErr)
		return runErr
	}
	fmt.Fprintln(cfg.Output, "daemon stopped")
	if current, err := readDaemonOwner(ownerPath); err == nil && current.Token == owner.Token {
		runErr = errors.Join(os.Remove(ownerPath), os.Remove(controlPath))
		if errors.Is(runErr, os.ErrNotExist) {
			runErr = nil
		}
	}
	return runErr
}

type daemonLineWriter struct {
	mu  sync.Mutex
	out io.Writer
	pid int
}

func (w *daemonLineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, line := range strings.SplitAfter(string(p), "\n") {
		if line == "" {
			continue
		}
		if _, err := fmt.Fprintf(w.out, "%d | %s", w.pid, line); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}
