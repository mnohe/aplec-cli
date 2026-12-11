package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path/filepath"
)

// SnapshotStamp returns a token that differs whenever ReadSnapshot of the same
// store could return a different snapshot. A long-running view compares stamps
// to avoid reloading a store that has not changed.
//
// The token covers every input of a snapshot: the commits named by the
// authority ref and the reconciliation tag, and the name, size and modification
// time of each file in the editable checkout. It costs two Git processes and a
// directory walk, where a full read costs about ten processes and decodes every
// record. A snapshot never depends on the clock, so an unchanged stamp means an
// unchanged snapshot.
//
// Take the stamp before reading the snapshot it will describe. A change that
// lands in between then only makes the next comparison fail, which costs one
// extra read and never serves stale data.
func SnapshotStamp(path string) (string, error) {
	ctx := context.Background()
	reader := authorityReader{}
	root, err := reader.dedicatedRoot(ctx, path)
	if err != nil {
		return "", err
	}
	refs, err := reader.refs(ctx, root)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	fmt.Fprintf(hash, "%s\n%s\n", refs.Authority, refs.Reconciled)
	err = filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == ".git" {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		fmt.Fprintf(hash, "%s %d %d\n", filepath.ToSlash(relative), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("stamp checkout %s: %w", root, err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
