package planner

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

var anchor = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func estimate(duration string) *core.PlanEstimate {
	return &core.PlanEstimate{Duration: duration, At: "2026-12-03T08:00:00+01:00", By: "planner@example"}
}

func planTask(id, project, duration string, priority int) core.Task {
	t := core.Task{ID: id, Project: project, State: "ready", Title: id, Planning: &core.TaskPlanning{Priority: &priority}}
	if duration != "" {
		t.Planning.Estimate = estimate(duration)
	}
	return t
}

func observed(tasks ...core.Task) core.Snapshot {
	s := core.Snapshot{ProductID: "PRODUCT", StoreID: "store", AuthorityCommit: "commit", Revision: 7, Policy: core.Policy{Verification: core.Bool(true)}, Tasks: map[string]core.Task{}}
	for _, task := range tasks {
		s.Tasks[task.ID] = task
	}
	return s
}

func findRow(t *testing.T, s Schedule, id string) Row {
	t.Helper()
	for _, row := range s.Tasks {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("no row for %s", id)
	return Row{}
}

func checkTimes(t *testing.T, r Row, start, end time.Time) {
	t.Helper()
	if r.Start == nil || !r.Start.Equal(start) || r.End == nil || !r.End.Equal(end) {
		t.Fatalf("%s scheduled %v to %v, want %v to %v", r.ID, r.Start, r.End, start, end)
	}
}

func TestRoleCapacityDependenciesAndWindow(t *testing.T) {
	a := planTask("PRODUCT-000001", "ACTV", "PT2H", 0)
	a.State = "planning"
	a.Title = "<script>alert(1)</script>"
	a.Planning.VerificationEstimate = estimate("PT1H")
	a.RoleResources = map[string][]string{implementer: {"phone"}, verifier: {"bench"}}
	b := planTask("ACTV-0002", "ACTV", "PT2H", 1)
	b.Planning.VerificationEstimate = estimate("PT2H")
	b.RoleResources = map[string][]string{implementer: {"bench"}}
	c := planTask("ACTV-0003", "ACTV", "PT1H", 2)
	c.Dependencies = []string{a.ID}
	c.Policy = &core.Policy{Verification: core.Bool(false)}
	snapshot := observed(c, b, a)
	options := Options{
		AsOf: anchor, Workers: map[string]int{implementer: 2},
		Resources: []Resource{{Name: "bench", Aliases: []string{"PHONE"}}},
		Baseline: &Baseline{Date: "2026-12-03", Tasks: []BaselineRow{
			{ID: a.ID, PlannedStart: "2026-12-03T10:00:00Z", PlannedEnd: "2026-12-03T11:00:00Z"},
		}},
		Milestones: []MilestoneDefinition{{ID: "decision", Task: a.ID, At: "end", Offset: "PT30M"}},
	}
	schedule, err := Build([]core.Snapshot{snapshot}, options)
	if err != nil {
		t.Fatal(err)
	}
	if len(schedule.Diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %#v", schedule.Diagnostics)
	}
	ra, rb, rc := findRow(t, schedule, a.ID), findRow(t, schedule, b.ID), findRow(t, schedule, c.ID)
	checkTimes(t, ra, anchor, anchor.Add(3*time.Hour))
	checkTimes(t, rb, anchor.Add(3*time.Hour), anchor.Add(7*time.Hour))
	checkTimes(t, rc, anchor.Add(3*time.Hour), anchor.Add(4*time.Hour))
	if !ra.PlanningOnly || !ra.FinishForecast || ra.Phases[1].Role != verifier || ra.Phases[1].Resources[0].Resource != "bench" ||
		!ra.Critical || !rb.Critical || rc.Critical || *ra.FinishDeltaSeconds != 7200 {
		t.Fatalf("role, state, baseline or critical-path mismatch: %#v %#v %#v", ra, rb, rc)
	}
	linked := false
	for _, edge := range schedule.Constraints {
		linked = linked || edge.Kind == "resource" && edge.FromTask == a.ID && edge.FromRole == verifier && edge.ToTask == b.ID
	}
	if !linked {
		t.Fatalf("missing shared-resource edge: %#v", schedule.Constraints)
	}
	window := Window{Start: timePointer(anchor.Add(3 * time.Hour)), End: timePointer(anchor.Add(5 * time.Hour))}
	report := window.Apply(schedule)
	if len(report.Tasks) != 2 || len(schedule.Tasks) != 3 || !report.Milestones[0].Date.Equal(anchor.Add(210*time.Minute)) {
		t.Fatalf("window changed planning results: %#v", report)
	}
	checkTimes(t, findRow(t, report.Schedule, b.ID), *rb.Start, *rb.End)
	again, err := Build([]core.Snapshot{snapshot}, options)
	first, _ := json.Marshal(schedule)
	second, _ := json.Marshal(again)
	if err != nil || !bytes.Equal(first, second) {
		t.Fatal("same committed inputs did not produce identical schedule JSON")
	}
	var html bytes.Buffer
	if err := writeHTML(&html, (Window{}).Apply(schedule), "https://example.test/tasks/", false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html.String(), "<script>") || !strings.Contains(html.String(), "https://example.test/tasks/PRODUCT-000001") {
		t.Fatal("board did not escape task titles or link task records")
	}
}

func TestObservedImplementationOutputReleasesOnlyImplementation(t *testing.T) {
	upstream := planTask("PRODUCT-000001", "ACTV", "", 1)
	upstream.Submitted, upstream.Verification = true, "pending"
	upstream.SubmissionOrigin = "published-submission"
	upstream.Output = &core.OutputReference{Kind: "git_commit", Value: strings.Repeat("a", 40)}
	upstream.Planning.VerificationEstimate = estimate("PT3H")
	ordinary := planTask("ACTV-0002", "ACTV", "PT1H", 1)
	ordinary.Policy = &core.Policy{Verification: core.Bool(false)}
	child := planTask("ACTV-0003", "ACTV", "PT1H", 1)
	child.Dependencies = []string{upstream.ID, ordinary.ID}
	child.DependencyMilestones = map[string]string{upstream.ID: "implementation_finished"}
	child.Planning.VerificationEstimate = estimate("PT1H")
	options := Options{AsOf: anchor}

	t.Run("verify after full prerequisite completion", func(t *testing.T) {
		s, err := Build([]core.Snapshot{observed(upstream, ordinary, child)}, options)
		if err != nil {
			t.Fatal(err)
		}
		r := findRow(t, s, child.ID)
		checkTimes(t, r, anchor.Add(time.Hour), anchor.Add(4*time.Hour))
		if len(r.Phases) != 2 || !r.Phases[1].Start.Equal(anchor.Add(3*time.Hour)) || r.DependencyMilestones[upstream.ID] != "implementation_finished" {
			t.Fatalf("verification date or milestone lost: %+v", r)
		}
	})
	t.Run("retained child submission can forecast verification", func(t *testing.T) {
		submitted := child
		submitted.Submitted, submitted.Verification = true, "pending"
		submitted.Dependencies = []string{upstream.ID}
		submitted.DependencyInputs = map[string]core.DependencyInput{upstream.ID: {Origin: upstream.SubmissionOrigin, Output: upstream.Output}}
		s, err := Build([]core.Snapshot{observed(upstream, submitted)}, options)
		if err != nil {
			t.Fatal(err)
		}
		r := findRow(t, s, submitted.ID)
		checkTimes(t, r, anchor.Add(3*time.Hour), anchor.Add(4*time.Hour))
		if len(r.Phases) != 1 || r.Phases[0].Role != verifier {
			t.Fatalf("submitted implementation was forecast to run again: %+v", r)
		}

		replaced := upstream
		replaced.Output = &core.OutputReference{Kind: "git_commit", Value: strings.Repeat("b", 40)}
		s, err = Build([]core.Snapshot{observed(replaced, submitted)}, options)
		if err != nil {
			t.Fatal(err)
		}
		if r := findRow(t, s, submitted.ID); r.Start != nil || len(r.Phases) != 0 {
			t.Fatalf("stale submission incorrectly released verification: %+v", r)
		}
	})
	t.Run("wait for completion without observed artifact", func(t *testing.T) {
		missing := upstream
		missing.Output = nil
		s, err := Build([]core.Snapshot{observed(missing, ordinary, child)}, options)
		if err != nil {
			t.Fatal(err)
		}
		checkTimes(t, findRow(t, s, child.ID), anchor.Add(3*time.Hour), anchor.Add(5*time.Hour))
	})
	t.Run("closure waits even without child verification", func(t *testing.T) {
		noVerification := child
		noVerification.Policy = &core.Policy{Verification: core.Bool(false)}
		s, err := Build([]core.Snapshot{observed(upstream, ordinary, noVerification)}, options)
		if err != nil {
			t.Fatal(err)
		}
		r := findRow(t, s, noVerification.ID)
		checkTimes(t, r, anchor.Add(time.Hour), anchor.Add(3*time.Hour))
		if !r.FinishForecast || len(r.Phases) != 1 || !r.Phases[0].End.Equal(anchor.Add(2*time.Hour)) || !findRow(t, s, upstream.ID).Critical {
			t.Fatalf("closure timing diverged from implementation effort: %+v", r)
		}
	})
	t.Run("undated upstream closure leaves early effort visible", func(t *testing.T) {
		missing := upstream
		missing.Planning = nil
		s, err := Build([]core.Snapshot{observed(missing, ordinary, child)}, options)
		if err != nil {
			t.Fatal(err)
		}
		r := findRow(t, s, child.ID)
		checkTimes(t, r, anchor.Add(time.Hour), anchor.Add(2*time.Hour))
		if r.FinishForecast || len(r.Phases) != 1 || r.Phases[0].Role != implementer {
			t.Fatalf("unsupported closure forecast: %+v", r)
		}
	})
}

func TestDependencyClosureAndIndefiniteOccupancy(t *testing.T) {
	a := planTask("PRODUCT-000001", "ACTV", "PT1H", 2)
	a.Dependencies = []string{"OTHER-0001"}
	b := planTask("OTHER-0001", "OTHER", "PT1H", 0)
	b.Dependencies = []string{"OTHER-0002"}
	c := planTask("OTHER-0002", "OTHER", "PT1H", 0)
	c.Dependencies = []string{"OTHER-0001"}
	active := planTask("ACTV-0002", "ACTV", "", 0)
	active.State = "ongoing"
	active.Claim = &core.Claim{Role: implementer}
	active.History = []core.Event{{Action: "task.claim", At: formatDate(timePointer(anchor.Add(-time.Hour)))}}
	root := planTask("ACTV-0003", "ACTV", "PT1H", 0)
	verification := planTask("ACTV-0004", "ACTV", "", 0)
	verification.Submitted = true
	verification.Policy = &core.Policy{Verification: core.Bool(true)}
	verification.Planning.VerificationEstimate = estimate("PT1H")
	snapshot := observed(a, b, c, active, root, verification)
	snapshot.Policy.Verification = core.Bool(false)
	s, err := Build([]core.Snapshot{snapshot}, Options{AsOf: anchor, Tags: []string{"project:ACTV"}})
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]string{}
	for _, d := range s.Diagnostics {
		codes[d.Task] = d.Code
	}
	for id, expected := range map[string]string{
		a.ID: "unscheduled-dependency", b.ID: "dependency-cycle", c.ID: "dependency-cycle",
		active.ID: "duration-unestimated", root.ID: "capacity-release-unknown",
	} {
		if codes[id] != expected {
			t.Fatalf("diagnostic for %s = %q, want %q; got %#v", id, codes[id], expected, s.Diagnostics)
		}
	}
	if !findRow(t, s, b.ID).DependencyOnly || !findRow(t, s, c.ID).DependencyOnly {
		t.Fatal("cross-project dependency closure was lost")
	}
	r := findRow(t, s, verification.ID)
	checkTimes(t, r, anchor, anchor.Add(time.Hour))
	if !r.FinishForecast || r.Phases[0].Role != verifier {
		t.Fatalf("unknown implementer occupancy incorrectly blocked verifier: %#v", r)
	}
}

