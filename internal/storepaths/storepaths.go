// Package storepaths resolves CLI stores without requiring a running daemon.
package storepaths

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mnohe/aplec/internal/core"
)

// Registration binds a coordinating checkout to its committed identity.
type Registration struct {
	Product string `json:"product_id"`
	Store   string `json:"store_id"`
	Path    string `json:"path"`
}

// DaemonDir returns the registration directory without creating it.
func DaemonDir() (string, error) {
	if path := os.Getenv("APLEC_DAEMON_DIR"); path != "" {
		return path, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "aplec", "daemon"), nil
}

// Registrations reads saved registrations. An absent directory is empty;
// unreadable directories and malformed files are errors, never fallback signals.
func Registrations(dir string) ([]Registration, error) {
	info, err := os.Stat(dir)
	if os.IsNotExist(err) {
		return []Registration{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read daemon registrations: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("daemon registration path is not a directory: %s", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read daemon registrations: %w", err)
	}
	items := []Registration{}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "product-") || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read registration %s: %w", path, err)
		}
		var r Registration
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, fmt.Errorf("read registration %s: %w", path, err)
		}
		if !filepath.IsAbs(r.Path) || r.Store == "" || !core.ValidProductID(r.Product) {
			return nil, fmt.Errorf("invalid datastore registration %s", path)
		}
		items = append(items, r)
	}
	return items, nil
}

// RegisteredPaths validates each registered checkout against its saved identity.
func RegisteredPaths(dir string) ([]string, error) {
	items, err := Registrations(dir)
	if err != nil {
		return nil, err
	}
	paths := []string{}
	products := map[string]bool{}
	for _, r := range items {
		if products[r.Product] {
			return nil, fmt.Errorf("product %s has multiple daemon registrations", r.Product)
		}
		products[r.Product] = true
		snapshot, err := core.ReadStoreIdentity(r.Path)
		if err != nil {
			return nil, fmt.Errorf("registered store %s: %w", r.Path, err)
		}
		if snapshot.StoreID != r.Store || snapshot.ProductID != r.Product {
			return nil, fmt.Errorf("registered repository identity changed at %s", r.Path)
		}
		paths = append(paths, r.Path)
	}
	sort.Strings(paths)
	return paths, nil
}

// Resolve prefers explicit paths, daemon configurations, the current folder,
// then ./aplec-db. Legacy product registrations remain a daemon fallback only
// when no managed-daemon configuration has been saved.
// Explicit paths are left to each command to inspect so diagnostics can report
// invalid inputs and creation commands can use their own destination handling.
func Resolve(explicit []string) ([]string, error) {
	if len(explicit) != 0 {
		for _, path := range explicit {
			if strings.TrimSpace(path) == "" {
				return nil, fmt.Errorf("--store requires a nonempty path")
			}
		}
		return append([]string(nil), explicit...), nil
	}
	dir, err := DaemonDir()
	if err != nil {
		return nil, err
	}
	paths, err := configuredStores(dir)
	if err != nil || len(paths) != 0 {
		return paths, err
	}
	paths, err = RegisteredPaths(dir)
	if err != nil || len(paths) != 0 {
		return paths, err
	}
	for _, candidate := range []string{".", "aplec-db"} {
		_, err := os.Lstat(filepath.Join(candidate, "store.yaml"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect local datastore %s: %w", candidate, err)
		}
		if _, err := core.ReadStoreIdentity(candidate); err != nil {
			return nil, fmt.Errorf("invalid local datastore %s: %w", candidate, err)
		}
		return []string{candidate}, nil
	}
	return nil, fmt.Errorf("no daemon-configured store, datastore in the current folder or ./aplec-db; use --store")
}

// One resolves a command that needs one unambiguous source or write target.
func One(explicit []string) (string, error) {
	paths, err := Resolve(explicit)
	if err != nil {
		return "", err
	}
	if len(paths) != 1 {
		return "", fmt.Errorf("command requires one store (only one --store is accepted); found %d (%s); select one with --store", len(paths), strings.Join(paths, ", "))
	}
	return paths[0], nil
}
