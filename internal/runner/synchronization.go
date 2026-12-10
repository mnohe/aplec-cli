package runner

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// refreshRegisteredStores retains each store's monitor lock until the caller
// closes it, including stores opened before a later registration fails.
func refreshRegisteredStores(c Config, stores []*storeRun) ([]*storeRun, error) {
	if c.RegisteredStores == nil {
		return stores, nil
	}
	paths, err := c.RegisteredStores()
	if err != nil {
		return stores, err
	}
	known := make(map[string]bool, len(stores))
	for _, st := range stores {
		known[st.path] = true
	}
	for _, path := range paths {
		if known[path] {
			continue
		}
		one := c
		one.Stores = []string{path}
		added, err := openStores(one)
		if err != nil {
			return stores, err
		}
		stores = append(stores, added...)
		known[path] = true
	}
	return stores, nil
}

// Synchronize publishes and receives committed authority without scheduling,
// reconciling retained worker sessions, or changing task and queue state. A drain
// does not suspend Git synchronization. Once mode reports publication failures;
// watch mode retries them without advancing the successful-scan heartbeat.
func Synchronize(ctx context.Context, c Config, once bool) error {
	if len(c.Commands) != 0 || c.CoordinatorKey != "" || len(c.ResourceProbes) != 0 {
		return fmt.Errorf("synchronization alone cannot use worker commands, a scheduler actor, or resource probes")
	}
	if err := validate(&c); err != nil {
		return err
	}
	stores, err := openStores(c)
	if err != nil {
		return err
	}
	defer func() {
		for _, st := range stores {
			st.store.Close()
			st.lock.Close()
		}
	}()
	tick := time.NewTicker(c.Interval)
	defer tick.Stop()
	for {
		if ctx.Err() != nil {
			return nil
		}
		stores, err = refreshRegisteredStores(c, stores)
		if err != nil {
			return err
		}
		var pending error
		for _, st := range stores {
			if !st.store.RequiresPublication() {
				continue
			}
			if err := st.store.Sync(ctx); err != nil {
				c.say("%s: synchronization pending: %v", st.path, err)
				pending = errors.Join(pending, fmt.Errorf("%s: synchronization pending: %w", st.path, err))
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		if pending == nil && c.ScanCompleted != nil {
			if err := c.ScanCompleted(); err != nil {
				return err
			}
		}
		if once {
			return pending
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}
