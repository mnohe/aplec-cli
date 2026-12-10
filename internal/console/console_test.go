package console

import (
	"bytes"
	"context"
	"github.com/mnohe/aplec/internal/core"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"
)

func TestQueueFocusReasonKeepsExistingQuestionVisible(t *testing.T) {
	root := core.Task{ID: "ROOT", State: "planning"}
	question := &core.WaitGate{ID: "human-question", Kind: "question", Value: "Which acceptance criterion applies?"}
	task := core.Task{ID: "OUTSIDE", SpecificationState: "planned", Scope: "Retain the unanswered question", AcceptanceCriteria: []string{"Preserve its identity and reason"}, Submitted: true, WaitGate: question}
	snapshot := core.Snapshot{
		Tasks:      map[string]core.Task{root.ID: root, task.ID: task},
		QueueFocus: &core.QueueFocus{ActivationOperationID: "focus-one", Milestone: root.ID},
	}
	row := taskRow("private-store", snapshot, task)
	if row.State != "planned" || row.WaitGate != question || row.WaitReason != question.Value || !strings.Contains(strings.Join(row.DispatchReasons, "; "), "exclusive queue focus") {
		t.Fatalf("focus hid or replaced the outstanding question: %+v", row)
	}
}

func store(t *testing.T, p, title string) {
	t.Helper()
	s, e := core.OpenProduct(p, "DEMO")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	requests := []core.Request{

		{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{ID: "DEMO-000001", Project: "DEMO", Title: title}},
	}
	for i, r := range requests {
		r.OperationID = string(rune('a' + i))
		if _, e = s.Apply(r); e != nil {
			t.Fatal(e)
		}
	}
}
func TestAggregatePreservesSourceAndDeterministicOrder(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.db"), filepath.Join(dir, "b.db")
	store(t, a, "first")
	store(t, b, "second")
	v, e := Snapshot([]string{b, a, a})
	if e != nil {
		t.Fatal(e)
	}
	if len(v.Stores) != 2 || len(v.Tasks) != 2 || v.Tasks[0].StorePath != a || v.Tasks[1].StorePath != b || v.Tasks[0].StoreID == v.Tasks[1].StoreID {
		t.Fatalf("source identity lost: %+v", v)
	}
	var before, after bytes.Buffer
	if e = Render(&before, v, true); e != nil {
		t.Fatal(e)
	}
	v, e = Snapshot([]string{a, b})
	if e != nil {
		t.Fatal(e)
	}
	if e = Render(&after, v, true); e != nil {
		t.Fatal(e)
	}
	if before.String() != after.String() {
		t.Fatal("JSON depends on input ordering")
	}
	before.Reset()
	if e = Render(&before, v, false); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(before.String(), a) || !strings.Contains(before.String(), b) {
		t.Fatal("text view omitted store qualification")
	}
}
func TestMissingDatastoreIsNotCreated(t *testing.T) {
	p := filepath.Join(t.TempDir(), "missing.db")
	if _, e := Snapshot([]string{p}); e == nil {
		t.Fatal("missing store accepted")
	}
	if _, e := os.Stat(p); !os.IsNotExist(e) {
		t.Fatal("read created a datastore")
	}
}
func TestPlainTextSanitizesTerminalControls(t *testing.T) {
	var out bytes.Buffer
	if e := Render(&out, View{Tasks: []Row{{StorePath: "source", Project: "DEMO", TaskID: "1", Title: "bad\x1b[2J\nnew row"}}}, false); e != nil {
		t.Fatal(e)
	}
	if strings.ContainsRune(out.String(), '\x1b') || strings.Contains(out.String(), "\nnew row") {
		t.Fatal("untrusted task can control terminal")
	}
}

func applyConsoleRequests(t *testing.T, path string, requests ...core.Request) {
	t.Helper()
	s, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, r := range requests {
		r.ExecutionKey = "operator"
		r.OperationID = "test-" + r.Action + "-" + r.TaskID
		if _, err := s.Apply(r); err != nil {
			t.Fatal(err)
		}
	}
}

