package planner

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

type placement struct {
	task taskKey
	role string
}

type slot struct {
	end     time.Time
	last    placement
	unknown bool
}

type pool []slot

func (p pool) available() int {
	best := -1
	for i := range p {
		if !p[i].unknown && (best < 0 || p[i].end.Before(p[best].end)) {
			best = i
		}
	}
	return best
}

type capacity struct {
	workers   map[string]pool
	resources map[string]pool
}

type allocation struct {
	name  string
	pool  pool
	index int
}

func (c capacity) allocations(spec phaseSpec) []allocation {
	worker := c.workers[spec.role]
	result := []allocation{{pool: worker, index: worker.available()}}
	for _, name := range spec.resources {
		p := c.resources[name]
		result = append(result, allocation{name: name, pool: p, index: p.available()})
	}
	return result
}

// Build schedules the complete selected graph and its dependency closure.
// Dependencies resolve inside their source store. Capacity is shared by all sources.
func Build(snapshots []core.Snapshot, options Options) (Schedule, error) {
	inputs := map[string]core.Snapshot{}
	projectIDs := map[string]bool{}
	var sources []Source
	for _, snapshot := range snapshots {
		product := snapshot.ProductID
		if product == "" {
			product = snapshot.StoreID
		}
		if _, duplicate := inputs[product]; product == "" || duplicate {
			return Schedule{}, fmt.Errorf("empty or duplicate plan product %q", product)
		}
		inputs[product] = snapshot
		sources = append(sources, Source{Product: product, Store: snapshot.StoreID, Revision: snapshot.Revision, Commit: snapshot.AuthorityCommit})
		for _, t := range snapshot.Tasks {
			for _, tag := range t.Tags {
				projectIDs[tag] = true
			}
			if t.Project != "" {
				projectIDs["project:"+t.Project] = true
			}
		}
	}
	for _, project := range options.Tags {
		if !projectIDs[project] {
			return Schedule{}, fmt.Errorf("unknown tag %q", project)
		}
	}
	options, unavailable, err := withResourceCatalog(options, inputs)
	if err != nil {
		return Schedule{}, err
	}
	s, aliases, err := preparation(options)
	if err != nil {
		return s, err
	}
	s.Sources = append(s.Sources, sources...)
	sort.Slice(s.Sources, func(i, j int) bool { return s.Sources[i].Product < s.Sources[j].Product })
	tasks := map[taskKey]*work{}
	var ordered []*work
	for _, source := range s.Sources {
		snapshot := inputs[source.Product]
		baseline, err := baselineRows(snapshot, source.Product, options.Baseline)
		if err != nil {
			return s, err
		}
		selected, dependencies := scope(snapshot, options.Tags, baseline, options.UseLegacyEstimates)
		ids := make([]string, 0, len(selected))
		for id := range selected {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			key := taskKey{product: source.Product, id: id}
			t := snapshot.Tasks[id]
			var b *BaselineRow
			if value, ok := baseline[id]; ok {
				b = &value
			}
			if options.UseLegacyEstimates && len(t.Dependencies) == 0 && b != nil && len(b.Dependencies) > 0 {
				s.note(key, "warning", "legacy-dependencies", "", "Dependencies come from the explicit baseline fallback.")
			}
			w := s.prepareTask(snapshot, t, key, dependencies[id], selected[id], b, aliases, unavailable, options)
			tasks[key] = w
			ordered = append(ordered, w)
		}
	}
	s.prepareGraph(ordered, tasks)
	c := capacity{workers: map[string]pool{}, resources: map[string]pool{}}
	for role, count := range s.Workers {
		c.workers[role] = make(pool, count)
	}
	for _, resource := range s.Resources {
		c.resources[resource.Name] = make(pool, resource.Capacity)
	}
	for _, w := range ordered {
		if w.active {
			// An active observation occupies capacity even when it cannot supply
			// a forecast completion for dependent work.
			s.reserveActive(w, c)
		}
	}
	s.forecast(ordered, tasks, c)
	s.markCritical(ordered, tasks)
	if err := s.addMilestones(options.Milestones, inputs, tasks); err != nil {
		return s, err
	}
	for _, w := range ordered {
		w.row.FinishForecast = w.settled && w.row.Kind == "forecast"
		if b := w.row.Baseline; b != nil && b.PlannedEnd != "" && w.row.End != nil && (w.settled || w.row.Kind == "actual") {
			baselineEnd, _ := dated(b.PlannedEnd)
			diff := w.row.End.Unix() - baselineEnd.Unix()
			w.row.FinishDeltaSeconds = &diff
		}
		s.Tasks = append(s.Tasks, w.row)
	}
	sort.Slice(s.Tasks, func(i, j int) bool {
		a, b := s.Tasks[i], s.Tasks[j]
		if a.Start != nil && b.Start != nil && !a.Start.Equal(*b.Start) {
			return a.Start.Before(*b.Start)
		}
		if (a.Start == nil) != (b.Start == nil) {
			return a.Start != nil
		}
		return lessTask(taskKey{a.Product, a.ID}, taskKey{b.Product, b.ID})
	})
	return s, nil
}

