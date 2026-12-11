package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ProductInput binds one Git checkout and its actual worktree bytes.
type ProductInput struct {
	Component string `json:"component"`
	Root      string `json:"root"`
	Head      string `json:"head"`
	Digest    string `json:"digest"`
}

type productFile struct {
	Path   string `json:"path"`
	Mode   string `json:"mode"`
	Digest string `json:"digest,omitempty"`
}

func assessmentDigest(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func sha256Identity(s string) bool { return fullAssessmentHash(s, 64) }

func fullAssessmentHash(s string, size int) bool {
	if len(s) != size || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// CaptureProduct inventories tracked and nonignored untracked paths, including
// committed paths removed from the index. If destination is supplied, it also
// writes the exact bytes hashed into a separate checkout-shaped directory.
func CaptureProduct(ctx context.Context, component, directory, destination string) (ProductInput, error) {
	var zero ProductInput
	if component == "" || !ValidComponent(component) || !filepath.IsAbs(directory) {
		return zero, fmt.Errorf("assessment repository requires a component and absolute Git root")
	}
	directory, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return zero, err
	}
	top, err := gitText(ctx, directory, "rev-parse", "--show-toplevel")
	if err != nil {
		return zero, err
	}
	isRoot := filepath.Clean(top) == filepath.Clean(directory)
	if !isRoot {
		rel, err := filepath.Rel(directory, filepath.FromSlash(top))
		isRoot = err == nil && rel == "."
	}
	if !isRoot {
		return zero, fmt.Errorf("assessment repository %q must be its Git root (%s)", directory, top)
	}
	head, err := gitText(ctx, directory, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return zero, err
	}
	index, err := gitRun(ctx, directory, gitOptions{Limit: 32 << 20}, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return zero, err
	}
	prior, err := gitRun(ctx, directory, gitOptions{Limit: 32 << 20}, "ls-tree", "-rz", "--name-only", head)
	if err != nil {
		return zero, err
	}
	membership := map[string]bool{}
	for _, list := range [][]byte{index, prior} {
		for name := range strings.SplitSeq(string(list), "\x00") {
			if name != "" {
				membership[name] = true
			}
		}
	}
	paths := make([]string, 0, len(membership))
	for name := range membership {
		paths = append(paths, name)
	}
	sort.Strings(paths)
	root, err := os.OpenRoot(directory)
	if err != nil {
		return zero, err
	}
	defer root.Close()
	if destination != "" {
		if err := os.MkdirAll(destination, 0700); err != nil {
			return zero, err
		}
	}
	files := make([]productFile, 0, len(paths))
	for _, name := range paths {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if !filepath.IsLocal(filepath.FromSlash(name)) || strings.ContainsAny(name, "\\\r\n") {
			return zero, fmt.Errorf("unsupported assessment path %q", name)
		}
		file, err := captureProductFile(root, name, destination)
		if err != nil {
			return zero, fmt.Errorf("assessment repository %s path %q: %w", component, name, err)
		}
		files = append(files, file)
	}
	return ProductInput{Component: component, Root: directory, Head: head, Digest: assessmentDigest(files)}, nil
}

func captureProductFile(root *os.Root, name, destination string) (productFile, error) {
	entry := productFile{Path: name}
	info, err := root.Lstat(name)
	if os.IsNotExist(err) {
		entry.Mode = "deleted"
		return entry, nil
	}
	if err != nil {
		return entry, err
	}
	if !info.Mode().IsRegular() {
		return entry, fmt.Errorf("unsupported linked, nested Git, or nonregular path; configure the participating checkouts separately")
	}
	input, err := root.Open(name)
	if err != nil {
		return entry, err
	}
	defer input.Close()
	h := sha256.New()
	var writer io.Writer = h
	var output *os.File
	permissions := info.Mode().Perm()
	entry.Mode = fmt.Sprintf("%03o", permissions)
	if destination != "" {
		target := filepath.Join(destination, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return entry, err
		}
		output, err = os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, permissions)
		if err != nil {
			return entry, err
		}
		defer output.Close()
		writer = io.MultiWriter(h, output)
	}
	n, err := io.Copy(writer, input)
	if err != nil {
		return entry, err
	}
	current, err := root.Lstat(name)
	if err != nil || n != info.Size() || !os.SameFile(info, current) || !info.ModTime().Equal(current.ModTime()) || info.Size() != current.Size() || info.Mode() != current.Mode() {
		return entry, fmt.Errorf("file changed while capturing inputs")
	}
	if output != nil {
		if err := output.Close(); err != nil {
			return entry, err
		}
	}
	entry.Digest = hex.EncodeToString(h.Sum(nil))
	return entry, nil
}

// CurrentAssessmentSpecTree returns the exact committed specification tree.
// The working tree must agree so that authored changes cannot slip past a plan.
func CurrentAssessmentSpecTree(path string) (string, error) {
	root, err := dedicatedRoot(context.Background(), path)
	if err != nil {
		return "", err
	}
	commit, err := gitText(context.Background(), root, "rev-parse", "--verify", AuthorityRef+"^{commit}")
	if err != nil {
		return "", err
	}
	return assessmentSpecTree(root, commit)
}

func assessmentSpecTree(root, commit string) (string, error) {
	out, err := gitText(context.Background(), root, "rev-parse", "--verify", commit+":"+SpecificationDirectory)
	if err != nil {
		return "", err
	}
	if _, err := gitText(context.Background(), root, "diff", "--quiet", "--no-ext-diff", commit, "--", SpecificationDirectory); err != nil {
		return "", fmt.Errorf("%w: commit or restore authored specification changes before assessing or reconciling", ErrStale)
	}
	untracked, err := gitText(context.Background(), root, "ls-files", "--others", "--exclude-standard", "--", SpecificationDirectory)
	if err != nil {
		return "", err
	}
	if untracked != "" {
		return "", fmt.Errorf("%w: commit or restore untracked specification files before assessing or reconciling", ErrStale)
	}
	return out, nil
}

// CheckAssessmentProducts verifies that the observed product remains available.
func CheckAssessmentProducts(inputs []ProductInput) error {
	for _, input := range inputs {
		got, err := CaptureProduct(context.Background(), input.Component, input.Root, "")
		if err != nil {
			return fmt.Errorf("%w: cannot confirm %s inputs: %v", ErrStale, input.Component, err)
		}
		if got != input {
			return fmt.Errorf("%w: %s inputs changed; run spec diff again", ErrStale, input.Component)
		}
	}
	return nil
}
