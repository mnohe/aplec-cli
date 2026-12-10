package planner

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

type phaseSpec struct {
	role        string
	resources   []string
	duration    time.Duration
	estimate    *core.PlanEstimate
	source      string
	valid       bool
	unavailable bool
}

type work struct {
	key      taskKey
	row      Row
	retry    time.Time
	eligible bool
	settled  bool
	active   bool
	activeAt time.Time
	priority int
	next     int
	length   time.Duration
	phases   []phaseSpec
	// Observed witnesses are available at the snapshot anchor. Projected
	// handoffs and passes use the finish of their own modeled phase.
	implementationInputs map[string]bool
	verificationPasses   map[string]bool
	projectedSubmission  time.Time
	projectedPass        time.Time
}

func scope(snap core.Snapshot, projects []string, baseline map[string]BaselineRow, legacy bool) (map[string]bool, map[string][]string) {
	requested := map[string]bool{}
	for _, project := range projects {
		requested[project] = true
	}
	deps := map[string][]string{}
	selected := map[string]bool{}
	for id, t := range snap.Tasks {
		input := t.Dependencies
		if len(input) == 0 && legacy {
			input = baseline[id].Dependencies
		}
		seen := map[string]bool{}
		add := func(dep string) {
			dep = snap.ResolveTaskID(dep)
			if dep != "" && !seen[dep] {
				seen[dep] = true
				deps[id] = append(deps[id], dep)
			}
		}
		for _, dep := range input {
			add(dep)
		}
		if t.WaitGate != nil && t.WaitGate.Kind == "resource" {
			if dep, ok := strings.CutPrefix(t.WaitGate.Value, "dependency:"); ok {
				dep = snap.ResolveTaskID(dep)
				if !slices.Contains(t.VerificationDependencies, dep) {
					add(dep)
				}
			}
		}
		sort.Strings(deps[id])
		matches := true
		for tag := range requested {
			if !slices.Contains(t.Tags, tag) && (t.Project == "" || tag != "project:"+t.Project) {
				matches = false
			}
		}
		if matches {
			selected[id] = true
		}
	}
	var visit func(string)
	visit = func(id string) {
		for _, dep := range append(slices.Clone(deps[id]), snap.Tasks[id].VerificationDependencies...) {
			dep = snap.ResolveTaskID(dep)
			_, included := selected[dep]
			if _, exists := snap.Tasks[dep]; exists && !included {
				selected[dep] = false
				visit(dep)
			}
		}
	}
	// Copy the roots before following cross-project dependencies.
	roots := make([]string, 0, len(selected))
	for id := range selected {
		roots = append(roots, id)
	}
	for _, id := range roots {
		visit(id)
	}
	return selected, deps
}

