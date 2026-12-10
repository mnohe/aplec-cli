// Package worktree provides explicit product-checkout operations without
// choosing a delivery branch, publishing changes, or modifying task records.
package worktree

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/mnohe/aplec/internal/processutil"
)

type Entry struct {
	Path     string `json:"path"`
	Head     string `json:"head"`
	Branch   string `json:"branch,omitempty"`
	Bare     bool   `json:"bare,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	Locked   bool   `json:"locked,omitempty"`
}

func git(ctx context.Context, repo string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "-C", repo}, args...)...)
	processutil.HideWindow(command)
	output, err := command.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

func commit(ctx context.Context, repo, ref string) (string, error) {
	if ref == "" {
		ref = "HEAD"
	}
	output, err := git(ctx, repo, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	return strings.TrimSpace(string(output)), err
}

// List returns registered worktrees using Git's NUL-delimited path protocol.
func List(ctx context.Context, repo string) ([]Entry, error) {
	output, err := git(ctx, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for _, field := range strings.Split(string(output), "\x00") {
		name, value, _ := strings.Cut(field, " ")
		if name == "worktree" {
			entries = append(entries, Entry{Path: value})
			continue
		}
		if len(entries) == 0 {
			continue
		}
		entry := &entries[len(entries)-1]
		switch name {
		case "HEAD":
			entry.Head = value
		case "branch":
			entry.Branch = strings.TrimPrefix(value, "refs/heads/")
		case "bare":
			entry.Bare = true
		case "detached":
			entry.Detached = true
		case "locked":
			entry.Locked = true
		}
	}
	return entries, nil
}

// Create adds a new named branch and worktree from a resolved commit. Git
// refuses existing directories/branches; no force or ambient checkout rollback
// is used. A failure can leave Git's newly created branch and is reported as-is.
func Create(ctx context.Context, repo, directory, branch, base string) (Entry, error) {
	if branch == "" {
		return Entry{}, fmt.Errorf("worktree creation requires an explicit branch")
	}
	if _, err := git(ctx, repo, "check-ref-format", "--branch", branch); err != nil {
		return Entry{}, err
	}
	head, err := commit(ctx, repo, base)
	if err != nil {
		return Entry{}, err
	}
	directory, err = filepath.Abs(directory)
	if err != nil {
		return Entry{}, err
	}
	if _, err := os.Lstat(directory); !os.IsNotExist(err) {
		if err != nil {
			return Entry{}, err
		}
		return Entry{}, fmt.Errorf("worktree target already exists: %s", directory)
	}
	if _, err = git(ctx, repo, "worktree", "add", "-b", branch, "--", directory, head); err != nil {
		return Entry{}, err
	}
	return Entry{Path: directory, Head: head, Branch: branch}, nil
}

// Diff returns the tracked working-tree changes against an explicit base.
// External diff drivers and text conversion commands are disabled for inspection.
func Diff(ctx context.Context, directory, base string) (string, error) {
	head, err := commit(ctx, directory, base)
	if err != nil {
		return "", err
	}
	output, err := git(ctx, directory, "diff", "--no-ext-diff", "--no-textconv", "--binary", head, "--")
	return string(output), err
}

// Remove removes a registered secondary worktree through Git's clean-worktree
// checks. It never removes the primary checkout, a locked tree or dirty work.
func Remove(ctx context.Context, repo, directory string) error {
	entries, err := List(ctx, repo)
	if err != nil {
		return err
	}
	directory, err = filepath.Abs(directory)
	if err != nil {
		return err
	}
	for i, entry := range entries {
		path := filepath.Clean(entry.Path)
		same := path == filepath.Clean(directory)
		if runtime.GOOS == "windows" {
			same = strings.EqualFold(path, filepath.Clean(directory))
		}
		if !same {
			continue
		}
		if i == 0 || entry.Bare || entry.Locked {
			return fmt.Errorf("cannot remove the primary, bare or locked worktree")
		}
		output, err := git(ctx, directory, "status", "--porcelain=v1", "--untracked-files=all")
		if err != nil {
			return err
		}
		if len(output) != 0 {
			return fmt.Errorf("worktree has uncommitted or untracked work: %s", directory)
		}
		_, err = git(ctx, repo, "worktree", "remove", "--", directory)
		return err
	}
	return fmt.Errorf("directory is not a registered worktree of the selected repository")
}
