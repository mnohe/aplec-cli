package agentcli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/mnohe/aplec/internal/runner"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type budget struct {
	mu     sync.Mutex
	n, max int64
}

func (b *budget) take(n int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.n += int64(n)
	if b.n > b.max {
		return fmt.Errorf("provider output exceeded %d bytes", b.max)
	}
	return nil
}

type boundedLog struct {
	file   *os.File
	budget *budget
}

func (l boundedLog) Write(p []byte) (int, error) {
	if e := l.budget.take(len(p)); e != nil {
		return 0, e
	}
	return l.file.Write(p)
}

type events struct {
	measurement *UsageRecord
	recordUsage func(int64)
	tokens      int64
	file        *os.File
	budget      *budget
	provider    string
	retained    func(string) error
	pending     []byte
	final       *Outcome
	failure     error
	completed   bool
}

func (e *events) Write(p []byte) (int, error) {
	if err := e.budget.take(len(p)); err != nil {
		return 0, err
	}
	if _, err := e.file.Write(p); err != nil {
		return 0, err
	}
	e.pending = append(e.pending, p...)
	for {
		line, rest, found := bytes.Cut(e.pending, []byte{'\n'})
		if !found {
			break
		}
		if err := e.line(line); err != nil {
			e.failure = err
			return 0, err
		}
		e.pending = rest
	}
	return len(p), nil
}
func (e *events) flush() error {
	if e.failure != nil {
		return e.failure
	}
	if len(bytes.TrimSpace(e.pending)) > 0 {
		if err := e.line(e.pending); err != nil {
			return err
		}
	}
	e.pending = nil
	return nil
}
func (e *events) line(line []byte) error {
	if len(bytes.TrimSpace(line)) == 0 {
		return nil
	}
	e.observeMeasurement(line)
	var event struct {
		Usage      json.RawMessage `json:"usage"`
		Type       string          `json:"type"`
		Subtype    string          `json:"subtype"`
		ThreadID   string          `json:"thread_id"`
		SessionID  string          `json:"session_id"`
		IsError    bool            `json:"is_error"`
		Structured json.RawMessage `json:"structured_output"`
		Result     string          `json:"result"`
	}
	if err := json.Unmarshal(line, &event); err != nil {
		return fmt.Errorf("malformed provider JSON event: %w", err)
	}
	if e.provider == "codex" {
		if event.Type == "turn.completed" {
			e.observeUsage(event.Usage)
			e.completed = true
		}
		if event.Type == "thread.started" {
			if err := e.retained(event.ThreadID); err != nil {
				return err
			}
		}
		if event.Type == "error" || event.Type == "turn.failed" {
			return fmt.Errorf("provider reported %s; inspect retained output", event.Type)
		}
	} else {
		if event.SessionID != "" {
			if err := e.retained(event.SessionID); err != nil {
				return err
			}
		}
		if event.Type == "result" {
			e.observeUsage(event.Usage)
			if event.IsError || event.Subtype != "success" {
				return fmt.Errorf("provider result is not successful (%s)", event.Subtype)
			}
			data := event.Structured
			if len(data) == 0 || string(data) == "null" {
				data = []byte(event.Result)
			}
			var result Outcome
			if err := decodeFreshOutcome(data, &result); err != nil {
				return fmt.Errorf("provider structured result: %w", err)
			}
			e.final = &result
		}
	}
	return nil
}
func cleanEnv() []string {
	var env []string
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		if !strings.HasPrefix(strings.ToUpper(key), "APLEC_") {
			env = append(env, v)
		}
	}
	return env
}
func providerArgs(c Config, dir, id string, resume bool, native string) []string {
	args := append([]string{}, c.ExecutableArgs...)
	if c.Provider == "codex" {
		args = append(args, "-a", "never", "--sandbox", c.Sandbox)
		if c.WindowsSandbox != "" {
			args = append(args, "-c", "windows.sandbox="+strconv.Quote(c.WindowsSandbox))
		}
		args = append(args, "exec")
		if resume {
			args = append(args, "resume")
		}
		args = append(args, "--json", "--output-schema", filepath.Join(dir, "outcome.schema.json"), "--output-last-message", filepath.Join(dir, id+".result.json"))
		if c.IgnoreUserConfig || !c.InheritMCP {
			args = append(args, "--ignore-user-config")
		}
		if c.Model != "" {
			args = append(args, "--model", c.Model)
		}
		args = append(args, reasoningArgs(c)...)
		if resume {
			args = append(args, native)
		}
		return append(args, "-")
	}
	args = append(args, "-p", "--output-format", "stream-json", "--verbose", "--json-schema", outcomeSchema, "--permission-mode", c.PermissionMode, "--permission-prompts", "none")
	if resume {
		args = append(args, "--resume", native)
	} else {
		args = append(args, "--session-id", native)
	}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	args = append(args, reasoningArgs(c)...)
	if !c.InheritMCP {
		args = append(args, "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`)
	}
	if c.Restricted {
		args = append(args, "--restricted")
	}
	names := map[string]bool{}
	for _, tool := range c.AllowedTools {
		name, _, _ := strings.Cut(tool, "(")
		names[name] = true
	}
	tools := make([]string, 0, len(names))
	for name := range names {
		tools = append(tools, name)
	}
	sort.Strings(tools)
	return append(args, "--tools", strings.Join(tools, ","), "--allowedTools", strings.Join(c.AllowedTools, ","))
}
func invoke(ctx context.Context, c Config, w runner.WorkerContext, dir, id string, resume bool, native, prompt string, retained func(string) error) (Outcome, error) {
	var zero Outcome
	if err := os.WriteFile(filepath.Join(dir, "outcome.schema.json"), []byte(outcomeSchema), 0600); err != nil {
		return zero, err
	}
	stdout, err := os.OpenFile(filepath.Join(dir, id+".stdout.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return zero, err
	}
	defer stdout.Close()
	stderr, err := os.OpenFile(filepath.Join(dir, id+".stderr.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return zero, err
	}
	defer stderr.Close()
	budget := &budget{max: c.MaxOutputBytes}
	events := &events{file: stdout, budget: budget, provider: c.Provider, retained: retained}
	started := time.Now()
	events.measurement = &UsageRecord{StoreID: w.StoreID, TaskID: w.Task.ID, Invocation: id, Provider: c.Provider, Model: c.Model, Role: w.Role, Actor: w.ExecutionKey, Session: w.SessionID, StartedAt: started.UTC().Format(time.RFC3339Nano)}
	events.recordUsage = func(tokens int64) {
		path := filepath.Join(w.Store+".runtime", "token-usage")
		err := os.MkdirAll(path, 0700)
		if err == nil {
			err = writeJSON(filepath.Join(path, id+".json"), usageReceipt{w.StoreID, w.Task.ID, id, tokens})
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "record token usage: %v\n", err)
		}
		detailPath := filepath.Join(w.Store+".runtime", "usage-details")
		events.measurement.Tokens = tokens
		elapsed := time.Since(started).Seconds()
		events.measurement.WallSeconds = &elapsed
		if err := os.MkdirAll(detailPath, 0700); err == nil {
			if err := writeJSON(filepath.Join(detailPath, id+".json"), events.measurement); err != nil {
				fmt.Fprintf(os.Stderr, "record usage detail: %v\n", err)
			}
		}
	}
	events.recordUsage(0)
	defer func() { events.recordUsage(events.tokens) }()
	cmd := exec.Command(c.Executable, providerArgs(c, dir, id, resume, native)...)
	cmd.Dir = w.Directory
	cmd.Env = cleanEnv()
	cmd.Stdin = strings.NewReader(prompt)
	cmd.Stdout = events
	cmd.Stderr = boundedLog{file: stderr, budget: budget}
	if err = runner.ExecuteContained(ctx, cmd); err != nil {
		return zero, fmt.Errorf("provider process failed (logs %s): %w", dir, err)
	}
	if err = events.flush(); err != nil {
		return zero, err
	}
	if c.Provider == "claude" {
		if events.final == nil {
			return zero, fmt.Errorf("provider returned no final structured result")
		}
		return *events.final, nil
	}
	if !events.completed {
		return zero, fmt.Errorf("provider stream ended without turn.completed")
	}
	f, err := os.Open(filepath.Join(dir, id+".result.json"))
	if err != nil {
		return zero, fmt.Errorf("provider final output missing: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, c.MaxOutputBytes+1))
	if err != nil {
		return zero, err
	}
	if int64(len(data)) > c.MaxOutputBytes {
		return zero, fmt.Errorf("provider final output exceeded limit")
	}
	if err = decodeFreshOutcome(data, &zero); err != nil {
		return zero, fmt.Errorf("provider final output: %w", err)
	}
	return zero, nil
}
