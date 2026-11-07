package diagnostics

import (
	"aplec/internal/agentcli"
	"aplec/internal/core"
	"aplec/internal/runner"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

func commandRole(c runner.Command) string {
	role := strings.ToLower(c.Role)
	if role == "" {
		role = "implementer"
	}
	return role
}
func checkConfig(r *Result, c runner.Config, stores []inspected) {
	if len(c.Stores) == 0 {
		r.add("error", "stores_missing", "", "Monitor configuration requires at least one store; add stores or supply an explicit --store override.")
	}
	if len(c.Commands) == 0 {
		r.add("error", "commands_missing", "", "Monitor configuration requires explicit commands.")
	}
	if c.MaxWorkers < 0 {
		r.add("error", "max_workers", "", "max_workers must be positive or zero for the default of one.")
	}
	if c.MaxRecoveries != nil && *c.MaxRecoveries < 0 {
		r.add("error", "max_recoveries", "", "max_recoveries cannot be negative.")
	}
	names := map[string]bool{}
	for _, cmd := range c.Commands {
		source := "command " + cmd.Name
		if strings.TrimSpace(cmd.Name) == "" || names[cmd.Name] {
			r.add("error", "command_name", source, "Command names must be nonempty and distinct.")
		}
		names[cmd.Name] = true
		role := commandRole(cmd)
		if role != "implementer" && role != "verifier" {
			r.add("error", "command_role", source, "Command role must be implementer or verifier.")
		}
		p, err := canonical(cmd.Store)
		var st *inspected
		if err == nil {
			for i := range stores {
				if stores[i].path == p {
					st = &stores[i]
					break
				}
			}
		}
		if st == nil {
			r.add("error", "command_store", source, "Command must name an explicit store among the selected stores.")
		} else if st.snap.StoreID != "" {
			if _, ok := st.snap.Projects[cmd.ProjectID]; !ok {
				r.add("error", "command_project", source, "Command project is absent from its selected store.")
			}
			if _, ok := st.snap.Actors[cmd.ActorID]; !ok {
				r.add("error", "command_actor", source, "Command actor is not registered in its selected store.")
			}
		}
		checkPath(r, cmd.Executable, false, source+" executable")
		checkPath(r, cmd.Directory, true, source+" directory")
		for k, v := range cmd.Env {
			if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
				r.add("error", "command_environment", source, "Command has an invalid environment entry; values are redacted.")
				break
			}
		}
		checkWorker(r, cmd, cmd.Args, source+" initial")
		if cmd.ResumeArgs != nil {
			checkWorker(r, cmd, cmd.ResumeArgs, source+" resume")
		}
	}
}
func checkPath(r *Result, path string, directory bool, source string) {
	if !filepath.IsAbs(path) {
		r.add("error", "path_absolute", source, "Configure an absolute path.")
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		r.add("error", "path_unreadable", source, "Configured path does not exist or is unreadable.")
		return
	}
	if directory {
		if !info.IsDir() {
			r.add("error", "path_directory", source, "Configured working directory is not a directory.")
		}
		return
	}
	if !info.Mode().IsRegular() {
		r.add("error", "path_executable", source, "Configured executable must be a regular file.")
		return
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
		r.add("error", "path_execute_permission", source, "Configured executable has no execute permission; diagnostics did not change permissions.")
	}
}