func TestLegacyBaselineIsExplicit(t *testing.T) {
	task := planTask("PRODUCT-000001", "ACTV", "", 1)
	duration := 0.5
	baseline := &Baseline{Date: "2026-11-27", Tasks: []BaselineRow{{ID: task.ID, DurationDays: &duration}}}
	options := Options{AsOf: anchor, Baseline: baseline, ImplementationOnly: true}
	input := []core.Snapshot{observed(task)}
	fresh, err := Build(input, options)
	if err != nil || findRow(t, fresh, task.ID).End != nil {
		t.Fatal("pinned comparison unexpectedly supplied an estimate")
	}
	options.UseLegacyEstimates = true
	withLegacy, err := Build(input, options)
	if err != nil {
		t.Fatal(err)
	}
	row := findRow(t, withLegacy, task.ID)
	checkTimes(t, row, anchor, anchor.Add(12*time.Hour))
	if row.Phases[0].EstimateSource != "legacy-baseline" {
		t.Fatalf("legacy estimate lacks provenance label: %#v", row.Phases)
	}
}

func TestSourceDatePrecisionAndUnresolvedClosure(t *testing.T) {
	closed := planTask("PRODUCT-000001", "ACTV", "", 0)
	closed.State = "done"
	closed.Planning.CompletedAt = "2026-12-02"
	unresolved := planTask("ACTV-0002", "ACTV", "", 0)
	unresolved.State = "planning"
	unresolved.Planning.CompletedAt = "2026-12-02"
	followup := planTask("ACTV-0003", "ACTV", "PT1H", 0)
	followup.Dependencies = []string{unresolved.ID}
	schedule, err := Build([]core.Snapshot{observed(closed, unresolved, followup)}, Options{
		AsOf: anchor, ImplementationOnly: true,
		Milestones: []MilestoneDefinition{
			{ID: "confirmed", Task: closed.ID, At: "end"},
			{ID: "pending", Task: unresolved.ID, At: "end"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	closedRow := findRow(t, schedule, closed.ID)
	if closedRow.TimingSource != "source_date" || closedRow.Kind != "actual" ||
		schedule.Milestones[0].Date == nil || schedule.Milestones[1].Date != nil ||
		findRow(t, schedule, followup.ID).End != nil {
		t.Fatalf("date precision or unresolved closure lost: %#v", schedule)
	}
	for _, diagnostic := range schedule.Diagnostics {
		if diagnostic.Code == "invalid-actual-timestamp" {
			t.Fatalf("valid date-only source observation reported as invalid: %#v", diagnostic)
		}
	}
}

func TestNativeAdmissionAndWithdrawalSupersedeImportedWait(t *testing.T) {
	for _, action := range []string{"task.admit", "task.withdraw"} {
		t.Run(action, func(t *testing.T) {
			task := planTask("PRODUCT-000001", "ACTV", "PT1H", 0)
			task.Planning.StartedAt = anchor.Add(-4 * time.Hour).Format(time.RFC3339)
			task.Planning.BlockedBy = "Imported question awaiting the original owner"
			task.History = []core.Event{{Action: action, At: anchor.Add(-time.Hour).Format(time.RFC3339)}}
			native, first, last, finish := executionTimes(task)
			if !native || !first.IsZero() || !last.IsZero() || !finish.IsZero() {
				t.Fatal("administrative event must establish native lifecycle without recording worker timing")
			}
			options := Options{AsOf: anchor, ImplementationOnly: true}
			schedule, err := Build([]core.Snapshot{observed(task)}, options)
			if err != nil {
				t.Fatal(err)
			}
			row := findRow(t, schedule, task.ID)
			checkTimes(t, row, anchor, anchor.Add(time.Hour))
			if !row.FinishForecast || row.Phases[0].Active || len(schedule.Diagnostics) != 0 ||
				row.Planning.BlockedBy != task.Planning.BlockedBy || row.Planning.StartedAt != task.Planning.StartedAt {
				t.Fatalf("historical state overrode native readiness or lost provenance: %#v", row)
			}
			task.State = "waiting"
			task.WaitGate = &core.WaitGate{ID: "current-question", Kind: "question", Value: "Confirm the current scope."}
			schedule, err = Build([]core.Snapshot{observed(task)}, options)
			if err != nil {
				t.Fatal(err)
			}
			row = findRow(t, schedule, task.ID)
			if row.End != nil || len(schedule.Diagnostics) != 1 || schedule.Diagnostics[0].Code != "question-gate" {
				t.Fatalf("forecast bypassed a current native gate: %#v", schedule)
			}
		})
	}
}

func TestNativeResourceObservationSurvivesCapacityOverride(t *testing.T) {
	first := planTask("PRODUCT-000001", "ACTV", "PT1H", 0)
	first.RequiredResources = []string{"phone"}
	second := planTask("ACTV-0002", "ACTV", "PT1H", 1)
	second.RequiredResources = []string{"phone"}
	input := observed(first, second)
	input.Resources = map[string]core.Resource{"phone": {Name: "phone", Capacity: 2, RequiresObservation: true}}
	options := Options{AsOf: anchor, Workers: map[string]int{implementer: 2}, ImplementationOnly: true}
	assertSchedule := func(opts Options, dated bool) {
		t.Helper()
		result, err := Build([]core.Snapshot{input}, opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range result.Tasks {
			if dated {
				checkTimes(t, row, anchor, anchor.Add(time.Hour))
			} else if row.End != nil {
				t.Fatalf("forecast invented the availability of phone: %#v", row)
			}
		}
	}
	override := options
	override.Resources = []Resource{{Name: "phone", Capacity: 3}}
	assertSchedule(override, false)
	resource := input.Resources["phone"]
	resource.Observation = &core.ResourceObservation{
		Available: true, At: formatDate(timePointer(anchor.Add(-time.Hour))), ExpiresAt: formatDate(timePointer(anchor)),
	}
	input.Resources["phone"] = resource
	assertSchedule(options, false)
	resource.Observation.ExpiresAt = formatDate(timePointer(anchor.Add(time.Hour)))
	assertSchedule(options, true)
}

func TestPlanCommandRegeneratesWithoutChangingStore(t *testing.T) {
	t.Setenv("APLEC_REPORT_CONFIG", "")
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(t.TempDir(), "no-saved-daemons"))
	temp := t.TempDir()
	path := filepath.Join(temp, "aplec-db")
	s, err := core.OpenProduct(path, "PRODUCT")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, req := range []core.Request{

		{OperationID: "task", Action: "task.create", Task: &core.Task{
			ID: "PRODUCT-000001", Project: "ACTV", Title: "Enable access", Scope: "Enable the provisioned access fixture", Steps: []string{"Enable access", "Verify access"}, AcceptanceCriteria: []string{"The access check passes"}, Planning: &core.TaskPlanning{
				Estimate: estimate("PT1H"), VerificationEstimate: estimate("PT1H"),
			},
		}},
		{OperationID: "plan", Action: "task.planned", TaskID: "PRODUCT-000001"},
	} {
		req.ExecutionKey = "owner"
		if _, err := s.Apply(req); err != nil {
			t.Fatal(err)
		}
	}
	before, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	full, narrow := filepath.Join(temp, "full"), filepath.Join(temp, "week")
	for _, entry := range []struct {
		dir   string
		extra []string
	}{{full, nil}, {narrow, []string{"--start", "2026-12-04"}}, {full, nil}} {
		args := append([]string{"--store", path, "--as-of", formatDate(timePointer(anchor)), "--output", entry.dir}, entry.extra...)
		var report bytes.Buffer
		if err := Run(args, nil, &report, io.Discard); err != nil {
			t.Fatalf("%v: %s", err, report.String())
		}
	}
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(temp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(previous); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	})
	if err = Run([]string{"--as-of", formatDate(timePointer(anchor)), "--output", filepath.Join(temp, "default")}, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(previous); err != nil {
		t.Fatal(err)
	}
	read := func(dir, file string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || len(data) == 0 {
			t.Fatalf("read %s: %v", file, err)
		}
		return data
	}
	if !bytes.Equal(read(full, "schedule.json"), read(narrow, "schedule.json")) ||
		bytes.Equal(read(full, "report.json"), read(narrow, "report.json")) ||
		!bytes.Contains(read(full, "gantt.html"), []byte("Enable access")) {
		t.Fatal("report window changed full schedule or Gantt rendering failed")
	}
	for _, file := range []string{"board.html", "schedule.csv", "diagnostics.json"} {
		read(full, file)
	}
	if err := Run([]string{"--store", path, "--as-of", formatDate(timePointer(anchor)), "--output", filepath.Join(path, "reports", "reject")}, nil, io.Discard, io.Discard); err == nil {
		t.Fatal("accepted report output inside the selected datastore")
	}
	after, err := core.ReadSnapshot(path)
	if err != nil || before.AuthorityCommit != after.AuthorityCommit || before.Revision != after.Revision {
		t.Fatalf("planning changed the datastore: %v", err)
	}
}

func TestForecastProtocolSharesCapacityAcrossProducts(t *testing.T) {
	t.Setenv("APLEC_REPORT_CONFIG", "")
	input := map[string]any{"version": 1, "as_of": anchor, "products": []forecastProduct{}}
	for _, id := range []string{"FIRST", "SECOND"} {
		task := planTask("PRODUCT-000001", "ACTV", "PT1H", 1)
		task.Policy = &core.Policy{Verification: core.Bool(false)}
		input["products"] = append(input["products"].([]forecastProduct), forecastProduct{Product: id, Tasks: map[string]core.Task{task.ID: task}})
	}
	data, _ := json.Marshal(input)
	var output bytes.Buffer
	if err := runForecast([]string{"--protocol", "1"}, bytes.NewReader(data), &output); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Version   int `json:"version"`
		Scheduled []struct {
			Product string    `json:"product"`
			Finish  time.Time `json:"finish"`
		} `json:"scheduled"`
	}
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Version != 1 || len(result.Scheduled) != 2 || result.Scheduled[0].Product != "FIRST" ||
		!result.Scheduled[0].Finish.Equal(anchor.Add(time.Hour)) || !result.Scheduled[1].Finish.Equal(anchor.Add(2*time.Hour)) {
		t.Fatalf("forecast did not share capacity or changed protocol: %s", output.String())
	}
}
