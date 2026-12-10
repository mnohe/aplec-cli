//go:build !windows

package pathutil

import "path/filepath"

// Resolve returns the physical path of an existing file or directory.
func Resolve(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
