package main

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/mnohe/aplec/internal/pathutil"
)

// Executables come from an explicitly selected local configuration, never from
// a task document or retained runtime evidence. Resolve existing parent links.
func validateExternalToolConfig(config, store string) error {
	resolve := func(path string) (string, error) {
		path, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		return pathutil.Resolve(path)
	}
	config, err := resolve(config)
	if err != nil {
		return err
	}
	store, err = resolve(store)
	if err != nil {
		return err
	}
	for _, root := range []string{store, store + ".runtime"} {
		resolved, err := pathutil.Resolve(root)
		if err == nil {
			root = resolved
		}
		rootPath, configPath := root, config
		if runtime.GOOS == "windows" {
			rootPath, configPath = strings.ToLower(root), strings.ToLower(config)
		}
		relative, err := filepath.Rel(rootPath, configPath)
		if err == nil && (relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)) {
			return fmt.Errorf("tool configuration must be outside datastore repositories and runtime evidence")
		}
	}
	return nil
}
