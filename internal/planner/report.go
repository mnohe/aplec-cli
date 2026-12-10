package planner

import (
	"fmt"
	"time"
)

// Window selects a half-open date range from a completed schedule.
type Window struct {
	Start *time.Time `json:"start,omitempty"`
	End   *time.Time `json:"end,omitempty"`
}

// Report is the visible part of a complete schedule, with unfiltered diagnostics.
type Report struct {
	Schedule
	Window Window `json:"window"`
}

func reportWindow(anchor time.Time, start, end string, week bool) (Window, error) {
	var w Window
	if week {
		if start != "" {
			return w, fmt.Errorf("select --start or --week")
		}
		start = anchor.AddDate(0, 0, -7).Format(time.RFC3339Nano)
	}
	parse := func(value string) (*time.Time, error) {
		if value == "" {
			return nil, nil
		}
		when, err := time.ParseInLocation(time.DateOnly, value, anchor.Location())
		if err != nil {
			when, err = time.Parse(time.RFC3339Nano, value)
		}
		return timePointer(when), err
	}
	var err error
	if w.Start, err = parse(start); err != nil {
		return w, fmt.Errorf("report start: %w", err)
	}
	if w.End, err = parse(end); err != nil {
		return w, fmt.Errorf("report end: %w", err)
	}
	if w.Start != nil && w.End != nil && !w.Start.Before(*w.End) {
		return w, fmt.Errorf("report end must be after start")
	}
	return w, nil
}

// Apply selects visible intervals and edges after scheduling. Undated rows
// remain visible because they have no date by which to exclude them.
func (w Window) Apply(full Schedule) Report {
	s := full
	s.Tasks = []Row{}
	s.Milestones = []Milestone{}
	s.Constraints = []Constraint{}
	included := map[taskKey]bool{}
	for _, row := range full.Tasks {
		if row.Start != nil && row.End != nil && !w.overlaps(*row.Start, *row.End) {
			continue
		}
		s.Tasks = append(s.Tasks, row)
		included[taskKey{row.Product, row.ID}] = true
	}
	for _, milestone := range full.Milestones {
		if milestone.Date == nil || w.overlaps(*milestone.Date, *milestone.Date) {
			s.Milestones = append(s.Milestones, milestone)
		}
	}
	for _, edge := range full.Constraints {
		if included[taskKey{edge.FromProduct, edge.FromTask}] && included[taskKey{edge.ToProduct, edge.ToTask}] {
			s.Constraints = append(s.Constraints, edge)
		}
	}
	return Report{Schedule: s, Window: w}
}

func (w Window) overlaps(start, end time.Time) bool {
	if w.End != nil && !start.Before(*w.End) {
		return false
	}
	if w.Start == nil {
		return true
	}
	if start.Equal(end) {
		return !end.Before(*w.Start)
	}
	return end.After(*w.Start)
}
