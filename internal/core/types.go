// Package core owns Aplec's transactional local task state.
package core

import (
	"encoding/json"
	"time"
)

const SchemaVersion = 1

func supportedSchema(version int) bool {
	return version == SchemaVersion
}

type Policy struct {
	Verification *bool `json:"verification,omitempty"`
	Environment  *bool `json:"environment,omitempty"`
	Review       *bool `json:"review,omitempty"`
	PR           *bool `json:"pr,omitempty"`
	Merge        *bool `json:"merge,omitempty"`
}

type Stage struct {
	Review        string     `json:"review,omitempty"`
	Environment   string     `json:"environment,omitempty"`
	ReviewedTasks []string   `json:"reviewed_tasks,omitempty"`
	Evidence      []Evidence `json:"evidence,omitempty"`
	ID            string     `json:"id"`
	Title         string     `json:"title"`
	Policy        *Policy    `json:"policy,omitempty"`
}
type Evidence struct {
	Check        *ConformanceCheck `json:"check,omitempty"`
	Kind         string            `json:"kind,omitempty"`
	Summary      string            `json:"summary"`
	Reference    string            `json:"reference,omitempty"`
	ExecutionKey string            `json:"execution_key,omitempty"`
	At           string            `json:"at,omitempty"`
}
type Event struct {
	DecisionOutcome          string              `json:"decision_outcome,omitempty"`
	RelatedTasks             []string            `json:"related_tasks,omitempty"`
	QueueChanged             bool                `json:"queue_changed,omitempty"`
	MilestoneDecisionFocusID string              `json:"milestone_decision_focus_id,omitempty"`
	QueueFocusID             string              `json:"queue_focus_id,omitempty"`
	Recovery                 *SubmissionRecovery `json:"recovery,omitempty"`
	VerificationPasses       map[string]string   `json:"verification_passes,omitempty"`
	WaitGate                 *WaitGate           `json:"wait_gate,omitempty"`
	ReplacedGate             *WaitGate           `json:"replaced_gate,omitempty"`
	StageID                  string              `json:"stage_id,omitempty"`
	OperationID              string              `json:"operation_id,omitempty"`
	Action                   string              `json:"action"`
	ExecutionKey             string              `json:"execution_key,omitempty"`
	TaskID                   string              `json:"task_id,omitempty"`
	At                       string              `json:"at,omitempty"`
	Reason                   string              `json:"reason,omitempty"`
	Evidence                 []Evidence          `json:"evidence,omitempty"`
	Revision                 int64               `json:"revision,omitempty"`
}
type Claim struct {
	Resources          []string                   `json:"resources,omitempty"`
	ResourcesBound     bool                       `json:"resources_bound,omitempty"`
	Yielded            bool                       `json:"yielded,omitempty"`
	Retired            bool                       `json:"retired,omitempty"`
	VerificationPasses map[string]string          `json:"verification_passes,omitempty"`
	OperationID        string                     `json:"operation_id,omitempty"`
	ContractDigest     string                     `json:"contract_digest,omitempty"`
	DependencyInputs   map[string]DependencyInput `json:"dependency_inputs,omitempty"`
	ExecutionKey       string                     `json:"execution_key"`
	Role               string                     `json:"role"` // implementer or verifier, selected for this task.
	SessionID          string                     `json:"session_id"`
}

