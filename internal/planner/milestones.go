package planner

import (
	"fmt"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func (s *Schedule) addMilestones(definitions []MilestoneDefinition, inputs map[string]core.Snapshot, tasks map[taskKey]*work) error {
	ids := map[string]bool{}
	for _, def := range definitions {
		if def.ID == "" || ids[def.ID] || def.Task == "" || (def.At != "start" && def.At != "end") {
			return fmt.Errorf("milestone requires a unique id, task, and start or end anchor: %q", def.ID)
		}
		ids[def.ID] = true
		if def.Label == "" {
			def.Label = def.ID
		}
		var offset time.Duration
		if def.Offset != "" {
			var err error
			offset, err = core.ParseElapsedDuration(def.Offset)
			if err != nil {
				return fmt.Errorf("milestone %s: %w", def.ID, err)
			}
		}
		var anchor *work
		for product, snapshot := range inputs {
			if def.Product != "" && product != def.Product {
				continue
			}
			id := snapshot.ResolveTaskID(def.Task)
			if candidate := tasks[taskKey{product, id}]; candidate != nil {
				if anchor != nil {
					return fmt.Errorf("milestone %s matches more than one product; specify product", def.ID)
				}
				anchor = candidate
			}
		}
		dated := Milestone{MilestoneDefinition: def}
		if anchor != nil {
			dated.Task, dated.Product = anchor.key.id, anchor.key.product
			instant := anchor.row.Start
			if def.At == "end" {
				instant = anchor.row.End
			}
			if instant != nil && (def.At == "start" || anchor.settled) {
				date := instant.Add(offset)
				if date.Year() > 9999 {
					return fmt.Errorf("milestone %s exceeds the supported date range", def.ID)
				}
				dated.Date = timePointer(date)
			}
		}
		if dated.Date == nil {
			s.note(taskKey{dated.Product, dated.Task}, "warning", "milestone-undated", "", def.ID+" has no dated anchor.")
		}
		s.Milestones = append(s.Milestones, dated)
	}
	return nil
}

func (s *Schedule) markCritical(ordered []*work, tasks map[taskKey]*work) {
	first, last, start, end := map[taskKey]placement{}, map[taskKey]placement{}, map[placement]time.Time{}, map[placement]time.Time{}
	makespan := s.AsOf
	for _, w := range ordered {
		for _, p := range w.row.Phases {
			current := placement{w.key, p.Role}
			if _, found := first[w.key]; !found {
				first[w.key] = current
			}
			last[w.key] = current
			start[current], end[current] = p.Start, p.End
		}
		if w.settled && w.row.Kind == "forecast" {
			makespan = latest(makespan, *w.row.End)
			if w.row.End.After(end[last[w.key]]) {
				completion := placement{w.key, closure}
				start[completion], end[completion] = *w.row.End, *w.row.End
				last[w.key] = completion
			}
		}
	}
	predecessors := map[placement][]placement{}
	add := func(from, to placement) {
		if t := end[from]; !t.IsZero() && t.Equal(start[to]) {
			predecessors[to] = append(predecessors[to], from)
		}
	}
	for _, w := range ordered {
		if len(w.row.Phases) == 2 {
			add(first[w.key], placement{w.key, w.row.Phases[1].Role})
		}
		for _, id := range w.row.Dependencies {
			parent := taskKey{w.key.product, id}
			from := last[parent]
			if w.row.DependencyMilestones[id] == "submitted" {
				if w.implementationInputs[id] {
					continue
				}
				from = placement{parent, implementer}
			}
			for _, phase := range w.row.Phases {
				if phase.Role != implementer || !w.implementationInputs[id] {
					add(from, placement{w.key, phase.Role})
				}
			}
			if last[w.key].role == closure {
				add(from, last[w.key])
			}
		}
		for _, id := range w.row.VerificationDependencies {
			if !w.verificationPasses[id] {
				add(placement{taskKey{w.key.product, id}, verifier}, placement{w.key, verifier})
			}
		}
	}
	for _, edge := range s.Constraints {
		add(placement{taskKey{edge.FromProduct, edge.FromTask}, edge.FromRole}, placement{taskKey{edge.ToProduct, edge.ToTask}, edge.ToRole})
	}
	marked := map[placement]bool{}
	var mark func(placement)
	mark = func(p placement) {
		if marked[p] {
			return
		}
		marked[p] = true
		tasks[p.task].row.Critical = true
		for _, from := range predecessors[p] {
			mark(from)
		}
	}
	for _, w := range ordered {
		if w.settled && w.row.Kind == "forecast" && w.row.End.Equal(makespan) {
			mark(last[w.key])
		}
	}
}