func (s *Schedule) prepareGraph(ordered []*work, tasks map[taskKey]*work) {
	// Find strongly connected components among unsettled dependency nodes.
	// Done dependencies supply their observed state regardless of old edges.
	index, low, inStack := map[taskKey]int{}, map[taskKey]int{}, map[taskKey]bool{}
	var stack []*work
	var visit func(*work)
	visit = func(w *work) {
		key := w.key
		index[key] = len(index) + 1
		low[key], inStack[key] = index[key], true
		stack = append(stack, w)
		self := false
		for _, id := range w.row.Dependencies {
			dep := tasks[taskKey{key.product, id}]
			if dep == nil || dep.settled || dep.row.State == "cancelled" {
				continue
			}
			self = self || dep == w
			if index[dep.key] == 0 {
				visit(dep)
				low[key] = min(low[key], low[dep.key])
			} else if inStack[dep.key] {
				low[key] = min(low[key], index[dep.key])
			}
		}
		if low[key] != index[key] {
			return
		}
		cyclic := stack[len(stack)-1] != w || self
		for {
			member := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			inStack[member.key] = false
			if cyclic {
				member.eligible = false
				s.note(member.key, "error", "dependency-cycle", "", "Task participates in a dependency cycle.")
			}
			if member == w {
				break
			}
		}
	}
	successors := map[taskKey][]*work{}
	for _, w := range ordered {
		if !w.settled && w.row.State != "cancelled" && index[w.key] == 0 {
			visit(w)
		}
		for _, dep := range w.row.Dependencies {
			key := taskKey{w.key.product, dep}
			if tasks[key] == nil && !w.settled && w.row.State != "cancelled" {
				w.eligible = false
				s.note(w.key, "error", "unknown-dependency", "", dep)
			}
			if tasks[key] != nil {
				successors[key] = append(successors[key], w)
			}
		}
		for _, dep := range w.row.VerificationDependencies {
			key := taskKey{w.key.product, dep}
			if tasks[key] != nil {
				successors[key] = append(successors[key], w)
			}
		}
	}
	computed := map[taskKey]bool{}
	var length func(*work) time.Duration
	length = func(w *work) time.Duration {
		if computed[w.key] || !w.eligible {
			return w.length
		}
		computed[w.key] = true
		for _, successor := range successors[w.key] {
			w.length = max(w.length, length(successor))
		}
		for _, phase := range w.phases {
			if math.MaxInt64-w.length < phase.duration {
				w.length = math.MaxInt64
				break
			}
			w.length += phase.duration
		}
		return w.length
	}
	for _, w := range ordered {
		length(w)
	}
}

