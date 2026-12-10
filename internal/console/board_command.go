package console

import (
	"fmt"
	"strings"

	"github.com/mnohe/aplec/internal/tasktools"
)

func expandBoardTaskTool(spec tasktools.Spec, values boardValues) (tasktools.Spec, error) {
	expand := func(command tasktools.Command) (tasktools.Command, error) {
		executable, args, _, err := expandBoardTool(BoardTool{Name: spec.Name, Executable: command.Executable, Args: command.Args}, values, false)
		return tasktools.Command{Executable: executable, Args: args}, err
	}
	var err error
	if spec.Command, err = expand(spec.Command); err != nil {
		return spec, err
	}
	if spec.Readiness != nil {
		command, err := expand(*spec.Readiness)
		if err != nil {
			return spec, err
		}
		spec.Readiness = &command
	}
	return spec, nil
}

// boardValues is deliberately expanded once. Inserted prompts, paths and user
// answers never become another template or a shell command.
type boardValues map[string]string

var boardPlaceholders = []string{"worktree", "task", "task_file", "store", "store_id", "project", "prompt", "prompt_file", "context_file", "answer_file", "session_file", "session_id", "native_session_id", "provider", "agent", "agent_executable", "model", "reasoning", "model_args", "reasoning_args", "actor", "gate_id", "question", "revision", "commit", "aplec"}

func expandBoardText(s string, values boardValues) (string, error) {
	var out strings.Builder
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "{{") {
			end := strings.Index(s[i+2:], "}}")
			if end < 0 {
				return "", fmt.Errorf("unclosed command placeholder")
			}
			key := s[i+2 : i+2+end]
			value, ok := values[key]
			if !ok {
				return "", fmt.Errorf("unknown command placeholder {{%s}}", key)
			}
			out.WriteString(value)
			i += end + 4
			continue
		}
		matched := false
		if s[i] == '{' {
			for _, key := range boardPlaceholders {
				token := "{" + key + "}"
				if strings.HasPrefix(s[i:], token) {
					out.WriteString(values[key])
					i += len(token)
					matched = true
					break
				}
			}
		}
		if !matched {
			out.WriteByte(s[i])
			i++
		}
	}
	return out.String(), nil
}

func validateBoardTool(tool BoardTool) error {
	values := boardValues{}
	for _, key := range boardPlaceholders {
		values[key] = ""
	}
	fields := append([]string{tool.Executable}, tool.Args...)
	fields = append(fields, tool.ResumeArgs...)
	for key, value := range tool.Env {
		if key == "" || strings.ContainsAny(key, "=\x00") {
			return fmt.Errorf("%s: invalid environment name", tool.Name)
		}
		fields = append(fields, value)
	}
	for _, field := range fields {
		if _, err := expandBoardText(field, values); err != nil {
			return fmt.Errorf("%s: %w", tool.Name, err)
		}
	}
	return nil
}

func expandBoardTool(tool BoardTool, values boardValues, resume bool) (string, []string, map[string]string, error) {
	executable, err := expandBoardText(tool.Executable, values)
	if err != nil {
		return "", nil, nil, err
	}
	input := tool.Args
	if resume {
		input = tool.ResumeArgs
		if len(input) == 0 {
			return "", nil, nil, fmt.Errorf("%s has no resume_args", tool.Name)
		}
	}
	var args []string
	for _, arg := range input {
		if arg == "{{model_args}}" {
			if values["model"] != "" {
				args = append(args, "--model", values["model"])
			}
			continue
		}
		if arg == "{{reasoning_args}}" {
			if values["reasoning"] != "" {
				if values["provider"] == "codex" {
					args = append(args, "-c", "model_reasoning_effort="+values["reasoning"])
				} else {
					args = append(args, "--effort", values["reasoning"])
				}
			}
			continue
		}
		value, err := expandBoardText(arg, values)
		if err != nil {
			return "", nil, nil, err
		}
		args = append(args, value)
	}
	env := map[string]string{}
	for key, value := range tool.Env {
		env[key], err = expandBoardText(value, values)
		if err != nil {
			return "", nil, nil, err
		}
	}
	return executable, args, env, nil
}
