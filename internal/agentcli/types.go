// Package agentcli connects claimed Aplec work to independently executed provider CLIs.
package agentcli

import "github.com/mnohe/aplec/internal/core"

type Config struct {
	Provider         string   `json:"provider"`
	Executable       string   `json:"executable"`
	ExecutableArgs   []string `json:"executable_args,omitempty"`
	Model            string   `json:"model,omitempty"`
	Reasoning        string   `json:"reasoning,omitempty"`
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
	Assessments []AssessmentDraft     `json:"assessments,omitempty"`
	Checks      []CheckEvidence       `json:"checks"`
	Outcome     string                `json:"outcome"`
	Summary     string                `json:"summary"`
	Evidence    []string              `json:"evidence"`
	WaitGate    *core.WaitGate        `json:"wait_gate,omitempty"`
	StepPlan    *WorkerStepPlan       `json:"step_plan,omitempty"`
	Output      *core.OutputReference `json:"output,omitempty"`
}

// AssessmentDraft carries provider judgments; the controller supplies provenance.
type AssessmentDraft struct {
	SpecID      string                   `json:"spec_id"`
	Findings    []core.AssessmentFinding `json:"findings"`
	Evidence    []AssessmentCheck        `json:"evidence"`
	Limitations []string                 `json:"limitations"`
}
type AssessmentCheck struct {
	ID        string   `json:"id"`
	Component string   `json:"component"`
	Argv      []string `json:"argv"`
	ExitCode  int      `json:"exit_code"`
	Output    string   `json:"output"`
}

// CheckEvidence carries an actual specification-bound check observation. The
// core validates its selected unit, revision, artefact and outcome; a provider
// label or successful process exit cannot supply those facts implicitly.
type CheckEvidence struct {
	Summary   string                `json:"summary"`
	Reference string                `json:"reference"`
	Check     core.ConformanceCheck `json:"check"`
}

// WorkerStepPlan carries advisory instructions with an implementation outcome.
// Resource bindings use a list so provider schemas can forbid unknown fields.
type WorkerStepPlan struct {
	Steps         []string              `json:"steps"`
	StepResources []StepResourceBinding `json:"step_resources"`
	CurrentStep   *int                  `json:"current_step"`
}

// StepResourceBinding associates one plan position with its declared resources.
type StepResourceBinding struct {
	Step      int      `json:"step"`
	Resources []string `json:"resources"`
}
type nativeState struct {
	OwnerInstructions []string `json:"owner_instructions,omitempty"`
	Version           int      `json:"version"`
	Provider          string   `json:"provider"`
	ConfigDigest      string   `json:"config_digest"`
	StoreID           string   `json:"store_id"`
	TaskID            string   `json:"task_id"`
	ExecutionKey      string   `json:"execution_key"`
	Role              string   `json:"role"`
	SessionID         string   `json:"session_id"`
	Directory         string   `json:"directory"`
	NativeSessionID   string   `json:"native_session_id,omitempty"`
	NativeObserved    bool     `json:"native_observed,omitempty"`
	Invocation        string   `json:"invocation,omitempty"`
}
type invocation struct {
	Assessments               []core.AssessmentRecord         `json:"assessments,omitempty"`
	ID                        string                          `json:"id"`
	ClaimRevision             int64                           `json:"claim_revision"`
	ClaimOperationID          string                          `json:"claim_operation_id,omitempty"`
	SupersededByClaimRevision int64                           `json:"superseded_by_claim_revision,omitempty"`
	ContentDigest             string                          `json:"content_digest"`
	ContentDigestVersion      int                             `json:"content_digest_version,omitempty"`
	PromptPlanDigest          string                          `json:"prompt_plan_digest,omitempty"`
	DependencyInputs          map[string]core.DependencyInput `json:"dependency_inputs,omitempty"`
	NativeSessionID           string                          `json:"native_session_id,omitempty"`
	Status                    string                          `json:"status"`
	StartedAt                 string                          `json:"started_at"`
	Outcome                   *Outcome                        `json:"outcome,omitempty"`
	Requests                  []core.Request                  `json:"requests,omitempty"`
	Receipt                   *core.Result                    `json:"receipt,omitempty"`
	Error                     string                          `json:"error,omitempty"`
}
