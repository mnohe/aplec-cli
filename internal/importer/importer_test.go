package importer

import (
	"aplec/internal/core"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T, kind string) Report {
	t.Helper()
	r, err := Import(filepath.Join("..", "..", "testdata", "import", kind), kind, kind+"-store")
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func TestRepresentativeSnapshots(t *testing.T) {
	cases := []struct {
		kind                         string
		projects, tasks, trackerOnly int
	}{
		{"taskctl", 1, 7, 0}, {"itur", 1, 7, 6}, {"cvai", 2, 2, 1}, {"braid", 1, 4, 0},
	}
	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			r := fixture(t, c.kind)
			if err := core.ValidateSnapshot(r.Snapshot); err != nil {
				t.Fatal(err)
			}
			if r.Counts.Projects != c.projects || r.Counts.Tasks != c.tasks || r.Counts.TrackerOnly != c.trackerOnly {
				t.Fatalf("counts: %+v", r.Counts)
			}
			for _, task := range r.Snapshot.Tasks {
				if task.Claim != nil || task.SessionID != "" {
					t.Fatalf("import activated historical worker: %s", task.ID)
				}
				var p Provenance
				if err := json.Unmarshal(task.Provenance, &p); err != nil {
					t.Fatal(err)
				}
				if p.StoreID != c.kind+"-store" || len(p.Records) == 0 {
					t.Fatal("missing source provenance")
				}
				for _, record := range p.Records {
					if filepath.IsAbs(record.Path) || record.SHA256 != recordHash(record.Content) {
						t.Fatal("invalid source record provenance")
					}
				}
			}
			a, _ := json.Marshal(r)
			b, _ := json.Marshal(fixture(t, c.kind))
			if !bytes.Equal(a, b) {
				t.Fatal("conversion is nondeterministic")
			}
		})
	}
}
func recordHash(s string) string { return record("", s).SHA256 }
func TestTaskctlPreservesTerminalStateMetricsAndHistory(t *testing.T) {
	r := fixture(t, "taskctl")
	done := r.Snapshot.Tasks["DEMO-1"]
	if done.State != "done" || len(done.History) != 4 || len(done.Steps) != 2 || len(done.AcceptanceCriteria) != 1 {
		t.Fatalf("lost source content: %+v", done)
	}
	if !strings.Contains(string(done.Provenance), "tracker_api_calls") {
		t.Fatal("lost measured metrics")
	}
	if task := r.Snapshot.Tasks["DEMO-5"]; task.State != "paused" || len(task.Unresolved) == 0 {
		t.Fatal("historical claim became runnable")
	}
	if task := r.Snapshot.Tasks["DEMO-6"]; task.State != "paused" || !strings.Contains(strings.Join(task.Unresolved, " "), "unknown dependency") {
		t.Fatal("unknown dependency silently accepted")
	}
	if task := r.Snapshot.Tasks["DEMO-7"]; task.State != "paused" || !strings.Contains(strings.Join(task.Unresolved, " "), "decision") {
		t.Fatal("decision branch silently converted")
	}
}
func TestProseTrackerOnlyClaimsRetryAndConflict(t *testing.T) {
	r := fixture(t, "itur")
	if x := r.Snapshot.Tasks["DEMO-A001"]; x.State != "ready" || len(x.Steps) != 1 {
		t.Fatal("tracker-only authoring lost")
	}
	if x := r.Snapshot.Tasks["DEMO-A002"]; x.State != "paused" || len(x.Unresolved) == 0 {
		t.Fatal("orphan claim lost")
	}
	if x := r.Snapshot.Tasks["DEMO-A003"]; x.RetryAt != "2026-01-03T10:00:00Z" || len(x.Dependencies) != 1 {
		t.Fatal("timed retry or dependency lost")
	}
	if x := r.Snapshot.Tasks["DEMO-A004"]; x.State != "paused" || x.WaitReason == "" {
		t.Fatal("quarantine gate lost")
	}
	if x := r.Snapshot.Tasks["DEMO-A005"]; x.State != "paused" || len(x.Unresolved) == 0 {
		t.Fatal("contradictory lifecycle guessed")
	}
	if x := r.Snapshot.Tasks["DEMO-A006"]; x.State != "paused" || x.Verification != "pending" {
		t.Fatal("pending verification treated as finished")
	}
	if x := r.Snapshot.Tasks["DEMO-A007"]; x.State != "done" || x.Verification != "skipped" {
		t.Fatal("waiver lost")
	}
}
func TestCVAIKeepsAttemptsAndProjectGate(t *testing.T) {
	r := fixture(t, "cvai")
	x := r.Snapshot.Tasks["DEMO-A001"]
	if x.State != "done" || len(x.History) < 4 || !strings.Contains(x.Scope, "obsolete target") {
		t.Fatal("verifier correction history lost")
	}
	if x := r.Snapshot.Tasks["NEXT-B001"]; x.State != "paused" || len(x.Unresolved) == 0 {
		t.Fatal("paused project allowed execution")
	}
}
func TestBraidAuthoritativeStateEventsAndManifestDrift(t *testing.T) {
	r := fixture(t, "braid")
	if x := r.Snapshot.Tasks["DEMO-A001"]; x.State != "done" || len(x.History) != 3 || x.History[2].Action != "verification" || x.Verification != "passed" || len(x.Evidence) != 2 {
		t.Fatalf("structured attempt history lost: %+v", x)
	}
	if x := r.Snapshot.Tasks["DEMO-A002"]; x.State != "ready" || len(x.Dependencies) != 1 {
		t.Fatal("structured dependency lost")
	}
	if x := r.Snapshot.Tasks["DEMO-A003"]; len(x.Unresolved) == 0 {
		t.Fatal("manifest drift silently accepted")
	}
	if x := r.Snapshot.Tasks["DEMO-A004"]; x.State != "paused" || len(x.Unresolved) == 0 {
		t.Fatal("historic structured claim activated")
	}
}
func TestStoreQualifiedRepeatedIdentity(t *testing.T) {
	a, b := fixture(t, "itur"), fixture(t, "cvai")
	if _, ok := a.Snapshot.Tasks["DEMO-A001"]; !ok {
		t.Fatal("missing first store task")
	}
	if _, ok := b.Snapshot.Tasks["DEMO-A001"]; !ok {
		t.Fatal("missing second store task")
	}
	var pa, pb Provenance
	json.Unmarshal(a.Snapshot.Tasks["DEMO-A001"].Provenance, &pa)
	json.Unmarshal(b.Snapshot.Tasks["DEMO-A001"].Provenance, &pb)
	if pa.StoreID == pb.StoreID || a.Snapshot.StoreID == b.Snapshot.StoreID {
		t.Fatal("source stores conflated")
	}
}
func TestUnknownFormatAndReadOnlySource(t *testing.T) {
	if _, err := Import(t.TempDir(), "unknown", "sample"); err == nil {
		t.Fatal("unknown format accepted")
	}
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "DEMO", "tasks"), 0700)
	os.WriteFile(filepath.Join(root, "DEMO", "project.yaml"), []byte("project:\n  name: Example\n"), 0600)
	p := filepath.Join(root, "DEMO", "tasks", "DEMO-1.adoc")
	body := []byte("= Unmapped\n:status: future-state\n")
	os.WriteFile(p, body, 0400)
	r, err := Import(root, "taskctl", "sample")
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(p)
	if !bytes.Equal(body, after) {
		t.Fatal("source changed")
	}
	if x := r.Snapshot.Tasks["DEMO-1"]; x.State != "paused" || len(x.Unresolved) == 0 {
		t.Fatal("unmapped state became eligible")
	}
}
func TestCopiedSourceSnapshots(t *testing.T) {
	root := os.Getenv("APLEC_FIXTURE_SNAPSHOTS")
	if root == "" {
		t.Skip("set APLEC_FIXTURE_SNAPSHOTS to ignored copied sources")
	}
	for _, kind := range []string{"taskctl", "itur", "cvai", "braid"} {
		t.Run(kind, func(t *testing.T) {
			r, err := Import(filepath.Join(root, kind), kind, "snapshot-"+kind)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("projects=%d tasks=%d tracker_only=%d issues=%d states=%v", r.Counts.Projects, r.Counts.Tasks, r.Counts.TrackerOnly, len(r.Issues), r.Counts.SourceStates)
			if err := core.ValidateSnapshot(r.Snapshot); err != nil {
				t.Fatal(err)
			}
			expected := map[string][2]int{"taskctl": {4, 98}, "itur": {25, 298}, "cvai": {36, 105}, "braid": {10, 97}}[kind]
			if r.Counts.Projects != expected[0] || r.Counts.Tasks != expected[1] {
				t.Fatalf("inventory mismatch got %d/%d want %v", r.Counts.Projects, r.Counts.Tasks, expected)
			}
			if r.Counts.Projects == 0 || r.Counts.Tasks == 0 {
				t.Fatal("empty copied source import")
			}
			for _, x := range r.Snapshot.Tasks {
				if x.Claim != nil || x.SessionID != "" {
					t.Fatal("source session activated")
				}
			}
		})
	}
}