func (s *Schedule) prepareTask(snap core.Snapshot, task core.Task, key taskKey, dependencies []string, inProject bool, baseline *BaselineRow, aliases, unavailable map[string]string, options Options) *work {
	verificationDependencies := slices.Clone(task.VerificationDependencies)
	for i, id := range verificationDependencies {
		verificationDependencies[i] = snap.ResolveTaskID(id)
	}
	sort.Strings(verificationDependencies)
	p := core.TaskPlanning{}
	if task.Planning != nil {
		p = *task.Planning
	}
	priority := 99
	if p.Priority != nil {
		priority = *p.Priority
	}
	w := &work{
		key: key, priority: priority, eligible: true,
		row: Row{
			Product: key.product, ID: key.id, Project: task.Project, ProjectTitle: task.Project,
			Title: task.Title, State: task.State, PlanningOnly: task.State == "planning", DependencyOnly: !inProject,
			Priority: priority, Dependencies: dependencies, Planning: task.Planning, Verification: task.Verification,
			DependencyMilestones: task.DependencyMilestones, VerificationDependencies: verificationDependencies,
			Unresolved: task.Unresolved, WaitGate: task.WaitGate, RetryAt: task.RetryAt, Kind: "undated", Baseline: baseline,
			RequiredResources: task.RequiredResources, RoleResources: task.RoleResources, AdmissionResources: task.AdmissionResources,
		},
	}
	if task.State == "done" || task.State == "cancelled" {
		w.settled = task.State == "done" && len(task.Unresolved) == 0
		w.eligible = false
		if task.State == "done" {
			s.actual(w, task, p)
			if reason := core.StaleDependencyVerification(snap, task); reason != "" {
				w.settled = false
				s.note(key, "error", "stale-dependency-completion", "", reason)
			}
		}
		return w
	}
	for _, id := range dependencies {
		parent := snap.Tasks[id]
		mode := task.DependencyMilestones[id]
		observed := mode == "implementation_finished" && parent.Output != nil || mode == "submitted" && !options.withoutReceiptProof
		if observed && parent.SubmissionOrigin != "" && core.DependencyReasonForRole(snap, task, id, implementer) == "" {
			if w.implementationInputs == nil {
				w.implementationInputs = map[string]bool{}
			}
			w.implementationInputs[id] = true
		}
	}
	if !options.withoutReceiptProof {
		for _, id := range verificationDependencies {
			wait := core.Task{VerificationDependencies: []string{id}}
			if core.DependencyReasonForRole(snap, wait, id, verifier) == "" {
				if w.verificationPasses == nil {
					w.verificationPasses = map[string]bool{}
				}
				w.verificationPasses[id] = true
			}
		}
	}
	native, first, last, _ := executionTimes(task)
	if !native && (p.CompletedAt != "" || p.HistoryDate != "") {
		w.eligible = false
		s.actual(w, task, p)
		s.note(key, "error", "source-completion-unresolved", "", "Source records report a close. Native completion remains unresolved.")
		return w
	}
	w.checkGates(s, snap, task, p, aliases, unavailable)
	// A source-active observation forecasts occupancy without importing a live claim.
	role := implementer
	if task.Submitted || (task.Claim != nil && task.Claim.Role == verifier) {
		role = verifier
	}
	sourceActive := !native && task.Claim == nil && p.StartedAt != "" && p.CompletedAt == "" && p.HistoryDate == ""
	w.active = task.Claim != nil || sourceActive
	if w.active {
		// A scenario may add a legacy prerequisite to the graph. Use that graph
		// to evaluate provisional occupancy without changing the claim's inputs.
		projected := task
		projected.Dependencies = dependencies
		for _, reason := range core.DependencyReasonsForRole(snap, projected, role) {
			w.eligible = false
			s.note(key, "error", "active-dependency-unsettled", role, reason)
		}
		if reason := core.ClaimDependencyProblem(snap, task); reason != "" {
			w.eligible = false
			s.note(key, "error", "active-dependency-stale", role, reason)
		}
		start, err := observedTime(p.StartedAt)
		if native && !last.IsZero() {
			start, err = last, nil
		} else if native && !first.IsZero() {
			start, err = first, nil
		}
		if err != nil || start.IsZero() || start.After(s.AsOf) {
			s.note(key, "error", "active-start-unknown", role, "An active task needs an observed start at or before as-of.")
		} else {
			w.activeAt = start
			w.row.TimingSource = "source_timestamp"
			if native && !last.IsZero() {
				w.row.TimingSource = "native_events"
			}
		}
	}
	if !task.Submitted || (w.active && role == implementer) {
		w.addPhase(s, task, implementer, p.Estimate, baseline, aliases, unavailable, options)
	}
	verification := core.EffectivePolicy(snap, task).Verification
	needsVerifier := !options.ImplementationOnly && verification != nil && *verification &&
		!task.VerificationWaived && task.Verification != "passed" && task.Verification != "skipped"
	if needsVerifier || (w.active && role == verifier) {
		w.addPhase(s, task, verifier, p.VerificationEstimate, nil, aliases, unavailable, options)
	}
	if len(w.phases) == 0 && w.eligible {
		w.eligible = false
		s.note(key, "error", "awaiting-completion", "", "Work is already submitted and has no modeled effort remaining. Its completion date is unknown.")
	}
	return w
}

