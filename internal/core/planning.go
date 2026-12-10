package core

import (
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"
)

// PlanEstimate describes an elapsed-duration forecast and its authorship.
type PlanEstimate struct {
	Duration string `json:"duration"`
	At       string `json:"at"`
	By       string `json:"by"`
}

// TaskPlanning records authored estimates and source observations. The latter
// survive migration and are distinct from native task-state events.
type TaskPlanning struct {
	Priority             *int          `json:"priority,omitempty"`
	Estimate             *PlanEstimate `json:"estimate,omitempty"`
	VerificationEstimate *PlanEstimate `json:"verification_estimate,omitempty"`
	StartedAt            string        `json:"started_at,omitempty"`
	CompletedAt          string        `json:"completed_at,omitempty"`
	HistoryDate          string        `json:"history_date,omitempty"`
	BlockedBy            string        `json:"blocked_by,omitempty"`
}

var elapsedPattern = regexp.MustCompile(`^P(?:(\d+(?:\.\d+)?)D)?(?:T(?:(\d+(?:\.\d+)?)H)?(?:(\d+(?:\.\d+)?)M)?(?:(\d+(?:\.\d+)?)S)?)?$`)

// ParseElapsedDuration parses ISO 8601 day, hour, minute and second units.
// A day is exactly 24 hours. Calendar years and months have no fixed length.
func ParseElapsedDuration(value string) (time.Duration, error) {
	parts := elapsedPattern.FindStringSubmatch(value)
	if len(value) > 80 || parts == nil || value == "P" || strings.HasSuffix(value, "T") {
		return 0, fmt.Errorf("invalid elapsed duration %q", value)
	}
	var total big.Rat
	for i, unit := range []time.Duration{24 * time.Hour, time.Hour, time.Minute, time.Second} {
		if parts[i+1] == "" {
			continue
		}
		var fraction, scale big.Rat
		fraction.SetString(parts[i+1])
		total.Add(&total, fraction.Mul(&fraction, scale.SetInt64(int64(unit))))
	}
	if !total.IsInt() || !total.Num().IsInt64() {
		return 0, fmt.Errorf("elapsed duration %q exceeds supported range or precision", value)
	}
	return time.Duration(total.Num().Int64()), nil
}

// Elapsed checks the estimate's duration and required provenance.
func (e PlanEstimate) Elapsed() (time.Duration, error) {
	duration, err := ParseElapsedDuration(e.Duration)
	if err != nil {
		return 0, err
	}
	if _, err := time.Parse(time.RFC3339Nano, e.At); err != nil {
		return 0, fmt.Errorf("estimate requires an RFC 3339 timestamp with offset: %w", err)
	}
	if strings.TrimSpace(e.By) == "" {
		return 0, fmt.Errorf("estimate requires an estimator")
	}
	return duration, nil
}

func validatePlanningAuthoring(p *TaskPlanning) error {
	if p == nil {
		return nil
	}
	if p.StartedAt != "" || p.CompletedAt != "" || p.HistoryDate != "" || p.BlockedBy != "" {
		return fmt.Errorf("source observations belong in import")
	}
	if p.Priority != nil && *p.Priority < 0 {
		return fmt.Errorf("planning priority must be nonnegative")
	}
	for _, estimate := range []*PlanEstimate{p.Estimate, p.VerificationEstimate} {
		if estimate != nil {
			if _, err := estimate.Elapsed(); err != nil {
				return err
			}
		}
	}
	return nil
}

func editTaskPlan(s *Snapshot, r Request) error {
	if r.Task == nil || r.ExpectedRevision == nil || r.ExpectedCommit == "" {
		return fmt.Errorf("task.plan requires a task and the original revision and commit")
	}
	task, ok := s.Tasks[r.Task.ID]
	if !ok || (r.TaskID != "" && r.TaskID != task.ID) {
		return fmt.Errorf("task.plan needs one known task ID")
	}

	if err := validatePlanningAuthoring(r.Task.Planning); err != nil {
		return err
	}
	var plan TaskPlanning
	if task.Planning != nil {
		plan = *task.Planning
	}
	var authored TaskPlanning
	if r.Task.Planning != nil {
		authored = *r.Task.Planning
	}
	plan.Priority = authored.Priority
	plan.Estimate = authored.Estimate
	plan.VerificationEstimate = authored.VerificationEstimate
	if plan == (TaskPlanning{}) {
		task.Planning = nil
	} else {
		task.Planning = &plan
	}
	s.Tasks[task.ID] = task
	return nil
}
