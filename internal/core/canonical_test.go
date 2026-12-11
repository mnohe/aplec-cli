package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func authorityFiles(t *testing.T, path string) (Authority, map[string]canonicalFile, []receipt) {
	t.Helper()
	a, f, r, err := loadAuthority(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return a, f, r
}
func publishTestFiles(t *testing.T, path string, change func(map[string]canonicalFile)) string {
	t.Helper()
	a, files, _ := authorityFiles(t, path)
	change(files)
	commit, err := publishTree(path, a.Commit, files, "docs(store): test human edit", "human test editor")
	if err != nil {
		t.Fatal(err)
	}
	if warning := materialize(path, a.Commit, commit); warning != "" {
		t.Fatal(warning)
	}
	return commit
}
func receiptBytes(t *testing.T, path, id string) []byte {
	t.Helper()
	_, _, receipts := authorityFiles(t, path)
	for _, r := range receipts {
		if r.ID == id {
			return r.Result
		}
	}
	t.Fatalf("receipt not found %s", id)
	return nil
}

func TestCanonicalHandleRejectsReplacementStoreIdentity(t *testing.T) {
	store, path := newStore(t)
	newTask(t, store, "PROJ-000001")
	other, replacement := newStore(t)
	newTask(t, other, "PROJ-000001")
	before := snap(t, other)
	if err := os.Rename(path, path+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Snapshot(); err == nil || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("bound snapshot accepted replacement: %v", err)
	}
	if _, err := store.Apply(Request{OperationID: "replacement-note", Action: "task.note", ExecutionKey: "human", TaskID: "PROJ-000001", Reason: "Must not reach other store"}); err == nil || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("bound Apply accepted replacement: %v", err)
	}
	if err := store.Backup(filepath.Join(t.TempDir(), "wrong.json")); err == nil {
		t.Fatal("bound backup accepted replacement")
	}
	if _, _, err := store.Replay(Request{OperationID: "unknown-replay", Action: "task.note", ExecutionKey: "human", TaskID: "PROJ-000001", Reason: "wrong store"}); err == nil || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("bound replay accepted replacement: %v", err)
	}
	after, err := ReadSnapshot(path)
	if err != nil || after.StoreID != before.StoreID || after.Revision != before.Revision || after.AuthorityCommit != before.AuthorityCommit {
		t.Fatalf("replacement authority changed: %v", err)
	}
}

func TestCanonicalHumanEditInvalidatesSubmissionDecisions(t *testing.T) {
	store, path := newStore(t)
	newTask(t, store, "PROJ-000001")
	apply(t, store, Request{Action: "policy.set", ExpectedRevision: revision(t, store), Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"first", "second"}})
	ready(t, store, "PROJ-000001")
	claim(t, store, "PROJ-000001", "worker", "implementer")
	submit(t, store, "PROJ-000001")
	claim(t, store, "PROJ-000001", "checker", "verifier")
	apply(t, store, Request{Action: "task.verify", TaskID: "PROJ-000001", ExecutionKey: "checker", Outcome: "passed", Evidence: []Evidence{{Summary: "Independent checks pass"}}})
	settleFixture(t, store, "PROJ-000001")
	publishTestFiles(t, path, func(files map[string]canonicalFile) {
		name := taskRecordPath(snap(t, store).Tasks["PROJ-000001"])
		file := files[name]
		file.Data = bytes.Replace(file.Data, []byte("Deliver a checked result"), []byte("New human-authored outcome"), 1)
		files[name] = file
	})
	observed := snap(t, store)
	if observed.Tasks["PROJ-000001"].Scope != "New human-authored outcome" || observed.Tasks["PROJ-000001"].Verification != "passed" {
		t.Fatal("read must retain human prose and historical verdict")
	}
	if !strings.Contains(strings.Join(observed.TaskProblems["PROJ-000001"], "; "), "content changed after submission") {
		t.Fatal("same-commit observation did not expose stale content diagnosis")
	}
	for _, req := range []Request{
		{Action: "task.complete", ExecutionKey: "worker"},
		{Action: "task.claim", ExecutionKey: "checker", Role: "verifier", SessionID: "new-verification"},
		{Action: "task.verification.skip", ExecutionKey: "human", Reason: "Attempt stale bypass"},
		{Action: "task.review", ExecutionKey: "human", Outcome: "passed", Reason: "Attempt stale review"},
		{Action: "task.environment", ExecutionKey: "human", Reason: "Attempt stale environment"},
		{Action: "task.pr", ExecutionKey: "human", Reason: "Attempt stale PR"},
		{Action: "task.merge", ExecutionKey: "human", Reason: "Attempt stale merge"},
	} {
		req.TaskID, req.OperationID = "PROJ-000001", newID()
		if _, err := store.Apply(req); err == nil || !strings.Contains(err.Error(), "content changed after submission") {
			t.Fatalf("%s accepted stale submission: %v", req.Action, err)
		}
	}
	if current := snap(t, store); current.AuthorityCommit != observed.AuthorityCommit {
		t.Fatal("failed decisions published history or receipts")
	}
	apply(t, store, Request{Action: "task.note", TaskID: "PROJ-000001", Reason: "Human edit needs renewed checks"})
	task := snap(t, store).Tasks["PROJ-000001"]
	updated := apply(t, store, Request{Action: "task.update", Task: &task, ExpectedRevision: revision(t, store)})
	if updated.Task.State != "ready" || updated.Task.Submitted {
		t.Fatal("corrective update did not return the task for implementation")
	}
	claim(t, store, task.ID, "worker", "implementer")
	submit(t, store, task.ID)
	claim(t, store, task.ID, "checker", "verifier")
	apply(t, store, Request{Action: "task.verify", TaskID: task.ID, ExecutionKey: "checker", Outcome: "passed", Evidence: []Evidence{{Summary: "New content independently checked"}}})
	settleFixture(t, store, task.ID)
	apply(t, store, Request{Action: "task.complete", TaskID: task.ID, ExecutionKey: "worker"})
	if snap(t, store).Tasks[task.ID].State != "done" {
		t.Fatal("corrective update and resubmission did not restore forward progress")
	}
	if len(snap(t, store).TaskProblems) != 0 {
		t.Fatal("renewed verdict retained a stale content diagnosis")
	}
}