func (w *work) checkGates(s *Schedule, snap core.Snapshot, task core.Task, p core.TaskPlanning, aliases, unavailable map[string]string) {
	block := func(code, message string) {
		w.eligible = false
		s.note(w.key, "error", code, "", message)
	}
	if reason := core.QueueFocusReason(snap, task); reason != "" {
		block("queue-focus", reason)
	}
	if issues := snap.TaskProblems[task.ID]; len(issues) > 0 {
		block("submission-ambiguous", strings.Join(issues, "; "))
	} else if task.Submitted {
		if reason := core.SubmissionDependencyProblem(snap, task); reason != "" {
			block("submission-ambiguous", reason)
		}
	}
	if p.Priority != nil && *p.Priority < 0 {
		block("invalid-priority", "Planning priority must be nonnegative.")
	}
	native, _, _, _ := executionTimes(task)
	if p.BlockedBy != "" && !native {
		block("source-blocker", p.BlockedBy)
	}
	for _, issue := range task.Unresolved {
		switch issue {
		case "source handoff lacks explicit steps or acceptance criteria",
			"historical claim requires explicit recovery", "Supervisor review required":
			s.note(w.key, "warning", "execution-admission", "", issue)
		default:
			block("unresolved", issue)
		}
	}
	retry, err := observedTime(task.RetryAt)
	if err != nil {
		block("invalid-retry", err.Error())
	}
	w.retry = retry
	switch {
	case task.WaitGate == nil:
		if (task.State == "waiting" || task.State == "paused") && retry.IsZero() {
			block("undated-wait", task.WaitReason)
		}
	case task.WaitGate.Kind == "resource":
		resource := task.WaitGate.Value
		if task.WaitGate.Operation && retry.IsZero() {
			block("operation-release-unknown", resource)
		} else if retry.IsZero() && resource != implementer && resource != verifier && !strings.HasPrefix(resource, "dependency:") && !strings.HasPrefix(resource, "queue-focus:") {
			canonical := aliases[strings.ToLower(resource)]
			if definition, ok := snap.Resources[canonical]; !ok || !definition.RequiresObservation {
				block("resource-availability-unknown", resource)
			}
			if reason := unavailable[canonical]; reason != "" {
				block("resource-availability-unknown", reason)
			}
		}
		if task.WaitGate.Operation && !retry.IsZero() {
			w.row.ForecastConditions = append(w.row.ForecastConditions, "operation capacity at retry")
			if reason := unavailable[aliases[strings.ToLower(resource)]]; reason != "" {
				block("resource-availability-unknown", reason)
			}
		}
	default:
		block(task.WaitGate.Kind+"-gate", task.WaitGate.Value)
	}
	policy := core.EffectivePolicy(snap, task)
	for _, gate := range []struct {
		name, outcome string
		required      *bool
	}{
		{"review", task.Review, policy.Review}, {"environment", task.Environment, policy.Environment},
		{"PR", task.PR, policy.PR}, {"merge", task.Merge, policy.Merge},
	} {
		if gate.required != nil && *gate.required && gate.outcome != "passed" {
			w.row.ForecastConditions = append(w.row.ForecastConditions, gate.name)
			s.note(w.key, "warning", "unmodeled-gate", "", gate.name+" is required. Forecast dates represent modeled effort.")
		}
	}
}

