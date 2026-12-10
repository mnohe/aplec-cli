package diagnostics

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func snapshot() core.Snapshot {
	return core.Snapshot{SchemaVersion: 1, ProductID: "ALPHA", StoreID: "retained-store", Queue: &core.TaskQueue{Tasks: []string{}}, Tasks: map[string]core.Task{}, Policy: core.Policy{Verification: core.Bool(true)}, AgentCLIs: []string{"codex", "claude"}}
}
func storeFixture(t *testing.T, path string, s core.Snapshot) core.Snapshot {
	t.Helper()
	store, err := core.OpenProduct(path, s.ProductID)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	initial, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Apply(core.Request{Action: "import", OperationID: "fixture-import", Snapshot: &s, ExpectedRevision: &initial.Revision, ExpectedCommit: initial.AuthorityCommit, Reason: "Synthetic diagnostic fixture source"}); err != nil {
		t.Fatal(err)
	}
	current, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return current
}
func claimFixture(t *testing.T, path, task, session string) {
	t.Helper()
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	observed, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if core.SpecificationStatus(observed, observed.Tasks[task]) != "planned" {
		if _, err = store.Apply(core.Request{OperationID: "planned:" + task, Action: "task.planned", TaskID: task}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = store.Apply(core.Request{OperationID: "queue:" + task, Action: "queue.add", TaskID: task}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Apply(core.Request{OperationID: "claim:" + task, Action: "task.claim", ExecutionKey: "one", TaskID: task, Role: "implementer", SessionID: session}); err != nil {
		t.Fatal(err)
	}
}
func fileFixture(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}
func tree(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	files := map[string][32]byte{}
	err := filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if e.IsDir() {
			files[relative+"/"] = [32]byte{}
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[relative] = sha256.Sum256(raw)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
func hasFinding(r Result, code string) bool {
	for _, f := range r.Findings {
		if f.Code == code {
			return true
		}
	}
	return false
}
func executable(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "never-run.exe")
	if err := os.WriteFile(p, []byte("This fixture is only inspected, never executed."), 0700); err != nil {
		t.Fatal(err)
	}
	return p
}
func configFixture(t *testing.T, path string) runner.Config {
	t.Helper()
	exe := executable(t)
	dir := t.TempDir()
	return runner.Config{Stores: []string{path}, Commands: []runner.Command{{Name: "implementation", Store: path, Project: "ALPHA", ExecutionKey: "one", Executable: exe, Directory: dir}, {Name: "verification", Store: path, Project: "ALPHA", ExecutionKey: "two", Role: "verifier", Executable: exe, Directory: dir}}}
}

func TestInspectionNeverCreatesMigratesOrChangesStoresRuntimeOrLocks(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "qualified # store")
	s := snapshot()
	s = storeFixture(t, path, s)
	c := configFixture(t, path)
	before := tree(t, root)
	for _, kind := range []string{"doctor", "report"} {
		r := Inspect(kind, Options{Stores: []string{path}, Config: &c})
		want := 0
		if kind == "report" {
			want = 1
		}
		if r.ExitCode != want || !hasFinding(r, "store_checked") {
			t.Fatalf("%s: %+v", kind, r)
		}
		if after := tree(t, root); !reflect.DeepEqual(before, after) {
			t.Fatalf("%s mutated inspected sources: before=%v after=%v", kind, before, after)
		}
	}
	missing := filepath.Join(root, "absent", "store")
	r := Inspect("doctor", Options{Stores: []string{missing}})
	if r.ExitCode != 2 || !hasFinding(r, "store_unreadable") {
		t.Fatalf("missing store appeared healthy: %+v", r)
	}
	if after := tree(t, root); !reflect.DeepEqual(before, after) {
		t.Fatal("missing inspection created source directories or files")
	}
}

func TestStorePathQualifiesDuplicateIdentitiesAcrossSharedAndProductStores(t *testing.T) {
	root := t.TempDir()
	shared := filepath.Join(root, "shared")
	product := filepath.Join(root, "product")
	s := snapshot()
	s = storeFixture(t, shared, s)
	if output, err := exec.Command("git", "clone", "--no-hardlinks", "--branch", "aplec", shared, product).CombinedOutput(); err != nil {
		t.Fatalf("clone fixture: %v %s", err, output)
	}
	c := configFixture(t, shared)
	r := Inspect("report", Options{Stores: []string{product, shared, shared}, Config: &c})
	if len(r.Stores) != 2 || !hasFinding(r, "duplicate_store_id") {
		t.Fatalf("stores collapsed by ID: %+v", r)
	}
	if len(r.Coverage) != 0 {
		t.Fatalf("empty stores fabricated task groupings: %+v", r.Coverage)
	}
	for _, coverage := range r.Coverage {
		if coverage.Observed != "unknown" {
			t.Fatalf("configuration fabricated active coverage: %+v", coverage)
		}
		if coverage.StorePath == product && len(coverage.ConfiguredCommands) != 0 {
			t.Fatal("duplicate StoreID inherited another path's commands")
		}
	}
	if r.ExitCode != 1 {
		t.Fatalf("missing/unproven coverage should exit 1, got %d", r.ExitCode)
	}
}

func TestMalformedForeignMissingAndUncertainSessionsAreVisibleAndReadOnly(t *testing.T) {
	for _, kind := range []string{"malformed", "foreign", "missing", "uncertain", "starting", "running unknown", "reused pid", "dead"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "store")
			s := snapshot()
			s.Tasks["ALPHA-1"] = core.Task{ID: "ALPHA-1", Project: "ALPHA", Title: "Task", State: "ready", Scope: "Inspect", Steps: []string{"Inspect"}, AcceptanceCriteria: []string{"Observed"}}
			s = storeFixture(t, path, s)
			claimFixture(t, path, "ALPHA-1", "sess")
			meta := runner.Session{SessionID: "sess", StoreID: s.StoreID, TaskID: "ALPHA-1", Project: "ALPHA", ExecutionKey: "one", Role: "implementer", Directory: root, Executable: executable(t), Status: "running", Attempt: 1}
			file := filepath.Join(path+".runtime", "sess.session.json")
			switch kind {
			case "foreign":
				meta.StoreID = "other"
			case "uncertain", "starting":
				meta.Status = kind
			case "running unknown":
				meta.PID = os.Getpid()
			case "reused pid":
				meta.PID = os.Getpid()
				meta.ProcessIdentity = "definitely-not-current"
			case "dead":
				meta.PID = 2147483647
				meta.ProcessIdentity = "old"
			}
			if kind != "missing" {
				fileFixture(t, file, meta)
			}
			if kind == "malformed" {
				if err := os.WriteFile(file, []byte("{invalid"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before := tree(t, root)
			r := Inspect("doctor", Options{Stores: []string{path}})
			switch kind {
			case "malformed":
				if !hasFinding(r, "session_malformed") {
					t.Fatal(r)
				}
			case "foreign":
				if !hasFinding(r, "session_foreign") {
					t.Fatal(r)
				}
			case "missing":
				if !hasFinding(r, "session_monitoring_unknown") || hasFinding(r, "session_missing") || r.ExitCode != 0 {
					t.Fatal(r)
				}
			case "uncertain", "starting":
				if !hasFinding(r, "session_uncertain") {
					t.Fatal(r)
				}
			case "running unknown":
				if len(r.Sessions) != 1 || r.Sessions[0].WorkerLiveness != "unknown" {
					t.Fatal(r)
				}
			case "reused pid", "dead":
				if runtime.GOOS == "windows" || runtime.GOOS == "linux" {
					if !hasFinding(r, "session_stale") || r.Sessions[0].WorkerLiveness != "dead" {
						t.Fatal(r)
					}
				}
			}
			if len(r.Sessions) > 0 && r.Sessions[0].MonitorLiveness != "unknown" {
				t.Fatal("PID alone established monitor identity")
			}
			if !reflect.DeepEqual(before, tree(t, root)) {
				t.Fatal("inspection changed runtime metadata or source store")
			}
		})
	}
}

func TestProfilesAreValidatedWithoutLaunchOrCredentialDisclosure(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "store")
	storeFixture(t, path, snapshot())
	c := configFixture(t, path)
	profile := filepath.Join(root, "worker.json")
	fileFixture(t, profile, map[string]any{"provider": "codex", "executable": c.Commands[0].Executable, "sandbox": "danger-full-access", "permission_mode": "bypassPermissions"})
	c.Commands[0].Args = []string{"worker", "--config", profile, "--context", "{context_path}"}
	c.Commands[0].Env = map[string]string{"API_TOKEN": "secret-credential-that-must-not-appear"}
	before := tree(t, root)
	r := Inspect("doctor", Options{Config: &c})
	if r.ExitCode != 2 || !hasFinding(r, "provider_profile") {
		t.Fatalf("unsafe profile appeared ready: %+v", r)
	}
	if runtime.GOOS != "windows" && !hasFinding(r, "monitored_provider_platform") {
		t.Fatal("unsupported monitored built-in platform was not reported")
	}
	var jsonOut, textOut bytes.Buffer
	if err := Render(&jsonOut, r, "json"); err != nil {
		t.Fatal(err)
	}
	if err := Render(&textOut, r, "text"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(jsonOut.String()+textOut.String(), "secret-credential") {
		t.Fatal("credential value leaked")
	}
	if !reflect.DeepEqual(before, tree(t, root)) {
		t.Fatal("profile preflight changed sources")
	}
	if err := os.WriteFile(profile, []byte(`{"provider":"codex","unexpected-secret-key":"secret-credential"}`), 0600); err != nil {
		t.Fatal(err)
	}
	r = Inspect("doctor", Options{Config: &c})
	if !hasFinding(r, "worker_profile") {
		t.Fatal("unknown profile fields accepted")
	}
}

func TestDispatchUsesCoreDependenciesRetriesIndependentActorsAndGates(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "store")
	store, err := core.OpenProduct(path, "ALPHA")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	serial := 0
	apply := func(request core.Request) core.Result {
		t.Helper()
		serial++
		request.OperationID = fmt.Sprintf("dispatch-fixture-%d", serial)
		result, err := store.Apply(request)
		if err != nil {
			t.Fatalf("%s: %v", request.Action, err)
		}
		return result
	}
	policy := func(enabled bool) {
		t.Helper()
		current, err := store.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		apply(core.Request{Action: "policy.set", ExpectedRevision: &current.Revision, ExpectedCommit: current.AuthorityCommit, Policy: &core.Policy{Verification: core.Bool(enabled)}})
	}
	policy(true)
	ready := core.Task{ID: "ALPHA-000001", Project: "ALPHA", Title: "Ready", SpecificationState: "planned", Scope: "Do work", Steps: []string{"Work"}, AcceptanceCriteria: []string{"Works"}}
	blocked := ready
	blocked.ID = "ALPHA-000002"
	blocked.Dependencies = []string{ready.ID}
	waiting := ready
	waiting.ID = "ALPHA-000003"
	verification := ready
	verification.ID = "ALPHA-000004"
	verification.Policy = &core.Policy{Review: core.Bool(true)}
	due := ready
	due.ID = "ALPHA-000005"
	for _, task := range []core.Task{ready, blocked, waiting, verification, due} {
		copy := task
		apply(core.Request{Action: "task.create", Task: &copy})
		apply(core.Request{Action: "queue.add", TaskID: task.ID})
	}
	now := time.Now().UTC()
	for _, timer := range []struct {
		task  core.Task
		retry time.Time
	}{{waiting, now.Add(24 * time.Hour)}, {due, now.Add(-24 * time.Hour)}} {
		claimed := apply(core.Request{Action: "task.claim", TaskID: timer.task.ID, ExecutionKey: "one", Role: "implementer", SessionID: "session-" + timer.task.ID})
		apply(core.Request{Action: "task.pause", TaskID: timer.task.ID, ExecutionKey: "one", ExpectedClaim: claimed.Task.Claim.OperationID, Reason: "Synthetic dispatch retry", RetryAt: timer.retry.Format(time.RFC3339Nano)})
		apply(core.Request{Action: "task.settle", TaskID: timer.task.ID, ExpectedClaim: claimed.Task.Claim.OperationID, Reason: "Synthetic fixture has no running process"})
	}
	// The configured verifier may use the same execution label: the distinct
	// role/claim supplies its attempt context, and labels grant no authority.
	claimed := apply(core.Request{Action: "task.claim", TaskID: verification.ID, ExecutionKey: "two", Role: "implementer", SessionID: "implementation-session"})
	apply(core.Request{Action: "task.submit", TaskID: verification.ID, ExecutionKey: "two", ExpectedClaim: claimed.Task.Claim.OperationID, Output: &core.OutputReference{Kind: "sha256", Value: strings.Repeat("a", 64)}, Evidence: []core.Evidence{{Summary: "Retained synthetic implementation"}}})
	apply(core.Request{Action: "task.settle", TaskID: verification.ID, ExpectedClaim: claimed.Task.Claim.OperationID, Reason: "Synthetic fixture has no running process"})
	state, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	c := configFixture(t, path)
	r := Inspect("report", Options{Config: &c})
	rows := map[string]Dispatch{}
	for _, d := range r.Dispatch {
		rows[d.TaskID+"/"+d.Role] = d
	}
	if !rows[ready.ID+"/implementer"].Eligible {
		t.Fatalf("ready task rejected: %+v", rows[ready.ID+"/implementer"])
	}
	if !reflect.DeepEqual(rows[blocked.ID+"/implementer"].Reasons, core.Eligibility(state, state.Tasks[blocked.ID])) {
		t.Fatal("dependency explanation diverged from core")
	}
	if !includes(rows[waiting.ID+"/implementer"].Reasons, "retry is not due") {
		t.Fatal("future retry ignored")
	}
	if d := rows[due.ID+"/implementer"]; !d.Eligible || d.Action != "task.claim" || d.WaitGate == nil || d.WaitGate.Kind != "resource" {
		t.Fatalf("due role retry rejected or silently resolved: %+v", d)
	}
	v := rows[verification.ID+"/verifier"]
	if !v.Eligible || v.Action != "task.claim" {
		t.Fatalf("execution label invented a verification barrier: %+v", v)
	}
	if !includes(v.ClosureGates, "review is pending") || !includes(v.ClosureGates, "verification is pending or failed") {
		t.Fatalf("closure gates missing: %+v", v)
	}
	// A later inspection rereads changed policy rather than caching eligibility.
	policy(false)
	r = Inspect("report", Options{Config: &c})
	for _, d := range r.Dispatch {
		if d.TaskID == verification.ID && d.Role == "verifier" && (d.Eligible || !includes(d.Reasons, "independent verification is unavailable or disabled")) {
			t.Fatalf("changed verification policy was cached: %+v", d)
		}
	}
	after, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if after.Tasks[due.ID].Claim != nil || after.Tasks[due.ID].WaitGate == nil || after.Tasks[waiting.ID].WaitGate == nil {
		t.Fatal("read-only dispatch inspection reserved work or resolved a gate")
	}
}

func TestTextSanitizesTerminalControls(t *testing.T) {
	r := Result{Kind: "doctor", Findings: []Finding{{Severity: "error", Code: "test", Source: "\x1b[31m", Message: "bad\r\nmessage\u202e"}}}
	var out bytes.Buffer
	if err := Render(&out, r, "text"); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(out.String(), "\x1b\r\u202e") || strings.Contains(out.String(), "bad\r\nmessage") {
		t.Fatal("terminal control injection")
	}
}

func TestNativeRuntimeFailuresAndReceiptsStayQualifiedAndReadOnly(t *testing.T) {
	for _, kind := range []string{"healthy receipt", "foreign binding", "malformed invocation", "missing invocation", "foreign request", "foreign receipt", "historical failure", "unconfirmed native"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "store")
			s := snapshot()
			s.Tasks["ALPHA-1"] = core.Task{ID: "ALPHA-1", Project: "ALPHA", Title: "Submitted", State: "ready", Scope: "Submit work", Steps: []string{"Work"}, AcceptanceCriteria: []string{"Submitted"}}
			s = storeFixture(t, path, s)
			claimFixture(t, path, "ALPHA-1", "sess")
			writer, err := core.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := writer.Apply(core.Request{OperationID: "worker:inv", Action: "task.submit", ExecutionKey: "one", TaskID: "ALPHA-1", ExpectedClaim: "claim:ALPHA-1", Evidence: []core.Evidence{{Summary: "Submitted evidence"}}})
			if err != nil {
				writer.Close()
				t.Fatal(err)
			}
			s, err = writer.Snapshot()
			writer.Close()
			if err != nil {
				t.Fatal(err)
			}
			session := runner.Session{SessionID: "sess", StoreID: s.StoreID, TaskID: "ALPHA-1", Project: "ALPHA", ExecutionKey: "one", Role: "implementer", Directory: root, Executable: executable(t), Status: "exited", Attempt: 1, ClaimRevision: 1, Args: []string{"worker"}}
			fileFixture(t, filepath.Join(path+".runtime", "sess.session.json"), session)
			native := nativeRecord{Version: 1, Provider: "codex", ConfigDigest: strings.Repeat("a", 64), StoreID: s.StoreID, TaskID: "ALPHA-1", ExecutionKey: "one", Role: "implementer", SessionID: "sess", Directory: root, NativeSessionID: "native", NativeObserved: true, Invocation: "inv"}
			inv := invocationRecord{ID: "inv", ClaimRevision: 1, ContentDigest: strings.Repeat("b", 64), NativeSessionID: "native", Status: "applied", Receipt: &receipt}
			switch kind {
			case "foreign binding":
				native.StoreID = "foreign"
			case "foreign request":
				revision := int64(1)
				inv.Requests = []core.Request{{OperationID: "worker:inv", ExecutionKey: "foreign", TaskID: "ALPHA-1", ExpectedRevision: &revision}}
			case "foreign receipt":
				inv.Receipt.StoreID = "foreign"
			case "historical failure":
				inv.Status = "error"
				inv.Receipt = nil
				inv.Error = "secret-private-provider-text"
			case "unconfirmed native":
				native.NativeObserved = false
			}
			dir := filepath.Join(path+".runtime", "sess.agent")
			fileFixture(t, filepath.Join(dir, "native.json"), native)
			if kind != "missing invocation" {
				fileFixture(t, filepath.Join(dir, "inv.json"), inv)
			}
			if kind == "malformed invocation" {
				if err := os.WriteFile(filepath.Join(dir, "inv.json"), []byte("not JSON"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before := tree(t, root)
			r := Inspect("doctor", Options{Stores: []string{path}})
			want := map[string]string{"healthy receipt": "invocation_receipt_observed", "foreign binding": "native_foreign", "malformed invocation": "invocation_malformed", "missing invocation": "invocation_missing", "foreign request": "invocation_request_binding", "foreign receipt": "invocation_receipt_binding", "historical failure": "invocation_failed", "unconfirmed native": "native_unconfirmed"}[kind]
			if !hasFinding(r, want) {
				t.Fatalf("%s missing: %+v", want, r)
			}
			if !reflect.DeepEqual(before, tree(t, root)) {
				t.Fatal("native inspection mutated retained source")
			}
			var out bytes.Buffer
			if err := Render(&out, r, "json"); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "secret-private-provider-text") {
				t.Fatal("raw provider failure leaked")
			}
		})
	}
}

func TestReadOnlyInspectionSeesPublishedAuthorityWithoutCreatingRuntime(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "live")
	writer, err := core.OpenProduct(path, "INSPECT")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	before := tree(t, root)
	r := Inspect("doctor", Options{Stores: []string{path}})
	if r.ExitCode != 0 || len(r.Stores) != 1 || r.Stores[0].Revision != 0 {
		t.Fatalf("published state missed: %+v", r)
	}
	after := tree(t, root)
	if len(before) != len(after) {
		t.Fatal("inspection created files or runtime ownership")
	}
	for path, sum := range after {
		prior, exists := before[path]
		if !exists {
			t.Fatalf("inspection created %s", path)
		}
		if prior != sum {
			t.Fatalf("inspection changed %s", path)
		}
	}
	current, err := writer.Snapshot()
	if err != nil || current.Revision != 0 {
		t.Fatalf("semantic state changed: %+v %v", current, err)
	}
}

