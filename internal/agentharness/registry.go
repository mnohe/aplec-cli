package agentharness

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/pathutil"
)

// Definition declares one installed harness, including its interactive contract.
type Definition struct {
	Profile
	Label           string   `json:"label,omitempty"`
	InteractiveArgs []string `json:"interactive_args,omitempty"`
	ResumeArgs      []string `json:"resume_args,omitempty"`
}

// Registry is machine configuration, never a task-owned executable registry.
type Registry struct {
	AgentHarnesses      map[string]Definition `json:"agent_harnesses"`
	DefaultAgentHarness string                `json:"default_agent_harness,omitempty"`
	Path                string                `json:"-"`
}

// ConfigPath resolves an explicit path, APLEC_CONFIG, or the user configuration.
func ConfigPath(path string) (string, error) {
	if path == "" {
		path = os.Getenv("APLEC_CONFIG")
	}
	if path == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(dir, "aplec", "config.yaml")
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("agent harness configuration path must be absolute")
	}
	return filepath.Clean(path), nil
}

// Load reads a bounded, strict registry without creating or changing files.
func Load(path string) (Registry, error) {
	path, err := ConfigPath(path)
	if err != nil {
		return Registry{}, err
	}
	raw, err := configfile.Read(path)
	if err != nil {
		return Registry{}, fmt.Errorf("agent harness configuration %s: %w", path, err)
	}
	var r Registry
	if err = configfile.Decode(raw, &r, true); err != nil {
		return r, fmt.Errorf("agent harness configuration %s: %w", path, err)
	}
	r.Path = path
	if r.AgentHarnesses == nil {
		return r, fmt.Errorf("agent harness configuration requires agent_harnesses")
	}
	for name, d := range r.AgentHarnesses {
		if !core.ValidAgentHarnessName(name) || name == "" {
			return r, fmt.Errorf("invalid agent harness name %q", name)
		}
		if d.AgentHarness != "" || d.HarnessConfig != "" {
			return r, fmt.Errorf("agent harness %s cannot recursively select a harness", name)
		}
		if strings.TrimSpace(d.Provider) == "" || !filepath.IsAbs(d.Executable) {
			return r, fmt.Errorf("agent harness %s needs a provider and absolute executable", name)
		}
		if d.Provider != "codex" && d.Provider != "claude" && d.InteractiveArgs == nil {
			return r, fmt.Errorf("custom agent harness %s requires interactive_args", name)
		}
		if d.Sandbox != "" && d.Sandbox != "read-only" && d.Sandbox != "workspace-write" {
			return r, fmt.Errorf("agent harness %s has an unsupported sandbox", name)
		}
		if d.WindowsSandbox != "" && d.WindowsSandbox != "elevated" && d.WindowsSandbox != "mxc" {
			return r, fmt.Errorf("agent harness %s requires an explicitly provisioned Windows sandbox", name)
		}
		if d.PermissionMode != "" && d.PermissionMode != "acceptEdits" && d.PermissionMode != "manual" && d.PermissionMode != "dontAsk" && d.PermissionMode != "plan" {
			return r, fmt.Errorf("agent harness %s has an unsupported permission_mode", name)
		}
		for _, tool := range d.AllowedTools {
			if strings.ContainsAny(tool, "\x00\r\n") {
				return r, fmt.Errorf("agent harness %s has an invalid allowed tool", name)
			}
		}
		for _, arg := range append(append(append([]string{}, d.ExecutableArgs...), d.InteractiveArgs...), d.ResumeArgs...) {
			if strings.ContainsAny(arg, "\x00\r\n") {
				return r, fmt.Errorf("agent harness %s has an invalid argument", name)
			}
		}
	}
	if r.DefaultAgentHarness != "" {
		if _, ok := r.AgentHarnesses[r.DefaultAgentHarness]; !ok {
			return r, fmt.Errorf("default agent harness %q is not registered", r.DefaultAgentHarness)
		}
	}
	return r, nil
}

