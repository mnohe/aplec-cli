package console

import (
	"fmt"

	"github.com/mnohe/aplec/internal/agentharness"
	"github.com/mnohe/aplec/internal/core"
)

func harnessBoardTool(name string, d agentharness.Definition) BoardTool {
	label := d.Label
	if label == "" {
		label = name
	}
	args, resume := d.Interactive()
	return BoardTool{Name: label, Harness: name, HarnessDigest: d.Digest(), ExecutableArgs: append([]string{}, d.ExecutableArgs...), Provider: d.Provider, Executable: d.Executable, Args: args, ResumeArgs: resume, Model: d.Model, Reasoning: d.Reasoning}
}

func (c *BoardTools) loadHarnesses(stores []string) error {
	r, err := agentharness.LoadOptional(c.HarnessConfig)
	if err != nil {
		return err
	}
	if r == nil {
		return nil
	}
	if err := agentharness.ValidateLocation(r.Path, stores); err != nil {
		return err
	}
	c.Registry = r
	c.Chats = make([]BoardTool, 0, len(r.AgentHarnesses))
	for _, name := range r.Names() {
		c.Chats = append(c.Chats, harnessBoardTool(name, r.AgentHarnesses[name]))
	}
	return nil
}

func (c BoardTools) answerTool(snap core.Snapshot, task core.Task) (BoardTool, error) {
	if c.Registry == nil {
		return c.Answer, nil
	}
	name := core.SelectedAgentHarness(snap, task)
	if name == "" {
		name = c.Registry.DefaultAgentHarness
	}
	d, ok := c.Registry.AgentHarnesses[name]
	if !ok {
		return BoardTool{}, fmt.Errorf("select a registered agent_harness for Answer; %q is unavailable", name)
	}
	return c.answerHarnessTool(name, d), nil
}

func (c BoardTools) answerHarnessTool(name string, d agentharness.Definition) BoardTool {
	tool := harnessBoardTool(name, d)
	tool.Name = "Answer (" + tool.Name + ")"
	if c.Answer.Provider == d.Provider {
		if c.Answer.Model != "" {
			tool.Model = c.Answer.Model
		}
		if c.Answer.Reasoning != "" {
			tool.Reasoning = c.Answer.Reasoning
		}
	}
	if d.Provider == "codex" {
		prefix := append([]string{}, d.ExecutableArgs...)
		prefix = append(prefix, "--enable", "default_mode_request_user_input")
		tool.Args = append(prefix, tool.Args[len(d.ExecutableArgs):]...)
	}
	return tool
}

// refreshHarnessTool resolves the selected definition off the board event loop,
// so an edited registry cannot silently resume a differently configured chat.
func (c BoardTools) refreshHarnessTool(tool BoardTool, purpose, store string) (BoardTool, error) {
	if tool.Harness == "" {
		return tool, nil
	}
	if c.Registry == nil {
		return tool, fmt.Errorf("named harness has no trusted registry")
	}
	r, err := agentharness.Load(c.Registry.Path)
	if err != nil {
		return tool, err
	}
	if err := agentharness.ValidateLocation(r.Path, []string{store}); err != nil {
		return tool, err
	}
	d, ok := r.AgentHarnesses[tool.Harness]
	if !ok {
		return tool, fmt.Errorf("agent harness %q is no longer registered", tool.Harness)
	}
	if purpose == "answer" {
		return c.answerHarnessTool(tool.Harness, d), nil
	}
	return harnessBoardTool(tool.Harness, d), nil
}
