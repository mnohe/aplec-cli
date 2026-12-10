package storepaths

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/pathutil"
)

const maxConfigBytes = 8 * 1024 * 1024

// daemonConfigurationReference remembers the file, not just the command-line
// arguments used to launch a process. Store identities detect replaced checkouts.
type daemonConfigurationReference struct {
	Config string         `json:"config"`
	Stores []Registration `json:"stores"`
}

func readConfigurationFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxConfigBytes {
		return nil, fmt.Errorf("configuration must be a regular file within 8 MiB: %s", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err == nil && len(data) > maxConfigBytes {
		return nil, fmt.Errorf("configuration exceeds 8 MiB: %s", path)
	}
	return data, err
}

// ConfiguredPaths resolves declared stores relative to their configuration file,
// so starting a daemon or discovering it from another folder means the same thing.
func ConfiguredPaths(config string, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, fmt.Errorf("daemon configuration %s declares no stores", config)
	}
	config, err := filepath.Abs(config)
	if err != nil {
		return nil, err
	}
	var result []string
	seen := map[string]bool{}
	for _, path := range paths {
		if strings.TrimSpace(path) == "" {
			return nil, fmt.Errorf("daemon configuration %s has an empty store", config)
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(config), path)
		}
		path, err = pathutil.Resolve(filepath.Clean(path))
		if err != nil {
			return nil, fmt.Errorf("resolve daemon-configured store: %w", err)
		}
		key := pathKey(path)
		if !seen[key] {
			result = append(result, path)
			seen[key] = true
		}
	}
	return result, nil
}

func pathKey(path string) string {
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	return path
}

func storesFromConfiguration(config string) ([]string, error) {
	data, err := readConfigurationFile(config)
	if err != nil {
		return nil, err
	}
	var fields map[string]any
	if err := configfile.Decode(data, &fields, false); err != nil {
		return nil, err
	}
	values, ok := fields["stores"].([]any)
	if !ok {
		return nil, fmt.Errorf("daemon configuration needs a stores array")
	}
	paths := make([]string, 0, len(values))
	for _, value := range values {
		path, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("daemon configuration stores must be paths")
		}
		paths = append(paths, path)
	}
	return ConfiguredPaths(config, paths)
}

// RememberDaemonConfig persists discovery after a daemon has acquired its store.
// No registration is written merely by inspecting a configuration or a store.
func RememberDaemonConfig(config string, stores []Registration) error {
	config, err := filepath.Abs(config)
	if err != nil {
		return err
	}
	paths, err := storesFromConfiguration(config)
	if err != nil {
		return fmt.Errorf("read daemon configuration %s: %w", config, err)
	}
	if len(paths) != len(stores) {
		return fmt.Errorf("daemon configuration changed before registration")
	}
	for _, store := range stores {
		if !filepath.IsAbs(store.Path) || store.Store == "" || store.Product != "" && !core.ValidProductID(store.Product) {
			return fmt.Errorf("invalid daemon store registration")
		}
	}
	for _, path := range paths {
		matched := false
		for _, store := range stores {
			if pathKey(path) == pathKey(store.Path) && store.Store != "" {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("daemon configuration changed before registration")
		}
	}
	dir, err := DaemonDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(daemonConfigurationReference{Config: config, Stores: stores})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".config-*")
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
	digest := sha256.Sum256([]byte(pathKey(config)))
	return os.Rename(f.Name(), filepath.Join(dir, "config-"+hex.EncodeToString(digest[:])+".json"))
}

// configuredStores reads current daemon configuration files. Invalid saved
// references are errors, never permission to fall back to another datastore.
func configuredStores(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read daemon configurations: %w", err)
	}
	seen := map[string]bool{}
	var paths []string
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "config-") || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := readConfigurationFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var reference daemonConfigurationReference
		if err := json.Unmarshal(data, &reference); err != nil {
			return nil, fmt.Errorf("invalid saved daemon configuration: %w", err)
		}
		if !filepath.IsAbs(reference.Config) || len(reference.Stores) == 0 {
			return nil, fmt.Errorf("invalid saved daemon configuration %s", entry.Name())
		}
		for _, store := range reference.Stores {
			if !filepath.IsAbs(store.Path) || store.Store == "" || store.Product != "" && !core.ValidProductID(store.Product) {
				return nil, fmt.Errorf("invalid saved daemon store identity in %s", entry.Name())
			}
		}
		configured, err := storesFromConfiguration(reference.Config)
		if err != nil {
			return nil, fmt.Errorf("read saved daemon configuration %s: %w; use --store to select explicitly", reference.Config, err)
		}
		for _, path := range configured {
			identity, err := core.ReadStoreIdentity(path)
			if err != nil {
				return nil, fmt.Errorf("daemon-configured store %s: %w", path, err)
			}
			for _, registered := range reference.Stores {
				if pathKey(path) == pathKey(registered.Path) && (identity.StoreID != registered.Store || identity.ProductID != registered.Product) {
					return nil, fmt.Errorf("daemon-configured repository identity changed at %s", path)
				}
			}
			key := pathKey(path)
			if !seen[key] {
				paths = append(paths, path)
				seen[key] = true
			}
		}
	}
	sort.Strings(paths)
	return paths, nil
}
