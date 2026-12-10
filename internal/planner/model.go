// Package planner forecasts work from immutable Aplec observations.
package planner

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

const (
	implementer = "implementer"
	verifier    = "verifier"
	closure     = "closure"
)

// Resource is a shared forecast capacity. Aliases refer to the same pool.
type Resource struct {
	Name        string   `json:"name"`
	Capacity    int      `json:"capacity,omitempty"`
	Aliases     []string `json:"aliases,omitempty"`
	Description string   `json:"description,omitempty"`
}

// Baseline stores pinned dates for comparison, with optional fallback estimates
// and dependencies supplied through the explicit legacy-plan input.
type Baseline struct {
	Date  string        `json:"baselineDate"`
	Tasks []BaselineRow `json:"tasks"`
}

// BaselineRow compares one task against a previously published projection.
type BaselineRow struct {
	ID           string   `json:"id"`
	Product      string   `json:"product,omitempty"`
	PlannedStart string   `json:"plannedStart,omitempty"`
	PlannedEnd   string   `json:"plannedFinish,omitempty"`
	DurationDays *float64 `json:"durationDays,omitempty"`
	Dependencies []string `json:"dependsOn,omitempty"`
}

// MilestoneDefinition derives a report marker from a scheduled task.
type MilestoneDefinition struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Product string `json:"product,omitempty"`
	Task    string `json:"task"`
	At      string `json:"at"`
	Offset  string `json:"offset,omitempty"`
}

// Options are the inputs to a schedule. Report windows apply separately.
type Options struct {
	AsOf                        time.Time
	Tags                        []string
	Workers                     map[string]int
	Resources                   []Resource
	Baseline                    *Baseline
	UseLegacyEstimates          bool
	Milestones                  []MilestoneDefinition
	ImplementationOnly          bool
	DefaultVerificationEstimate *core.PlanEstimate
	// The external forecast protocol does not carry native receipt proofs.
	withoutReceiptProof bool
}

// Source identifies the committed observation used by a plan.
type Source struct {
	Product  string `json:"product"`
	Store    string `json:"store_id,omitempty"`
	Revision int64  `json:"revision"`
	Commit   string `json:"authority_commit,omitempty"`
}

// Diagnostic identifies evidence missing from the forecast or an assumption
// made when using it.
type Diagnostic struct {
	Severity string `json:"severity"`
	Code     string `json:"code"`
	Product  string `json:"product,omitempty"`
	Task     string `json:"task,omitempty"`
	Role     string `json:"role,omitempty"`
	Message  string `json:"message"`
}

// Assignment identifies a forecast capacity slot.
type Assignment struct {
	Resource string `json:"resource"`
	Slot     int    `json:"slot"`
}

// Phase is a non-preemptive interval for one role.
type Phase struct {
	Role           string             `json:"role"`
	Start          time.Time          `json:"start"`
	End            time.Time          `json:"end"`
	Worker         int                `json:"worker,omitempty"`
	Resources      []Assignment       `json:"resources,omitempty"`
	Estimate       *core.PlanEstimate `json:"estimate,omitempty"`
	EstimateSource string             `json:"estimate_source"`
	Active         bool               `json:"active,omitempty"`
}

// Row contains observed task state and any forecast or historical interval.
// An undated row stays in the inventory and never implies a finish date.
type Row struct {
	Product                  string              `json:"product"`
	ID                       string              `json:"id"`
	Project                  string              `json:"project"`
	ProjectTitle             string              `json:"project_title,omitempty"`
	Title                    string              `json:"title"`
	State                    string              `json:"state"`
	Verification             string              `json:"verification,omitempty"`
	Priority                 int                 `json:"priority"`
	Dependencies             []string            `json:"dependencies,omitempty"`
	DependencyMilestones     map[string]string   `json:"dependency_milestones,omitempty"`
	VerificationDependencies []string            `json:"verification_dependencies,omitempty"`
	RequiredResources        []string            `json:"required_resources,omitempty"`
	RoleResources            map[string][]string `json:"role_resources,omitempty"`
	AdmissionResources       map[string][]string `json:"admission_resources,omitempty"`
	Planning                 *core.TaskPlanning  `json:"planning,omitempty"`
	PlanningOnly             bool                `json:"planning_only,omitempty"`
	DependencyOnly           bool                `json:"dependency_only,omitempty"`
	Unresolved               []string            `json:"unresolved,omitempty"`
	WaitGate                 *core.WaitGate      `json:"wait_gate,omitempty"`
	RetryAt                  string              `json:"retry_at,omitempty"`
	Start                    *time.Time          `json:"start,omitempty"`
	End                      *time.Time          `json:"end,omitempty"`
	FinishForecast           bool                `json:"finish_forecast,omitempty"`
	Kind                     string              `json:"kind"` // actual, forecast, undated
	TimingSource             string              `json:"timing_source,omitempty"`
	Phases                   []Phase             `json:"phases,omitempty"`
	Baseline                 *BaselineRow        `json:"baseline,omitempty"`
	FinishDeltaSeconds       *int64              `json:"finish_delta_seconds,omitempty"`
	ForecastConditions       []string            `json:"forecast_conditions,omitempty"`
	Critical                 bool                `json:"critical,omitempty"`
}

// Constraint preserves capacity-induced ordering separately from dependencies.
type Constraint struct {
	FromProduct string `json:"from_product"`
	FromTask    string `json:"from_task"`
	FromRole    string `json:"from_role"`
	ToProduct   string `json:"to_product"`
	ToTask      string `json:"to_task"`
	ToRole      string `json:"to_role"`
	Kind        string `json:"kind"`
	Resource    string `json:"resource,omitempty"`
	Slot        int    `json:"slot"`
}

