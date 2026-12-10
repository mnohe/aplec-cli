package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

// ResourceProbe is an operator-configured availability check. It is separate
// from datastore resource definitions, which never supply executable probes.
type ResourceProbe struct {
	NeedsAttention bool              `json:"needs_attention,omitempty"`
	FailureReason  string            `json:"failure_reason,omitempty"`
	Name           string            `json:"name"`
	Executable     string            `json:"executable"`
	Directory      string            `json:"directory"`
	Args           []string          `json:"args,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds float64           `json:"timeout_seconds,omitempty"`
	ValidSeconds   float64           `json:"valid_seconds,omitempty"`
}

const maxResourceProbes = 4

func validateProbes(c *Config) error {
	// Copy the slice before filling defaults. Callers may reuse the config.
	c.ResourceProbes = append([]ResourceProbe(nil), c.ResourceProbes...)
	names := map[string]bool{}
	for i := range c.ResourceProbes {
		probe := &c.ResourceProbes[i]
		if probe.Name == "" || strings.TrimSpace(probe.Name) != probe.Name || strings.ContainsAny(probe.Name, "\x00\r\n") || names[probe.Name] {
			return fmt.Errorf("resource probes need distinct resource names")
		}
		names[probe.Name] = true
		if !filepath.IsAbs(probe.Executable) || !filepath.IsAbs(probe.Directory) {
			return fmt.Errorf("resource probe %s requires absolute executable and directory paths", probe.Name)
		}
		executable, exeErr := os.Stat(probe.Executable)
		directory, dirErr := os.Stat(probe.Directory)
		if exeErr != nil || dirErr != nil || !executable.Mode().IsRegular() || !directory.IsDir() {
			return fmt.Errorf("resource probe %s requires an existing executable file and working directory", probe.Name)
		}
		for key, value := range probe.Env {
			if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, 0) {
				return fmt.Errorf("invalid environment for resource probe %s", probe.Name)
			}
		}
		for _, arg := range probe.Args {
			if strings.ContainsRune(arg, 0) {
				return fmt.Errorf("invalid argument for resource probe %s", probe.Name)
			}
		}
		if probe.TimeoutSeconds == 0 {
			probe.TimeoutSeconds = 10
		}
		if probe.ValidSeconds == 0 {
			probe.ValidSeconds = 30
		}
		if math.IsNaN(probe.TimeoutSeconds) || probe.TimeoutSeconds < .001 || probe.TimeoutSeconds > 300 ||
			math.IsNaN(probe.ValidSeconds) || probe.ValidSeconds < 1 || probe.ValidSeconds > (24*time.Hour).Seconds() {
			return fmt.Errorf("invalid timeout or validity for resource probe %s", probe.Name)
		}
	}
	return nil
}

type resourceProbeKey struct {
	store *storeRun
	name  string
}

type resourceProbeResult struct {
	needsAttention bool
	failureReason  string
	key            resourceProbeKey
	definition     core.Resource
	context        context.Context
	product        string
	problem        error
	started        time.Time
	observed       time.Time
	expires        time.Time
	status         string
	outputHash     string
}

type resourceProbes struct {
	results     chan resourceProbeResult
	active      map[resourceProbeKey]context.CancelFunc
	controllers map[resourceProbeKey]*os.File
	attempted   map[resourceProbeKey]bool
}

func (p *resourceProbes) scan(ctx context.Context, c Config, st *storeRun, snap core.Snapshot) error {
	if p == nil || probeDraining(c) {
		return nil
	}
	for _, probe := range c.ResourceProbes {
		if len(p.active) >= maxResourceProbes || ctx.Err() != nil || probeDraining(c) {
			break
		}
		resource, ok := snap.Resources[probe.Name]
		key := resourceProbeKey{store: st, name: probe.Name}
		if !ok || !resource.RequiresObservation || p.active[key] != nil || p.attempted[key] || freshProbeObservation(resource.Observation, time.Now()) {
			continue
		}

		if snap.ProductID != "" && c.ResourceDirectory == "" {
			return fmt.Errorf("resource probe %s on a product datastore requires a shared resource_directory", probe.Name)
		}
		path := resourceLockPath(c, st, probe.Name) + ".probe-controller"
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		controller, err := acquireLock(path)
		if lockContended(err) {
			continue
		}
		if err != nil {
			return err
		}
		if p.controllers == nil {
			p.controllers = map[resourceProbeKey]*os.File{}
		}
		p.controllers[key] = controller
		probeCtx, cancel := context.WithCancel(ctx)
		p.active[key] = cancel
		if p.attempted != nil {
			p.attempted[key] = true
		}
		go func() {
			defer cancel()
			result := prepareResourceProbe(probeCtx, key, resource, probe, snap.ProductID, c.CoordinatorKey)
			result.context, result.product = ctx, snap.ProductID
			p.results <- result
		}()
	}
	return nil
}

func prepareResourceProbe(ctx context.Context, key resourceProbeKey, definition core.Resource, probe ResourceProbe, product, actor string) resourceProbeResult {
	if product != "" {
		if err := syncProbeAuthority(ctx, key.store); err != nil {
			if ctx.Err() != nil {
				return resourceProbeResult{key: key, status: "cancelled"}
			}
			return resourceProbeResult{key: key, problem: fmt.Errorf("refresh authority before probing resource %s: %w", key.name, err)}
		}
		snap, err := key.store.store.Snapshot()
		if err != nil {
			return resourceProbeResult{key: key, problem: err}
		}
		observed, ok := snap.Resources[key.name]
		if !ok || !sameProbeDefinition(definition, observed) || freshProbeObservation(observed.Observation, time.Now()) {
			return resourceProbeResult{key: key, status: "superseded"}
		}

	}
	probeCtx, stop := context.WithTimeout(ctx, time.Duration(probe.TimeoutSeconds*float64(time.Second)))
	defer stop()
	return executeResourceProbe(probeCtx, key, definition, probe)
}

func sameProbeDefinition(before, after core.Resource) bool {
	sameActivity := before.ActivityProof == nil && after.ActivityProof == nil ||
		before.ActivityProof != nil && after.ActivityProof != nil && *before.ActivityProof == *after.ActivityProof
	return sameActivity && before.Name == after.Name && before.RequiresObservation == after.RequiresObservation && before.Capacity == after.Capacity && before.DefinitionID == after.DefinitionID && before.DefinedAt == after.DefinedAt
}

func syncProbeAuthority(ctx context.Context, store *storeRun) error {
	err := store.store.Sync(ctx)
	if errors.Is(err, core.ErrStale) && ctx.Err() == nil {
		// Sync has preserved the rejected local scheduling proposal and
		// advanced to the winner. Verify the resulting authority once.
		return store.store.Sync(ctx)
	}
	return err
}

func probeDraining(c Config) bool {
	if c.StopRequested != nil {
		if stop, _ := c.StopRequested(); stop {
			return true
		}
	}
	return c.DrainRequested != nil && c.DrainRequested()
}

func freshProbeObservation(observation *core.ResourceObservation, now time.Time) bool {
	if observation == nil {
		return false
	}
	at, atErr := time.Parse(time.RFC3339Nano, observation.At)
	expires, expiresErr := time.Parse(time.RFC3339Nano, observation.ExpiresAt)
	return atErr == nil && expiresErr == nil && !now.Before(at) && now.Before(expires)
}

func executeResourceProbe(ctx context.Context, key resourceProbeKey, definition core.Resource, probe ResourceProbe) resourceProbeResult {
	result := resourceProbeResult{key: key, definition: definition, started: time.Now().UTC(), needsAttention: probe.NeedsAttention, failureReason: probe.FailureReason}
	output := sha256.New()
	cmd := exec.Command(probe.Executable, probe.Args...)
	cmd.Dir = probe.Directory
	// The operator lists any environment the probe needs. Worker credentials
	// and execution context must not implicitly enter probe processes.
	cmd.Env = make([]string, 0, len(probe.Env))
	for name, value := range probe.Env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	sort.Strings(cmd.Env)
	cmd.Stdout, cmd.Stderr = output, output
	cmd.WaitDelay = 250 * time.Millisecond
	err := ExecuteContained(ctx, cmd)
	result.observed = time.Now().UTC()
	result.expires = result.observed.Add(time.Duration(probe.ValidSeconds * float64(time.Second)))
	result.outputHash = hex.EncodeToString(output.Sum(nil))
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		result.status = "cancelled"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		result.status = "timed out"
	case err != nil:
		result.status = "failed"
	default:
		result.status = "passed"
	}
	return result
}

func (p *resourceProbes) cancel() {
	if p != nil {
		for _, stop := range p.active {
			stop()
		}
	}
}

func (p *resourceProbes) close() {
	if p == nil {
		return
	}
	p.cancel()
	for len(p.active) > 0 {
		result := <-p.results
		delete(p.active, result.key)
	}
	for key := range p.controllers {
		p.releaseController(key)
	}
}

func (p *resourceProbes) releaseController(key resourceProbeKey) {
	if lock := p.controllers[key]; lock != nil {
		_ = lock.Close()
		delete(p.controllers, key)
	}
}

func waitProbePublisher(ctx context.Context, path string) (*os.File, error) {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		lock, err := acquireLock(path)
		if !lockContended(err) {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
	return nil, ctx.Err()
}

func (p *resourceProbes) finish(c Config, result resourceProbeResult) error {
	delete(p.active, result.key)
	defer p.releaseController(result.key)
	if result.status == "cancelled" || result.status == "superseded" || probeDraining(c) || result.context.Err() != nil {
		return nil
	}
	if result.problem != nil {
		return result.problem
	}
	ctx, cancel := context.WithDeadline(result.context, result.expires)
	defer cancel()
	if result.product != "" {
		// Distinct observations may be computed concurrently, but their guarded
		// commits are published one at a time by cooperating product runners.
		lockContext, stopWaiting := context.WithTimeout(ctx, 5*time.Second)
		publisher, err := waitProbePublisher(lockContext, filepath.Join(c.ResourceDirectory, ".probe-publisher.lock"))
		stopWaiting()
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return fmt.Errorf("resource observation %s could not obtain the shared publication lock: %w", result.key.name, err)
		}
		defer publisher.Close()
	}
	for attempt := 0; attempt < 3 && time.Now().Before(result.expires); attempt++ {
		if result.product != "" {
			if err := syncProbeAuthority(ctx, result.key.store); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("refresh authority before publishing resource %s: %w", result.key.name, err)
			}
		}
		if ctx.Err() != nil || probeDraining(c) {
			return nil
		}
		snap, err := result.key.store.store.Snapshot()
		if err != nil {
			return err
		}
		current, ok := snap.Resources[result.key.name]
		if !ok || !sameProbeDefinition(result.definition, current) {
			return nil
		}
		if current.Observation != nil {
			at, err := time.Parse(time.RFC3339Nano, current.Observation.At)
			if err == nil && !at.Before(result.started) {
				// A later operator or scheduler fact takes precedence.
				return nil
			}
		}
		current.Observation = &core.ResourceObservation{
			Available: result.status == "passed", At: result.observed.Format(time.RFC3339Nano), ExpiresAt: result.expires.Format(time.RFC3339Nano),
			Evidence: []core.Evidence{{Kind: "resource-probe", Summary: "Configured availability probe " + result.status, Reference: "sha256:" + result.outputHash}},
		}
		if result.status == "failed" {
			current.Observation.NeedsAttention = result.needsAttention
			current.Observation.Reason = result.failureReason
		} else if result.status != "passed" {
			current.Observation.Reason = "Availability check did not establish the prerequisite: " + result.status
		}
		publication, err := result.key.store.store.Apply(core.Request{
			OperationID: id(), ExpectedRevision: &snap.Revision, ExpectedCommit: snap.AuthorityCommit,
			Action: "resource.observe", Probe: true, ExecutionKey: c.CoordinatorKey, Resource: &current, Reason: "configured availability probe completed",
		})
		if errors.Is(err, core.ErrStale) {
			continue
		}
		if publication.PushPending {
			return fmt.Errorf("resource observation %s is committed locally and publication is pending; worker dispatch is blocked until authority synchronization succeeds", result.key.name)
		}
		if err == nil {
			c.say("%s / resource %s: probe %s", result.key.store.path, result.key.name, result.status)
		}
		return err
	}
	return nil
}
