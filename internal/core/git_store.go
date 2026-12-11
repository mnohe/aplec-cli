package core

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mnohe/aplec/internal/processutil"
)

const AuthorityRef = "refs/heads/aplec"

type Authority struct {
	Path            string   `json:"path"`
	Ref             string   `json:"ref"`
	Commit          string   `json:"commit"`
	Snapshot        Snapshot `json:"snapshot"`
	CheckoutWarning string   `json:"checkout_warning,omitempty"`
}

// gitProcesses counts Git processes started by this package. Tests use it to
// keep the number of launches on read paths from growing unnoticed.
var gitProcesses atomic.Int64

// gitPreservedVariables are the inherited GIT_* variables a child process keeps.
// Identity variables supply commit attribution. Tracing variables only add
// diagnostic output, so keeping them lets operators measure Aplec's Git use
// without changing which repository, objects or configuration Git reads.
var gitPreservedVariables = []string{
	"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_AUTHOR_DATE",
	"GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "GIT_COMMITTER_DATE",
	"GIT_TRACE", "GIT_TRACE2", "GIT_TRACE2_EVENT", "GIT_TRACE2_PERF", "GIT_TRACE_PERFORMANCE",
}

func gitEnv(extra ...string) []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if !strings.HasPrefix(key, "GIT_") || slices.Contains(gitPreservedVariables, key) {
			env = append(env, entry)
		}
	}
	env = append(env, "GIT_NO_LAZY_FETCH=1")
	return append(env, extra...)
}

// gitOptions are the optional settings of one Git process. The zero value runs
// Git in the store with empty input and the default output bound.
type gitOptions struct {
	// Input is supplied on standard input when it is not nil.
	Input []byte
	// Env adds variables to the sanitized environment from gitEnv.
	Env []string
	// Limit bounds standard output; zero means defaultGitOutputLimit.
	Limit int64
	// Dir is the working directory of the process; empty inherits it.
	Dir string
	// Location replaces the default "-C root" repository selection.
	Location []string
}

// defaultGitOutputLimit admits a complete canonical tree plus Git's framing.
const defaultGitOutputLimit = maxCanonicalTreeBytes + 32*1024*1024

type gitOutputBuffer struct {
	buffer    bytes.Buffer
	remaining int64
}

func (b *gitOutputBuffer) Bytes() []byte  { return b.buffer.Bytes() }
func (b *gitOutputBuffer) String() string { return b.buffer.String() }

func (b *gitOutputBuffer) Write(p []byte) (int, error) {
	if int64(len(p)) > b.remaining {
		return 0, fmt.Errorf("Git output size bound exceeded")
	}
	n, err := b.buffer.Write(p)
	b.remaining -= int64(n)
	return n, err
}