func filterStores(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.db"), filepath.Join(dir, "b.db")
	store(t, a, "ready in first")
	store(t, b, "planning in second")
	s, err := core.ReadSnapshot(a)
	if err != nil {
		t.Fatal(err)
	}
	task := s.Tasks["DEMO-000001"]
	task.Scope, task.Steps, task.AcceptanceCriteria = "Bounded scope", []string{"Implement"}, []string{"Works"}
	applyConsoleRequests(t, a,
		core.Request{Action: "task.update", TaskID: task.ID, Task: &task, ExpectedRevision: &s.Revision, ExpectedCommit: s.AuthorityCommit},
		core.Request{Action: "task.planned", TaskID: task.ID},
		core.Request{Action: "queue.add", TaskID: task.ID},
		core.Request{Action: "task.create", Task: &core.Task{ID: "DEMO-000002", Project: "NEXT", Title: "Other work"}},
	)
	return a, b
}

func TestFilteredSnapshotsKeepQualifiedRowsAndMetadata(t *testing.T) {
	a, b := filterStores(t)
	all, err := Snapshot([]string{a, b})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		filters Filters
		want    []string
	}{
		{"repeated project IDs across stores", Filters{Projects: []string{"DEMO"}}, []string{a + "/DEMO-000001", b + "/DEMO-000001"}},
		{"raw ready", Filters{States: []string{"ready"}}, []string{a + "/DEMO-000001"}},
		{"state ready", Filters{States: []string{"ready"}}, []string{a + "/DEMO-000001"}},
		{"OR within filters AND across", Filters{Projects: []string{"NEXT", "DEMO", "DEMO"}, States: []string{"ready", "planning", "planning"}}, []string{a + "/DEMO-000001", a + "/DEMO-000002", b + "/DEMO-000001"}},
		{"AND excludes other project", Filters{Projects: []string{"NEXT"}, States: []string{"ready", "ready"}}, nil},
		{"unknown project", Filters{Projects: []string{"UNKNOWN"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, err := SnapshotFiltered([]string{b, a, b}, tc.filters)
			if err != nil {
				t.Fatal(err)
			}
			if len(v.Stores) != 2 || v.Stores[0] != all.Stores[0] || v.Stores[1] != all.Stores[1] || len(v.Tasks) != len(tc.want) {
				t.Fatalf("selection lost rows/metadata: %+v", v)
			}
			for i, row := range v.Tasks {
				source := v.Stores[0]
				if row.StorePath == b {
					source = v.Stores[1]
				}
				if row.StorePath+"/"+row.TaskID != tc.want[i] || row.StoreID != source.StoreID {
					t.Fatalf("wrong source-qualified row: %+v", row)
				}
			}
			var out bytes.Buffer
			if err := RenderFiltered(&out, v, false); err != nil {
				t.Fatal(err)
			}
			for _, s := range v.Stores {
				if !strings.Contains(out.String(), s.Path) || !strings.Contains(out.String(), s.StoreID) {
					t.Fatalf("missing text metadata: %s", &out)
				}
			}
		})
	}
}

func TestTaskStateIsNotReplacedBySchedulingVocabulary(t *testing.T) {
	task := core.Task{ID: "DEMO-000001", SpecificationState: "planned", Scope: "Projection fixture", AcceptanceCriteria: []string{"Preserve authored intent"}, Dependencies: []string{"missing"}}
	snapshot := core.Snapshot{Queue: &core.TaskQueue{Tasks: []string{task.ID}}}
	row := taskRow("store", snapshot, task)
	if row.State != "blocked" || row.SpecificationState != "planned" || row.Outcome != "" || task.SpecificationState != "planned" {
		t.Fatalf("projection conflated authoring and execution: %+v", row)
	}
	filter := Filters{States: []string{"blocked"}}
	if err := filter.Validate(); err != nil || !filter.matches(row) {
		t.Fatalf("execution state filter mismatch: %v", err)
	}
	task.Outcome = "cancelled"
	row = taskRow("store", snapshot, task)
	if row.State != "cancelled" || row.SpecificationState != "planned" || row.ExecutionState != "" {
		t.Fatalf("terminal projection replaced authored specification: %+v", row)
	}
	legacy := taskRow("store", snapshot, core.Task{State: "paused", WaitReason: "historical pause"})
	if legacy.State != "planning" || legacy.SpecificationState != "planning" || legacy.ExecutionState != "" || legacy.WaitGate != nil || !strings.Contains(legacy.WaitReason, "Legacy") {
		t.Fatal("unqueued legacy pause changed default authoring, invented execution, or lost its retained reason")
	}
	for _, removed := range []string{"eligible", "question", "import-hold", "closure", "verification", "execution-failed"} {
		if err := (Filters{States: []string{removed}}).Validate(); err == nil {
			t.Fatalf("accepted removed status %s", removed)
		}
	}
}
func TestInvalidFiltersFailBeforeStoreReads(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.db")
	for _, f := range []Filters{{States: []string{""}}, {States: []string{" "}}, {States: []string{"ready", "bogus"}}, {States: []string{"ready eligible"}}, {Projects: []string{""}}, {Projects: []string{"\t"}}} {
		if _, err := SnapshotFiltered([]string{missing}, f); err == nil || !strings.Contains(err.Error(), "--") || strings.Contains(err.Error(), "absent.db") {
			t.Fatalf("invalid filter did not fail first: %+v, %v", f, err)
		}
		if err := WatchFiltered(context.Background(), []string{missing}, time.Millisecond, &bytes.Buffer{}, f); err == nil || !strings.Contains(err.Error(), "--") {
			t.Fatalf("watch validation: %v", err)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("invalid filter created store")
	}
}

type frameWriter struct {
	bytes.Buffer
	cancel context.CancelFunc
	frames int
}

func (w *frameWriter) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("STORE / PROJECT / TASK")) {
		w.frames++
		if w.frames == 2 {
			w.cancel()
		}
	}
	return w.Buffer.Write(p)
}