func TestImportedEligibilityReplay(t *testing.T) {
	ready := fixture(t, "itur")
	if reasons := core.Eligibility(ready.Snapshot, ready.Snapshot.Tasks["DEMO-A001"]); len(reasons) != 0 {
		t.Fatalf("complete tracker-only handoff is blocked: %v", reasons)
	}
	for _, id := range []string{"DEMO-A002", "DEMO-A004", "DEMO-A005", "DEMO-A006"} {
		if reasons := core.Eligibility(ready.Snapshot, ready.Snapshot.Tasks[id]); len(reasons) == 0 {
			t.Fatalf("unsafe imported state became eligible: %s", id)
		}
	}
	braid := fixture(t, "braid")
	if reasons := core.Eligibility(braid.Snapshot, braid.Snapshot.Tasks["DEMO-A002"]); len(reasons) != 0 {
		t.Fatalf("accepted prerequisite blocks dependent: %v", reasons)
	}
	dep := braid.Snapshot.Tasks["DEMO-A001"]
	dep.Unresolved = []string{"verification dispute"}
	braid.Snapshot.Tasks[dep.ID] = dep
	if reasons := core.Eligibility(braid.Snapshot, braid.Snapshot.Tasks["DEMO-A002"]); len(reasons) == 0 {
		t.Fatal("disputed accepted prerequisite enables dependent")
	}
	unknown := fixture(t, "taskctl")
	if reasons := core.Eligibility(unknown.Snapshot, unknown.Snapshot.Tasks["DEMO-6"]); len(reasons) == 0 {
		t.Fatal("unknown source dependency enables dispatch")
	}
}
func TestDatedAndUndatedHistoryBullets(t *testing.T) {
	s := "= History\n\n* 2026-01-01 — DEMO-A001: completed\n  Verification remains pending.\n\n* xref:tasks/DEMO-A002.adoc[DEMO-A002] — completed\n\n* DEMO-A003 — completed\n"
	es := bulletEntries(s, "history.adoc", "completed")
	if len(es) != 3 || es[0].id != "DEMO-A001" || !strings.Contains(es[0].text, "pending") {
		t.Fatalf("history records lost: %+v", es)
	}
}
func TestVerificationDoesNotGuessPass(t *testing.T) {
	for _, s := range []string{"failed", "rejected", "uncertain", "synthetic-verifier", "waiver rejected", "not skipped", "skip requested"} {
		v, unresolved := verification(s)
		if v == "passed" || !unresolved {
			t.Fatalf("%q guessed pass", s)
		}
	}
	if v, u := verification("passed"); v != "passed" || u {
		t.Fatal("explicit pass lost")
	}
}
func TestDuplicateRetainsBothRecords(t *testing.T) {
	r := reader{report: Report{Kind: "sample", StoreID: "sample", Counts: Counts{SourceStates: map[string]int{}}, Snapshot: core.Snapshot{Tasks: map[string]core.Task{}}}}
	task := core.Task{ID: "DEMO-1", State: "planning"}
	r.add(task, Provenance{SourceState: "planning", Records: []Record{record("one.adoc", "first")}})
	r.add(task, Provenance{SourceState: "planning", Records: []Record{record("two.adoc", "second")}})
	var p Provenance
	json.Unmarshal(r.report.Snapshot.Tasks[task.ID].Provenance, &p)
	if len(p.Records) != 2 || p.Records[1].Content != "second" || r.report.Issues[0].Path != "two.adoc" {
		t.Fatal("conflicting evidence discarded")
	}
}

