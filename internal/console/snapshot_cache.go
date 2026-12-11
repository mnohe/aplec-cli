package console

import (
	"sync"

	"github.com/mnohe/aplec/internal/core"
)

// snapshotCache lets a view that refreshes repeatedly skip reloading stores
// that have not changed. Each refresh compares a cheap stamp, rather than
// loading every record again, and reuses the previous snapshot when it matches.
// Snapshots are shared between refreshes, so callers must treat them as
// read-only, as the board already does.
type snapshotCache struct {
	mu      sync.Mutex
	entries map[string]cachedSnapshot
}

type cachedSnapshot struct {
	stamp    string
	snapshot core.Snapshot
}

// read returns the store's snapshot, reusing the previous one when the store's
// stamp is unchanged. A stamp that cannot be computed falls back to a full
// read, which then reports any real error.
func (c *snapshotCache) read(path string) (core.Snapshot, error) {
	stamp, stampErr := core.SnapshotStamp(path)
	if stampErr == nil {
		c.mu.Lock()
		entry, ok := c.entries[path]
		c.mu.Unlock()
		if ok && entry.stamp == stamp {
			return entry.snapshot, nil
		}
	}
	snapshot, err := core.ReadSnapshot(path)
	if err != nil {
		return core.Snapshot{}, err
	}
	if stampErr == nil {
		c.mu.Lock()
		if c.entries == nil {
			c.entries = map[string]cachedSnapshot{}
		}
		c.entries[path] = cachedSnapshot{stamp: stamp, snapshot: snapshot}
		c.mu.Unlock()
	}
	return snapshot, nil
}
