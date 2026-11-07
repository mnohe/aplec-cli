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
	"strconv"
	"strings"
	"time"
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
		if !strings.HasPrefix(strings.ToUpper(key), "GIT_") {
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
	full := []string{"--no-replace-objects", "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "commit.gpgSign=false", "-c", "core.fsync=committed", "-c", "core.fsyncMethod=fsync", "-C", root}
	full = append(full, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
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
func dedicatedRootContext(ctx context.Context, path string) (string, error) {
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
	admin, err := gitTextContext(ctx, absolute, "rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir")
	if err != nil {
		return "", err
	}
	dirs := strings.Split(admin, "\n")
	if len(dirs) != 2 || !samePath(dirs[0], filepath.Join(absolute, ".git")) || !samePath(dirs[1], filepath.Join(absolute, ".git")) {
		return "", fmt.Errorf("store does not own its Git common directory")
	}
	top, err := gitTextContext(ctx, absolute, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	if !samePath(top, absolute) {
		return "", fmt.Errorf("store path is not the dedicated Git top level")
	}
	bare, err := gitTextContext(ctx, absolute, "rev-parse", "--is-bare-repository")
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
	listing, err := gitRunContext(ctx, root, nil, nil, "ls-tree", "-r", "-l", "-z", commit)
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
	raw, err := gitRunContext(ctx, root, input, nil, "cat-file", "--batch")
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
	root, err := dedicatedRootContext(ctx, path)
	if err != nil {
		return Authority{}, nil, nil, err
	}
	if symbolic, err := gitTextContext(ctx, root, "symbolic-ref", "-q", AuthorityRef); err == nil && symbolic != "" {
		return Authority{}, nil, nil, fmt.Errorf("authority ref must be direct, not symbolic")
	}
	commit, err := gitTextContext(ctx, root, "rev-parse", "--verify", AuthorityRef+"^{commit}")
	if err != nil {
		return Authority{}, nil, nil, fmt.Errorf("missing Aplec authority ref: %w", err)
	}
	files, err := readTreeContext(ctx, root, commit)
	if err != nil {
		return Authority{}, nil, nil, err
	}
	snapshot, receipts, err := decodeFiles(files)
	if err != nil {
		return Authority{}, nil, nil, err
	}
	snapshot.AuthorityCommit = commit
	snapshot.TaskProblems = submissionProblems(snapshot, receipts)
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
func publishTree(root, parent string, files map[string]canonicalFile, message, actor string, initial ...bool) (published string, err error) {
	if err := validateFileMap(files); err != nil {
		return "", err
	}
	lock, err := lockPublication(root)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	expected := parent
	if len(initial) > 0 && initial[0] {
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
	args := []string{"commit-tree", strings.TrimSpace(string(tree))}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	if strings.TrimSpace(actor) == "" {
		return "", fmt.Errorf("commit attribution is required")
	}
	actor = strings.NewReplacer("\n", " ", "\r", " ", "<", "[", ">", "]").Replace(actor)
	sum := fmt.Sprintf("%x", sha256Bytes([]byte(actor)))
	authorEnv := []string{"GIT_AUTHOR_NAME=" + actor, "GIT_COMMITTER_NAME=" + actor, "GIT_AUTHOR_EMAIL=" + sum[:16] + "@aplec.invalid", "GIT_COMMITTER_EMAIL=" + sum[:16] + "@aplec.invalid"}
	commit, err := gitRun(root, []byte(message+"\n"), authorEnv, args...)
	if err != nil {
		return "", err
	}
	oid := strings.TrimSpace(string(commit))
	old := parent
	if old == "" || len(initial) > 0 && initial[0] {
		old = strings.Repeat("0", len(oid))
	}
	if _, err = gitRun(root, nil, nil, "update-ref", "--no-deref", AuthorityRef, oid, old); err != nil {
		return "", err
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