func TestConfigurationFailureDoesNotReadDefaultStoreAndIsStructured(t *testing.T) {
	r := ConfigurationFailure("doctor", "missing.json")
	if r.ExitCode != 2 || len(r.Stores) != 0 || !hasFinding(r, "configuration_unreadable") {
		t.Fatal(r)
	}
	var out bytes.Buffer
	if err := Render(&out, r, "json"); err != nil {
		t.Fatal(err)
	}
	var saved Result
	if err := json.Unmarshal(out.Bytes(), &saved); err != nil || saved.ExitCode != 2 {
		t.Fatal("missing structured failure", err)
	}
}

func TestEmptyConfiguredStoresRequiresExplicitOverride(t *testing.T) {
	unselected := Inspect("doctor", Options{})
	if unselected.ExitCode != 2 || !hasFinding(unselected, "stores_missing") || len(unselected.Stores) != 0 {
		t.Fatalf("implicit datastore selection survived: %+v", unselected)
	}
	root := t.TempDir()
	path := filepath.Join(root, "store")
	storeFixture(t, path, snapshot())
	config := configFixture(t, path)
	config.Stores = nil
	r := Inspect("doctor", Options{Config: &config})
	if r.ExitCode != 2 || !hasFinding(r, "stores_missing") || len(r.Stores) != 0 {
		t.Fatalf("empty configured stores fell back to a different authority: %+v", r)
	}
	r = Inspect("doctor", Options{Config: &config, Stores: []string{path}})
	if r.ExitCode != 0 || hasFinding(r, "stores_missing") || len(r.Stores) != 1 {
		t.Fatalf("explicit store did not override empty configured stores: %+v", r)
	}
}

