//go:build !windows && !linux && !darwin

package core

import "fmt"

func publishDirectory(source, target string) error {
	return fmt.Errorf("atomic no-overwrite directory restore is unsupported on this platform")
}
