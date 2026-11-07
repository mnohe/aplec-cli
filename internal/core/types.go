// Package core owns Aplec's transactional local task state.
package core

import "encoding/json"

const SchemaVersion = 2

type Policy struct {
	Verification *bool `json:"verification,omitempty"`
	Environment  *bool `json:"environment,omitempty"`
	Review       *bool `json:"review,omitempty"`
	PR           *bool `json:"pr,omitempty"`
	Merge        *bool `json:"merge,omitempty"`
}

type Actor struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // human or agent; registration is attribution, not authentication.
	Name string `json:"name,omitempty"`
}
type Grant struct {
	ID        string `json:"id"`
	Recipient string `json:"recipient"`
	Role      string `json:"role"` // supervisor or same-task-verification waiver.
	ProjectID string `json:"project_id,omitempty"`
	TaskID    string `json:"task_id,omitempty"`
	GrantedBy string `json:"granted_by"`
	Reason    string `json:"reason"`
}
type Project struct {
	Tags        []string `json:"tags,omitempty"`
	IDProfile   string   `json:"id_profile,omitempty"`
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Policy      *Policy  `json:"policy,omitempty"`
}
type Stage struct {
	Review        string     `json:"review,omitempty"`
	Environment   string     `json:"environment,omitempty"`
	ReviewedTasks []string   `json:"reviewed_tasks,omitempty"`
	Evidence      []Evidence `json:"evidence,omitempty"`
	ID            string     `json:"id"`
	ProjectID     string     `json:"project_id"`
	Title         string     `json:"title"`
	Policy        *Policy    `json:"policy,omitempty"`
}
type Evidence struct {
	Kind      string `json:"kind,omitempty"`
	Summary   string `json:"summary"`
	Reference string `json:"reference,omitempty"`
	ActorID   string `json:"actor_id,omitempty"`
	At        string `json:"at,omitempty"`
}
type Event struct {
	StageID     string     `json:"stage_id,omitempty"`
	OperationID string     `json:"operation_id,omitempty"`
	Action      string     `json:"action"`
	ActorID     string     `json:"actor_id,omitempty"`
	TaskID      string     `json:"task_id,omitempty"`
	At          string     `json:"at,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	Evidence    []Evidence `json:"evidence,omitempty"`
	Revision    int64      `json:"revision,omitempty"`
}
type Claim struct {
	ActorID   string `json:"actor_id"`
	Role      string `json:"role"` // implementer or verifier, selected for this task.
	SessionID string `json:"session_id"`
}
type Task struct {
	Tags               []string          `json:"tags,omitempty"`
	IDProfile          string            `json:"id_profile,omitempty"`
	VerificationWaived bool              `json:"verification_waived,omitempty"` // Explicit Supervisor skip, distinct from disabled configuration.
	Sessions           map[string]string `json:"sessions,omitempty"`
	ID                 string            `json:"id"`
	ProjectID          string            `json:"project_id"`
	StageID            string            `json:"stage_id,omitempty"`
	Title              string            `json:"title"`
	Scope              string            `json:"scope,omitempty"`
	Steps              []string          `json:"steps,omitempty"`
	AcceptanceCriteria []string          `json:"acceptance_criteria,omitempty"`
	Dependencies       []string          `json:"dependencies,omitempty"`
	State              string            `json:"state"`
	Policy             *Policy           `json:"policy,omitempty"`
	Claim              *Claim            `json:"claim,omitempty"`
	Implementers       []string          `json:"implementers,omitempty"`
	SessionID          string            `json:"session_id,omitempty"`
	Submitted          bool              `json:"submitted,omitempty"`
	Verification       string            `json:"verification,omitempty"` // pending, passed, failed, skipped, unavailable
	Review             string            `json:"review,omitempty"`
	Environment        string            `json:"environment,omitempty"`
	PR                 string            `json:"pr,omitempty"`
	Merge              string            `json:"merge,omitempty"`
	WaitReason         string            `json:"wait_reason,omitempty"`
	RetryAt            string            `json:"retry_at,omitempty"`
	Unresolved         []string          `json:"unresolved,omitempty"`
	Evidence           []Evidence        `json:"evidence,omitempty"`
	History            []Event           `json:"history,omitempty"`
	Provenance         json.RawMessage   `json:"provenance,omitempty"`
}
type IDMigration struct {
	OperationID            string                       `json:"operation_id"`
	ActorID                string                       `json:"actor_id"`
	Reason                 string                       `json:"reason"`
	Revision               int64                        `json:"revision"`
	Projects               map[string]string            `json:"projects,omitempty"`
	Tasks                  map[string]string            `json:"tasks,omitempty"`
	RetiredSessions        map[string]map[string]string `json:"retired_sessions,omitempty"`
	RetiredLastSessions    map[string]string            `json:"retired_last_sessions,omitempty"`
	RetiredRuntimeSessions map[string][]string          `json:"retired_runtime_sessions,omitempty"`
}
type IDMigrationPlan struct {
	Projects            map[string]string `json:"projects,omitempty"`
	Tasks               map[string]string `json:"tasks,omitempty"`
	RetireContinuations bool              `json:"retire_continuations,omitempty"`
}
type Snapshot struct {
	AuthorityCommit  string              `json:"-"`
	TaskProblems     map[string][]string `json:"-"`
	IssuedTaskIDs    map[string]bool     `json:"issued_task_ids,omitempty"`
	IssuedProjectIDs map[string]bool     `json:"issued_project_ids,omitempty"`
	IDMigrations     []IDMigration       `json:"id_migrations,omitempty"`
	SchemaVersion    int                 `json:"schema_version"`
	StoreID          string              `json:"store_id"`
	Revision         int64               `json:"revision"`
	Projects         map[string]Project  `json:"projects"`
	Stages           map[string]Stage    `json:"stages"`
	Tasks            map[string]Task     `json:"tasks"`
	Actors           map[string]Actor    `json:"actors"`
	Grants           []Grant             `json:"grants,omitempty"`
	History          []Event             `json:"history,omitempty"`
	Policy           Policy              `json:"policy"`
	AgentCLIs        []string            `json:"agent_clis,omitempty"`
}
type Request struct {
	ExpectedCommit   string           `json:"expected_commit,omitempty"`
	IDMigration      *IDMigrationPlan `json:"id_migration,omitempty"`
	OperationID      string           `json:"operation_id"`
	ExpectedRevision *int64           `json:"expected_revision,omitempty"`
	Action           string           `json:"action"`
	ActorID          string           `json:"actor_id,omitempty"`
	ProjectID        string           `json:"project_id,omitempty"`
	StageID          string           `json:"stage_id,omitempty"`
	TaskID           string           `json:"task_id,omitempty"`
	Project          *Project         `json:"project,omitempty"`
	Stage            *Stage           `json:"stage,omitempty"`
	Task             *Task            `json:"task,omitempty"`
	Actor            *Actor           `json:"actor,omitempty"`
	Grant            *Grant           `json:"grant,omitempty"`
	Policy           *Policy          `json:"policy,omitempty"`
	AgentCLIs        []string         `json:"agent_clis,omitempty"`
	Snapshot         *Snapshot        `json:"snapshot,omitempty"`
	Reason           string           `json:"reason,omitempty"`
	Role             string           `json:"role,omitempty"`
	SessionID        string           `json:"session_id,omitempty"`
	RetryAt          string           `json:"retry_at,omitempty"`
	Outcome          string           `json:"outcome,omitempty"`
	Evidence         []Evidence       `json:"evidence,omitempty"`
}
type Result struct {
	Warnings    []string `json:"warnings,omitempty"`
	OperationID string   `json:"operation_id"`
	StoreID     string   `json:"store_id"`
	Revision    int64    `json:"revision"`
	Action      string   `json:"action"`
	Task        *Task    `json:"task,omitempty"`
}
