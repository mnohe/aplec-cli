//go:build !windows

package planner

import "path/filepath"

func existingPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