// LoadOptional distinguishes an absent registry from malformed configuration.
func LoadOptional(path string) (*Registry, error) {
	r, err := Load(path)
	if errors.Is(err, os.ErrNotExist) && path == "" && os.Getenv("APLEC_CONFIG") == "" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// Names provides stable menu order independent of YAML mapping order.
func (r Registry) Names() []string {
	names := make([]string, 0, len(r.AgentHarnesses))
	for name := range r.AgentHarnesses {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Interactive returns literal argv templates, including trusted prefix arguments.
func (d Definition) Interactive() (args, resume []string) {
	args, resume = d.InteractiveArgs, d.ResumeArgs
	if args == nil {
		switch d.Provider {
		case "codex":
			args = []string{"{{model_args}}", "{{reasoning_args}}", "[Aplec {{session_id}}] Read {{prompt_file}} and follow its instructions."}
		case "claude":
			args = []string{"--session-id", "{{native_session_id}}", "{{model_args}}", "{{reasoning_args}}", "Read {{prompt_file}} and follow its instructions."}
		}
	}
	if resume == nil {
		switch d.Provider {
		case "codex":
			resume = []string{"resume", "{{native_session_id}}", "Read {{prompt_file}} and follow its instructions."}
		case "claude":
			resume = []string{"--resume", "{{native_session_id}}", "Read {{prompt_file}} and follow its instructions."}
		}
	}
	prefix := append([]string{}, d.ExecutableArgs...)
	switch d.Provider {
	case "codex":
		if d.Sandbox != "" {
			prefix = append(prefix, "--sandbox", d.Sandbox)
		}
		if d.WindowsSandbox != "" {
			prefix = append(prefix, "-c", "windows.sandbox="+strconv.Quote(d.WindowsSandbox))
		}
		if d.IgnoreUserConfig {
			prefix = append(prefix, "--ignore-user-config")
		}
	case "claude":
		if d.PermissionMode != "" {
			prefix = append(prefix, "--permission-mode", d.PermissionMode)
		}
		if d.Restricted {
			prefix = append(prefix, "--restricted")
		}
		if len(d.AllowedTools) != 0 {
			bases := map[string]bool{}
			for _, selector := range d.AllowedTools {
				base, _, _ := strings.Cut(selector, "(")
				bases[base] = true
			}
			names := make([]string, 0, len(bases))
			for name := range bases {
				names = append(names, name)
			}
			sort.Strings(names)
			prefix = append(prefix, "--tools", strings.Join(names, ","), "--allowedTools", strings.Join(d.AllowedTools, ","))
		}
	}
	args = append(append([]string{}, prefix...), args...)
	if len(resume) != 0 {
		resume = append(append([]string{}, prefix...), resume...)
	}
	return args, resume
}

// Digest binds executable, settings and invocation templates, excluding its label.
func (d Definition) Digest() string {
	d.Label = ""
	raw, _ := json.Marshal(d)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// Resolve applies operation, task, product, then machine selection. A legacy
// inline provider is an explicit operation override and does not consult defaults.
func Resolve(c Profile, task, product string, stores ...string) (Profile, error) {
	if c.AgentHarness == "" && c.Provider != "" {
		return c, nil
	}
	r, err := Load(c.HarnessConfig)
	if err != nil {
		return c, err
	}
	if err := ValidateLocation(r.Path, stores); err != nil {
		return c, err
	}
	name := c.AgentHarness
	if name == "" {
		name = task
	}
	if name == "" {
		name = product
	}
	if name == "" {
		name = r.DefaultAgentHarness
	}
	if name == "" {
		return c, fmt.Errorf("no agent harness selected; set agent_harness or default_agent_harness")
	}
	d, ok := r.AgentHarnesses[name]
	if !ok {
		return c, fmt.Errorf("agent harness %q is not registered", name)
	}
	if c.Provider != "" || c.Executable != "" || len(c.ExecutableArgs) != 0 || c.Sandbox != "" || c.WindowsSandbox != "" || len(c.AllowedTools) != 0 || c.PermissionMode != "" || c.Restricted || c.IgnoreUserConfig || c.InheritMCP {
		return c, fmt.Errorf("named agent harness selection cannot mix an inline executable, provider or containment profile")
	}
	resolved := d.Profile
	resolved.AgentHarness, resolved.HarnessConfig = name, r.Path
	if c.Model != "" {
		resolved.Model = c.Model
	}
	if c.Reasoning != "" {
		resolved.Reasoning = c.Reasoning
	}
	if c.TimeoutSeconds != 0 {
		resolved.TimeoutSeconds = c.TimeoutSeconds
	}
	if c.MaxOutputBytes != 0 {
		resolved.MaxOutputBytes = c.MaxOutputBytes
	}
	info, err := os.Stat(resolved.Executable)
	if err != nil {
		return c, fmt.Errorf("agent harness %s executable: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return c, fmt.Errorf("agent harness %s executable is not a regular file", name)
	}
	return resolved, nil
}

// ValidateLocation keeps machine launcher definitions outside task authority.
func ValidateLocation(path string, stores []string) error {
	config, err := pathutil.Resolve(path)
	if err != nil {
		return err
	}
	for _, store := range stores {
		if store == "" {
			continue
		}
		for _, root := range []string{store, store + ".runtime"} {
			resolved, err := pathutil.Resolve(root)
			if errors.Is(err, os.ErrNotExist) {
				parent, parentErr := pathutil.Resolve(filepath.Dir(root))
				if parentErr != nil {
					return parentErr
				}
				resolved, err = filepath.Join(parent, filepath.Base(root)), nil
			}
			if err != nil {
				return err
			}
			compareConfig := config
			if runtime.GOOS == "windows" {
				resolved, compareConfig = strings.ToLower(resolved), strings.ToLower(config)
			}
			relative, err := filepath.Rel(resolved, compareConfig)
			if err == nil && (relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)) {
				return fmt.Errorf("agent harness configuration must be outside datastore repositories and runtime evidence")
			}
		}
	}
	return nil
}