func TestWatchFiltersEveryFrame(t *testing.T) {
	a, b := filterStores(t)
	// Frame completion, not the wall clock, ends the watch. The timeout is a
	// watchdog for a stuck refresh while these Git-backed reads can be slow.
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	out := &frameWriter{cancel: cancel}
	if err := WatchFiltered(ctx, []string{a, b}, time.Millisecond, out, Filters{Projects: []string{"DEMO"}, States: []string{"ready"}}); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == context.DeadlineExceeded {
		t.Fatalf("watch stalled after %d rendered frames", out.frames)
	}
	// A tick already ready when cancellation arrives may produce one more
	// frame. Check each separately so duplicates cannot hide a missing row.
	frames := strings.Split(out.String(), "\x1b[H\x1b[2J")[1:]
	if len(frames) < 2 || len(frames) != out.frames {
		t.Fatalf("watch emitted %d framed refreshes and %d headers", len(frames), out.frames)
	}
	for i, frame := range frames {
		if strings.Count(frame, "ready in first") != 1 || strings.Contains(frame, "planning in second") || strings.Contains(frame, "Other work") || !strings.Contains(frame, "Store: "+a) || strings.Count(frame, "Store: "+b) != 1 {
			t.Fatalf("frame %d did not retain filters and metadata: %s", i+1, frame)
		}
	}
}

func TestTaskTextSanitizesEveryAuthoredField(t *testing.T) {
	bad := "value\x1b[2J\x00\t\n\r\x7f\u009b31m\u202e\u2028\u2029"
	task := core.Task{ID: bad, Project: bad, StageID: bad, Title: bad, State: bad, Scope: bad, Steps: []string{bad}, AcceptanceCriteria: []string{bad}, Dependencies: []string{bad}, Claim: &core.Claim{ExecutionKey: bad, Role: bad, SessionID: bad}, Verification: bad, Review: bad, Environment: bad, PR: bad, Merge: bad, WaitReason: bad, RetryAt: bad, Unresolved: []string{bad}, Evidence: []core.Evidence{{Summary: bad, Reference: bad, Kind: bad, ExecutionKey: bad, At: bad}}, History: []core.Event{{Action: bad, Evidence: []core.Evidence{{Reference: bad}}}}}
	s := core.Snapshot{StoreID: bad, Stages: map[string]core.Stage{bad: {Evidence: []core.Evidence{{Reference: bad}}}}}
	var out bytes.Buffer
	if err := RenderTask(&out, filepath.Join(t.TempDir(), "detail.db"), s, task); err != nil {
		t.Fatal(err)
	}
	for _, r := range out.String() {
		if (unicode.IsControl(r) && r != '\n') || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			t.Fatalf("unsafe rune %U in text detail", r)
		}
	}
	for _, label := range []string{"Store path", "Store ID", "Project", "State", "Status", "Execution channel", "Claim role", "Session", "Submitted", "Verification", "Gates enabled", "Dependencies", "Scope", "Steps", "Acceptance criteria", "Evidence", "History evidence", "Stage evidence"} {
		if !strings.Contains(out.String(), label) {
			t.Fatalf("detail omitted %s", label)
		}
	}
	if !strings.Contains(out.String(), "reference: value [2J") {
		t.Fatalf("evidence references missing: %s", &out)
	}
}
