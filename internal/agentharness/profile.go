// Package agentharness resolves trusted, named agent launchers shared by Aplec frontends.
package agentharness

// Profile is the effective configuration consumed by a provider adapter.
// AgentHarness and HarnessConfig select a shared definition; inline profiles
// remain explicit operation overrides for existing configurations.
type Profile struct {
	AgentHarness     string   `json:"agent_harness,omitempty"`
	HarnessConfig    string   `json:"harness_config,omitempty"`
	Provider         string   `json:"provider,omitempty"`
	Executable       string   `json:"executable,omitempty"`
	ExecutableArgs   []string `json:"executable_args,omitempty"`
	Model            string   `json:"model,omitempty"`
	Reasoning        string   `json:"reasoning,omitempty"`
	TimeoutSeconds   float64  `json:"timeout_seconds,omitempty"`
	Sandbox          string   `json:"sandbox,omitempty"`
	WindowsSandbox   string   `json:"windows_sandbox,omitempty"`
	AllowedTools     []string `json:"allowed_tools,omitempty"`
	PermissionMode   string   `json:"permission_mode,omitempty"`
	Restricted       bool     `json:"restricted,omitempty"`
	IgnoreUserConfig bool     `json:"ignore_user_config,omitempty"`
	InheritMCP       bool     `json:"inherit_mcp,omitempty"`
	MaxOutputBytes   int64    `json:"max_output_bytes,omitempty"`
}