func option(args []string, key string) (string, bool) {
	var value string
	found := false
	for i := 0; i < len(args); i++ {
		if args[i] == key {
			found = true
			value = ""
			if i+1 < len(args) {
				i++
				value = args[i]
			}
		} else if strings.HasPrefix(args[i], key+"=") {
			value = strings.TrimPrefix(args[i], key+"=")
			found = true
		}
	}
	return value, found
}
func checkWorker(r *Result, cmd runner.Command, args []string, source string) {
	if len(args) == 0 || args[0] != "worker" {
		r.add("info", "custom_command_unchecked", source, "Custom command behavior, authentication and containment beyond the runner platform boundary are untested.")
		return
	}
	if runtime.GOOS != "windows" {
		r.add("error", "monitored_provider_platform", source, "Monitored built-in provider adapters require Windows Job Objects; nested Unix containment is unsupported and provider launch would be refused.")
	}
	profile, ok := option(args, "--config")
	if !ok || profile == "" || profile == "-" || strings.ContainsAny(profile, "{}") {
		r.add("error", "worker_profile", source, "Built-in worker requires a literal readable --config profile path.")
		return
	}
	if !filepath.IsAbs(profile) {
		profile = filepath.Join(cmd.Directory, profile)
	}
	var cfg agentcli.Config
	if err := ReadConfig(profile, &cfg); err != nil {
		r.add("error", "worker_profile", source, "Provider profile is unreadable or does not match its YAML/JSON schema; credential values are redacted.")
		return
	}
	if context, ok := option(args, "--context"); !ok || context != "{context_path}" {
		r.add("error", "worker_context", source, "Monitored built-in worker must bind --context to {context_path}.")
	}
	checkPath(r, cfg.Executable, false, source+" provider executable")
	var invalid []string
	if cfg.Provider != "codex" && cfg.Provider != "claude" {
		invalid = append(invalid, "provider must be codex or claude")
	}
	if cfg.TimeoutSeconds < 0 || cfg.TimeoutSeconds > 86400 {
		invalid = append(invalid, "timeout_seconds must be between zero (default) and 86400")
	}
	if cfg.MaxOutputBytes != 0 && (cfg.MaxOutputBytes < 1024 || cfg.MaxOutputBytes > 128<<20) {
		invalid = append(invalid, "max_output_bytes must be between 1024 and 134217728")
	}
	if !oneOf(cfg.Sandbox, "", "read-only", "workspace-write") {
		invalid = append(invalid, "sandbox must be read-only or workspace-write")
	}
	if !oneOf(cfg.WindowsSandbox, "", "elevated", "mxc") {
		invalid = append(invalid, "windows_sandbox must be elevated or mxc")
	}
	if !oneOf(cfg.PermissionMode, "", "acceptEdits", "manual", "dontAsk", "plan") {
		invalid = append(invalid, "permission_mode must select a supported non-bypass mode")
	}
	for _, v := range append(append([]string{}, cfg.ExecutableArgs...), cfg.AllowedTools...) {
		if strings.ContainsAny(v, "\x00\r\n") {
			invalid = append(invalid, "invalid executable argument or allowed tool")
			break
		}
	}
	if len(invalid) > 0 {
		r.add("error", "provider_profile", source, strings.Join(invalid, "; "))
	} else {
		r.add("info", "provider_profile_checked", source, fmt.Sprintf("%s profile policy fields checked; see executable-path findings. Authentication, installed CLI flags, model access and sandbox provisioning remain untested.", cfg.Provider))
	}
	if cfg.Provider == "codex" && runtime.GOOS == "windows" && cfg.WindowsSandbox == "" {
		r.add("warning", "windows_sandbox_unchecked", source, "Codex windows_sandbox is not explicit; availability depends on provider configuration and requires separate qualification.")
	}
}

func scopeCommands(c *runner.Config, path, project, role string) []runner.Command {
	var commands []runner.Command
	if c != nil {
		for _, cmd := range c.Commands {
			p, err := canonical(cmd.Store)
			if err == nil && p == path && cmd.ProjectID == project && commandRole(cmd) == role {
				commands = append(commands, cmd)
			}
		}
	}
	sort.SliceStable(commands, func(i, j int) bool { return commands[i].Name < commands[j].Name })
	return commands
}
func inspectCoverage(r *Result, st inspected, c *runner.Config) {
	projects := make([]string, 0, len(st.snap.Projects))
	for id := range st.snap.Projects {
		projects = append(projects, id)
	}
	sort.Strings(projects)
	for _, project := range projects {
		verification := core.VerificationEnabled(st.snap, core.Task{ProjectID: project})
		for _, t := range st.snap.Tasks {
			if t.ProjectID == project && core.VerificationEnabled(st.snap, t) {
				verification = true
			}
		}
		for _, role := range []string{"implementer", "verifier"} {
			names := []string{}
			for _, cmd := range scopeCommands(c, st.path, project, role) {
				names = append(names, cmd.Name)
			}
			required := role == "implementer" || verification
			reason := "Retained sessions identify workers, not the complete scope or identity of a currently running monitor."
			if required && len(names) == 0 {
				r.add("warning", "coverage_missing", st.path, "Project "+project+" has no configured "+role+" command.")
			}
			if role == "verifier" && !verification {
				reason += " Independent verification is unavailable or disabled by store/project/task policy; fewer than two distinct configured CLI names cannot establish availability."
			}
			r.Coverage = append(r.Coverage, Coverage{st.path, st.snap.StoreID, project, role, required, names, "unknown", reason})
		}
	}
}