func TestFormerFileStoresRemainUntouchedAndUnhealthy(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "historical.db")
	if err := os.WriteFile(path, []byte("SQLite format 3\x00preserved historical bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	before := tree(t, root)
	r := Inspect("doctor", Options{Stores: []string{path}})
	if r.ExitCode != 2 || !hasFinding(r, "store_unreadable") {
		t.Fatalf("file store accepted: %+v", r)
	}
	if !reflect.DeepEqual(before, tree(t, root)) {
		t.Fatal("rejected historical file was modified")
	}
}

func TestYAMLAndJSONConfigurationProduceEqualTypedProfiles(t *testing.T) {
	root := t.TempDir()
	yamlPath := filepath.Join(root, "profile.yaml")
	jsonPath := filepath.Join(root, "profile.json")
	profile := struct {
		Provider       string   `json:"provider"`
		TimeoutSeconds float64  `json:"timeout_seconds"`
		AllowedTools   []string `json:"allowed_tools"`
	}{"codex", 900, []string{"Read", "Bash(go test *)"}}
	encoded, err := core.EncodeYAML(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(yamlPath, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	fileFixture(t, jsonPath, profile)
	var fromYAML, fromJSON struct {
		Provider       string   `json:"provider"`
		TimeoutSeconds float64  `json:"timeout_seconds"`
		AllowedTools   []string `json:"allowed_tools"`
	}
	if err = ReadConfig(yamlPath, &fromYAML); err != nil {
		t.Fatal(err)
	}
	if err = ReadConfig(jsonPath, &fromJSON); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fromYAML, fromJSON) {
		t.Fatalf("profile changed across input representations: %+v %+v", fromYAML, fromJSON)
	}
	for _, invalid := range []string{"provider: codex\nprovider: claude\n", "provider: codex\nprivate_token: secret-value\n", "provider: &secret codex\n", "provider: codex\n---\nprovider: claude\n"} {
		if err = os.WriteFile(yamlPath, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if err = ReadConfig(yamlPath, &fromYAML); err == nil || strings.Contains(err.Error(), "secret-value") {
			t.Fatalf("invalid YAML accepted or disclosed credentials: %v", err)
		}
	}
}

func TestDoctorInspectsFixedAuthorityAndRejectsMissingRefWithoutWrites(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "store")
	storeFixture(t, path, snapshot())
	r := Inspect("doctor", Options{Stores: []string{path}})
	if r.ExitCode != 0 || len(r.Stores) != 1 || r.Stores[0].AuthorityRef != core.AuthorityRef || r.Stores[0].Commit == "" {
		t.Fatalf("authority provenance absent: %+v", r)
	}
	if output, err := exec.Command("git", "-C", path, "update-ref", "-d", core.AuthorityRef).CombinedOutput(); err != nil {
		t.Fatalf("remove disposable authority ref: %v %s", err, output)
	}
	before := tree(t, root)
	r = Inspect("doctor", Options{Stores: []string{path}})
	if r.ExitCode != 2 || !hasFinding(r, "store_invalid") {
		t.Fatalf("missing authority ref was accepted: %+v", r)
	}
	if !reflect.DeepEqual(before, tree(t, root)) {
		t.Fatal("doctor repaired or modified missing authority ref")
	}
}

func TestUncommittedProjectionCannotSupplyDiagnosticAuthority(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "store")
	storeFixture(t, path, snapshot())
	committed, err := core.ReadAuthority(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(path, "store.yaml"), []byte("not the committed declaration\n"), 0600); err != nil {
		t.Fatal(err)
	}
	before := tree(t, root)
	r := Inspect("doctor", Options{Stores: []string{path}})
	if r.ExitCode != 0 || !hasFinding(r, "checkout_projection") || len(r.Stores) != 1 || r.Stores[0].Commit != committed.Commit || r.Stores[0].StoreID != committed.Snapshot.StoreID {
		t.Fatalf("local projection replaced committed authority: %+v", r)
	}
	if !reflect.DeepEqual(before, tree(t, root)) {
		t.Fatal("doctor changed or repaired local projection")
	}
}

func TestManualClaimWithoutRunnerEvidenceIsHealthyEvenWithConfiguration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "store")
	state := snapshot()
	state.Tasks["ALPHA-1"] = core.Task{ID: "ALPHA-1", Project: "ALPHA", Title: "Manual", State: "ready", Scope: "Manual execution", Steps: []string{"Work"}, AcceptanceCriteria: []string{"Checked"}}
	state = storeFixture(t, path, state)
	claimFixture(t, path, "ALPHA-1", "manual-session")
	config := configFixture(t, path)
	for _, cfg := range []*runner.Config{nil, &config} {
		before := tree(t, root)
		result := Inspect("doctor", Options{Stores: []string{path}, Config: cfg})
		if result.ExitCode != 0 || hasFinding(result, "session_missing") || !hasFinding(result, "session_monitoring_unknown") {
			t.Fatalf("valid manual claim was classified as broken monitoring: %+v", result)
		}
		if len(result.Sessions) != 1 || result.Sessions[0].WorkerLiveness != "unknown" || result.Sessions[0].Status != "unobserved" {
			t.Fatalf("manual ownership was fabricated: %+v", result.Sessions)
		}
		if !reflect.DeepEqual(before, tree(t, root)) {
			t.Fatal("manual-session inspection created runtime metadata")
		}
	}
	// Matching retained worker context plus an applicable command establishes a
	// configured monitored continuation; configuration by itself did not.
	fileFixture(t, filepath.Join(path+".runtime", "manual-session.context.json"), runner.WorkerContext{Store: path, StoreID: state.StoreID, Task: core.Task{ID: "ALPHA-1", Project: "ALPHA"}, ExecutionKey: "one", SessionID: "manual-session", Role: "implementer", Directory: config.Commands[0].Directory})
	result := Inspect("doctor", Options{Stores: []string{path}, Config: &config})
	if result.ExitCode != 2 || !hasFinding(result, "session_missing") {
		t.Fatalf("broken configured monitored continuation was hidden: %+v", result)
	}
}

