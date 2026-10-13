// Package agentcli connects claimed Aplec work to independently executed provider CLIs.
package agentcli

import "aplec/internal/core"

type Config struct {
	Provider         string   `json:"provider"`
	Executable       string   `json:"executable"`
	ExecutableArgs   []string `json:"executable_args,omitempty"`
	Model            string   `json:"model,omitempty"`
	TimeoutSeconds   float64  `json:"timeout_seconds,omitempty"`
	Sandbox          string   `json:"sandbox,omitempty"`
	WindowsSandbox   string   `json:"windows_sandbox,omitempty"` // Explicit provisioned implementation; no weaker fallback.
	AllowedTools     []string `json:"allowed_tools,omitempty"`
	PermissionMode   string   `json:"permission_mode,omitempty"`
	Restricted       bool     `json:"restricted,omitempty"`
	IgnoreUserConfig bool     `json:"ignore_user_config,omitempty"`
	InheritMCP       bool     `json:"inherit_mcp,omitempty"`
	MaxOutputBytes   int64    `json:"max_output_bytes,omitempty"`
}
type Outcome struct {
	Outcome  string   `json:"outcome"`
	Summary  string   `json:"summary"`
	Evidence []string `json:"evidence"`
}
type nativeState struct {
	Version         int    `json:"version"`
	Provider        string `json:"provider"`
	ConfigDigest    string `json:"config_digest"`
	StoreID         string `json:"store_id"`
	TaskID          string `json:"task_id"`
	ActorID         string `json:"actor_id"`
	Role            string `json:"role"`
	SessionID       string `json:"session_id"`
	Directory       string `json:"directory"`
	NativeSessionID string `json:"native_session_id,omitempty"`
	NativeObserved  bool   `json:"native_observed,omitempty"`
	Invocation      string `json:"invocation,omitempty"`
}
type invocation struct {
	ID                        string         `json:"id"`
	ClaimRevision             int64          `json:"claim_revision"`
	SupersededByClaimRevision int64          `json:"superseded_by_claim_revision,omitempty"`
	ContentDigest             string         `json:"content_digest"`
	NativeSessionID           string         `json:"native_session_id,omitempty"`
	Status                    string         `json:"status"`
	StartedAt                 string         `json:"started_at"`
	Outcome                   *Outcome       `json:"outcome,omitempty"`
	Requests                  []core.Request `json:"requests,omitempty"`
	Receipt                   *core.Result   `json:"receipt,omitempty"`
	Error                     string         `json:"error,omitempty"`
}

const outcomeSchema = `{"type":"object","additionalProperties":false,"properties":{"outcome":{"type":"string","enum":["submitted","passed","failed","question","blocked"]},"summary":{"type":"string","minLength":1},"evidence":{"type":"array","items":{"type":"string","minLength":1}}},"required":["outcome","summary","evidence"]}`
