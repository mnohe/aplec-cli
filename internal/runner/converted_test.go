package runner_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/mnohe/aplec/internal/console"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const qualificationProject = "QUAL"

var qualificationOps atomic.Int64

// This process is the test binary, never a model CLI. It may work only on newly
// authored qualification tasks, in the explicitly configured disposable store.
func TestConvertedWorkerProcess(t *testing.T) {
	if os.Getenv("APLEC_CONVERTED_WORKER") != "1" {
		return
	}
	raw, err := os.ReadFile(os.Getenv("APLEC_CONTEXT_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	var wc runner.WorkerContext
	if err = json.Unmarshal(raw, &wc); err != nil {
		t.Fatal(err)
	}
	if wc.Store != os.Getenv("APLEC_CONVERTED_STORE") || wc.Task.Project != qualificationProject {
		t.Fatal("worker routed outside its qualified disposable project")
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Clean(cwd) != filepath.Clean(wc.Directory) || filepath.Clean(cwd) != filepath.Clean(os.Getenv("APLEC_CONVERTED_DIRECTORY")) {
		t.Fatal("worker directory differs from explicit configuration")
	}
	aID, bID := os.Getenv("APLEC_CONVERTED_TASK_A"), os.Getenv("APLEC_CONVERTED_TASK_B")
	if aID == "" || bID == "" || wc.Task.ID != aID && wc.Task.ID != bID {
		t.Fatalf("imported task dispatched: %s", wc.Task.ID)
	}
	store, err := core.Open(wc.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	snap, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	task := snap.Tasks[wc.Task.ID]
	if snap.StoreID != wc.StoreID || task.Claim == nil || wc.Task.Claim == nil || task.Claim.OperationID != wc.Task.Claim.OperationID || task.Claim.ExecutionKey != wc.ExecutionKey || task.Claim.SessionID != wc.SessionID || task.Claim.Role != wc.Role {
		t.Fatal("worker started without its qualified atomic claim")
	}
	if task.ID == bID {
		dep := snap.Tasks[aID]
		if dep.State != "done" || dep.Verification != "passed" {
			t.Fatal("dependent dispatched before prerequisite verification and completion")
		}
	}
	artifact := filepath.Join(cwd, task.ID+".result")
	payload := []byte(snap.StoreID + "/" + task.ID)
	req := core.Request{ExecutionKey: wc.ExecutionKey, TaskID: task.ID, ExpectedClaim: wc.Task.Claim.OperationID}
	switch wc.Role {
	case "implementer":
		if err = os.WriteFile(artifact, payload, 0600); err != nil {
			t.Fatal(err)
		}
		req.Action = "task.submit"
		req.Evidence = []core.Evidence{{Kind: "disposable-result", Summary: "Fake worker produced the expected store-qualified artifact", Reference: artifact}}
	case "verifier":
		result, err := os.ReadFile(artifact)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(result, payload) {
			t.Fatal("independent artifact check failed")
		}
		req.Action = "task.verify"
		req.Outcome = "passed"
		req.Evidence = []core.Evidence{{Kind: "disposable-check", Summary: "Independent fake verifier checked the store-qualified artifact", Reference: artifact}}
	default:
		t.Fatal("unexpected worker role")
	}
	req.OperationID = wc.SessionID + "-" + req.Action
	if _, err = store.Apply(req); err != nil {
		t.Fatal(err)
	}
}

type convertedStore struct {
	kind, path, directory string
	qualificationIDs      [2]string
	sourceProjects        []string
	store                 *core.Store
	baseline              map[string]json.RawMessage
	fixture               string
	fixtureBytes          []byte
}

func qualificationApply(t *testing.T, s *core.Store, r core.Request) core.Result {
	t.Helper()
	if r.ExpectedRevision == nil {
		snap, err := s.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		r.ExpectedRevision = &snap.Revision
	}
	r.OperationID = fmt.Sprintf("converted-setup-%d", qualificationOps.Add(1))
	if r.ExecutionKey == "" {
		r.ExecutionKey = "operator"
	}
	result, err := s.Apply(r)
	if err != nil {
		t.Fatalf("%s: %v", r.Action, err)
	}
	return result
}
func loadConvertedStore(t *testing.T, root, kind string) *convertedStore {
	t.Helper()
	fixture := filepath.Join("..", "..", "testdata", "structural", kind+".json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var input struct {
		Snapshot core.Snapshot `json:"snapshot"`
	}
	if err = json.Unmarshal(raw, &input); err != nil {
		t.Fatal(err)
	}
	// These retained structural source fixtures predate the current `project`
	// wire key. Preserve their original grouping explicitly rather than turning
	// a missing grouping into a wildcard worker configuration.
	var legacy struct {
		Snapshot struct {
			Projects map[string]json.RawMessage `json:"projects"`
			Tasks    map[string]struct {
				ProjectID string `json:"project_id"`
			} `json:"tasks"`
		} `json:"snapshot"`
	}
	if err = json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	for id, source := range legacy.Snapshot.Tasks {
		task := input.Snapshot.Tasks[id]
		if task.Project == "" {
			task.Project = source.ProjectID
			input.Snapshot.Tasks[id] = task
		}
	}
	sourceProjects := []string{}
	for id := range legacy.Snapshot.Projects {
		if id == "" {
			t.Fatal("converted fixture contains an empty source project ID")
		}
		sourceProjects = append(sourceProjects, id)
	}
	sort.Strings(sourceProjects)
	dir := filepath.Join(root, kind, "worker")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, kind, "store.git")
	s, err := core.OpenProduct(p, strings.ToUpper(kind))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	beforeImport, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	qualificationApply(t, s, core.Request{Action: "import", ExpectedRevision: &beforeImport.Revision, ExpectedCommit: beforeImport.AuthorityCommit, Snapshot: &input.Snapshot})
	beforePolicy, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	qualificationApply(t, s, core.Request{Action: "policy.set", ExpectedRevision: &beforePolicy.Revision, ExpectedCommit: beforePolicy.AuthorityCommit, Policy: &core.Policy{Verification: core.Bool(true)}, AgentCLIs: []string{"test-implementation-cli", "test-verification-cli"}})
	imported, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"taskctl": 98, "itur": 298, "cvai": 105, "braid": 97}[kind]
	if len(imported.Tasks) != want {
		t.Fatalf("converted %s inventory changed: %d != %d", kind, len(imported.Tasks), want)
	}
	baseline := map[string]json.RawMessage{}
	for id, task := range imported.Tasks {
		if len(core.Eligibility(imported, task)) == 0 {
			t.Fatalf("corpus unexpectedly contains runnable task %s; audit before extending dispatch expectations", id)
		}
		b, err := json.Marshal(task)
		if err != nil {
			t.Fatal(err)
		}
		baseline[id] = b
	}
	t.Cleanup(func() {
		after, err := os.ReadFile(fixture)
		if err != nil || !bytes.Equal(after, raw) {
			t.Errorf("committed source fixture changed: %s", fixture)
		}
	})
	return &convertedStore{kind: kind, path: p, directory: dir, store: s, baseline: baseline, fixture: fixture, fixtureBytes: raw, sourceProjects: sourceProjects}
}
func convertedCommand(t *testing.T, s *convertedStore, project, role string) runner.Command {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return runner.Command{Name: s.kind + "-" + project + "-" + role, Store: s.path, Project: project, ExecutionKey: "fake-" + role, Role: role, Executable: exe, Directory: s.directory, Args: []string{"-test.run=^TestConvertedWorkerProcess$"}, Env: map[string]string{"APLEC_CONVERTED_WORKER": "1", "APLEC_CONVERTED_STORE": s.path, "APLEC_CONVERTED_DIRECTORY": s.directory, "APLEC_CONVERTED_TASK_A": s.qualificationIDs[0], "APLEC_CONVERTED_TASK_B": s.qualificationIDs[1]}}
}
func runConvertedMonitor(t *testing.T, c runner.Config) {
	t.Helper()
	// Four corpus authorities require Git reads/publications as well as real
	// subprocess work; concurrent Windows qualification can exceed three minutes.
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	if err := runner.Run(ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		for _, store := range c.Stores {
			files, _ := filepath.Glob(filepath.Join(store+".runtime", "*.session.json"))
			for _, path := range files {
				data, err := os.ReadFile(path)
				t.Logf("timeout runtime %s: %s (%v)", path, data, err)
			}
		}
		t.Fatal("converted-store monitor failed to drain")
	}
}
func convertedSessions(t *testing.T, s *convertedStore) []runner.Session {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(s.path+".runtime", "*.session.json"))
	if err != nil {
		t.Fatal(err)
	}
	sessions := []runner.Session{}
	for _, p := range files {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var session runner.Session
		if err = json.Unmarshal(raw, &session); err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, session)
	}
	return sessions
}
func assertImportedRetained(t *testing.T, s *convertedStore) {
	t.Helper()
	snap, err := s.store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	for id, before := range s.baseline {
		task, ok := snap.Tasks[id]
		if !ok {
			t.Fatalf("%s imported record disappeared: %s", s.kind, id)
		}
		after, err := json.Marshal(task)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Fatalf("%s imported record changed without resolution: %s", s.kind, id)
		}
	}
	for _, session := range convertedSessions(t, s) {
		if _, imported := s.baseline[session.TaskID]; imported {
			t.Fatalf("imported task dispatched without audited resolution: %s / %s", s.kind, session.TaskID)
		}
	}
}
func authorQualificationTasks(t *testing.T, s *convertedStore) {
	t.Helper()
	for i, label := range []string{"A", "B"} {
		task := core.Task{Project: qualificationProject, Title: "Disposable " + label, Scope: "Write and independently inspect a store-qualified artifact in the configured temporary directory.", Steps: []string{"Write the disposable result file.", "Record its evidence."}, AcceptanceCriteria: []string{"The result file contains this store identity and task identity."}}
		if i == 1 {
			task.Dependencies = []string{s.qualificationIDs[0]}
		}
		created := qualificationApply(t, s.store, core.Request{Action: "task.create", Task: &task})
		s.qualificationIDs[i] = created.Task.ID
		qualificationApply(t, s.store, core.Request{Action: "task.planned", TaskID: created.Task.ID})
		qualificationApply(t, s.store, core.Request{Action: "queue.add", TaskID: created.Task.ID})
	}
}