func TestRetiredMigrationRuntimeIsHistoricalAndInert(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "store")
	state := snapshot()

	state.Tasks["ALPHA-1"] = core.Task{ID: "ALPHA-1", Project: "ALPHA", Title: "Retire", State: "ready", Scope: "Original work", Steps: []string{"Work"}, AcceptanceCriteria: []string{"Checked"}}
	state = storeFixture(t, path, state)
	claimFixture(t, path, "ALPHA-1", "session")
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err = store.Apply(core.Request{OperationID: "pause:retirement", Action: "task.pause", ExecutionKey: "one", TaskID: "ALPHA-1", ExpectedClaim: "claim:ALPHA-1", Reason: "Explicit retirement"}); err != nil {
		t.Fatal(err)
	}
	session := runner.Session{StoreID: state.StoreID, TaskID: "ALPHA-1", Project: "ALPHA", ExecutionKey: "one", Role: "implementer", SessionID: "session", Directory: root, Executable: executable(t), Status: "exited", Attempt: 1, ClaimRevision: 1, Args: []string{"worker"}}
	fileFixture(t, filepath.Join(path+".runtime", "session.session.json"), session)
	for _, sid := range []string{"session", "older-native-only"} {
		fileFixture(t, filepath.Join(path+".runtime", sid+".agent", "native.json"), nativeRecord{Version: 1, Provider: "codex", ConfigDigest: strings.Repeat("a", 64), StoreID: state.StoreID, TaskID: "ALPHA-1", ExecutionKey: "one", Role: "implementer", SessionID: sid, Directory: root})
	}
	observed, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Apply(core.Request{OperationID: "migration:unsettled", Action: "ids.migrate", ExpectedRevision: &observed.Revision, ExpectedCommit: observed.AuthorityCommit, Reason: "Reviewed identity migration", IDMigration: &core.IDMigrationPlan{Tasks: map[string]string{"ALPHA-1": "ALPHA-100001"}, RetireContinuations: true}}); err == nil {
		t.Fatal("exited runtime metadata silently settled original custody")
	}
	if current, err := store.Snapshot(); err != nil || current.AuthorityCommit != observed.AuthorityCommit || current.Tasks["ALPHA-1"].Claim == nil {
		t.Fatal("refused unsettled migration mutated authority or ownership", err)
	}
	if _, err = store.Apply(core.Request{OperationID: "settle:retirement", Action: "task.settle", TaskID: "ALPHA-1", ExpectedClaim: "claim:ALPHA-1", Reason: "Synthetic session is exited and has no running process"}); err != nil {
		t.Fatal(err)
	}
	observed, err = store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Apply(core.Request{OperationID: "migration:retirement", Action: "ids.migrate", ExecutionKey: "owner", ExpectedRevision: &observed.Revision, ExpectedCommit: observed.AuthorityCommit, Reason: "Reviewed identity migration", IDMigration: &core.IDMigrationPlan{Tasks: map[string]string{"ALPHA-1": "ALPHA-100001"}, RetireContinuations: true}})
	if err != nil {
		t.Fatal(err)
	}
	before := tree(t, root)
	result := Inspect("doctor", Options{Stores: []string{path}})
	if result.ExitCode != 0 || !hasFinding(result, "session_retired") || !hasFinding(result, "native_retired") || hasFinding(result, "session_foreign") || hasFinding(result, "native_foreign") {
		t.Fatalf("retired evidence was treated as current foreign ownership: %+v", result)
	}
	if len(result.Sessions) != 1 || !result.Sessions[0].Historical || result.Sessions[0].ClaimMatches {
		t.Fatalf("retired session became current: %+v", result.Sessions)
	}
	nativeRetired := 0
	for _, finding := range result.Findings {
		if finding.Code == "native_retired" {
			nativeRetired++
		}
	}
	if nativeRetired != 2 {
		t.Fatal("runtime-only retired native evidence was lost")
	}
	if !reflect.DeepEqual(before, tree(t, root)) {
		t.Fatal("retired evidence was rewritten or resumed")
	}
	// An old task ID alone is not a retirement grant for unrelated metadata.
	session.SessionID = "unretired"
	fileFixture(t, filepath.Join(path+".runtime", "unretired.session.json"), session)
	result = Inspect("doctor", Options{Stores: []string{path}})
	if result.ExitCode != 2 || !hasFinding(result, "session_foreign") {
		t.Fatal("unretired foreign runtime evidence was accepted")
	}
}