// Milestone contains a definition and its derived date when available.
type Milestone struct {
	MilestoneDefinition
	Date *time.Time `json:"date,omitempty"`
}

// Schedule is the complete, reproducible result. Report filters never modify it.
type Schedule struct {
	Version      int            `json:"version"`
	AsOf         time.Time      `json:"as_of"`
	Sources      []Source       `json:"sources"`
	Workers      map[string]int `json:"workers"`
	Resources    []Resource     `json:"resources"`
	Policy       string         `json:"verification_mode"`
	BaselineDate string         `json:"baseline_date,omitempty"`
	Tasks        []Row          `json:"tasks"`
	Constraints  []Constraint   `json:"constraints"`
	Milestones   []Milestone    `json:"milestones"`
	Diagnostics  []Diagnostic   `json:"diagnostics"`
}

type taskKey struct{ product, id string }

func lessTask(a, b taskKey) bool {
	if a.product != b.product {
		return a.product < b.product
	}
	return a.id < b.id
}

func timePointer(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

func observedTime(value string) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339Nano, value)
}

func dated(value string) (time.Time, error) {
	if t, err := time.Parse(time.DateOnly, value); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339Nano, value)
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func preparation(options Options) (Schedule, map[string]string, error) {
	s := Schedule{
		Version: 1, AsOf: options.AsOf.UTC(),
		Policy: "policy", Workers: map[string]int{implementer: 1, verifier: 1},
		Sources: []Source{}, Tasks: []Row{}, Milestones: []Milestone{}, Diagnostics: []Diagnostic{}, Constraints: []Constraint{},
		Resources: append([]Resource{}, options.Resources...),
	}
	if s.AsOf.IsZero() {
		return s, nil, fmt.Errorf("as-of timestamp is required")
	}
	for role, count := range options.Workers {
		if (role != implementer && role != verifier) || count < 1 || count > 10000 {
			return s, nil, fmt.Errorf("invalid worker count %d for %q", count, role)
		}
		s.Workers[role] = count
	}
	if options.ImplementationOnly {
		s.Policy = "implementation-only"
	}
	if options.DefaultVerificationEstimate != nil {
		if options.ImplementationOnly {
			return s, nil, fmt.Errorf("default verification estimate requires policy verification mode")
		}
		if _, err := options.DefaultVerificationEstimate.Elapsed(); err != nil {
			return s, nil, fmt.Errorf("default verification estimate: %w", err)
		}
	}
	if options.UseLegacyEstimates && options.Baseline == nil {
		return s, nil, fmt.Errorf("legacy estimates require a baseline")
	}
	if options.Baseline != nil {
		s.BaselineDate = options.Baseline.Date
	}
	aliases := map[string]string{}
	sort.Slice(s.Resources, func(i, j int) bool { return s.Resources[i].Name < s.Resources[j].Name })
	for i := range s.Resources {
		r := &s.Resources[i]
		if r.Capacity == 0 {
			r.Capacity = 1
		}
		if r.Capacity < 1 || r.Capacity > 10000 {
			return s, nil, fmt.Errorf("invalid capacity for resource %q", r.Name)
		}
		for _, name := range append([]string{r.Name}, r.Aliases...) {
			key := strings.ToLower(name)
			if strings.TrimSpace(name) != name || name == "" || aliases[key] != "" || key == implementer || key == verifier {
				return s, nil, fmt.Errorf("invalid, duplicate or reserved resource name %q", name)
			}
			aliases[key] = r.Name
		}
	}
	return s, aliases, nil
}

func (s *Schedule) note(task taskKey, severity, code, role, message string) {
	s.Diagnostics = append(s.Diagnostics, Diagnostic{
		Product: task.product, Task: task.id, Severity: severity, Code: code, Role: role, Message: message,
	})
}

func baselineRows(snap core.Snapshot, product string, baseline *Baseline) (map[string]BaselineRow, error) {
	rows := map[string]BaselineRow{}
	if baseline == nil {
		return rows, nil
	}
	if baseline.Date != "" {
		if _, err := dated(baseline.Date); err != nil {
			return nil, fmt.Errorf("invalid baseline date: %w", err)
		}
	}
	for _, row := range baseline.Tasks {
		if row.Product != "" && row.Product != product {
			continue
		}
		row.ID = snap.ResolveTaskID(row.ID)
		_, duplicate := rows[row.ID]
		if row.ID == "" || duplicate {
			return nil, fmt.Errorf("empty or duplicate baseline task ID %q", row.ID)
		}
		for _, value := range []string{row.PlannedStart, row.PlannedEnd} {
			if value != "" {
				if _, err := dated(value); err != nil {
					return nil, fmt.Errorf("baseline task %s: %w", row.ID, err)
				}
			}
		}
		if row.PlannedStart != "" && row.PlannedEnd != "" {
			start, _ := dated(row.PlannedStart)
			end, _ := dated(row.PlannedEnd)
			if end.Before(start) {
				return nil, fmt.Errorf("baseline task %s ends before it starts", row.ID)
			}
		}
		if row.DurationDays != nil && (*row.DurationDays < 0 || *row.DurationDays >= float64(math.MaxInt64)/float64(24*time.Hour)) {
			return nil, fmt.Errorf("invalid baseline duration for %s", row.ID)
		}
		rows[row.ID] = row
	}
	return rows, nil
}