func TestFullStructuralCorpus(t *testing.T) {
	expected := map[string][2]int{"taskctl": {4, 98}, "itur": {25, 298}, "cvai": {36, 105}, "braid": {10, 97}}
	totalProjects, totalTasks := 0, 0
	stores := map[string]bool{}
	for _, kind := range []string{"taskctl", "itur", "cvai", "braid"} {
		t.Run(kind, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "structural", kind+".json"))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(b, []byte("Workspace")) || bytes.Contains(b, []byte("http")) || bytes.Contains(b, []byte("claimed_by")) || bytes.Contains(b, []byte("\"content\"")) {
				t.Fatal("structural corpus contains excluded source fields")
			}
			var corpus struct {
				Counts   Counts        `json:"source_counts"`
				Snapshot core.Snapshot `json:"snapshot"`
			}
			if err := json.Unmarshal(b, &corpus); err != nil {
				t.Fatal(err)
			}
			s := corpus.Snapshot
			if err := core.ValidateSnapshot(s); err != nil {
				t.Fatal(err)
			}
			want := expected[kind]
			if len(s.Projects) != want[0] || len(s.Tasks) != want[1] || corpus.Counts.Projects != want[0] || corpus.Counts.Tasks != want[1] {
				t.Fatal("full source inventory lost")
			}
			if stores[s.StoreID] {
				t.Fatal("store identities collided")
			}
			stores[s.StoreID] = true
			if _, ok := s.Tasks["TASK-0001"]; !ok {
				t.Fatal("repeated task identity fixture missing")
			}
			unresolved := 0
			for _, x := range s.Tasks {
				if x.Claim != nil || x.SessionID != "" {
					t.Fatal("structural source activated worker")
				}
				reasons := core.Eligibility(s, x)
				if len(x.Unresolved) > 0 {
					unresolved++
					if len(reasons) == 0 {
						t.Fatal("unresolved task became runnable")
					}
				}
				if x.State != "ready" && len(reasons) == 0 {
					t.Fatal("historical state became runnable")
				}
				if len(reasons) == 0 {
					for _, id := range x.Dependencies {
						dep, ok := s.Tasks[id]
						if !ok || dep.State != "done" || len(dep.Unresolved) > 0 {
							t.Fatal("unsafe prerequisite admitted")
						}
					}
				}
			}
			if unresolved != corpus.Counts.UnresolvedTasks {
				t.Fatalf("quarantine cardinality changed: %d != %d", unresolved, corpus.Counts.UnresolvedTasks)
			}
			totalProjects += len(s.Projects)
			totalTasks += len(s.Tasks)
		})
	}
	if totalProjects != 75 || totalTasks != 598 {
		t.Fatal("combined corpus inventory changed")
	}
}