func qualificationRows(t *testing.T, paths []string) map[string]console.Row {
	t.Helper()
	view, err := console.Snapshot(paths)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]console.Row{}
	for _, r := range view.Tasks {
		if r.Project == qualificationProject {
			key := r.StorePath + "\x00" + r.TaskID
			if _, exists := rows[key]; exists {
				t.Fatal("aggregate board conflated qualified tasks")
			}
			rows[key] = r
		}
	}
	return rows
}
func assertQualificationStatus(t *testing.T, s *convertedStore, rows map[string]console.Row, a, b string) {
	t.Helper()
	for id, want := range map[string]string{s.qualificationIDs[0]: a, s.qualificationIDs[1]: b} {
		r, ok := rows[s.path+"\x00"+id]
		if !ok || r.Status != want {
			for _, session := range convertedSessions(t, s) {
				if data, err := os.ReadFile(session.LogPath); err == nil {
					t.Logf("qualified worker %s / %s: %s", session.TaskID, session.Role, data)
				}
			}
			t.Fatalf("%s / %s board status: %+v; want %s", s.kind, id, r, want)
		}
	}
}

func TestConvertedStoresMonitorLoopAndQualifiedBoard(t *testing.T) {
	root := t.TempDir()
	stores := []*convertedStore{}
	paths := []string{}
	zero := 0
	configuredProjects := 0
	cfg := runner.Config{MaxWorkers: 4, Interval: 10 * time.Millisecond, MaxRecoveries: &zero}
	for _, kind := range []string{"taskctl", "itur", "cvai", "braid"} {
		s := loadConvertedStore(t, root, kind)
		stores = append(stores, s)
		paths = append(paths, s.path)
		cfg.Stores = append(cfg.Stores, s.path)
		snap, err := s.store.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		projects := append([]string(nil), s.sourceProjects...)
		for id := range snap.Groupings() {
			if id == "" {
				t.Fatal("converted fixture lost its source project grouping")
			}
			if !sort.StringsAreSorted(projects) {
				t.Fatal("source project inventory is not ordered")
			}
			index := sort.SearchStrings(projects, id)
			if index == len(projects) || projects[index] != id {
				t.Fatalf("converted task grouping is absent from source metadata: %s", id)
			}
		}
		sort.Strings(projects)
		for _, p := range projects {
			cfg.Commands = append(cfg.Commands, convertedCommand(t, s, p, "implementer"))
			configuredProjects++
		}
	}
	if configuredProjects != 75 {
		t.Fatalf("converted project inventory changed: %d != 75", configuredProjects)
	}
	t.Run("all-converted-projects-stay-inert", func(t *testing.T) {
		runConvertedMonitor(t, cfg)
		view, err := console.Snapshot(paths)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Stores) != 4 || len(view.Tasks) != 598 {
			t.Fatal("aggregate converted inventory lost")
		}
		unresolved, projectGated, nonready := 0, 0, 0
		for _, s := range stores {
			assertImportedRetained(t, s)
			if len(convertedSessions(t, s)) != 0 {
				t.Fatalf("%s dispatched converted records", s.kind)
			}
			snap, err := s.store.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			for _, task := range snap.Tasks {
				if len(task.Unresolved) > 0 {
					unresolved++
				}
				if strings.Contains(strings.Join(task.Unresolved, " "), "source-project-gate") {
					projectGated++
				}
				if task.State != "ready" {
					nonready++
				}
			}
		}
		if unresolved == 0 || projectGated == 0 || nonready != 598 {
			t.Fatalf("missing actual corpus gates: unresolved=%d project=%d nonready=%d", unresolved, projectGated, nonready)
		}
		t.Logf("598 records across all 75 configured imported projects retained; %d unresolved and %d project-gated records launched no workers", unresolved, projectGated)
	})
	for _, s := range stores {
		authorQualificationTasks(t, s)
		cfg.Commands = append(cfg.Commands, convertedCommand(t, s, qualificationProject, "implementer"))
	}
	t.Run("submitted-prerequisite-blocks-dependent", func(t *testing.T) {
		runConvertedMonitor(t, cfg)
		rows := qualificationRows(t, paths)
		if len(rows) != 8 {
			t.Fatal("qualified task rows were lost or conflated")
		}
		identities := map[string]bool{}
		for _, s := range stores {
			assertQualificationStatus(t, s, rows, "ready", "blocked")
			assertImportedRetained(t, s)
			snap, err := s.store.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			a, b := snap.Tasks[s.qualificationIDs[0]], snap.Tasks[s.qualificationIDs[1]]
			if !a.Submitted || a.Verification != "pending" || a.State != "waiting" || a.WaitGate == nil || a.WaitGate.Kind != "resource" || a.WaitGate.Value != "verifier" || b.State != "waiting" || b.WaitGate == nil || b.WaitGate.Kind != "resource" || b.WaitGate.Value != "dependency:"+s.qualificationIDs[0] || b.Submitted || a.Claim != nil {
				t.Fatalf("%s submission/dependency gate failed", s.kind)
			}
			if len(convertedSessions(t, s)) != 1 {
				t.Fatalf("%s dependent or verifier launched early", s.kind)
			}
			identities[snap.StoreID] = true
		}
		if len(identities) != 4 {
			t.Fatal("import reused source store identity")
		}
	})
	cfg.Commands = append(cfg.Commands, convertedCommand(t, stores[0], qualificationProject, "verifier"))
	t.Run("verification-routes-to-one-store-only", func(t *testing.T) {
		runConvertedMonitor(t, cfg)
		rows := qualificationRows(t, paths)
		assertQualificationStatus(t, stores[0], rows, "done", "done")
		for _, s := range stores[1:] {
			assertQualificationStatus(t, s, rows, "ready", "blocked")
			if len(convertedSessions(t, s)) != 1 {
				t.Fatal("verifier command affected another store")
			}
		}
		one, err := console.Snapshot([]string{stores[0].path})
		if err != nil {
			t.Fatal(err)
		}
		if len(one.Stores) != 1 || len(one.Tasks) != 100 {
			t.Fatal("single-store view leaked aggregate records")
		}
		for _, s := range stores {
			assertImportedRetained(t, s)
		}
	})
	for _, s := range stores[1:] {
		cfg.Commands = append(cfg.Commands, convertedCommand(t, s, qualificationProject, "verifier"))
	}
	t.Run("independent-verification-unlocks-completion-in-all-stores", func(t *testing.T) {
		runConvertedMonitor(t, cfg)
		rows := qualificationRows(t, paths)
		for _, s := range stores {
			assertQualificationStatus(t, s, rows, "done", "done")
			assertImportedRetained(t, s)
			var implementerChannel, verifierChannel string
			for _, command := range cfg.Commands {
				if command.Store != s.path || command.Project != qualificationProject {
					continue
				}
				switch command.Role {
				case "implementer":
					implementerChannel = command.Name
				case "verifier":
					verifierChannel = command.Name
				}
			}
			if implementerChannel == "" || verifierChannel == "" || implementerChannel == verifierChannel {
				t.Fatal("qualification requires distinct configured execution channels")
			}
			snap, err := s.store.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range s.qualificationIDs {
				task := snap.Tasks[id]
				if task.State != "done" || task.Verification != "passed" || len(task.Evidence) != 2 || task.Claim != nil || task.Review != "" || task.Environment != "" || task.PR != "" || task.Merge != "" {
					t.Fatalf("%s / %s did not finish configured default workflow: %+v", s.kind, id, task)
				}
				var verified, completed int64
				for _, event := range task.History {
					if event.Action == "task.verify" {
						if event.ExecutionKey != verifierChannel || event.ExecutionKey == implementerChannel {
							t.Fatalf("verification used %q instead of independent configured channel %q", event.ExecutionKey, verifierChannel)
						}
						verified = event.Revision
					}
					if event.Action == "task.complete" {
						completed = event.Revision
					}
				}
				if verified == 0 || completed <= verified {
					t.Fatal("completion preceded independent verification")
				}
			}
			sessions := convertedSessions(t, s)
			if len(sessions) != 4 {
				t.Fatalf("%s expected two implementations and two independent verifications; got %d", s.kind, len(sessions))
			}
			for _, session := range sessions {
				if session.StoreID != snap.StoreID || session.Directory != s.directory || session.ExitCode == nil || *session.ExitCode != 0 {
					t.Fatalf("worker failed or routed incorrectly: %+v", session)
				}
			}
		}
		view, err := console.Snapshot(paths)
		if err != nil {
			t.Fatal(err)
		}
		if len(view.Tasks) != 606 {
			t.Fatal("aggregate lost converted or newly authored records")
		}
	})
}