func TestRetirementRequiresAuditedTaskAndSessionAcrossAllRegistries(t *testing.T) {
	for _, audit := range []core.IDMigration{
		{RetiredSessions: map[string]map[string]string{"OLD-1": {"actor": "retired"}}},
		{RetiredLastSessions: map[string]string{"OLD-1": "retired"}},
		{RetiredRuntimeSessions: map[string][]string{"OLD-1": {"retired"}}},
	} {
		state := core.Snapshot{IDMigrations: []core.IDMigration{audit}}
		if !retiredBinding(state, "OLD-1", "actor", "retired") {
			t.Fatal("explicit retirement registry was ignored")
		}
		if retiredBinding(state, "OTHER-1", "actor", "retired") || retiredBinding(state, "OLD-1", "actor", "unretired") {
			t.Fatal("retirement was inferred from an unrelated identity")
		}
	}
}

func TestTaskContentProblemsBlockDiagnosticClosureWithoutDiscardingHistoricalFlags(t *testing.T) {
	state := snapshot()
	task := core.Task{ID: "ALPHA-1", Project: "ALPHA", Title: "Edited after verification", State: "waiting", Submitted: true, Verification: "passed", Review: "passed", Environment: "passed", PR: "passed", Merge: "passed"}
	problem := "content changed after submission; resubmit and reverify"
	state.Tasks[task.ID] = task
	state.TaskProblems = map[string][]string{task.ID: {problem}}
	st := inspected{path: filepath.Join(t.TempDir(), "explicit-store"), snap: state}
	result := Result{Kind: "doctor", Findings: []Finding{}, Dispatch: []Dispatch{}}
	inspectTaskProblems(&result, st)
	config := runner.Config{Commands: []runner.Command{{Name: "implementation", Store: st.path, Project: task.Project, ExecutionKey: "one", Role: "implementer"}, {Name: "verification", Store: st.path, Project: task.Project, ExecutionKey: "two", Role: "verifier"}}}
	inspectDispatch(&result, st, &config, time.Now())
	if result.ExitCode != 2 || !hasFinding(result, "task_content_changed") || hasFinding(result, "store_invalid") {
		t.Fatalf("freshness problem was hidden or made the store unreadable: %+v", result)
	}
	if len(result.Dispatch) != 2 {
		t.Fatal("missing role explanations")
	}
	for _, row := range result.Dispatch {
		if row.Eligible || !includes(row.Reasons, problem) || !includes(row.ClosureGates, problem) {
			t.Fatalf("historical flags allowed forward progress: %+v", row)
		}
		for _, gate := range row.ClosureGates {
			if strings.Contains(gate, "recorded closure gates satisfied") {
				t.Fatal("stale content was described as closure-ready")
			}
		}
	}
	if state.Tasks[task.ID].Verification != "passed" || state.Tasks[task.ID].Review != "passed" || state.TaskProblems[task.ID][0] != problem {
		t.Fatal("diagnostics rewrote historical outcomes or core metadata")
	}
}