func (s *Schedule) reserveActive(w *work, c capacity) {
	if len(w.phases) == 0 {
		return
	}
	spec := w.phases[0]
	allocations := c.allocations(spec)
	for i := range allocations {
		a := &allocations[i]
		if a.index < 0 || !a.pool[a.index].end.IsZero() {
			poolName := a.name
			if poolName == "" {
				poolName = spec.role
			}
			s.note(w.key, "warning", "active-capacity-overlap", spec.role, fmt.Sprintf("Observed work exceeds %s capacity.", poolName))
		}
	}
	if w.activeAt.IsZero() || !spec.valid {
		for _, a := range allocations {
			if a.index >= 0 {
				a.pool[a.index].unknown = true
			}
		}
		w.eligible = false
		return
	}
	end := w.activeAt.Add(spec.duration)
	if end.Year() > 9999 {
		for _, a := range allocations {
			if a.index >= 0 {
				a.pool[a.index].unknown = true
			}
		}
		w.eligible = false
		s.note(w.key, "error", "finish-overflow", spec.role, "Forecast exceeds the supported date range.")
		return
	}
	if end.Before(s.AsOf) {
		s.note(w.key, "warning", "active-overdue", spec.role, "Estimated finish has passed. The interval ends at the observation anchor.")
		end = s.AsOf
	}
	s.place(w, spec, w.activeAt, end, allocations, true)
}

func (s *Schedule) place(w *work, spec phaseSpec, start, end time.Time, allocations []allocation, active bool) {
	phase := Phase{Role: spec.role, Start: start.UTC(), End: end.UTC(), Active: active, Estimate: spec.estimate, EstimateSource: spec.source}
	for _, a := range allocations {
		if a.index < 0 {
			continue
		}
		slot := &a.pool[a.index]
		kind := "worker"
		if a.name == "" {
			phase.Worker = a.index + 1
		} else {
			kind = "resource"
			phase.Resources = append(phase.Resources, Assignment{Resource: a.name, Slot: a.index + 1})
		}
		if !active && slot.last.task.id != "" {
			s.Constraints = append(s.Constraints, Constraint{
				FromProduct: slot.last.task.product, FromTask: slot.last.task.id, FromRole: slot.last.role,
				ToProduct: w.key.product, ToTask: w.key.id, ToRole: spec.role, Kind: kind, Resource: a.name, Slot: a.index + 1,
			})
		}
		if !slot.end.After(end) {
			slot.end, slot.last = end, placement{task: w.key, role: spec.role}
		}
	}
	w.row.Phases = append(w.row.Phases, phase)
	if w.row.Start == nil {
		w.row.Start = timePointer(start)
	}
	w.row.Kind, w.row.End = "forecast", timePointer(end)
	if w.eligible {
		if spec.role == implementer {
			w.projectedSubmission = end
		} else {
			w.projectedPass = end
		}
	}
	w.next++
}

type candidate struct {
	work        *work
	start       time.Time
	allocations []allocation
}

func (a candidate) before(b candidate) bool {
	if b.work == nil || !a.start.Equal(b.start) {
		return b.work == nil || a.start.Before(b.start)
	}
	if a.work.priority != b.work.priority {
		return a.work.priority < b.work.priority
	}
	if a.work.length != b.work.length {
		return a.work.length > b.work.length
	}
	return lessTask(a.work.key, b.work.key)
}

