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

func gitEnv(extra ...string) []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		identity := slices.Contains([]string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_AUTHOR_DATE", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "GIT_COMMITTER_DATE"}, strings.ToUpper(key))
		if identity || !strings.HasPrefix(strings.ToUpper(key), "GIT_") {
			env = append(env, entry)
		}
	}
	env = append(env, "GIT_NO_LAZY_FETCH=1")
	return append(env, extra...)
}
func gitRun(root string, input []byte, extraEnv []string, args ...string) ([]byte, error) {
	return gitRunContext(context.Background(), root, input, extraEnv, args...)
}
func gitRunContext(ctx context.Context, root string, input []byte, extraEnv []string, args ...string) ([]byte, error) {
	return gitRunContextBound(ctx, root, input, extraEnv, maxCanonicalTreeBytes+32*1024*1024, args...)
}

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

func gitRunContextBound(ctx context.Context, root string, input []byte, extraEnv []string, limit int64, args ...string) ([]byte, error) {
	return gitOutput(ctx, "", []string{"-C", root}, input, extraEnv, limit, args...)
}

func gitOutput(ctx context.Context, directory string, location []string, input []byte, extraEnv []string, limit int64, args ...string) ([]byte, error) {
	full := []string{"--no-replace-objects", "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "commit.gpgSign=false", "-c", "core.fsync=committed", "-c", "core.fsyncMethod=fsync"}
	full = append(full, location...)
	full = append(full, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	processutil.HideWindow(cmd)
	cmd.Dir = directory
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = gitEnv(extraEnv...)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	stderr := gitOutputBuffer{remaining: 1024 * 1024}
	stdout := gitOutputBuffer{remaining: limit}
	cmd.Stderr = &stderr
	cmd.Stdout = &stdout
	err := cmd.Run()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
func gitText(root string, args ...string) (string, error) {
	raw, err := gitRun(root, nil, nil, args...)
	return strings.TrimSpace(string(raw)), err
}
func dedicatedRoot(path string) (string, error) {
	return dedicatedRootContext(context.Background(), path)
}

// An explicit working directory lets a reader stay in its permitted execution
// directory while reading the designated store through its existing read access.
type authorityReader struct {
	directory string
}

func (r authorityReader) run(ctx context.Context, root string, input []byte, args ...string) ([]byte, error) {
	if r.directory == "" {
		return gitRunContext(ctx, root, input, nil, args...)
	}
	location := []string{"--git-dir=" + filepath.Join(root, ".git"), "--work-tree=" + root}
	return gitOutput(ctx, r.directory, location, input, nil, maxCanonicalTreeBytes+32*1024*1024, args...)
}

func (r authorityReader) text(ctx context.Context, root string, args ...string) (string, error) {
	raw, err := r.run(ctx, root, nil, args...)
	return strings.TrimSpace(string(raw)), err
}

func dedicatedRootContext(ctx context.Context, path string) (string, error) {
	return (authorityReader{}).dedicatedRoot(ctx, path)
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
	admin, err := r.text(ctx, absolute, "rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir")
	if err != nil {
		return "", err
	}
	dirs := strings.Split(admin, "\n")
	if len(dirs) != 2 || !samePath(dirs[0], filepath.Join(absolute, ".git")) || !samePath(dirs[1], filepath.Join(absolute, ".git")) {
		return "", fmt.Errorf("store does not own its Git common directory")
	}
	top, err := r.text(ctx, absolute, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	if !samePath(top, absolute) {
		return "", fmt.Errorf("store path is not the dedicated Git top level")
	}
	bare, err := r.text(ctx, absolute, "rev-parse", "--is-bare-repository")
	if err != nil || bare != "false" {
		return "", fmt.Errorf("store must be a dedicated non-bare Git repository")
	}
	return absolute, nil
}
func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
func readTree(root, commit string) (map[string]canonicalFile, error) {
	return readTreeContext(context.Background(), root, commit)
}
func readTreeContext(ctx context.Context, root, commit string) (map[string]canonicalFile, error) {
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
			return nil, fmt.Errorf("store blob size bound exceeded")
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
			return nil, fmt.Errorf("store blob size bound exceeded")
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
func loadAuthority(path string) (Authority, map[string]canonicalFile, []receipt, error) {
	return loadAuthorityContext(context.Background(), path)
}
func loadAuthorityContext(ctx context.Context, path string) (Authority, map[string]canonicalFile, []receipt, error) {
	return (authorityReader{}).load(ctx, path)
}

func (r authorityReader) load(ctx context.Context, path string) (Authority, map[string]canonicalFile, []receipt, error) {
	root, err := r.dedicatedRoot(ctx, path)
	if err != nil {
		return Authority{}, nil, nil, err
	}
	if symbolic, err := r.text(ctx, root, "symbolic-ref", "-q", AuthorityRef); err == nil && symbolic != "" {
		return Authority{}, nil, nil, fmt.Errorf("authority ref must be direct, not symbolic")
	}
	commit, err := r.text(ctx, root, "rev-parse", "--verify", AuthorityRef+"^{commit}")
	if err != nil {
		return Authority{}, nil, nil, fmt.Errorf("missing Aplec authority ref: %w", err)
	}
	files, err := r.readTree(ctx, root, commit)
	if err != nil {
		return Authority{}, nil, nil, err
	}
	snapshot, receipts, err := decodeFiles(files, func(s *Snapshot) error { return r.hydrateSpecifications(ctx, root, commit, files, s) })
	if err != nil {
		return Authority{}, nil, nil, err
	}
	snapshot.AuthorityCommit = commit
	snapshot.ReconciledCommit, err = r.reconciliationTag(ctx, root)
	if err != nil {
		return Authority{}, nil, nil, err
	}
	find := submissionResults(receipts)
	snapshot.proofProblems = dependencyReceiptProblems(snapshot, find)
	snapshot.TaskProblems = taskSubmissionProblems(snapshot, find)
	return Authority{Path: root, Ref: AuthorityRef, Commit: commit, Snapshot: snapshot}, files, receipts, nil
}

// ReadAuthority observes one immutable designated-ref commit. Local checkout/index
// edits and other branches never supply semantic state.
func ReadAuthority(path string) (Authority, error) {
	return ReadAuthorityContext(context.Background(), path)
}
func ReadAuthorityContext(ctx context.Context, path string) (Authority, error) {
	authority, _, _, err := loadAuthorityContext(ctx, path)
	if err != nil {
		return Authority{}, err
	}
	authority.CheckoutWarning = checkoutWarningContext(ctx, authority.Path, authority.Commit)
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
func checkoutWarning(root, commit string) string {
	return checkoutWarningContext(context.Background(), root, commit)
}
func checkoutWarningContext(ctx context.Context, root, commit string) string {
	headRef, err := gitTextContext(ctx, root, "symbolic-ref", "-q", "HEAD")
	if err != nil || headRef != AuthorityRef {
		return "checkout is not on " + AuthorityRef + "; inspect committed authority " + commit + " and preserve local files before switching"
	}
	head, err := gitTextContext(ctx, root, "rev-parse", "HEAD")
	if err != nil || head != commit {
		return "checkout HEAD differs from committed authority " + commit
	}
	dirty, err := gitTextContext(ctx, root, "status", "--porcelain=v1", "--untracked-files=all", "--ignored")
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
	if symbolic, err := gitText(root, "symbolic-ref", "-q", AuthorityRef); err == nil && symbolic != "" {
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
		if _, err = gitRun(root, nil, env, "read-tree", parent); err != nil {
			return "", err
		}
	} else {
		if _, err = gitRun(root, nil, env, "read-tree", "--empty"); err != nil {
			return "", err
		}
	}
	existing := map[string]canonicalFile{}
	if parent != "" {
		existing, err = readTree(root, parent)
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
		oid, err := gitRun(root, file.Data, nil, "hash-object", "-w", "--stdin", "--no-filters")
		if err != nil {
			return "", err
		}
		updates.WriteString(file.Mode + " " + strings.TrimSpace(string(oid)) + "\t" + name + "\x00")
	}
	if updates.Len() > 0 {
		if _, err = gitRun(root, updates.Bytes(), env, "update-index", "-z", "--index-info"); err != nil {
			return "", err
		}
	}
	tree, err := gitRun(root, nil, env, "write-tree")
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
		specTree, e := gitText(root, "rev-parse", "--verify", strings.TrimSpace(string(tree))+":"+SpecificationDirectory)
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
	commit, err := gitRun(root, []byte(message+"\n"), nil, args...)
	if err != nil {
		return "", err
	}
	oid := strings.TrimSpace(string(commit))
	old := parent
	if old == "" || options.Initial {
		old = strings.Repeat("0", len(oid))
	}
	if options.Reconciled == nil {
		if _, err = gitRun(root, nil, nil, "update-ref", "--no-deref", AuthorityRef, oid, old); err != nil {
			return "", err
		}
	} else {
		previous := *options.Reconciled
		if previous == "" {
			previous = strings.Repeat("0", len(oid))
		}
		transaction := "start\nupdate " + AuthorityRef + " " + oid + " " + old + "\nupdate " + ReconciliationRef + " " + oid + " " + previous + "\nprepare\ncommit\n"
		if _, err = gitRun(root, []byte(transaction), nil, "update-ref", "--no-deref", "--stdin"); err != nil {
			current, readErr := gitText(root, "rev-parse", "--verify", AuthorityRef)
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
	if warning := checkoutWarning(root, commit); warning != "" { // HEAD resolves to new ref after CAS; index/worktree still represents parent.
		headRef, _ := gitText(root, "symbolic-ref", "-q", "HEAD")
		if headRef != AuthorityRef {
			return warning
		}
	}
	// The ordinary index must still be exactly the evaluated parent tree. The -m -u
	// update refuses unstaged edits and collisions instead of resetting them.
	if current, err := gitText(root, "rev-parse", "--verify", AuthorityRef); err != nil || current != commit {
		return "committed authority " + commit + "; a newer authority publication exists, so checkout was preserved"
	}
	if parent != "" {
		if _, err := gitRun(root, nil, nil, "diff", "--cached", "--quiet", parent, "--"); err != nil {
			return "committed authority " + commit + "; checkout index changed and was preserved"
		}
		if _, err := gitRun(root, nil, nil, "diff", "--quiet", "--"); err != nil {
			return "committed authority " + commit + "; local tracked edits were preserved"
		}
	}
	untracked, err := gitText(root, "ls-files", "--others", "--exclude-standard")
	ignored, err2 := gitText(root, "ls-files", "--others", "--ignored", "--exclude-standard")
	if err != nil || err2 != nil || untracked != "" || ignored != "" {
		return "committed authority " + commit + "; untracked/ignored checkout files were preserved; inspect before synchronizing"
	}
	args := []string{"read-tree", "-m", "-u"}
	if parent != "" {
		args = append(args, parent, commit)
	} else {
		args = append(args, commit)
	}
	if _, err = gitRun(root, nil, nil, args...); err != nil {
		return "committed authority " + commit + "; checkout update refused local changes; preserve them before synchronizing"
	}
	if current, err := gitText(root, "rev-parse", "--verify", AuthorityRef); err != nil || current != commit {
		return "committed authority " + commit + "; checkout needs synchronization to a newer authority publication"
	}
	return ""
}

func gitTextContext(ctx context.Context, root string, args ...string) (string, error) {
	raw, err := gitRunContext(ctx, root, nil, nil, args...)
	return strings.TrimSpace(string(raw)), err
}