func TestCanonicalClearedNarrativeDoesNotRetainStaleOwnedText(t *testing.T) {
	task := Task{ID: "PROJ-000001", Project: "PROJ", Title: "Plan", Scope: "Old scope", Steps: []string{"Old step"}, AcceptanceCriteria: []string{"Old criterion"}}
	first, err := renderDocument(task, "task", task.ID, task.Title, nil)
	if err != nil {
		t.Fatal(err)
	}
	first = append(first, []byte("\n== Human notes\n\nKeep these notes.\n")...)
	task.Scope, task.Steps, task.AcceptanceCriteria = "", nil, nil
	cleared, err := renderDocument(task, "task", task.ID, task.Title, first)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(cleared, []byte("Old scope")) || bytes.Contains(cleared, []byte("Old step")) || bytes.Contains(cleared, []byte("Old criterion")) || !bytes.Contains(cleared, []byte("Keep these notes.")) {
		t.Fatal("clearing authored fields retained stale prose or discarded human notes")
	}
}

func TestCanonicalReservedTaskRecordsRequireTaskHistory(t *testing.T) {
	for _, kind := range []string{"task"} {
		t.Run(kind, func(t *testing.T) {
			snapshot := fresh()
			snapshot.ProductID = "PROJ"
			files, err := renderFiles(snapshot, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			task := Task{ID: "PROJ-000001", Title: "Resource shaped like a task", Scope: "Human planning material"}
			name := taskRecordPath(task)
			raw, err := renderDocument(task, kind, task.ID, task.Title, nil)
			snapshot.Tasks[task.ID] = task
			if err != nil {
				t.Fatal(err)
			}
			files[name] = canonicalFile{"100644", raw}
			if _, err := renderFiles(snapshot, nil, files); err == nil || !strings.Contains(err.Error(), "missing task history") {
				t.Fatalf("task without its managed history was silently adopted: %v", err)
			}
			if !bytes.Equal(files[name].Data, raw) {
				t.Fatal("failed rendering mutated opaque resource")
			}
		})
	}
}

func TestCanonicalGitOutputBoundEnforcedDuringSubprocessRead(t *testing.T) {
	root := t.TempDir()
	if _, err := gitRun(context.Background(), root, gitOptions{Input: []byte("blob data"), Limit: 8}, "hash-object", "--stdin"); err == nil || !strings.Contains(err.Error(), "output size bound") {
		t.Fatalf("oversized subprocess stdout accepted: %v", err)
	}
	if result, err := gitRun(context.Background(), root, gitOptions{Input: []byte("blob data")}, "hash-object", "--stdin"); err != nil || len(bytes.TrimSpace(result)) != 40 {
		t.Fatalf("ordinary bounded subprocess failed: %q %v", result, err)
	}
}

func TestCanonicalReplayOnlyRecoversExactReceiptWithoutPublishing(t *testing.T) {
	store, path := newStore(t)
	newTask(t, store, "PROJ-000001")
	ready(t, store, "PROJ-000001")
	claim(t, store, "PROJ-000001", "worker", "implementer")
	legacy := Request{OperationID: "exact-submit", Action: "task.submit", ExecutionKey: "worker", TaskID: "PROJ-000001", ExpectedClaim: snap(t, store).Tasks["PROJ-000001"].Claim.OperationID, ExpectedRevision: revision(t, store), Evidence: []Evidence{{Summary: "Original provider evidence"}}}
	first, err := store.Apply(legacy)
	if err != nil {
		t.Fatal(err)
	}
	apply(t, store, Request{Action: "task.note", TaskID: "PROJ-000001", Reason: "Later observation"})
	fileBytes := func() map[string][]byte {
		files := map[string][]byte{}
		err := filepath.WalkDir(path, func(name string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !entry.IsDir() {
				data, err := os.ReadFile(name)
				if err != nil {
					return err
				}
				files[name] = data
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	before := fileBytes()
	again, found, err := store.Replay(legacy)
	if err != nil || !found || !sameSemantic(first, again) {
		t.Fatalf("legacy replay changed outcome: %+v %v %v", again, found, err)
	}
	missing := Request{OperationID: "unbound-never-committed", Action: "task.note", ExecutionKey: "human", TaskID: "PROJ-000001", Reason: "Must never publish on replay miss"}
	if _, found, err := store.Replay(missing); err != nil || found {
		t.Fatalf("replay miss evaluated a new operation: %v %v", found, err)
	}
	conflict := legacy
	conflict.Reason = "Changed wire input"
	if _, found, err := store.Replay(conflict); !found || !errors.Is(err, ErrConflict) {
		t.Fatalf("replay mismatch did not retain conflict semantics: %v %v", found, err)
	}
	if !sameSemantic(before, fileBytes()) {
		t.Fatal("receipt-only reads changed canonical or Git files")
	}
}
func TestCanonicalHumanBodyEditDuringApplyIsNotLost(t *testing.T) {
	store, path := newStore(t)
	newTask(t, store, "PROJ-000001")
	before := snap(t, store)
	var once sync.Once
	store.beforePublish = func() {
		once.Do(func() {
			publishTestFiles(t, path, func(files map[string]canonicalFile) {
				name := taskRecordPath(before.Tasks["PROJ-000001"])
				file := files[name]
				file.Data = bytes.Replace(file.Data, []byte("Deliver a checked result"), []byte("Human amended outcome"), 1)
				file.Data = append(file.Data, []byte("\n== Research notes\n\nPreserve this extra human section.\n")...)
				files[name] = file
			})
		})
	}
	result := apply(t, store, Request{OperationID: "raced-note", Action: "task.note", TaskID: "PROJ-000001", Reason: "Concurrent note"})
	if result.Revision != before.Revision+1 {
		t.Fatal("race published duplicate transitions")
	}
	after := snap(t, store)
	if after.Tasks["PROJ-000001"].Scope != "Human amended outcome" {
		t.Fatal("CAS retry lost human body edit")
	}
	_, files, receipts := authorityFiles(t, path)
	if !bytes.Contains(files[taskRecordPath(after.Tasks["PROJ-000001"])].Data, []byte("Preserve this extra human section.")) {
		t.Fatal("unknown prose was lost")
	}
	count := 0
	for _, r := range receipts {
		if r.ID == "raced-note" {
			count++
		}
	}
	if count != 1 {
		t.Fatal("failed candidate leaked a receipt")
	}
}
func TestCanonicalMaterializationPreservesConcurrentDirtyText(t *testing.T) {
	store, path := newStore(t)
	newTask(t, store, "PROJ-000001")
	name := taskRecordPath(snap(t, store).Tasks["PROJ-000001"])
	target := filepath.Join(path, filepath.FromSlash(name))
	var edited []byte
	store.beforeMaterialize = func() {
		raw, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		edited = append(raw, []byte("\nUncommitted human edit.\n")...)
		if err = os.WriteFile(target, edited, 0600); err != nil {
			t.Fatal(err)
		}
	}
	result := apply(t, store, Request{Action: "task.note", TaskID: "PROJ-000001", Reason: "Published independently"})
	if result.OperationID == "" {
		t.Fatal("publication receipt missing")
	}
	actual, _ := os.ReadFile(target)
	if !bytes.Equal(actual, edited) {
		t.Fatal("checkout synchronization overwrote local edit")
	}
	if len(snap(t, store).Tasks["PROJ-000001"].History) < 2 {
		t.Fatal("successful authority publication was hidden")
	}
}
func TestCanonicalDesignatedRefAndUnmanagedResources(t *testing.T) {
	store, path := newStore(t)
	newTask(t, store, "PROJ-000001")
	before := snap(t, store)
	name := taskRecordPath(before.Tasks["PROJ-000001"])
	publishTestFiles(t, path, func(files map[string]canonicalFile) {
		files["research/opaque.bin"] = canonicalFile{"100755", []byte{0, 1, 2, 255}}
		files["projects/notes.adoc"] = canonicalFile{"100644", []byte("= Unmanaged project direction\n")}
	})
	raw, _ := os.ReadFile(filepath.Join(path, filepath.FromSlash(name)))
	if err := os.WriteFile(filepath.Join(path, filepath.FromSlash(name)), bytes.Replace(raw, []byte("Deliver a checked result"), []byte("Uncommitted"), 1), 0600); err != nil {
		t.Fatal(err)
	}
	observed, err := ReadAuthority(path)
	if err != nil {
		t.Fatal(err)
	}
	if observed.Snapshot.Tasks["PROJ-000001"].Scope != "Deliver a checked result" || observed.CheckoutWarning == "" {
		t.Fatal("checkout became alternate authority")
	}
	nested := filepath.Join(path, "research")
	if _, err := ReadSnapshot(nested); err == nil {
		t.Fatal("ambient parent repository accepted as store")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadAuthorityContext(ctx, path); err == nil {
		t.Fatal("canceled read launched Git")
	}
}
func TestReadCommittedAuthorityFromSeparateDirectory(t *testing.T) {
	store, path := newStore(t)
	newTask(t, store, "PROJ-000001")
	_, other := newStore(t)
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	baseline, err := ReadAuthority(path)
	if err != nil {
		t.Fatal(err)
	}
	record := taskRecordPath(baseline.Snapshot.Tasks["PROJ-000001"])
	if err := os.WriteFile(filepath.Join(path, filepath.FromSlash(record)), []byte("uncommitted change"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadCommittedAuthorityFrom(context.Background(), path, other)
	if err != nil || got.Commit != baseline.Commit || got.CheckoutWarning != "" || !reflect.DeepEqual(got.Snapshot, baseline.Snapshot) {
		t.Fatalf("separate-directory read returned a different committed authority: %v", err)
	}
	if _, err := ReadCommittedAuthorityFrom(context.Background(), path, "."); err == nil {
		t.Fatal("accepted relative process directory")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadCommittedAuthorityFrom(ctx, path, other); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read: %v", err)
	}
	if _, err := gitText(context.Background(), path, "config", "core.worktree", other); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCommittedAuthorityFrom(context.Background(), path, other); err == nil {
		t.Fatal("explicit Git flags masked a redirected worktree")
	}
	if _, err := gitText(context.Background(), path, "config", "--unset", "core.worktree"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitText(context.Background(), path, "config", "core.bare", "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCommittedAuthorityFrom(context.Background(), path, other); err == nil {
		t.Fatal("explicit Git flags masked a bare store")
	}
	linked := t.TempDir()
	if err := os.WriteFile(filepath.Join(linked, ".git"), []byte("gitdir: "+filepath.Join(path, ".git")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCommittedAuthorityFrom(context.Background(), linked, other); err == nil {
		t.Fatal("accepted a linked worktree")
	}
}

func TestCanonicalRejectsDeclarationCorruptionWithoutWrites(t *testing.T) {
	store, path := newStore(t)
	publishTestFiles(t, path, func(files map[string]canonicalFile) {
		file := files[markerPath]
		file.Data = bytes.Replace(file.Data, []byte("format_version: 2"), []byte("format_version: 99"), 1)
		files[markerPath] = file
	})
	before, _ := gitText(context.Background(), path, "rev-parse", AuthorityRef)
	if _, err := store.Snapshot(); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("unknown format accepted: %v", err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("write open repaired unknown format")
	}
	after, _ := gitText(context.Background(), path, "rev-parse", AuthorityRef)
	if before != after {
		t.Fatal("rejected read/open mutated authority")
	}
}
func TestCanonicalSafeYAMLRejectsDangerousAndAmbiguousForms(t *testing.T) {
	cases := []string{"a: 1\na: 2\n", "a: &ref 1\n", "a: *ref\n", "a: !!str x\n", "a: [one]\n", "a: 2026-11-07\n", "a: .nan\n", "a: \"safe\"\n---\nb: x\n", "a: 01\n", "a: true\r\n", "a: value\n\n"}
	for _, raw := range cases {
		var value any
		if err := unmarshalYAML([]byte(raw), &value); err == nil {
			t.Fatalf("unsafe/noncanonical YAML accepted %q", raw)
		}
	}
	var value struct {
		A string `json:"a"`
	}
	if err := DecodeYAML([]byte("# Safe human config\r\na: value\r\n"), &value); err != nil || value.A != "value" {
		t.Fatalf("configuration YAML: %+v %v", value, err)
	}
	if err := DecodeYAML([]byte("a: value\nunknown: x\n"), &value); err == nil {
		t.Fatal("unknown configuration field accepted")
	}
}
func TestCanonicalExplicitRevisionRacePublishesNoStaleReceipt(t *testing.T) {
	store, path := newStore(t)
	newTask(t, store, "PROJ-000001")
	expected := snap(t, store).Revision
	var once sync.Once
	store.beforePublish = func() {
		once.Do(func() {
			publishTestFiles(t, path, func(files map[string]canonicalFile) {
				files["operator/concurrent.adoc"] = canonicalFile{Mode: "100644", Data: []byte("An external Git writer advanced authority.\n")}
			})
		})
	}
	_, err := store.Apply(Request{OperationID: "stale-explicit", ExecutionKey: "human", Action: "task.note", TaskID: "PROJ-000001", ExpectedRevision: &expected, Reason: "Must not silently reconcile"})
	if !errors.Is(err, ErrStale) {
		t.Fatalf("stale explicit writer succeeded %v", err)
	}
	_, _, receipts := authorityFiles(t, path)
	for _, r := range receipts {
		if r.ID == "stale-explicit" {
			t.Fatal("stale candidate receipt was published")
		}
	}
}

func TestCanonicalInitExistingDedicatedRepositoryPreservesResourcesAndHEAD(t *testing.T) {
	root := t.TempDir()
	if _, err := gitRun(context.Background(), root, gitOptions{}, "init", "-q", "--initial-branch=main"); err != nil {
		t.Fatal(err)
	}
	files := map[string]canonicalFile{"research/direction.adoc": {"100644", []byte("= Direction\n\nUnmanaged project research.\n")}, "research/tool": {"100755", []byte("#!/bin/sh\necho research\n")}}
	base, err := publishTree(root, "", files, "docs: initial resources", "human researcher", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = gitRun(context.Background(), root, gitOptions{}, "update-ref", "refs/heads/main", base); err != nil {
		t.Fatal(err)
	}
	if _, err = gitRun(context.Background(), root, gitOptions{}, "update-ref", "-d", AuthorityRef, base); err != nil {
		t.Fatal(err)
	}
	if _, err = gitRun(context.Background(), root, gitOptions{}, "read-tree", "-m", "-u", base); err != nil {
		t.Fatal(err)
	}
	originalIndex, _ := os.ReadFile(filepath.Join(root, ".git", "index"))
	s, err := OpenProduct(root, "PROJ")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	authority, committed, _ := authorityFiles(t, root)
	if !bytes.Equal(committed["research/direction.adoc"].Data, files["research/direction.adoc"].Data) || committed["research/tool"].Mode != "100755" {
		t.Fatal("initialization lost committed resource or mode")
	}
	head, _ := gitText(context.Background(), root, "symbolic-ref", "HEAD")
	main, _ := gitText(context.Background(), root, "rev-parse", "refs/heads/main")
	parent, _ := gitText(context.Background(), root, "rev-parse", authority.Commit+"^")
	indexAfter, _ := os.ReadFile(filepath.Join(root, ".git", "index"))
	if head != "refs/heads/main" || main != base || parent != base || !bytes.Equal(originalIndex, indexAfter) {
		t.Fatal("initialization changed unrelated HEAD/index/history")
	}
}
func TestCanonicalTagsUpdateAndTaskMigrationPreserveRichNotes(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-000001")
	snapshot := snap(t, s)
	taskPath := taskRecordPath(snapshot.Tasks["PROJ-000001"])
	publishTestFiles(t, path, func(files map[string]canonicalFile) {
		f := files[taskPath]
		f.Data = append(f.Data, []byte("\n== Research and goals\n\nHuman direction retained.\n")...)
		files[taskPath] = f
	})
	task := snap(t, s).Tasks["PROJ-000001"]
	task.Tags = []string{"storage", "user-selected"}
	task.Steps = append(task.Steps, "One additional step")
	apply(t, s, Request{Action: "task.update", Task: &task, ExpectedRevision: revision(t, s)})
	if got := snap(t, s).Tasks[task.ID].Tags; len(got) != 2 || got[1] != "user-selected" {
		t.Fatal("authored task tags lost")
	}
	apply(t, s, Request{Action: "ids.migrate", IDMigration: &IDMigrationPlan{Tasks: map[string]string{"PROJ-000001": "PROJ-100001"}}, ExpectedRevision: revision(t, s), Reason: "Reviewed identity migration"})
	_, files, _ := authorityFiles(t, path)
	if !bytes.Contains(files[taskRecordPath(Task{ID: "PROJ-100001"})].Data, []byte("Human direction retained.")) {
		t.Fatal("task ID migration discarded rich body notes")
	}
	document := files[taskRecordPath(Task{ID: "PROJ-100001"})].Data
	for _, heading := range []string{"== Scope\n", "== Steps\n", "=== Step 1\n", "== Acceptance criteria\n", "=== Criterion 1\n"} {
		if !bytes.Contains(document, []byte(heading)) {
			t.Fatalf("coherent body lacks %s", heading)
		}
	}
}

func TestCanonicalReplacementRequiresObservedCommitEvenBeforeApply(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-000001")
	observed := snap(t, s)
	stale := observed.Tasks["PROJ-000001"]
	stale.Title = "Stale authored title"
	publishTestFiles(t, path, func(files map[string]canonicalFile) {
		name := taskRecordPath(observed.Tasks[stale.ID])
		file := files[name]
		file.Data = bytes.Replace(file.Data, []byte("Deliver a checked result"), []byte("Human change before Apply"), 1)
		files[name] = file
	})
	expected := observed.Revision
	_, err := s.Apply(Request{OperationID: "stale-preexisting-human", Action: "task.update", ExecutionKey: "human", Task: &stale, ExpectedRevision: &expected, ExpectedCommit: observed.AuthorityCommit})
	if !errors.Is(err, ErrStale) {
		t.Fatalf("stale commit was not rejected: %v", err)
	}
	if snap(t, s).Tasks[stale.ID].Scope != "Human change before Apply" {
		t.Fatal("stale replacement overwrote committed human prose")
	}
	_, _, receipts := authorityFiles(t, path)
	for _, r := range receipts {
		if r.ID == "stale-preexisting-human" {
			t.Fatal("rejected replacement published receipt")
		}
	}
	_, err = s.Apply(Request{OperationID: "missing-observation", Action: "task.update", ExecutionKey: "human", Task: &stale, ExpectedRevision: &expected})
	if !errors.Is(err, ErrInvalid) {
		t.Fatal("replacement without original immutable observation accepted")
	}
}
func TestCanonicalRacingReplacementDoesNotRetryAgainstHumanEdit(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-000001")
	observed := snap(t, s)
	stale := observed.Tasks["PROJ-000001"]
	stale.Title = "Racing stale replacement"
	expected := observed.Revision
	var once sync.Once
	s.beforePublish = func() {
		once.Do(func() {
			publishTestFiles(t, path, func(files map[string]canonicalFile) {
				name := taskRecordPath(stale)
				file := files[name]
				file.Data = bytes.Replace(file.Data, []byte("Deliver a checked result"), []byte("Human change at publication gap"), 1)
				files[name] = file
			})
		})
	}
	_, err := s.Apply(Request{OperationID: "racing-replacement", Action: "task.update", ExecutionKey: "human", Task: &stale, ExpectedRevision: &expected, ExpectedCommit: observed.AuthorityCommit})
	if !errors.Is(err, ErrStale) {
		t.Fatalf("racing replacement silently reconciled: %v", err)
	}
	after := snap(t, s)
	if after.Revision != observed.Revision || after.Tasks[stale.ID].Scope != "Human change at publication gap" {
		t.Fatal("failed replacement changed authority/history")
	}
	_, _, receipts := authorityFiles(t, path)
	for _, r := range receipts {
		if r.ID == "racing-replacement" {
			t.Fatal("failed candidate receipt integrated")
		}
	}
}
func TestCanonicalMissingRefAndSharedCommonDirectoryFailClosed(t *testing.T) {
	s, path := newStore(t)
	authority, _, _ := authorityFiles(t, path)
	if _, err := gitRun(context.Background(), path, gitOptions{}, "update-ref", "--no-deref", "-d", AuthorityRef, authority.Commit); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("missing authority ref silently reinitialized")
	}
	if _, err := s.Snapshot(); err == nil {
		t.Fatal("missing designated ref accepted")
	}
	other := t.TempDir()
	if _, err := gitRun(context.Background(), other, gitOptions{}, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, ".git", "commondir"), []byte(filepath.Join(other, ".git")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAuthority(path); err == nil {
		t.Fatal("borrowed Git common directory accepted")
	}
}
func TestCanonicalReplaceAndSymbolicRefsCannotSelectOtherAuthority(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-000001")
	original, _, _ := authorityFiles(t, path)
	replacement := publishTestFiles(t, path, func(files map[string]canonicalFile) {
		name := taskRecordPath(original.Snapshot.Tasks["PROJ-000001"])
		file := files[name]
		file.Data = bytes.Replace(file.Data, []byte("Deliver a checked result"), []byte("Replacement object text"), 1)
		files[name] = file
	})
	if _, err := gitRun(context.Background(), path, gitOptions{}, "update-ref", "--no-deref", AuthorityRef, original.Commit, replacement); err != nil {
		t.Fatal(err)
	}
	if _, err := gitRun(context.Background(), path, gitOptions{}, "replace", original.Commit, replacement); err != nil {
		t.Fatal(err)
	}
	observed, err := ReadAuthority(path)
	if err != nil {
		t.Fatal(err)
	}
	if observed.Snapshot.Tasks["PROJ-000001"].Scope != "Deliver a checked result" {
		t.Fatal("replace ref changed immutable observation")
	}
	if _, err := gitRun(context.Background(), path, gitOptions{}, "update-ref", "refs/heads/unrelated", original.Commit); err != nil {
		t.Fatal(err)
	}
	if _, err := gitRun(context.Background(), path, gitOptions{}, "symbolic-ref", AuthorityRef, "refs/heads/unrelated"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSnapshot(path); err == nil {
		t.Fatal("symbolic authority ref accepted")
	}
	if _, err := s.Apply(Request{OperationID: "no-symbolic-write", ExecutionKey: "human", Action: "task.note", TaskID: "PROJ-000001", Reason: "Must fail closed"}); err == nil {
		t.Fatal("publication followed symbolic ref")
	}
	unrelated, _ := gitText(context.Background(), path, "rev-parse", "refs/heads/unrelated")
	if unrelated != original.Commit {
		t.Fatal("unrelated branch changed")
	}
}
func TestCanonicalShadowHistoryAndUnsafeFileMapsRejected(t *testing.T) {
	s, path := newStore(t)
	newTask(t, s, "PROJ-000001")
	_, base, _ := authorityFiles(t, path)
	for _, kind := range []string{"store history", "task history", "missing task journal", "marker mode", "unsafe path", "dot path", "prefix collision", "case collision"} {
		t.Run(kind, func(t *testing.T) {
			files := map[string]canonicalFile{}
			for name, file := range base {
				files[name] = file
			}
			switch kind {
			case "store history":
				var metadata map[string]any
				if err := unmarshalYAML(files[markerPath].Data, &metadata); err != nil {
					t.Fatal(err)
				}
				metadata["history"] = []any{}
				raw, _ := marshalYAML(metadata)
				files[markerPath] = canonicalFile{"100644", raw}
			case "task history":
				name := taskRecordPath(Task{ID: "PROJ-000001", Project: "PROJ"})
				front, body, err := splitDocument(files[name].Data)
				if err != nil {
					t.Fatal(err)
				}
				front["history"] = []any{}
				raw, _ := marshalYAML(map[string]any{"aplec": front})
				files[name] = canonicalFile{"100644", append(append([]byte("---\n"), raw...), []byte("---\n"+body)...)}
			case "missing task journal":
				delete(files, taskHistoryPath("PROJ-000001"))
			case "marker mode":
				file := files[markerPath]
				file.Mode = "120000"
				files[markerPath] = file
			case "unsafe path":
				files["../outside"] = canonicalFile{"100644", []byte("unsafe")}
			case "dot path":
				files["."] = canonicalFile{"100644", nil}
			case "prefix collision":
				files["research"] = canonicalFile{"100644", nil}
				files["research/note"] = canonicalFile{"100644", nil}
			case "case collision":
				files["research/A"] = canonicalFile{"100644", nil}
				files["research/a"] = canonicalFile{"100644", nil}
			}
			if _, _, err := decodeFiles(files); err == nil {
				t.Fatalf("accepted %s", kind)
			}
		})
	}
}
func TestCanonicalGitRestorePreservesExactNumericEvidence(t *testing.T) {
	store, path := newStore(t)
	provenance := json.RawMessage(`{"precise":0.12345678901234567890,"exponent":1e999,"integer":900719925474099312345,"decimal":1.0}`)
	apply(t, store, Request{Action: "task.create", Task: &Task{ID: "PROJ-000001", Title: "Exact numeric evidence", Provenance: provenance}})
	filename := filepath.Join(t.TempDir(), "numeric.json")
	if err := Backup(path, filename); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "numbers")
	if err := Restore(destination, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	observed, err := ReadSnapshot(destination)
	if err != nil {
		t.Fatal(err)
	}
	if !sameSemantic(observed.Tasks["PROJ-000001"].Provenance, provenance) {
		t.Fatal("numeric evidence changed")
	}
}

func TestCanonicalRawReceiptBytesAndRetryAreLossless(t *testing.T) {
	s, path := newStore(t)
	request := Request{OperationID: "wire-original", ExecutionKey: "human", Action: "task.create", Task: &Task{ID: "PROJ-00A1B2", Project: "PROJ", Title: "Raw provenance", Provenance: json.RawMessage("{\"z\":1.0,\"a\":0.12345678901234567890}")}}
	first, err := s.Apply(request)
	if err != nil {
		t.Fatal(err)
	}
	rawFirst, _ := json.Marshal(first)
	stored := receiptBytes(t, path, request.OperationID)
	if !bytes.Equal(rawFirst, stored) {
		t.Fatal("first result differs from retained original receipt bytes")
	}
	again, err := s.Apply(request)
	if err != nil {
		t.Fatal(err)
	}
	rawAgain, _ := json.Marshal(again)
	if !bytes.Equal(rawFirst, rawAgain) {
		t.Fatal("unchanged request retry changed wire JSON")
	}
	portable := filepath.Join(t.TempDir(), "portable.json")
	if err := Backup(path, portable); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(portable)
	destination := filepath.Join(t.TempDir(), "restored-wire")
	if err := Restore(destination, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, receiptBytes(t, destination, request.OperationID)) {
		t.Fatal("portable restore altered original receipt bytes")
	}
}
func TestCanonicalImportedSourceHeadersAndBodyExamplesAreLiteralProse(t *testing.T) {
	const raw = "= Historical task\n:status: paused\n:claimed-by: former-worker\n\nOriginal description.\n"
	path := filepath.Join(t.TempDir(), "literal-source")
	store, err := OpenProduct(path, "DEMO")
	if err != nil {
		t.Fatal(err)
	}

	imported := Snapshot{SchemaVersion: SchemaVersion, Tasks: map[string]Task{"DEMO-1": {ID: "DEMO-1", Project: "DEMO", Title: "Original source", Scope: raw, State: "done", Outcome: "done"}}}
	apply(t, store, Request{Action: "import", Snapshot: &imported, ExpectedRevision: revision(t, store)})
	snapshot := snap(t, store)
	if snapshot.Tasks["DEMO-1"].State != "done" || snapshot.Tasks["DEMO-1"].Scope != raw {
		t.Fatal("literal source header affected canonical workflow or prose")
	}
	publishTestFiles(t, path, func(files map[string]canonicalFile) {
		name := taskRecordPath(snapshot.Tasks["DEMO-1"])
		file := files[name]
		file.Data = append(file.Data, []byte("\n== Format examples\n\n[source,asciidoc]\n----\n:state: waiting\n:status: paused\n----\n")...)
		files[name] = file
	})
	if got := snap(t, store).Tasks["DEMO-1"]; got.State != "done" || got.Scope != raw {
		t.Fatal("body example became another machine state")
	}
	apply(t, store, Request{Action: "task.note", TaskID: "DEMO-1", Reason: "Preserve research examples"})
	_, files, _ := authorityFiles(t, path)
	if !bytes.Contains(files[taskRecordPath(snapshot.Tasks["DEMO-1"])].Data, []byte(":state: waiting")) {
		t.Fatal("unmanaged prose example was discarded")
	}
}