func (s *Schedule) forecast(ordered []*work, tasks map[taskKey]*work, capacity capacity) {
	for {
		s.settleFinished(ordered, tasks)
		var next candidate
		for _, w := range ordered {
			if !w.eligible || w.settled || w.next == len(w.phases) {
				continue
			}
			spec := w.phases[w.next]
			if !spec.valid || spec.unavailable {
				continue
			}
			at := s.start(w, tasks, spec.role)
			if at.IsZero() {
				continue
			}
			allocations := capacity.allocations(spec)
			for _, a := range allocations {
				if a.index < 0 {
					at = time.Time{}
					break
				}
				at = latest(at, a.pool[a.index].end)
			}
			if proposed := (candidate{w, at, allocations}); !at.IsZero() && proposed.before(next) {
				next = proposed
			}
		}
		if next.work == nil {
			break
		}
		spec := next.work.phases[next.work.next]
		end := next.start.Add(spec.duration)
		if end.Year() > 9999 {
			s.note(next.work.key, "error", "finish-overflow", spec.role, "Forecast exceeds the supported date range.")
			next.work.eligible = false
			continue
		}
		if spec.role == verifier {
			for _, dep := range next.work.row.VerificationDependencies {
				if !next.work.verificationPasses[dep] {
					next.work.row.ForecastConditions = append(next.work.row.ForecastConditions, dep+" passes independent verification")
				}
			}
		}
		s.place(next.work, spec, next.start, end, next.allocations, false)
	}
	for _, w := range ordered {
		if w.settled || !w.eligible {
			continue
		}
		role := closure
		if w.next < len(w.phases) {
			spec := w.phases[w.next]
			if !spec.valid || spec.unavailable {
				continue
			}
			role = spec.role
		}
		if s.start(w, tasks, role).IsZero() {
			var unmet []string
			for _, id := range w.row.Dependencies {
				if _, ready := w.dependencyTime(tasks[taskKey{w.key.product, id}], id, role); !ready {
					label := id
					if w.row.DependencyMilestones[id] == "submitted" {
						label += " (submission)"
					}
					unmet = append(unmet, label)
				}
			}
			if role == verifier {
				for _, id := range w.row.VerificationDependencies {
					if _, ready := w.verificationTime(tasks[taskKey{w.key.product, id}], id); !ready {
						unmet = append(unmet, id+" (verification pass)")
					}
				}
			}
			s.note(w.key, "error", "unscheduled-dependency", role, strings.Join(unmet, ", "))
		} else {
			s.note(w.key, "error", "capacity-release-unknown", role, "A reserved capacity slot has no forecast release.")
		}
	}
}

// Settle completed effort in dependency order before choosing the next phase.
// An implementation can finish while a prerequisite for closure is still open.
func (s *Schedule) settleFinished(ordered []*work, tasks map[taskKey]*work) {
	for {
		changed := false
		for _, w := range ordered {
			if !w.eligible || w.settled || w.next != len(w.phases) {
				continue
			}
			at := s.start(w, tasks, closure)
			if at.IsZero() {
				continue
			}
			if at.After(*w.row.End) {
				w.row.End = timePointer(at)
				w.row.ForecastConditions = append(w.row.ForecastConditions, "prerequisite completion")
			}
			w.settled, changed = true, true
		}
		if !changed {
			return
		}
	}
}

func (s Schedule) start(w *work, tasks map[taskKey]*work, role string) time.Time {
	start := latest(s.AsOf, w.retry)
	if w.row.End != nil {
		start = latest(start, *w.row.End)
	}
	for _, id := range w.row.Dependencies {
		at, ready := w.dependencyTime(tasks[taskKey{w.key.product, id}], id, role)
		if !ready {
			return time.Time{}
		}
		start = latest(start, at)
	}
	if role == verifier {
		for _, id := range w.row.VerificationDependencies {
			at, ready := w.verificationTime(tasks[taskKey{w.key.product, id}], id)
			if !ready {
				return time.Time{}
			}
			start = latest(start, at)
		}
	}
	return start
}

func (w *work) dependencyTime(parent *work, id, role string) (time.Time, bool) {
	if w.row.DependencyMilestones[id] == "submitted" {
		if w.implementationInputs[id] {
			return time.Time{}, true
		}
		if parent == nil {
			return time.Time{}, false
		}
		return parent.projectedSubmission, !parent.projectedSubmission.IsZero()
	}
	if role == implementer && w.implementationInputs[id] {
		return time.Time{}, true
	}
	if parent == nil || !parent.settled {
		return time.Time{}, false
	}
	if parent.row.End != nil {
		return *parent.row.End, true
	}
	return time.Time{}, true
}

func (w *work) verificationTime(parent *work, id string) (time.Time, bool) {
	if w.verificationPasses[id] {
		return time.Time{}, true
	}
	if parent == nil {
		return time.Time{}, false
	}
	return parent.projectedPass, !parent.projectedPass.IsZero()
}
