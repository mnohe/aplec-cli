// Package tasktools executes named, locally configured inspection and
// environment adapters. It contains no product- or company-specific commands.
package tasktools

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/pathutil"
	"github.com/mnohe/aplec/internal/processutil"
)

type Command struct {
	Executable string   `json:"executable"`
	Args       []string `json:"args,omitempty"`
}

// Spec is an executable adapter. Preparation must supply a separate readiness
// command; a startup exit code alone is not treated as environment readiness.
type Spec struct {
	Name           string   `json:"name"`
	Kind           string   `json:"kind"` // inspect, check, prepare, cleanup
	Command        Command  `json:"command"`
	Readiness      *Command `json:"readiness,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

type Config struct {
	Tools []Spec `json:"tools"`
}

type Observation struct {
	StoreID   string    `json:"store_id"`
	Commit    string    `json:"authority_commit"`
	Revision  int64     `json:"revision"`
	Task      core.Task `json:"task"`
	Directory string    `json:"directory"`
}

type Artifact struct {
	Root   string `json:"root"`
	Head   string `json:"head"`
	Digest string `json:"sha256"`
	Dirty  bool   `json:"dirty"`
}

type Result struct {
	Tool        string      `json:"tool"`
	Kind        string      `json:"kind"`
	Observation Observation `json:"observation"`
	Artifact    Artifact    `json:"artifact"`
	StartedAt   string      `json:"started_at"`
	EndedAt     string      `json:"ended_at"`
	Status      string      `json:"status"`
	Error       string      `json:"error,omitempty"`
	Log         string      `json:"log"`
	Receipt     string      `json:"receipt"`
	Truncated   bool        `json:"truncated,omitempty"`
}

// Executor owns process cancellation and containment. A frontend supplies its
// platform executor; tests and future hosts can provide compatible adapters.
type Executor func(context.Context, *exec.Cmd) error

// Mutation turns retained execution evidence into a fenced domain operation.
// Check commands do not invent provider verification; only a matching named
// manual-action check may record its own explicit passed/failed result.
func Mutation(result Result, actor, operation string) (core.Request, error) {
	if result.Receipt == "" {
		return core.Request{}, fmt.Errorf("tool execution has no retained receipt")
	}
	data, err := os.ReadFile(result.Receipt)
	if err != nil {
		return core.Request{}, err
	}
	observation := result.Observation
	reason := "Tool " + result.Tool + ": " + result.Status
	if result.Error != "" {
		reason += " | " + result.Error
	}
	request := core.Request{OperationID: operation, Action: "task.note", ExecutionKey: actor, TaskID: observation.Task.ID, ExpectedRevision: &observation.Revision, ExpectedCommit: observation.Commit,
		Reason: reason, Evidence: []core.Evidence{{Kind: "tool." + result.Kind, Summary: "Artifact " + result.Artifact.Digest, Reference: fmt.Sprintf("sha256:%x %s", sha256.Sum256(data), result.Receipt)}}}
	if observation.Task.WaitGate != nil {
		request.GateID = observation.Task.WaitGate.ID
	}
	if action := observation.Task.Action; action != nil && action.Performed && action.Check == result.Tool && result.Kind == "check" {
		request.Action, request.CheckName = "task.action.check", result.Tool
		request.Outcome = "failed"
		if result.Status == "passed" {
			request.Outcome = "passed"
		}
	} else if observation.Task.Submitted && observation.Task.Claim == nil && (observation.Task.State == "ready" || observation.Task.State == "waiting") {
		if result.Kind == "prepare" || result.Kind == "cleanup" {
			request.Action, request.Outcome = "task.environment", "cleared"
			if result.Kind == "prepare" && result.Status == "passed" {
				request.Outcome = "passed"
			}
		}
	}
	return request, nil
}

func git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "-C", dir}, args...)...)
	processutil.HideWindow(command)
	data, err := command.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("observe product checkout: %w: %s", err, strings.TrimSpace(string(data)))
	}
	return data, nil
}

// ObserveArtifact hashes HEAD, tracked files and nonignored untracked files.
// The bounded snapshot detects ordinary source changes during a tool run.
func ObserveArtifact(ctx context.Context, directory string) (Artifact, error) {
	var result Artifact
	root, err := git(ctx, directory, "rev-parse", "--show-toplevel")
	if err != nil {
		return result, err
	}
	directory, err = filepath.Abs(strings.TrimSpace(string(root)))
	if err != nil {
		return result, err
	}
	physicalRoot, err := pathutil.Resolve(directory)
	if err != nil {
		return result, err
	}
	result.Root = directory
	head, err := git(ctx, directory, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return result, err
	}
	result.Head = strings.TrimSpace(string(head))
	status, err := git(ctx, directory, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return result, err
	}
	result.Dirty = len(status) != 0
	listed, err := git(ctx, directory, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return result, err
	}
	files := strings.Split(strings.TrimSuffix(string(listed), "\x00"), "\x00")
	sort.Strings(files)
	hash := sha256.New()
	_, _ = io.WriteString(hash, result.Head)
	var total int64
	previous := ""
	for _, name := range files {
		if name == "" || name == previous {
			continue
		}
		previous = name
		if err := ctx.Err(); err != nil {
			return result, err
		}
		path := filepath.Join(directory, filepath.FromSlash(name))
		relative, err := filepath.Rel(directory, path)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
			return result, fmt.Errorf("artifact path escapes checkout")
		}
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			_, _ = io.WriteString(hash, "deleted\x00"+name+"\x00")
			continue
		}
		if err != nil {
			return result, err
		}
		if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return result, fmt.Errorf("unsupported artifact entry %s", name)
		}
		physicalParent, err := pathutil.Resolve(filepath.Dir(path))
		if err != nil {
			return result, err
		}
		if !artifactParentWithin(physicalRoot, physicalParent) {
			return result, fmt.Errorf("artifact parent is outside the physical checkout")
		}
		total += info.Size()
		if total > 128<<20 {
			return result, fmt.Errorf("artifact snapshot exceeds 128 MiB")
		}
		var data []byte
		if info.Mode()&os.ModeSymlink != 0 {
			value, e := os.Readlink(path)
			data, err = []byte(value), e
		} else {
			data, err = os.ReadFile(path)
		}
		if err != nil {
			return result, err
		}
		_ = binary.Write(hash, binary.LittleEndian, uint64(len(name)))
		_, _ = io.WriteString(hash, name)
		_ = binary.Write(hash, binary.LittleEndian, uint64(info.Mode()))
		_ = binary.Write(hash, binary.LittleEndian, uint64(len(data)))
		_, _ = hash.Write(data)
	}
	result.Digest = hex.EncodeToString(hash.Sum(nil))
	return result, nil
}

func artifactParentWithin(root, parent string) bool {
	relative, err := filepath.Rel(root, parent)
	return err == nil && !filepath.IsAbs(relative) && relative != ".." &&
		!strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

type boundedLog struct {
	file      *os.File
	remaining int
	truncated bool
}

func (log *boundedLog) Write(data []byte) (int, error) {
	n := len(data)
	keep := min(n, log.remaining)
	if keep > 0 {
		if _, err := log.file.Write(data[:keep]); err != nil {
			return 0, err
		}
		log.remaining -= keep
	}
	if keep != n {
		log.truncated = true
	}
	return n, nil
}

// Run retains a success or failure receipt and output log. Preparation and checks
// operate on the observed artifact; changes during execution invalidate success.
func Run(ctx context.Context, spec Spec, observation Observation, evidenceDir string, execute Executor) (result Result, err error) {
	return run(ctx, spec, observation, evidenceDir, execute, true)
}

// RunLiteral executes commands whose placeholders have already been expanded by
// the frontend. Inserted prompt text and paths are never interpreted again.
func RunLiteral(ctx context.Context, spec Spec, observation Observation, evidenceDir string, execute Executor) (Result, error) {
	return run(ctx, spec, observation, evidenceDir, execute, false)
}

func run(ctx context.Context, spec Spec, observation Observation, evidenceDir string, execute Executor, expand bool) (result Result, err error) {
	result = Result{Tool: spec.Name, Kind: spec.Kind, Observation: observation, StartedAt: time.Now().UTC().Format(time.RFC3339Nano), Status: "failed"}
	if spec.Name == "" || spec.Command.Executable == "" || execute == nil {
		return result, fmt.Errorf("tool needs a name, executable and process executor")
	}
	if spec.Kind != "inspect" && spec.Kind != "check" && spec.Kind != "prepare" && spec.Kind != "cleanup" {
		return result, fmt.Errorf("unknown tool kind %q", spec.Kind)
	}
	if spec.Kind == "prepare" && (spec.Readiness == nil || spec.Readiness.Executable == "") {
		return result, fmt.Errorf("preparation requires an explicit readiness command")
	}
	if spec.Readiness != nil && spec.Readiness.Executable == "" {
		return result, fmt.Errorf("readiness needs an executable")
	}
	if !filepath.IsAbs(observation.Directory) {
		return result, fmt.Errorf("tool directory must be absolute")
	}
	if spec.TimeoutSeconds < 0 {
		return result, fmt.Errorf("tool timeout must be nonnegative")
	}
	limit := spec.TimeoutSeconds
	if limit == 0 {
		limit = 300
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(limit)*time.Second)
	defer cancel()
	if err := os.MkdirAll(evidenceDir, 0700); err != nil {
		return result, err
	}
	logFile, err := os.CreateTemp(evidenceDir, "tool-*.log")
	if err != nil {
		return result, err
	}
	result.Log, result.Receipt = logFile.Name(), strings.TrimSuffix(logFile.Name(), ".log")+".json"
	log := &boundedLog{file: logFile, remaining: 2 << 20}
	defer func() {
		result.EndedAt, result.Truncated = time.Now().UTC().Format(time.RFC3339Nano), log.truncated
		if closeErr := logFile.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
			result.Status = "failed"
		}
		if err != nil {
			result.Error = err.Error()
		}
		data, encodeErr := json.MarshalIndent(result, "", "  ")
		if encodeErr == nil {
			encodeErr = os.WriteFile(result.Receipt, append(data, '\n'), 0600)
		}
		if encodeErr != nil {
			err = errors.Join(err, fmt.Errorf("retain tool receipt: %w", encodeErr))
			result.Status = "failed"
		}
	}()
	result.Artifact, err = ObserveArtifact(ctx, observation.Directory)
	if err != nil {
		return result, err
	}
	if output := observation.Task.Output; output != nil && output.Kind == "git_commit" && (output.Value != result.Artifact.Head || result.Artifact.Dirty) {
		return result, fmt.Errorf("checkout does not match the task's immutable submitted commit")
	}
	run := func(command Command) error {
		replace := strings.NewReplacer("{worktree}", observation.Directory, "{task}", observation.Task.ID, "{store_id}", observation.StoreID)
		args := make([]string, len(command.Args))
		for i, arg := range command.Args {
			args[i] = arg
			if expand {
				args[i] = replace.Replace(arg)
			}
		}
		process := exec.Command(command.Executable, args...)
		process.Dir = observation.Directory
		process.Stdout, process.Stderr = log, log
		return execute(ctx, process)
	}
	if err = run(spec.Command); err != nil {
		return result, err
	}
	if spec.Readiness != nil {
		if err = run(*spec.Readiness); err != nil {
			return result, fmt.Errorf("readiness: %w", err)
		}
	}
	after, err := ObserveArtifact(ctx, observation.Directory)
	if err != nil {
		return result, err
	}
	if after != result.Artifact {
		return result, fmt.Errorf("product artifact changed during tool execution")
	}
	result.Status = "passed"
	return result, nil
}
