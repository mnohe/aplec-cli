package console

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/mnohe/aplec/internal/pathutil"
)

// Resolve the existing ancestor as well as the final file. A not-yet-created
// preference file under a symlink/junction must not escape this check.
func resolvedSettingsPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	current := filepath.Clean(abs)
	var suffix []string
	for {
		_, err = os.Lstat(current)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		suffix = append(suffix, filepath.Base(current))
		current = parent
	}
	current, err = pathutil.Resolve(current)
	if err != nil {
		return "", err
	}
	for i := len(suffix) - 1; i >= 0; i-- {
		current = filepath.Join(current, suffix[i])
	}
	return filepath.Clean(current), nil
}
func insideSettingsRoot(root, path string) bool {
	if runtime.GOOS == "windows" {
		root, path = strings.ToLower(root), strings.ToLower(path)
	}
	relative, err := filepath.Rel(root, path)
	return err == nil && (relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative))
}
func validateSettingsPath(path string, stores []string) (string, error) {
	settings, err := resolvedSettingsPath(path)
	if err != nil {
		return "", err
	}
	for _, store := range stores {
		absolute, err := filepath.Abs(store)
		if err != nil {
			return "", err
		}
		absolute = filepath.Clean(absolute)
		for _, root := range []string{absolute, absolute + ".runtime"} {
			resolved, err := resolvedSettingsPath(root)
			if err != nil {
				return "", err
			}
			if insideSettingsRoot(resolved, settings) {
				return "", fmt.Errorf("presentation settings must be outside datastore repositories and runtime evidence")
			}
		}
	}
	return settings, nil
}