func (w *work) addPhase(s *Schedule, task core.Task, role string, estimate *core.PlanEstimate, baseline *BaselineRow, aliases, unavailable map[string]string, options Options) {
	spec := phaseSpec{role: role, estimate: estimate, source: "task", valid: true}
	if spec.estimate == nil && role == verifier && options.DefaultVerificationEstimate != nil {
		spec.estimate = options.DefaultVerificationEstimate
		spec.source = "scenario-default"
	}
	switch {
	case spec.estimate != nil:
		elapsed, err := spec.estimate.Elapsed()
		if err != nil {
			spec.valid = false
			s.note(w.key, "error", "invalid-estimate", role, err.Error())
		}
		spec.duration = elapsed
	case options.UseLegacyEstimates && baseline != nil && baseline.DurationDays != nil:
		spec.duration = time.Duration(*baseline.DurationDays * float64(24*time.Hour))
		spec.source = "legacy-baseline"
		s.note(w.key, "warning", "legacy-estimate", role, "Duration comes from the explicit baseline fallback.")
	default:
		spec.valid = false
		s.note(w.key, "error", "duration-unestimated", role, "No duration estimate with provenance is available.")
	}
	names := append([]string(nil), task.RequiredResources...)
	names = append(names, task.RoleResources[role]...)
	if role == implementer {
		for _, resources := range task.StepResources {
			names = append(names, resources...)
		}
	}
	if (role == verifier) == task.Submitted {
		names = append(names, task.RequestedResources...)
	}
	sort.Strings(names)
	seen := map[string]bool{}
	observe := func(name string, reserve bool) {
		if seen[name] {
			return
		}
		seen[name] = true
		canonical, ok := aliases[strings.ToLower(name)]
		if !ok {
			spec.valid = false
			code := "unknown-resource"
			if !reserve {
				code = "unknown-admission-resource"
			}
			s.note(w.key, "error", code, role, fmt.Sprintf("Resource %q is absent from the resource registry.", name))
			return
		}
		if reason := unavailable[canonical]; reason != "" {
			spec.unavailable = true
			severity := "error"
			if w.active && len(w.phases) == 0 {
				severity = "warning"
			}
			code := "resource-availability-unknown"
			if !reserve {
				code = "admission-resource-unavailable"
			}
			s.note(w.key, severity, code, role, reason)
		}
		if reserve {
			spec.resources = append(spec.resources, canonical)
		}
	}
	for _, name := range names {
		observe(name, true)
	}
	admission := core.AdmissionResourcesForRole(task, role)
	sort.Strings(admission)
	for _, name := range admission {
		observe(name, false)
	}
	sort.Strings(spec.resources)
	if len(spec.resources) > 1 {
		j := 1
		for i := 1; i < len(spec.resources); i++ {
			if spec.resources[i] != spec.resources[j-1] {
				spec.resources[j] = spec.resources[i]
				j++
			}
		}
		spec.resources = spec.resources[:j]
	}
	w.phases = append(w.phases, spec)
}

func executionTimes(task core.Task) (native bool, first, last, finish time.Time) {
	for _, e := range task.History {
		switch e.Action {
		case "task.create", "task.ready", "task.reopen", "task.update",
			"task.unpark", "task.resolve", "task.answer", "task.admit", "task.withdraw":
			native = true
			if e.Action == "task.reopen" {
				first, last, finish = time.Time{}, time.Time{}, time.Time{}
			}
		case "task.claim", "task.resume":
			native = true
			if when, err := observedTime(e.At); err == nil && !when.IsZero() {
				last = when
				if first.IsZero() {
					first = last
				}
			}
		case "task.complete":
			native = true
			finish, _ = observedTime(e.At)
		}
	}
	return
}

func (s *Schedule) actual(w *work, task core.Task, p core.TaskPlanning) {
	_, nativeStart, _, nativeEnd := executionTimes(task)
	start, startErr := observedTime(p.StartedAt)
	end, endErr := observedTime(p.CompletedAt)
	source := "source_timestamp"
	if !nativeEnd.IsZero() {
		// Native completion supersedes timing from a previous imported lifecycle.
		start, end, startErr, endErr = nativeStart, nativeEnd, nil, nil
		source = "native_events"
	} else {
		if startErr != nil {
			if date, err := time.Parse(time.DateOnly, p.StartedAt); err == nil {
				start, startErr, source = date, nil, "source_date"
			}
		}
		if endErr != nil {
			if date, err := time.Parse(time.DateOnly, p.CompletedAt); err == nil {
				end, endErr, source = date, nil, "source_date"
			}
		}
	}
	if startErr != nil || endErr != nil {
		s.note(w.key, "error", "invalid-actual-timestamp", "", "A retained source timestamp is invalid.")
	}
	if end.IsZero() && p.HistoryDate != "" {
		history, err := time.Parse(time.DateOnly, p.HistoryDate)
		if err != nil {
			s.note(w.key, "error", "invalid-history-date", "", err.Error())
		} else {
			end, source = history, "source_history_date"
		}
	}
	if end.IsZero() || end.After(s.AsOf) {
		s.note(w.key, "warning", "actual-finish-unknown", "", "Completion is observed, but its finish timestamp is unavailable at as-of.")
		return
	}
	if start.IsZero() || ((source == "source_history_date" || source == "source_date") && end.Before(start)) {
		start = end
		s.note(w.key, "warning", "actual-start-unknown", "", "Completion is shown as a marker because an actual start is unavailable.")
	}
	if end.Before(start) {
		s.note(w.key, "error", "invalid-actual-interval", "", "Actual finish precedes its start.")
		return
	}
	w.row.Kind, w.row.TimingSource = "actual", source
	w.row.Start, w.row.End = timePointer(start), timePointer(end)
}
