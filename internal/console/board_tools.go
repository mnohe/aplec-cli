package console

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/aplec/internal/agentharness"
	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/tasktools"
	"github.com/mnohe/tuingo"
)

// BoardTool is an executable and argument vector, never a shell command string.
// Executable, arguments and environment support the board's {{name}} placeholders.
type BoardTool struct {
	ExecutableArgs []string          `json:"-"`
	Harness        string            `json:"-"`
	HarnessDigest  string            `json:"-"`
	Name           string            `json:"name"`
	Executable     string            `json:"executable,omitempty"`
	Args           []string          `json:"args,omitempty"`
	ResumeArgs     []string          `json:"resume_args,omitempty"`
	Provider       string            `json:"provider,omitempty"`
	Model          string            `json:"model,omitempty"`
	Reasoning      string            `json:"reasoning,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
}

// BoardWorkspace associates local directories with qualified task identities.
// An empty Task selects the project's default directory.
type BoardWorkspace struct {
	Store     string `json:"store"`
	Project   string `json:"project"`
	Task      string `json:"task,omitempty"`
	Directory string `json:"directory"`
}

// BoardTools holds machine-local inspection and interactive chat configuration.
type BoardTools struct {
	HarnessConfig string                 `json:"harness_config,omitempty"`
	Registry      *agentharness.Registry `json:"-"`
	Tools         []tasktools.Spec       `json:"tools,omitempty"`
	Worktree      BoardTool              `json:"worktree"`
	Answer        BoardTool              `json:"answer"`
	Chat          *BoardTool             `json:"chat,omitempty"`
	Chats         []BoardTool            `json:"chats,omitempty"`
	Workspaces    []BoardWorkspace       `json:"workspaces,omitempty"`
}

type toolResult struct {
	answerDraftKey string
	chooseChat     bool
	notice         string
	complete       bool
	closeKey       string
	request        *core.Request
	row            Row
	key            string
}

// DefaultBoardTools uses the system file explorer and installed provider CLIs.
func DefaultBoardTools() BoardTools {
	viewer := "xdg-open"
	if runtime.GOOS == "windows" {
		viewer = "explorer.exe"
	} else if runtime.GOOS == "darwin" {
		viewer = "open"
	}
	installed := func(name string) string {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
		return name
	}
	return BoardTools{
		Worktree: BoardTool{Name: "File explorer", Executable: viewer, Args: []string{"{{worktree}}"}},
		Answer: BoardTool{Name: "Answer", Provider: "codex", Executable: installed("codex"), Model: "gpt-6-luna", Reasoning: "low",
			Args: []string{"--enable", "default_mode_request_user_input", "{{model_args}}", "{{reasoning_args}}", "Read {{prompt_file}} and follow its instructions."}},
		Chats: []BoardTool{
			{Name: "Codex CLI", Provider: "codex", Executable: installed("codex"), Args: []string{"{{model_args}}", "{{reasoning_args}}", "[Aplec {{session_id}}] Read {{prompt_file}} and follow its instructions."}, ResumeArgs: []string{"resume", "{{native_session_id}}", "Read {{prompt_file}} and follow its instructions."}},
			{Name: "Claude", Provider: "claude", Executable: installed("claude"), Args: []string{"--session-id", "{{native_session_id}}", "{{model_args}}", "{{reasoning_args}}", "Read {{prompt_file}} and follow its instructions."}, ResumeArgs: []string{"--resume", "{{native_session_id}}", "Read {{prompt_file}} and follow its instructions."}},
		},
	}
}

// LoadBoardTools reads --config, or creates the default user configuration once.
// An explicitly named file must already exist; it is never overwritten.
func LoadBoardTools(path string, stores []string) (BoardTools, error) {
	create := path == ""
	if create {
		dir, err := os.UserConfigDir()
		if err != nil {
			return BoardTools{}, err
		}
		path = filepath.Join(dir, "aplec", "board-tools.yaml")
	}
	if _, err := validateSettingsPath(path, stores); err != nil {
		return BoardTools{}, err
	}
	var cfg BoardTools
	data, err := configfile.Read(path)
	if os.IsNotExist(err) && create {
		defaults := DefaultBoardTools()
		registry, registryErr := agentharness.LoadOptional("")
		if registryErr != nil {
			return BoardTools{}, registryErr
		}
		if registry != nil {
			if err := agentharness.ValidateLocation(registry.Path, stores); err != nil {
				return BoardTools{}, err
			}
			defaults.Chats = nil
			defaults.Answer = BoardTool{Name: defaults.Answer.Name, Provider: defaults.Answer.Provider, Model: defaults.Answer.Model, Reasoning: defaults.Answer.Reasoning}
		}
		data, err = configfile.Encode(defaults)
		if err != nil {
			return BoardTools{}, err
		}
		if err = configfile.Create(path, data); os.IsExist(err) {
			return LoadBoardTools("", stores)
		}
	}
	if err != nil {
		return BoardTools{}, fmt.Errorf("board tools %s: %w", path, err)
	}
	if err = configfile.Decode(data, &cfg, true); err != nil {
		return cfg, fmt.Errorf("board tools %s: %w", path, err)
	}
	if create || cfg.HarnessConfig != "" || cfg.Chat == nil && cfg.Chats == nil && cfg.Answer.Executable == "" {
		if err := cfg.loadHarnesses(stores); err != nil {
			return cfg, err
		}
	}
	return validateBoardTools(cfg)
}

func validateBoardTools(cfg BoardTools) (BoardTools, error) {
	if cfg.Registry == nil && cfg.Answer.Executable == "" {
		cfg.Answer = DefaultBoardTools().Answer
	} else if cfg.Registry != nil {
		defaults := DefaultBoardTools().Answer
		if cfg.Answer.Name == "" {
			cfg.Answer.Name = defaults.Name
		}
		if cfg.Answer.Provider == "" {
			cfg.Answer.Provider = defaults.Provider
		}
		if cfg.Answer.Provider == "codex" {
			if cfg.Answer.Model == "" {
				cfg.Answer.Model = defaults.Model
			}
			if cfg.Answer.Reasoning == "" {
				cfg.Answer.Reasoning = defaults.Reasoning
			}
		}
	}
	if cfg.Worktree.Executable == "" {
		cfg.Worktree = DefaultBoardTools().Worktree
	}
	if cfg.Chats == nil && cfg.Chat == nil {
		cfg.Chats = DefaultBoardTools().Chats
	}
	all := append([]BoardTool{cfg.Worktree}, cfg.Chats...)
	if cfg.Registry == nil {
		all = append(all, cfg.Answer)
	}
	if cfg.Chat != nil {
		all = append(all, *cfg.Chat)
	}
	for _, tool := range all {
		if strings.TrimSpace(tool.Name) == "" || strings.TrimSpace(tool.Executable) == "" {
			return cfg, fmt.Errorf("board tools require a name and executable")
		}
		if err := validateBoardTool(tool); err != nil {
			return cfg, err
		}
	}
	for _, spec := range cfg.Tools {
		commands := []tasktools.Command{spec.Command}
		if spec.Readiness != nil {
			commands = append(commands, *spec.Readiness)
		}
		for _, command := range commands {
			if err := validateBoardTool(BoardTool{Name: spec.Name, Executable: command.Executable, Args: command.Args}); err != nil {
				return cfg, err
			}
		}
	}
	for _, w := range cfg.Workspaces {
		if !filepath.IsAbs(w.Store) || !filepath.IsAbs(w.Directory) || w.Project == "" {
			return cfg, fmt.Errorf("board workspaces require absolute store/directory paths and a project")
		}
	}
	return cfg, nil
}

func (f boardFrame) selectedTask(key string) (Row, core.Snapshot, core.Task, error) {
	for _, r := range f.view.Tasks {
		if rowKey(r) == key {
			snap := f.snapshots[tuple(r.StorePath, r.StoreID)]
			task, ok := snap.Tasks[r.TaskID]
			if ok && snap.StoreID == r.StoreID && task.Project == r.Project {
				return r, snap, task, nil
			}
		}
	}
	return Row{}, core.Snapshot{}, core.Task{}, fmt.Errorf("the displayed task is no longer available")
}

func (c BoardTools) directory(r Row) (string, error) {
	return c.resolveDirectory(r, false)
}

// chatDirectory permits database-only discussion when no local checkout exists.
func (c BoardTools) chatDirectory(r Row) (string, error) {
	return c.resolveDirectory(r, true)
}

func (c BoardTools) resolveDirectory(r Row, chat bool) (string, error) {
	store, err := filepath.Abs(r.StorePath)
	if err != nil {
		return "", err
	}
	// Prefer an exact task binding over a project default. Ambiguity is an error.
	for _, task := range []string{r.TaskID, ""} {
		var matches []string
		for _, w := range c.Workspaces {
			if sameLocalPath(w.Store, store) && w.Project == r.Project && w.Task == task {
				matches = append(matches, w.Directory)
			}
		}
		if len(matches) > 1 {
			return "", fmt.Errorf("multiple workspaces configured for %s", r.TaskID)
		}
		if len(matches) == 1 {
			return existingDirectory(matches[0])
		}
	}
	localDirectory := func(path string) (string, error) {
		directory, err := existingDirectory(path)
		if chat && errors.Is(err, os.ErrNotExist) {
			return existingDirectory(store)
		}
		return directory, err
	}
	if r.Worktree != "" {
		return localDirectory(r.Worktree)
	}
	// Runtime sessions record the directory actually used by this task's worker.
	files, err := filepath.Glob(filepath.Join(store+".runtime", "*.session.json"))
	if err != nil {
		return "", err
	}
	var directory string
	var latest time.Time
	for _, file := range files {
		// Keep the runtime format independent of runner's execution machinery.
		var s struct {
			StoreID   string `json:"store_id"`
			Project   string `json:"project,omitempty"`
			TaskID    string `json:"task_id"`
			SessionID string `json:"session_id"`
			Directory string `json:"directory"`
			StartedAt string `json:"started_at"`
		}
		data, e := os.ReadFile(file)
		if e != nil {
			return "", e
		}
		if json.Unmarshal(data, &s) != nil {
			continue
		}
		if s.StoreID != r.StoreID || s.TaskID != r.TaskID || filepath.Base(file) != s.SessionID+".session.json" || (r.SessionID != "" && s.SessionID != r.SessionID) {
			continue
		}
		at, e := time.Parse(time.RFC3339Nano, s.StartedAt)
		if e == nil && (directory == "" || at.After(latest)) {
			directory, latest = s.Directory, at
		}
	}
	if directory == "" {
		if chat {
			return existingDirectory(store)
		}
		return "", fmt.Errorf("%s has no local worktree; add a workspace binding to board-tools.yaml", r.TaskID)
	}
	return localDirectory(directory)
}

func sameLocalPath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func existingDirectory(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("worktree path must be absolute: %s", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("worktree: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("worktree is not a directory: %s", path)
	}
	return filepath.Clean(path), nil
}

func toolArgs(tool BoardTool, r Row, directory, prompt string) []string {
	replace := strings.NewReplacer("{worktree}", directory, "{task}", r.TaskID, "{store}", r.StorePath, "{prompt}", prompt)
	args := make([]string, len(tool.Args))
	for i, arg := range tool.Args {
		args[i] = replace.Replace(arg)
	}
	return args
}

func (b *cardBoard) detailAction(key rune) {
	switch key {
	case 'o':
		b.startTool(b.tools.Worktree, false)
	case 'c':
		b.openChat()
	case 'a':
		b.answerQuestion()
	default:
		b.operatorAction(key)
	}
}

func (b *cardBoard) chatMenu() {
	key := b.detailKey
	back := func() { b.closeOverlay(); b.showDetailsFor(key) }
	pick := func(value string) {
		i, err := strconv.Atoi(value)
		if err != nil || i < 0 || i >= len(b.tools.Chats) {
			return
		}
		back()
		b.startTool(b.tools.Chats[i], true)
	}
	menu := tuingo.NewSelection(pick, back)
	options := make([]tuingo.Option, len(b.tools.Chats))
	for i, tool := range b.tools.Chats {
		options[i] = tuingo.Option{Key: strconv.Itoa(i), Label: fmt.Sprintf("%d. %s", i+1, tool.Name)}
	}
	title := "Open chat | 1-9 or Enter | Esc returns"
	if len(options) == 0 {
		title = "No chat commands configured | Esc returns"
	}
	selected := "0"
	if b.tools.Registry != nil {
		if _, snap, task, err := b.frame.selectedTask(key); err == nil {
			name := core.SelectedAgentHarness(snap, task)
			if name == "" {
				name = b.tools.Registry.DefaultAgentHarness
			}
			found := name == ""
			for i, tool := range b.tools.Chats {
				if tool.Harness == name {
					selected, found = strconv.Itoa(i), true
				}
			}
			if !found {
				title = "Configured harness " + name + " unavailable | choose a launcher | Esc returns"
			}
		}
	}
	menu.Show(title, options, selected)
	menu.SetShortcuts("123456789")
	b.mode, b.overlay = "chats", menu
	b.openOverlay(menu)
}

func (b *cardBoard) startTool(tool BoardTool, interactive bool) {
	purpose := "viewer"
	if interactive {
		purpose = "chat"
	}
	b.startBoardCommand(tool, purpose, "", "")
}

func (b *cardBoard) reportTool(result toolResult) {
	select {
	case b.actionResults <- result:
		b.app.QueueEvent(tcell.NewEventKey(tcell.KeyF23, 0, 0))
	case <-b.actionContext.Done():
	}
}
