package console

import (
	"aplec/internal/core"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"
)

func store(t *testing.T, p, title string) {
	t.Helper()
	s, e := core.Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	requests := []core.Request{
		{Action: "actor.register", ActorID: "operator", Actor: &core.Actor{ID: "operator", Kind: "human"}},
		{Action: "project.create", ActorID: "operator", Project: &core.Project{ID: "DEMO", Title: "Repeated project"}},
		{Action: "task.create", ActorID: "operator", Task: &core.Task{ID: "DEMO-0001", ProjectID: "DEMO", Title: title}},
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
	if e := Render(&out, View{Tasks: []Row{{StorePath: "source", ProjectID: "DEMO", TaskID: "1", Title: "bad\x1b[2J\nnew row"}}}, false); e != nil {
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
		r.ActorID = "operator"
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
	task := s.Tasks["DEMO-0001"]
	task.Scope, task.Steps, task.AcceptanceCriteria = "Bounded scope", []string{"Implement"}, []string{"Works"}
	applyConsoleRequests(t, a,
		core.Request{Action: "task.update", TaskID: task.ID, Task: &task, ExpectedRevision: &s.Revision, ExpectedCommit: s.AuthorityCommit},
		core.Request{Action: "task.ready", TaskID: task.ID},
		core.Request{Action: "project.create", Project: &core.Project{ID: "NEXT", Title: "Other project"}},
		core.Request{Action: "task.create", Task: &core.Task{ID: "NEXT-0001", ProjectID: "NEXT", Title: "Other work"}},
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
		{"repeated project IDs across stores", Filters{Projects: []string{"DEMO"}}, []string{a + "/DEMO-0001", b + "/DEMO-0001"}},
		{"raw ready", Filters{States: []string{"ready"}}, []string{a + "/DEMO-0001"}},
		{"derived eligible", Filters{States: []string{"eligible"}}, []string{a + "/DEMO-0001"}},
		{"OR within filters AND across", Filters{Projects: []string{"NEXT", "DEMO", "DEMO"}, States: []string{"eligible", "planning", "planning"}}, []string{a + "/DEMO-0001", a + "/NEXT-0001", b + "/DEMO-0001"}},
		{"AND excludes other project", Filters{Projects: []string{"NEXT"}, States: []string{"ready", "eligible"}}, nil},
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

func TestRawAndDerivedStateSelections(t *testing.T) {
	on := true
	s := core.Snapshot{AgentCLIs: []string{"one", "two"}, Policy: core.Policy{Verification: &on, Review: &on, Environment: &on, PR: &on, Merge: &on}}
	for _, tc := range []struct {
		task   core.Task
		status string
	}{
		{core.Task{State: "ready", Dependencies: []string{"missing"}}, "blocked"},
		{core.Task{State: "paused", WaitReason: "Question: clarify"}, "question"},
		{core.Task{State: "ongoing", Claim: &core.Claim{Role: "verifier"}}, "verifying"},
		{core.Task{State: "waiting", Submitted: true}, "verification"},
		{core.Task{State: "waiting", Submitted: true, Verification: "passed"}, "review"},
		{core.Task{State: "waiting", Submitted: true, Verification: "passed", Review: "passed"}, "environment"},
		{core.Task{State: "waiting", Submitted: true, Verification: "passed", Review: "passed", Environment: "passed"}, "pr"},
		{core.Task{State: "waiting", Submitted: true, Verification: "passed", Review: "passed", Environment: "passed", PR: "passed"}, "merge"},
		{core.Task{State: "waiting", Submitted: true, Verification: "passed", Review: "passed", Environment: "passed", PR: "passed", Merge: "passed"}, "closure"},
	} {
		r := taskRow("store", s, tc.task)
		if r.Status != tc.status {
			t.Fatalf("derived status: got %s want %s", r.Status, tc.status)
		}
		for _, state := range []string{tc.task.State, tc.status} {
			f := Filters{States: []string{state}}
			if err := f.Validate(); err != nil || !f.matches(r) {
				t.Fatalf("state %s did not match %+v: %v", state, r, err)
			}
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
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out := &frameWriter{cancel: cancel}
	if err := WatchFiltered(ctx, []string{a, b}, time.Millisecond, out, Filters{Projects: []string{"DEMO"}, States: []string{"eligible"}}); err != nil {
		t.Fatal(err)
	}
	// A tick already ready when cancellation arrives may produce one more frame.
	if out.frames < 2 || strings.Count(out.String(), "ready in first") != out.frames || strings.Contains(out.String(), "planning in second") || strings.Contains(out.String(), "Other work") || strings.Count(out.String(), b) != out.frames {
		t.Fatalf("watch did not retain filters and metadata: %s", out.String())
	}
}

func TestTaskTextSanitizesEveryAuthoredField(t *testing.T) {
	bad := "value\x1b[2J\x00\t\n\r\x7f\u009b31m\u202e\u2028\u2029"
	task := core.Task{ID: bad, ProjectID: bad, StageID: bad, Title: bad, State: bad, Scope: bad, Steps: []string{bad}, AcceptanceCriteria: []string{bad}, Dependencies: []string{bad}, Claim: &core.Claim{ActorID: bad, Role: bad, SessionID: bad}, Verification: bad, Review: bad, Environment: bad, PR: bad, Merge: bad, WaitReason: bad, RetryAt: bad, Unresolved: []string{bad}, Evidence: []core.Evidence{{Summary: bad, Reference: bad, Kind: bad, ActorID: bad, At: bad}}, History: []core.Event{{Action: bad, Evidence: []core.Evidence{{Reference: bad}}}}}
	s := core.Snapshot{StoreID: bad, Projects: map[string]core.Project{bad: {Title: bad}}, Stages: map[string]core.Stage{bad: {Evidence: []core.Evidence{{Reference: bad}}}}}
	var out bytes.Buffer
	if err := RenderTask(&out, filepath.Join(t.TempDir(), "detail.db"), s, task); err != nil {
		t.Fatal(err)
	}
	for _, r := range out.String() {
		if (unicode.IsControl(r) && r != '\n') || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			t.Fatalf("unsafe rune %U in text detail", r)
		}
	}
	for _, label := range []string{"Store path", "Store ID", "Project title", "State", "Status", "Claim actor", "Claim role", "Session", "Submitted", "Verification", "Gates enabled", "Dependencies", "Scope", "Steps", "Acceptance criteria", "Evidence", "History evidence", "Stage evidence"} {
		if !strings.Contains(out.String(), label) {
			t.Fatalf("detail omitted %s", label)
		}
	}
	if !strings.Contains(out.String(), "reference: value [2J") {
		t.Fatalf("evidence references missing: %s", &out)
	}
}