// gitRun runs one Git command for the repository at root and returns its
// standard output. Every process uses the same safety configuration and
// sanitized environment, and is counted in gitProcesses.
func gitRun(ctx context.Context, root string, opts gitOptions, args ...string) ([]byte, error) {
	full := []string{"--no-replace-objects", "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "commit.gpgSign=false", "-c", "core.fsync=committed", "-c", "core.fsyncMethod=fsync"}
	if opts.Location != nil {
		full = append(full, opts.Location...)
	} else {
		full = append(full, "-C", root)
	}
	full = append(full, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	processutil.HideWindow(cmd)
	cmd.Dir = opts.Dir
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = gitEnv(opts.Env...)
	if opts.Input != nil {
		cmd.Stdin = bytes.NewReader(opts.Input)
	}
	limit := opts.Limit
	if limit == 0 {
		limit = defaultGitOutputLimit
	}
	stderr := gitOutputBuffer{remaining: 1024 * 1024}
	stdout := gitOutputBuffer{remaining: limit}
	cmd.Stderr = &stderr
	cmd.Stdout = &stdout
	gitProcesses.Add(1)
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// gitText runs one Git command for the repository at root and returns its
// output without surrounding whitespace.
func gitText(ctx context.Context, root string, args ...string) (string, error) {
	raw, err := gitRun(ctx, root, gitOptions{}, args...)
	return strings.TrimSpace(string(raw)), err
}

// dedicatedRoot validates that path is a dedicated store repository and
// returns its absolute path.
func dedicatedRoot(ctx context.Context, path string) (string, error) {
	return (authorityReader{}).dedicatedRoot(ctx, path)
}

// An explicit working directory lets a reader stay in its permitted execution
// directory while reading the designated store through its existing read access.
type authorityReader struct {
	directory string
}

func (r authorityReader) run(ctx context.Context, root string, input []byte, args ...string) ([]byte, error) {
	opts := gitOptions{Input: input}
	if r.directory != "" {
		opts.Dir = r.directory
		opts.Location = []string{"--git-dir=" + filepath.Join(root, ".git"), "--work-tree=" + root}
	}
	return gitRun(ctx, root, opts, args...)
}

func (r authorityReader) text(ctx context.Context, root string, args ...string) (string, error) {
	raw, err := r.run(ctx, root, nil, args...)
	return strings.TrimSpace(string(raw)), err
}

func (r authorityReader) dedicatedRoot(ctx context.Context, path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	absolute = filepath.Clean(absolute)
	info, err := os.Lstat(absolute)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("store must be an unlinked dedicated Git directory")
	}
	gitInfo, err := os.Lstat(filepath.Join(absolute, ".git"))
	if err != nil || !gitInfo.IsDir() || gitInfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("store must own its .git directory; parent repositories and linked worktrees are not stores")
	}
	if _, e := os.Lstat(filepath.Join(absolute, ".git", "commondir")); e == nil {
		return "", fmt.Errorf("store must not share a Git common directory")
	}
	if r.directory != "" {
		// --work-tree overrides these configuration values. Check the original
		// topology before trusting the explicit Git locations.
		bare, err := r.text(ctx, absolute, "config", "--type=bool", "--default=false", "--get", "core.bare")
		if err != nil {
			return "", err
		}
		if bare != "false" {
			return "", fmt.Errorf("store must be a dedicated non-bare Git repository")
		}
		worktree, err := r.text(ctx, absolute, "config", "--path", "--default="+absolute, "--get", "core.worktree")
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(worktree) {
			worktree = filepath.Join(absolute, ".git", worktree)
		}
		if !samePath(worktree, absolute) {
			return "", fmt.Errorf("configured Git worktree differs from the dedicated store")
		}
	}
	// One rev-parse answers every topology question; it prints one line per
	// option, in the order the options are given.
	topology, err := r.text(ctx, absolute, "rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir", "--is-bare-repository", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("inspect store repository %s: %w", absolute, err)
	}
	lines := strings.Split(topology, "\n")
	if len(lines) != 4 {
		return "", fmt.Errorf("inspect store repository %s: unexpected rev-parse output", absolute)
	}
	gitDir, commonDir, bare, top := lines[0], lines[1], lines[2], lines[3]
	ownGitDir := filepath.Join(absolute, ".git")
	if !samePath(gitDir, ownGitDir) || !samePath(commonDir, ownGitDir) {
		return "", fmt.Errorf("store does not own its Git common directory")
	}
	if bare != "false" {
		return "", fmt.Errorf("store must be a dedicated non-bare Git repository")
	}
	if !samePath(top, absolute) {
		return "", fmt.Errorf("store path is not the dedicated Git top level")
	}
	return absolute, nil
}
func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// readTree reads every file at commit in the store repository at root.
func readTree(ctx context.Context, root, commit string) (map[string]canonicalFile, error) {
	return (authorityReader{}).readTree(ctx, root, commit)
}

func (r authorityReader) readTree(ctx context.Context, root, commit string, selectedPaths ...string) (map[string]canonicalFile, error) {
	args := []string{"ls-tree", "-r", "-l", "-z", commit}
	if len(selectedPaths) > 0 {
		args = append(args, "--")
		args = append(args, selectedPaths...)
	}
	listing, err := r.run(ctx, root, nil, args...)
	if err != nil {
		return nil, err
	}
	files := map[string]canonicalFile{}
	var declaredTotal int64
	var ids []string
	var paths []string
	var modes []string
	for _, record := range bytes.Split(listing, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		meta, name, ok := strings.Cut(string(record), "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 4 || fields[1] != "blob" || !safeGitPath(name) {
			return nil, fmt.Errorf("unsupported or unsafe Git tree member")
		}
		if fields[0] != "100644" && fields[0] != "100755" && fields[0] != "120000" {
			return nil, fmt.Errorf("unsupported Git file mode")
		}
		size, e := strconv.ParseInt(fields[3], 10, 64)
		if e != nil || size < 0 || size > maxCanonicalFileBytes {
			return nil, fmt.Errorf("store blob size bound exceeded by %s", name)
		}
		declaredTotal += size
		if declaredTotal > maxCanonicalTreeBytes {
			return nil, fmt.Errorf("canonical tree size bound exceeded before blob read")
		}
		ids = append(ids, fields[2])
		paths = append(paths, name)
		modes = append(modes, fields[0])
		if len(ids) > 100000 {
			return nil, fmt.Errorf("store tree exceeds file bound")
		}
	}
	if len(ids) == 0 {
		if err := validateFileMap(files); err != nil {
			return nil, err
		}
		return files, nil
	}
	input := []byte(strings.Join(ids, "\n") + "\n")
	raw, err := r.run(ctx, root, input, "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	reader := bufio.NewReader(bytes.NewReader(raw))
	var total int64
	for i := range ids {
		header, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[0] != ids[i] || fields[1] != "blob" {
			return nil, fmt.Errorf("invalid Git blob response")
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		total += size
		if err != nil || size < 0 || size > maxCanonicalFileBytes || total > maxCanonicalTreeBytes {
			return nil, fmt.Errorf("store blob size bound exceeded by %s", paths[i])
		}
		data := make([]byte, size)
		if _, err = io.ReadFull(reader, data); err != nil {
			return nil, err
		}
		if b, err := reader.ReadByte(); err != nil || b != '\n' {
			return nil, fmt.Errorf("invalid Git blob separator")
		}
		files[paths[i]] = canonicalFile{modes[i], data}
	}
	if err := validateFileMap(files); err != nil {
		return nil, err
	}
	return files, nil
}

// loadAuthority reads and decodes the committed authority of the store at path.
func loadAuthority(ctx context.Context, path string) (Authority, map[string]canonicalFile, []receipt, error) {
	return (authorityReader{}).load(ctx, path)
}

func (r authorityReader) load(ctx context.Context, path string) (Authority, map[string]canonicalFile, []receipt, error) {
	root, err := r.dedicatedRoot(ctx, path)
	if err != nil {
		return Authority{}, nil, nil, err
	}
	refs, err := r.refs(ctx, root)
	if err != nil {
		return Authority{}, nil, nil, err
	}
	commit := refs.Authority
	files, err := r.readTree(ctx, root, commit)
	if err != nil {
		return Authority{}, nil, nil, err
	}
	snapshot, receipts, err := decodeFiles(files, func(s *Snapshot) error { return r.hydrateSpecifications(ctx, root, commit, files, s) })
	if err != nil {
		return Authority{}, nil, nil, err
	}
	snapshot.AuthorityCommit = commit
	snapshot.ReconciledCommit = refs.Reconciled
	find := submissionResults(receipts)
	snapshot.proofProblems = dependencyReceiptProblems(snapshot, find)
	snapshot.TaskProblems = taskSubmissionProblems(snapshot, find)
	return Authority{Path: root, Ref: AuthorityRef, Commit: commit, Snapshot: snapshot}, files, receipts, nil
}

// storeRefs are the commits named by the references that define a store's
// committed state. Reconciled is empty when no reconciliation has been recorded.
type storeRefs struct {
	Authority  string
	Reconciled string
}

// refs reads the authority ref and the reconciliation tag with one Git process.
// Both must be direct references to commits: a symbolic reference could be
// redirected without a publication, and an annotated reconciliation tag is not
// a supported marker.
func (r authorityReader) refs(ctx context.Context, root string) (storeRefs, error) {
	raw, err := r.text(ctx, root, "for-each-ref", "--format=%(refname) %(objectname) %(objecttype) %(symref)", AuthorityRef, ReconciliationRef)
	if err != nil {
		return storeRefs{}, fmt.Errorf("read store refs in %s: %w", root, err)
	}
	var refs storeRefs
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != AuthorityRef && fields[0] != ReconciliationRef {
			continue // The patterns also match refs nested below these names.
		}
		symbolic := len(fields) == 4
		switch fields[0] {
		case AuthorityRef:
			if symbolic {
				return storeRefs{}, fmt.Errorf("authority ref must be direct, not symbolic")
			}
			if len(fields) != 3 || fields[2] != "commit" {
				return storeRefs{}, fmt.Errorf("missing Aplec authority ref: %s does not name a commit", AuthorityRef)
			}
			refs.Authority = fields[1]
		case ReconciliationRef:
			if symbolic {
				return storeRefs{}, fmt.Errorf("reconciliation tag must be direct")
			}
			if len(fields) != 3 || fields[2] != "commit" {
				return storeRefs{}, fmt.Errorf("reconciliation marker must be a lightweight commit tag")
			}
			refs.Reconciled = fields[1]
		}
	}
	if refs.Authority == "" {
		return storeRefs{}, fmt.Errorf("missing Aplec authority ref: %s not found in %s", AuthorityRef, root)
	}
	return refs, nil
}

// authorityUnchanged reports whether a store's refs still name the commits a
// snapshot was loaded from. Rechecking costs one Git process, where reloading
// the snapshot reads and decodes every record again.
func authorityUnchanged(root string, s Snapshot) (bool, error) {
	refs, err := (authorityReader{}).refs(context.Background(), root)
	if err != nil {
		return false, err
	}
	return refs.Authority == s.AuthorityCommit && refs.Reconciled == s.ReconciledCommit, nil
}

// ReadAuthority observes one immutable designated-ref commit. Local checkout/index
// edits and other branches never supply semantic state.
func ReadAuthority(path string) (Authority, error) {
	return ReadAuthorityContext(context.Background(), path)
}
func ReadAuthorityContext(ctx context.Context, path string) (Authority, error) {
	authority, _, _, err := loadAuthority(ctx, path)
	if err != nil {
		return Authority{}, err
	}
	authority.CheckoutWarning = checkoutWarning(ctx, authority.Path, authority.Commit)
	return authority, nil
}

// ReadCommittedAuthorityFrom reads the designated ref with Git processes
// running in directory. It only examines committed objects and repository
// metadata, so its result carries no checkout status or index warning.
func ReadCommittedAuthorityFrom(ctx context.Context, path, directory string) (Authority, error) {
	if !filepath.IsAbs(path) || !filepath.IsAbs(directory) {
		return Authority{}, fmt.Errorf("store and Git working directory must be absolute")
	}
	authority, _, _, err := (authorityReader{directory: directory}).load(ctx, path)
	return authority, err
}

// checkoutWarning describes how the checkout at root differs from the
// committed authority, or returns "" when it matches commit exactly.
func checkoutWarning(ctx context.Context, root, commit string) string {
	headRef, err := gitText(ctx, root, "symbolic-ref", "-q", "HEAD")
	if err != nil || headRef != AuthorityRef {
		return "checkout is not on " + AuthorityRef + "; inspect committed authority " + commit + " and preserve local files before switching"
	}
	head, err := gitText(ctx, root, "rev-parse", "HEAD")
	if err != nil || head != commit {
		return "checkout HEAD differs from committed authority " + commit
	}
	dirty, err := gitText(ctx, root, "status", "--porcelain=v1", "--untracked-files=all", "--ignored")
	if err != nil || dirty != "" {
		return "checkout or index has local/ignored files; committed authority is " + commit + "; preserve local files before synchronizing"
	}
	return ""
}

type gitPublication struct {
	Initial        bool
	SpecRevisionID string
	Reconciled     *string // Original lightweight-tag object ID; empty means absent.
}

func publishTree(root, parent string, files map[string]canonicalFile, message, _ string, initial ...bool) (string, error) {
	return publishGitTree(root, parent, files, message, gitPublication{Initial: len(initial) > 0 && initial[0]})
}

func publishGitTree(root, parent string, files map[string]canonicalFile, message string, options gitPublication) (published string, err error) {
	if err := validateFileMap(files); err != nil {
		return "", err
	}
	lock, err := lockPublication(root)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	expected := parent
	if options.Initial {
		expected = ""
	}
	// Inspect failures only while the evaluated parent is still known. Permission
	// errors at a stable ref are genuine failures, never evidence of contention.
	defer func() {
		if err != nil {
			err = publicationFailure(root, expected, err)
		}
	}()
	if symbolic, err := gitText(context.Background(), root, "symbolic-ref", "-q", AuthorityRef); err == nil && symbolic != "" {
		return "", fmt.Errorf("authority ref must be direct, not symbolic")
	}
	current, err := authorityRefValue(root)
	if err != nil {
		return "", err
	}
	if current != expected {
		return "", fmt.Errorf("%w: authority changed before object publication", ErrStale)
	}
	if options.Reconciled != nil {
		actual, e := (authorityReader{}).reconciliationTag(context.Background(), root)
		if e != nil {
			return "", e
		}
		if actual != *options.Reconciled {
			return "", fmt.Errorf("%w: reconciliation tag changed", ErrStale)
		}
	}
	gitDir := filepath.Join(root, ".git")
	temp, err := os.CreateTemp(gitDir, "aplec-index-*")
	if err != nil {
		return "", err
	}
	index := temp.Name()
	temp.Close()
	os.Remove(index)
	defer os.Remove(index)
	env := []string{"GIT_INDEX_FILE=" + index}
	if parent != "" {
		if _, err = gitRun(context.Background(), root, gitOptions{Env: env}, "read-tree", parent); err != nil {
			return "", err
		}
	} else {
		if _, err = gitRun(context.Background(), root, gitOptions{Env: env}, "read-tree", "--empty"); err != nil {
			return "", err
		}
	}
	existing := map[string]canonicalFile{}
	if parent != "" {
		existing, err = readTree(context.Background(), root, parent)
		if err != nil {
			return "", err
		}
	}
	var updates bytes.Buffer
	for name := range existing {
		if _, ok := files[name]; !ok {
			updates.WriteString("0 " + strings.Repeat("0", func() int {
				if len(parent) == 64 {
					return 64
				}
				return 40
			}()) + "\t" + name + "\x00")
		}
	}
	for name, file := range files {
		if prior, ok := existing[name]; ok && prior.Mode == file.Mode && bytes.Equal(prior.Data, file.Data) {
			continue
		}
		oid, err := gitRun(context.Background(), root, gitOptions{Input: file.Data}, "hash-object", "-w", "--stdin", "--no-filters")
		if err != nil {
			return "", err
		}
		updates.WriteString(file.Mode + " " + strings.TrimSpace(string(oid)) + "\t" + name + "\x00")
	}
	if updates.Len() > 0 {
		if _, err = gitRun(context.Background(), root, gitOptions{Input: updates.Bytes(), Env: env}, "update-index", "-z", "--index-info"); err != nil {
			return "", err
		}
	}
	tree, err := gitRun(context.Background(), root, gitOptions{Env: env}, "write-tree")
	if err != nil {
		return "", err
	}
	if strings.ContainsRune(message, 0) {
		return "", fmt.Errorf("Git commit message cannot contain NUL")
	}
	if options.SpecRevisionID != "" {
		if !validSpecRevisionID(options.SpecRevisionID) {
			return "", fmt.Errorf("invalid specification revision ID")
		}
		specTree, e := gitText(context.Background(), root, "rev-parse", "--verify", strings.TrimSpace(string(tree))+":"+SpecificationDirectory)
		if e != nil {
			return "", fmt.Errorf("durable specification reference requires a specs/ tree: %w", e)
		}
		message += "\nSpec-Revision-ID: " + options.SpecRevisionID + "\nSpec-Tree: " + specTree
	}
	args := []string{"commit-tree", strings.TrimSpace(string(tree))}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	// Git resolves the caller's configured identity. Aplec never manufactures an
	// author from coordination labels; Git identity itself is not authentication.
	commit, err := gitRun(context.Background(), root, gitOptions{Input: []byte(message + "\n")}, args...)
	if err != nil {
		return "", err
	}
	oid := strings.TrimSpace(string(commit))
	old := parent
	if old == "" || options.Initial {
		old = strings.Repeat("0", len(oid))
	}
	if options.Reconciled == nil {
		if _, err = gitRun(context.Background(), root, gitOptions{}, "update-ref", "--no-deref", AuthorityRef, oid, old); err != nil {
			return "", err
		}
	} else {
		previous := *options.Reconciled
		if previous == "" {
			previous = strings.Repeat("0", len(oid))
		}
		transaction := "start\nupdate " + AuthorityRef + " " + oid + " " + old + "\nupdate " + ReconciliationRef + " " + oid + " " + previous + "\nprepare\ncommit\n"
		if _, err = gitRun(context.Background(), root, gitOptions{Input: []byte(transaction)}, "update-ref", "--no-deref", "--stdin"); err != nil {
			current, readErr := gitText(context.Background(), root, "rev-parse", "--verify", AuthorityRef)
			tag, tagErr := (authorityReader{}).reconciliationTag(context.Background(), root)
			if readErr == nil && tagErr == nil && (current != expected || tag != *options.Reconciled) {
				return "", fmt.Errorf("%w: authority or reconciliation tag changed during publication", ErrStale)
			}
			return "", err
		}
	}
	return oid, nil
}
func materialize(root, parent, commit string) string {
	if warning := checkoutWarning(context.Background(), root, commit); warning != "" { // HEAD resolves to new ref after CAS; index/worktree still represents parent.
		headRef, _ := gitText(context.Background(), root, "symbolic-ref", "-q", "HEAD")
		if headRef != AuthorityRef {
			return warning
		}
	}
	// The ordinary index must still be exactly the evaluated parent tree. The -m -u
	// update refuses unstaged edits and collisions instead of resetting them.
	if current, err := gitText(context.Background(), root, "rev-parse", "--verify", AuthorityRef); err != nil || current != commit {
		return "committed authority " + commit + "; a newer authority publication exists, so checkout was preserved"
	}
	if parent != "" {
		if _, err := gitRun(context.Background(), root, gitOptions{}, "diff", "--cached", "--quiet", parent, "--"); err != nil {
			return "committed authority " + commit + "; checkout index changed and was preserved"
		}
		if _, err := gitRun(context.Background(), root, gitOptions{}, "diff", "--quiet", "--"); err != nil {
			return "committed authority " + commit + "; local tracked edits were preserved"
		}
	}
	untracked, err := gitText(context.Background(), root, "ls-files", "--others", "--exclude-standard")
	ignored, err2 := gitText(context.Background(), root, "ls-files", "--others", "--ignored", "--exclude-standard")
	if err != nil || err2 != nil || untracked != "" || ignored != "" {
		return "committed authority " + commit + "; untracked/ignored checkout files were preserved; inspect before synchronizing"
	}
	args := []string{"read-tree", "-m", "-u"}
	if parent != "" {
		args = append(args, parent, commit)
	} else {
		args = append(args, commit)
	}
	if _, err = gitRun(context.Background(), root, gitOptions{}, args...); err != nil {
		return "committed authority " + commit + "; checkout update refused local changes; preserve them before synchronizing"
	}
	if current, err := gitText(context.Background(), root, "rev-parse", "--verify", AuthorityRef); err != nil || current != commit {
		return "committed authority " + commit + "; checkout needs synchronization to a newer authority publication"
	}
	return ""
}
