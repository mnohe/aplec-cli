package agentcli

import (
	"fmt"
	"github.com/mnohe/aplec/internal/agentharness"
	"github.com/mnohe/aplec/internal/configfile"
	"strconv"
	"strings"
)

// SessionProfile records the provider settings used by an unattended worker.
// It describes the worker; it does not authorize attaching to that session.
type SessionProfile struct {
	AgentHarness string `json:"agent_harness,omitempty"`
	StoreID      string `json:"store_id"`
	TaskID       string `json:"task_id"`
	SessionID    string `json:"session_id"`
	Provider     string `json:"provider"`
	Executable   string `json:"executable"`
	Model        string `json:"model"`
	Reasoning    string `json:"reasoning"`
}

func profile(c Config) SessionProfile {
	model := c.Model
	reasoning := c.Reasoning
	if reasoning == "" {
		for i, arg := range c.ExecutableArgs {
			value := ""
			if arg == "-c" && i+1 < len(c.ExecutableArgs) {
				value = c.ExecutableArgs[i+1]
			}
			if (arg == "--effort" || arg == "--reasoning-effort") && i+1 < len(c.ExecutableArgs) {
				reasoning = c.ExecutableArgs[i+1]
			}
			if strings.HasPrefix(arg, "--config=") {
				value = strings.TrimPrefix(arg, "--config=")
			}
			if effort, ok := strings.CutPrefix(value, "model_reasoning_effort="); ok {
				reasoning = strings.Trim(effort, "\"'")
			}
		}
	}
	if model == "" {
		for i, arg := range c.ExecutableArgs {
			if (arg == "--model" || arg == "-m") && i+1 < len(c.ExecutableArgs) {
				model = c.ExecutableArgs[i+1]
			}
			if value, ok := strings.CutPrefix(arg, "--model="); ok {
				model = value
			}
		}
	}
	return SessionProfile{AgentHarness: c.AgentHarness, Provider: c.Provider, Executable: c.Executable, Model: model, Reasoning: reasoning}
}

// ReadBoundProfile reconstructs an older worker's settings only when the
// original native binding still matches its configuration. Edited profiles are
// refused instead of silently substituting another agent, model or reasoning.
func ReadBoundProfile(path, expectedDigest string) (SessionProfile, error) {
	data, err := configfile.Read(path)
	if err != nil {
		return SessionProfile{}, err
	}
	var c Config
	if err = configfile.Decode(data, &c, true); err != nil {
		return SessionProfile{}, err
	}
	if c.Provider == "" {
		c, err = agentharness.Resolve(c, "", "")
		if err != nil {
			return SessionProfile{}, err
		}
	}
	if err = config(&c); err != nil {
		return SessionProfile{}, err
	}
	binding := c
	binding.TimeoutSeconds = 0
	binding.MaxOutputBytes = 0
	if expectedDigest == "" || digest(binding) != expectedDigest {
		return SessionProfile{}, fmt.Errorf("worker profile has changed since this session; original settings are unavailable")
	}
	return profile(c), nil
}

func reasoningArgs(c Config) []string {
	if c.Reasoning == "" {
		return nil
	}
	if c.Provider == "codex" {
		return []string{"-c", "model_reasoning_effort=" + strconv.Quote(c.Reasoning)}
	}
	return []string{"--effort", c.Reasoning}
}