// WaitGate identifies one handoff. Resolutions refer to its ID even if the
// task has subsequently asked another question with exactly the same wording.
type WaitGate struct {
	WithholdSubmission bool   `json:"withhold_submission,omitempty"`
	Operation          bool   `json:"operation,omitempty"`
	ID                 string `json:"id"`
	Kind               string `json:"kind"` // question, resource, or parked
	Value              string `json:"value"`
}
type Task struct {
	AgentHarness             string                       `json:"agent_harness,omitempty"`
	Remediation              *RemediationReference        `json:"remediation,omitempty"`
	Component                string                       `json:"component,omitempty"`
	Specifications           []SpecBinding                `json:"specifications,omitempty"`
	WorkKey                  string                       `json:"work_key,omitempty"`
	SpecificationState       string                       `json:"specification_state,omitempty"`
	ExecutionState           string                       `json:"execution_state,omitempty"`
	Outcome                  string                       `json:"outcome,omitempty"`
	Blockers                 []Blocker                    `json:"blockers,omitempty"`
	Action                   *ActionTask                  `json:"action,omitempty"`
	Decision                 *Decision                    `json:"decision,omitempty"`
	Status                   string                       `json:"status,omitempty"`
	Notes                    string                       `json:"notes,omitempty"`
	Branch                   string                       `json:"branch,omitempty"`
	Worktree                 string                       `json:"worktree,omitempty"`
	Location                 string                       `json:"location,omitempty"`
	CheckedCriteria          map[string]bool              `json:"checked_criteria,omitempty"`
	ImportedHandoff          *ImportedHandoff             `json:"imported_handoff,omitempty"`
	VerificationDependencies []string                     `json:"verification_dependencies,omitempty"`
	AdmissionResources       map[string][]string          `json:"admission_resources,omitempty"`
	RoleSessions             map[string]map[string]string `json:"role_sessions,omitempty"`
	DependencyMilestones     map[string]string            `json:"dependency_milestones,omitempty"`
	SubmissionOrigin         string                       `json:"submission_origin,omitempty"`
	Output                   *OutputReference             `json:"output,omitempty"`
	DependencyInputs         map[string]DependencyInput   `json:"dependency_inputs,omitempty"`
	ReverificationInputs     map[string]DependencyInput   `json:"reverification_inputs,omitempty"`
	Planning                 *TaskPlanning                `json:"planning,omitempty"`
	WaitGate                 *WaitGate                    `json:"wait_gate,omitempty"`
	RequiredResources        []string                     `json:"required_resources,omitempty"`
	RoleResources            map[string][]string          `json:"role_resources,omitempty"`
	StepResources            map[string][]string          `json:"step_resources,omitempty"`
	CurrentStep              int                          `json:"current_step,omitempty"`
	// RequestedResources are additional leases requested during this step.
	// They survive handoff and are released when the implementation advances.
	RequestedResources   []string          `json:"requested_resources,omitempty"`
	Tags                 []string          `json:"tags,omitempty"`
	IDProfile            string            `json:"id_profile,omitempty"`
	VerificationWaived   bool              `json:"verification_waived,omitempty"` // Explicit Supervisor skip, distinct from disabled configuration.
	Sessions             map[string]string `json:"sessions,omitempty"`
	ID                   string            `json:"id"`
	Project              string            `json:"project,omitempty"`
	StageID              string            `json:"stage_id,omitempty"`
	Title                string            `json:"title"`
	Scope                string            `json:"scope,omitempty"`
	Steps                []string          `json:"steps,omitempty"`
	AcceptanceCriteria   []string          `json:"acceptance_criteria,omitempty"`
	Dependencies         []string          `json:"dependencies,omitempty"`
	State                string            `json:"state"`
	Policy               *Policy           `json:"policy,omitempty"`
	Claim                *Claim            `json:"claim,omitempty"`
	Implementers         []string          `json:"implementers,omitempty"`
	SessionID            string            `json:"session_id,omitempty"`
	Submitted            bool              `json:"submitted,omitempty"`
	Verification         string            `json:"verification,omitempty"` // pending, passed, failed, skipped, unavailable
	VerificationFailures int               `json:"verification_failures,omitempty"`
	Review               string            `json:"review,omitempty"`
	Environment          string            `json:"environment,omitempty"`
	PR                   string            `json:"pr,omitempty"`
	Merge                string            `json:"merge,omitempty"`
	WaitReason           string            `json:"wait_reason,omitempty"`
	RetryAt              string            `json:"retry_at,omitempty"`
	Unresolved           []string          `json:"unresolved,omitempty"`
	Evidence             []Evidence        `json:"evidence,omitempty"`
	History              []Event           `json:"history,omitempty"`
	Provenance           json.RawMessage   `json:"provenance,omitempty"`
}
type IDMigration struct {
	RetiredRoleSessions    map[string]map[string]map[string]string `json:"retired_role_sessions,omitempty"`
	OperationID            string                                  `json:"operation_id"`
	ExecutionKey           string                                  `json:"execution_key"`
	Reason                 string                                  `json:"reason"`
	Revision               int64                                   `json:"revision"`
	Tasks                  map[string]string                       `json:"tasks,omitempty"`
	RetiredSessions        map[string]map[string]string            `json:"retired_sessions,omitempty"`
	RetiredLastSessions    map[string]string                       `json:"retired_last_sessions,omitempty"`
	RetiredRuntimeSessions map[string][]string                     `json:"retired_runtime_sessions,omitempty"`
}
type IDMigrationPlan struct {
	Tasks               map[string]string `json:"tasks,omitempty"`
	RetireContinuations bool              `json:"retire_continuations,omitempty"`
}
type Snapshot struct {
	AgentHarness          string                               `json:"agent_harness,omitempty"`
	Assessments           map[string]AssessmentRecord          `json:"assessments,omitempty"`
	FindingDispositions   map[string]FindingDisposition        `json:"finding_dispositions,omitempty"`
	RemediationPlans      map[string]RemediationPlan           `json:"remediation_plans,omitempty"`
	Reconciliations       map[string]AppliedSpecReconciliation `json:"reconciliations,omitempty"`
	EvidenceApplicability []EvidenceApplicability              `json:"evidence_applicability,omitempty"`
	Specifications        map[string]Specification             `json:"-"` // Git-resolved documents; never another stored registry.
	specificationTree     string
	specificationRevision string
	ReconciledCommit      string      `json:"-"`
	Queue                 *TaskQueue  `json:"queue,omitempty"`
	QueueFocus            *QueueFocus `json:"queue_focus,omitempty"`
	legacySessionRole     string
	proofProblems         map[string]string
	Resources             map[string]Resource `json:"resources,omitempty"`
	evaluationAt          time.Time
	AuthorityCommit       string              `json:"-"`
	FormatVersion         int                 `json:"-"` // Observed datastore layout, independent of executable version.
	TaskProblems          map[string][]string `json:"-"`
	IssuedTaskIDs         map[string]bool     `json:"issued_task_ids,omitempty"`
	IDMigrations          []IDMigration       `json:"id_migrations,omitempty"`
	SchemaVersion         int                 `json:"schema_version"`
	ProductID             string              `json:"product_id,omitempty"`
	StoreID               string              `json:"store_id"`
	Revision              int64               `json:"revision"`
	Stages                map[string]Stage    `json:"stages"`
	Tasks                 map[string]Task     `json:"tasks"`
	History               []Event             `json:"history,omitempty"`
	Policy                Policy              `json:"policy"`
	AgentCLIs             []string            `json:"agent_clis,omitempty"`
}
type Request struct {
	AgentHarness          *string                 `json:"agent_harness,omitempty"`
	CompletionAssessments []AssessmentRecord      `json:"completion_assessments,omitempty"`
	TaskSelector          string                  `json:"task_selector,omitempty"`
	TaskIDs               []string                `json:"task_ids,omitempty"`
	Destination           string                  `json:"destination,omitempty"`
	Tags                  *TaskTagEdit            `json:"tags,omitempty"`
	Assessment            *AssessmentRecord       `json:"assessment,omitempty"`
	Disposition           *FindingDisposition     `json:"disposition,omitempty"`
	RemediationPlan       *RemediationPlan        `json:"remediation_plan,omitempty"`
	PlanID                string                  `json:"plan_id,omitempty"`
	SpecCommit            *SpecCommit             `json:"spec_commit,omitempty"`
	ExpectedReconciled    *string                 `json:"expected_reconciled,omitempty"`
	Reassessment          *SpecReassessment       `json:"reassessment,omitempty"`
	SpecSchedule          *SpecSchedule           `json:"spec_schedule,omitempty"`
	Reconciliation        *SpecReconciliationPlan `json:"reconciliation,omitempty"`
	SpecID                string                  `json:"spec_id,omitempty"`
	ExpectedTaskDigest    string                  `json:"expected_task_digest,omitempty"`
	First                 bool                    `json:"first,omitempty"`
	Last                  bool                    `json:"last,omitempty"`
	CheckName             string                  `json:"check_name,omitempty"`
	Metadata              *TaskMetadata           `json:"metadata,omitempty"`
	Before                string                  `json:"before,omitempty"`
	After                 string                  `json:"after,omitempty"`
	Dependents            bool                    `json:"dependents,omitempty"`
	QueueFocusMode        *bool                   `json:"queue_focus_mode,omitempty"`
	QueueFocus            *QueueFocus             `json:"queue_focus,omitempty"`
	ExpectedFocusID       string                  `json:"expected_focus_id,omitempty"`
	Recovery              *SubmissionRecovery     `json:"recovery,omitempty"`
	AdmissionResources    map[string][]string     `json:"admission_resources,omitempty"`
	ExpectedClaim         string                  `json:"expected_claim,omitempty"`
	Output                *OutputReference        `json:"output,omitempty"`
	Resource              *Resource               `json:"resource,omitempty"`
	RoleResources         map[string][]string     `json:"role_resources,omitempty"`
	StepPlan              *StepPlan               `json:"step_plan,omitempty"`
	// Probe marks a renewable, controller-generated observation proposal. A
	// manual observation without this marker is an ordinary durable write.
	Probe bool `json:"probe,omitempty"`
	// Schedule marks a scheduler's observed resource wait or empty queue refill.
	// Worker handoffs and manual queue decisions remain durable.
	Schedule         bool             `json:"schedule,omitempty"`
	WaitGate         *WaitGate        `json:"wait_gate,omitempty"`
	GateID           string           `json:"gate_id,omitempty"`
	ResumeState      string           `json:"resume_state,omitempty"`
	Step             *int             `json:"step,omitempty"`
	ExpectedCommit   string           `json:"expected_commit,omitempty"`
	IDMigration      *IDMigrationPlan `json:"id_migration,omitempty"`
	OperationID      string           `json:"operation_id"`
	ExpectedRevision *int64           `json:"expected_revision,omitempty"`
	Action           string           `json:"action"`
	ExecutionKey     string           `json:"-"` // Internal execution routing, not caller identity or authority.
	Project          string           `json:"project,omitempty"`
	StageID          string           `json:"stage_id,omitempty"`
	TaskID           string           `json:"task_id,omitempty"`
	Stage            *Stage           `json:"stage,omitempty"`
	Task             *Task            `json:"task,omitempty"`
	Policy           *Policy          `json:"policy,omitempty"`
	AgentCLIs        []string         `json:"agent_clis,omitempty"`
	Snapshot         *Snapshot        `json:"snapshot,omitempty"`
	Reason           string           `json:"reason,omitempty"`
	Role             string           `json:"role,omitempty"`
	SessionID        string           `json:"session_id,omitempty"`
	RetryAt          string           `json:"retry_at,omitempty"`
	Outcome          string           `json:"outcome,omitempty"`
	Evidence         []Evidence       `json:"evidence,omitempty"`

	IDReconciliation *IDReconciliation `json:"id_reconciliation,omitempty"`
	Admission        *TaskAdmission    `json:"admission,omitempty"`
}
type Result struct {
	Assessment                *AssessmentRecord          `json:"assessment,omitempty"`
	Disposition               *FindingDisposition        `json:"disposition,omitempty"`
	RemediationPlan           *RemediationPlan           `json:"remediation_plan,omitempty"`
	SpecRevisionID            string                     `json:"spec_revision_id,omitempty"`
	ReconciliationTagAdvanced bool                       `json:"reconciliation_tag_advanced,omitempty"`
	Reconciliation            *AppliedSpecReconciliation `json:"reconciliation,omitempty"`
	RelatedTasks              map[string]Task            `json:"related_tasks,omitempty"`
	Queue                     *TaskQueue                 `json:"queue,omitempty"`
	QueueFocus                *QueueFocus                `json:"queue_focus,omitempty"`
	ReleasedFocusID           string                     `json:"released_focus_id,omitempty"`
	Recovery                  *SubmissionRecovery        `json:"recovery,omitempty"`
	Resource                  *Resource                  `json:"resource,omitempty"`
	PushPending               bool                       `json:"push_pending,omitempty"`
	Warnings                  []string                   `json:"warnings,omitempty"`
	OperationID               string                     `json:"operation_id"`
	StoreID                   string                     `json:"store_id"`
	Revision                  int64                      `json:"revision"`
	Action                    string                     `json:"action"`
	Task                      *Task                      `json:"task,omitempty"`

	ImportedSubmissionBaselines map[string]Task  `json:"imported_submission_baselines,omitempty"`
	Admission                   *TaskAdmission   `json:"admission,omitempty"`
	IDMigration                 *IDMigrationPlan `json:"id_migration,omitempty"`
}
