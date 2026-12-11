package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func gitSpecificationStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenProduct(filepath.Join(t.TempDir(), "db"), "GITSPEC")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func writeGitSpecification(t *testing.T, s *Store, text string) {
	t.Helper()
	definition := SpecDeclaration{ID: "demo:feature", Title: "Feature", EntryPoint: "specs/feature.adoc", Requirements: []SpecRequirement{{ID: "UC-001", Title: "Return result", Path: "specs/feature.adoc", Variants: []string{"api", "ui"}}}}
	data, err := json.Marshal(definition)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.path, "specs"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"feature.aplec.json": data, "feature.adoc": []byte(text)} {
		if err := os.WriteFile(filepath.Join(s.path, "specs", name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func commitGitSpecification(t *testing.T, s *Store, operation string) Result {
	t.Helper()
	_, token, err := ReadWorkingSpecifications(s.path)
	if err != nil {
		t.Fatal(err)
	}
	before := snap(t, s)
	result, err := s.Apply(Request{Action: "spec.commit", OperationID: operation, SpecCommit: &SpecCommit{ExpectedContent: token}, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Commit agreed specification edits"})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func reconcileGitSpecification(t *testing.T, s *Store, operation string, plan *SpecReconciliationPlan) Result {
	t.Helper()
	before := snap(t, s)
	tag := before.ReconciledCommit
	result, err := s.Apply(Request{Action: "spec.reconcile", OperationID: operation, SpecID: "demo:feature", Reconciliation: plan, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, ExpectedReconciled: &tag, Reason: "Account for the accepted specification"})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestGitSpecificationsSingleCopyAndPartialReconciliationTag(t *testing.T) {
	s := gitSpecificationStore(t)
	writeGitSpecification(t, s, "= Feature\nReturn the declared result.\n")
	commitGitSpecification(t, s, "spec-edit")
	message, err := gitText(context.Background(), s.path, "show", "-s", "--format=%B", AuthorityRef)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(message, "Spec-Revision-ID:") {
		t.Fatal("ordinary spec commit assigned an unnecessary durable ID")
	}
	first := reconcileGitSpecification(t, s, "first-package", &SpecReconciliationPlan{Packages: []SpecWorkPackage{{Ref: "api", Units: []AcceptanceUnit{{"UC-001", "api"}}}}})
	if first.ReconciliationTagAdvanced || !validSpecRevisionID(first.SpecRevisionID) {
		t.Fatal("partial reconciliation advanced tag or lacked durable binding", first)
	}
	after := snap(t, s)
	if after.ReconciledCommit != "" || len(after.Tasks) != 1 {
		t.Fatal("partial reconciliation lost work or advanced cursor")
	}
	if _, err := SpecGitDiff(s.path, "", ""); err != nil {
		t.Fatal(err)
	}
	second := reconcileGitSpecification(t, s, "second-package", &SpecReconciliationPlan{Packages: []SpecWorkPackage{{Ref: "ui", Units: []AcceptanceUnit{{"UC-001", "ui"}}}}})
	if !second.ReconciliationTagAdvanced || second.SpecRevisionID != "" {
		t.Fatal("completed accounting did not advance tag or reused ID was unnecessarily replaced", second)
	}
	after = snap(t, s)
	if after.ReconciledCommit != after.AuthorityCommit || len(after.Tasks) != 2 {
		t.Fatal("tag and tasks did not publish together")
	}
	for _, task := range after.Tasks {
		if task.Specifications[0].Baseline != first.SpecRevisionID {
			t.Fatal("task uses a raw Git commit instead of durable message identity")
		}
	}
	diff, err := SpecGitDiff(s.path, "", "")
	if err != nil || diff != "" {
		t.Fatal("reconciled spec diff is not empty", diff, err)
	}
	_, files, _, err := loadAuthority(context.Background(), s.path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(files[markerPath].Data), "\nspecifications:") {
		t.Fatal("a duplicate specification registry was persisted")
	}
	for name, file := range files {
		if strings.HasPrefix(name, "specs/") {
			continue
		}
		if strings.Contains(string(file.Data), "Return the declared result.") {
			t.Fatal("specification text copied outside its authoritative folder", name)
		}
	}
	if work, err := ProposedSpecWork(after, "demo:feature"); err != nil || len(work) != 0 {
		t.Fatal("repeated accounting proposed duplicate work", work, err)
	}
	// An invalid marker is not an absent marker. Diff must refuse it rather
	// than silently peeling an annotated tag or falling back to an empty tree.
	if _, err := gitText(context.Background(), s.path, "tag", "--force", "--annotate", "aplec/spec-reconciled", "--message=invalid marker", AuthorityRef); err != nil {
		t.Fatal(err)
	}
	if _, err := SpecGitDiff(s.path, "", ""); err == nil {
		t.Fatal("diff accepted a non-lightweight reconciliation marker")
	}
}

func TestGitSpecificationsWholeProductRoutesComponentsIndependently(t *testing.T) {
	s := gitSpecificationStore(t)
	writeGitSpecification(t, s, "= Feature\nReturn result.\n")
	other := SpecDeclaration{ID: "demo:console", Title: "Console", EntryPoint: "specs/console.adoc", Requirements: []SpecRequirement{{ID: "UC-002", Title: "Manage result", Path: "specs/console.adoc", Variants: []string{"admin"}}}}
	data, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"console.aplec.json": data, "console.adoc": []byte("= Console\nManage results.\n")} {
		if err := os.WriteFile(filepath.Join(s.path, "specs", name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	commitGitSpecification(t, s, "product-specs")
	before := snap(t, s)
	tag := before.ReconciledCommit
	plan := &SpecReconciliationPlan{Packages: []SpecWorkPackage{
		{SpecID: "demo:feature", Ref: "android", ExecutionPlan: ExecutionPlan{Component: "android"}, Units: []AcceptanceUnit{{"UC-001", "api"}, {"UC-001", "ui"}}},
		{SpecID: "demo:console", Ref: "console", ExecutionPlan: ExecutionPlan{Component: "admin-web", DependsOn: []PackageDependency{{Package: "android"}}}, Units: []AcceptanceUnit{{"UC-002", "admin"}}},
	}}
	result, err := s.Apply(Request{Action: "spec.reconcile", OperationID: "product-plan", Reconciliation: plan, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, ExpectedReconciled: &tag, Reason: "Implement both components from one product store"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.ReconciliationTagAdvanced {
		t.Fatal("complete product accounting did not advance tag")
	}
	after := snap(t, s)
	var android, console Task
	for _, task := range after.Tasks {
		switch task.Component {
		case "android":
			android = task
		case "admin-web":
			console = task
		default:
			t.Fatal("lost component", task)
		}
	}
	if android.ID == "" || console.ID == "" || len(console.Dependencies) != 1 || console.Dependencies[0] != android.ID {
		t.Fatal("component graph lost", android, console)
	}
	if android.Project != "" || console.Project != "" {
		t.Fatal("component routing introduced a project")
	}
}

func TestGitSpecificationWorkingConfinementAndMembership(t *testing.T) {
	s := gitSpecificationStore(t)
	writeGitSpecification(t, s, "= Feature\nlink:unrelated.adoc[Ordinary link]\n")
	if err := os.WriteFile(filepath.Join(s.path, "specs", "unrelated.adoc"), []byte("Non-normative note"), 0600); err != nil {
		t.Fatal(err)
	}
	documents, _, err := ReadWorkingSpecifications(s.path)
	if err != nil || len(documents["demo:feature"].Files) != 1 {
		t.Fatal("ordinary link changed normative membership", err)
	}
	before := snap(t, s)
	for name, body := range map[string][]byte{
		"undeclared include": []byte("include::unrelated.adoc[]\n"),
		"remote include":     []byte("include::https://example.invalid/a[]\n"),
		"invalid encoding":   {0xff},
		"nul":                {0},
		"file bound":         bytes.Repeat([]byte("x"), 1024*1024+1),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(s.path, "specs", "feature.adoc"), body, 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := ReadWorkingSpecifications(s.path); err == nil {
				t.Fatal("invalid specification accepted")
			}
		})
	}
	writeGitSpecification(t, s, "Valid file\n")
	for _, path := range []string{"../outside.adoc", "outside.adoc", "specs/../outside.adoc", "specs/CON", "C:/outside.adoc"} {
		d := SpecDeclaration{ID: "bad", Title: "Bad", EntryPoint: path, Requirements: []SpecRequirement{{ID: "UC-1", Title: "Bad", Path: path, Variants: []string{"nominal"}}}}
		data, _ := json.Marshal(d)
		if err := os.WriteFile(filepath.Join(s.path, "specs", "bad.aplec.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadWorkingSpecifications(s.path); err == nil {
			t.Fatalf("unsafe input accepted: %s", path)
		}
	}
	if after := snap(t, s); after.AuthorityCommit != before.AuthorityCommit {
		t.Fatal("working validation published refs")
	}
}

func TestGitSpecificationDeclarationBounds(t *testing.T) {
	filesFor := func(count, size int) map[string]canonicalFile {
		d := SpecDeclaration{ID: "bounded", Title: "Bounded", EntryPoint: "specs/file_000.adoc", Requirements: []SpecRequirement{{ID: "UC-001", Title: "Bounded", Path: "specs/file_000.adoc", Variants: []string{"nominal"}}}}
		files := map[string]canonicalFile{}
		for i := 0; i < count; i++ {
			name := fmt.Sprintf("specs/file_%03d.adoc", i)
			files[name] = canonicalFile{Mode: "100644", Data: bytes.Repeat([]byte("x"), size)}
			if i > 0 {
				d.Constituents = append(d.Constituents, name)
			}
		}
		data, _ := json.Marshal(d)
		files["specs/bounded.aplec.json"] = canonicalFile{Mode: "100644", Data: data}
		return files
	}
	for _, size := range []struct {
		name         string
		count, bytes int
		valid        bool
	}{
		{"file exact", 1, 1024 * 1024, true}, {"file over", 1, 1024*1024 + 1, false},
		{"total exact", 8, 1024 * 1024, true}, {"total over", 9, 1024 * 1024, false},
		{"count exact", 256, 1, true}, {"count over", 257, 1, false},
	} {
		t.Run(size.name, func(t *testing.T) {
			_, err := documentsFromSpecFiles(filesFor(size.count, size.bytes), "working")
			if (err == nil) != size.valid {
				t.Fatal("wrong declaration bound", err)
			}
		})
	}
}

func TestGitSpecificationLinkedInputsAreRefused(t *testing.T) {
	s := gitSpecificationStore(t)
	writeGitSpecification(t, s, "Valid file\n")
	outside := filepath.Join(t.TempDir(), "outside.adoc")
	if err := os.WriteFile(outside, []byte("Outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.path, "specs", "linked.adoc")); err != nil {
		if runtime.GOOS != "windows" {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		// NTFS junctions exercise directory escapes without requiring the
		// separate Windows privilege for creating file symbolic links.
		link := filepath.Join(s.path, "specs", "linked_directory")
		output, linkErr := exec.Command("cmd.exe", "/c", "mklink", "/J", link, filepath.Dir(outside)).CombinedOutput()
		if linkErr != nil {
			t.Skipf("native link creation unavailable: %v %s", linkErr, output)
		}
	}
	if _, _, err := ReadWorkingSpecifications(s.path); err == nil {
		t.Fatal("linked input accepted")
	}
}

func TestGitSpecificationMissingReferencedHistoryFailsClosed(t *testing.T) {
	s := gitSpecificationStore(t)
	initial := snap(t, s).AuthorityCommit
	writeGitSpecification(t, s, "= Feature\nReturn value.\n")
	commitGitSpecification(t, s, "intent")
	reconcileGitSpecification(t, s, "work", nil)
	current := snap(t, s)
	tree, err := gitText(context.Background(), s.path, "rev-parse", AuthorityRef+"^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	rewritten, err := gitText(context.Background(), s.path, "commit-tree", tree, "-p", initial, "-m", "A rewrite that lost the required message identity")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = gitText(context.Background(), s.path, "update-ref", AuthorityRef, rewritten, current.AuthorityCommit); err != nil {
		t.Fatal(err)
	}
	if _, err = gitText(context.Background(), s.path, "update-ref", "-d", ReconciliationRef, current.ReconciledCommit); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSnapshot(s.path); err == nil || !strings.Contains(err.Error(), "missing from Git history") {
		t.Fatal("missing history substituted current content", err)
	}
}

func TestGitSpecificationCurrentIdentityIsReachableFromPublishedAuthority(t *testing.T) {
	s := gitSpecificationStore(t)
	writeGitSpecification(t, s, "= Feature\nReturn value.\n")
	commitGitSpecification(t, s, "intent")
	intent := snap(t, s).AuthorityCommit
	proposal := reconcileGitSpecification(t, s, "proposal", nil)
	proposed := snap(t, s)
	if _, err := gitText(context.Background(), s.path, "update-ref", "refs/heads/unpublished-proposal", proposed.AuthorityCommit); err != nil {
		t.Fatal(err)
	}
	if _, err := gitText(context.Background(), s.path, "update-ref", "-d", ReconciliationRef, proposed.ReconciledCommit); err != nil {
		t.Fatal(err)
	}
	// This isolated fixture models an unpublished proposal on another branch.
	if _, err := gitText(context.Background(), s.path, "reset", "--hard", intent); err != nil {
		t.Fatal(err)
	}
	if current := snap(t, s); validSpecRevisionID(current.specificationRevision) {
		t.Fatal("current identity depends on an unpublished branch")
	}
	accepted := reconcileGitSpecification(t, s, "accepted", nil)
	if !validSpecRevisionID(accepted.SpecRevisionID) || accepted.SpecRevisionID == proposal.SpecRevisionID {
		t.Fatal("authority did not publish its own durable reference")
	}
	clone := filepath.Join(t.TempDir(), "clone")
	if _, err := gitText(context.Background(), filepath.Dir(clone), "clone", "--no-local", "--single-branch", "--branch", "aplec", "--no-tags", s.path, clone); err != nil {
		t.Fatal(err)
	}
	if copied, err := ReadSnapshot(clone); err != nil || len(copied.Tasks) != 2 {
		t.Fatal("single-branch clone cannot resolve published task references", err)
	}
}

func TestGitSpecificationRemoteSynchronisesAuthorityAndTagAtomically(t *testing.T) {
	s := gitSpecificationStore(t)
	writeGitSpecification(t, s, "= Feature\nReturn value.\n")
	commitGitSpecification(t, s, "intent")
	directory := t.TempDir()
	upstream := filepath.Join(directory, "upstream.git")
	followerPath := filepath.Join(directory, "follower")
	for _, args := range [][]string{{"clone", "--bare", "--no-hardlinks", s.path, upstream}, {"clone", "--branch", "aplec", "--no-hardlinks", upstream, followerPath}} {
		if _, err := gitText(context.Background(), directory, args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := gitText(context.Background(), s.path, "remote", "add", "origin", upstream); err != nil {
		t.Fatal(err)
	}
	first := reconcileGitSpecification(t, s, "remote-work", nil)
	if first.PushPending {
		t.Fatal("initial atomic publication failed", first.Warnings)
	}
	follower, err := Open(followerPath)
	if err != nil {
		t.Fatal(err)
	}
	defer follower.Close()
	if err := follower.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := snap(t, s)
	observed := snap(t, follower)
	if observed.AuthorityCommit != before.AuthorityCommit || observed.ReconciledCommit != before.ReconciledCommit || len(observed.Tasks) != 2 {
		t.Fatal("follower lost Git inputs, tasks or tag")
	}
	remoteTip, err := gitText(context.Background(), upstream, "rev-parse", AuthorityRef)
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(upstream, "refs", "tags", "aplec", "spec-reconciled.lock")
	if err := os.WriteFile(lock, []byte("fixture contention"), 0600); err != nil {
		t.Fatal(err)
	}
	blocked := reconcileGitSpecification(t, s, "tag-contention", nil)
	if !blocked.PushPending {
		t.Fatal("remote tag lock did not block publication")
	}
	afterRemote, err := gitText(context.Background(), upstream, "rev-parse", AuthorityRef)
	if err != nil || afterRemote != remoteTip {
		t.Fatal("failed tag publication partially advanced authority", err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := follower.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	latest := snap(t, s)
	observed = snap(t, follower)
	if observed.ReconciledCommit != latest.ReconciledCommit || observed.AuthorityCommit != latest.AuthorityCommit {
		t.Fatal("movable tag did not follow confirmed authority")
	}
}

func TestGitSpecificationTagConflictPublishesNoTasks(t *testing.T) {
	s := gitSpecificationStore(t)
	writeGitSpecification(t, s, "= Feature\nReturn result.\n")
	commitGitSpecification(t, s, "spec-edit")
	before := snap(t, s)
	tag := ""
	lock := filepath.Join(s.path, ".git", "refs", "tags", "aplec", "spec-reconciled.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, []byte("held by competing tag publisher"), 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(lock)
	_, err := s.Apply(Request{Action: "spec.reconcile", OperationID: "conflicting-tag", SpecID: "demo:feature", ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, ExpectedReconciled: &tag, Reason: "Publish accounted work atomically"})
	if err == nil {
		t.Fatal("locked reconciliation tag accepted")
	}
	after := snap(t, s)
	if after.AuthorityCommit != before.AuthorityCommit || len(after.Tasks) != 0 || after.ReconciledCommit != "" {
		t.Fatal("tag failure partially published tasks or authority")
	}
}

func TestGitSpecificationRevisionSurvivesPureRebaseAndRejectsChangedContent(t *testing.T) {
	s := gitSpecificationStore(t)
	writeGitSpecification(t, s, "= Feature\nReturn result.\n")
	commitGitSpecification(t, s, "spec-edit")
	result := reconcileGitSpecification(t, s, "account", nil)
	before := snap(t, s)
	message, err := gitText(context.Background(), s.path, "show", "-s", "--format=%B", AuthorityRef)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := gitText(context.Background(), s.path, "rev-parse", AuthorityRef+"^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := gitText(context.Background(), s.path, "rev-parse", AuthorityRef+"~2")
	if err != nil {
		t.Fatal(err)
	}
	rewritten, err := gitRun(context.Background(), s.path, gitOptions{Input: []byte(message + "\n")}, "commit-tree", tree, "-p", parent)
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.TrimSpace(string(rewritten))
	if commit == before.AuthorityCommit {
		t.Fatal("fixture did not rewrite the commit")
	}
	for _, ref := range []string{AuthorityRef, ReconciliationRef} {
		if _, err := gitText(context.Background(), s.path, "update-ref", "--no-deref", ref, commit, before.AuthorityCommit); err != nil {
			t.Fatal(err)
		}
	}
	after := snap(t, s)
	for _, task := range after.Tasks {
		if task.Specifications[0].Baseline != result.SpecRevisionID || SpecificationProblem(after, task) != "" {
			t.Fatal("pure rebase invalidated the durable reference")
		}
	}
	_, files, _, err := loadAuthority(context.Background(), s.path)
	if err != nil {
		t.Fatal(err)
	}
	file := files["specs/feature.adoc"]
	file.Data = []byte("= Feature\nChanged behaviour.\n")
	files["specs/feature.adoc"] = file
	if _, err := publishTree(s.path, after.AuthorityCommit, files, message, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := loadAuthority(context.Background(), s.path); err == nil || !strings.Contains(err.Error(), "changed its declared Git tree") {
		t.Fatal("changed content reused an immutable revision identity", err)
	}
}

func TestGitSpecificationBackupPreservesHistoricalInputsAndTag(t *testing.T) {
	s := gitSpecificationStore(t)
	writeGitSpecification(t, s, "= Feature\nOriginal behaviour.\n")
	commitGitSpecification(t, s, "initial-spec")
	result := reconcileGitSpecification(t, s, "initial-work", nil)
	before := snap(t, s)
	tag := before.ReconciledCommit
	writeGitSpecification(t, s, "= Feature\nRevised behaviour.\n")
	commitGitSpecification(t, s, "revised-spec")
	before = snap(t, s)
	backupPath := filepath.Join(t.TempDir(), "backup.json")
	if err := s.Backup(backupPath); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	if _, exists := envelope["snapshot"]; exists {
		t.Fatal("backup stores a duplicate specification snapshot")
	}
	if _, exists := envelope["files"]; exists {
		t.Fatal("backup duplicates the Git bundle as another file registry")
	}
	target := filepath.Join(t.TempDir(), "restored")
	if err := Restore(target, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	restored, err := ReadSnapshot(target)
	if err != nil {
		t.Fatal(err)
	}
	if restored.StoreID != before.StoreID || restored.AuthorityCommit != before.AuthorityCommit || restored.ReconciledCommit != tag {
		t.Fatal("Git recovery changed identity, authority or reconciliation cursor")
	}
	old := restored.Specifications["demo:feature"].Revisions[result.SpecRevisionID]
	if old.Files["specs/feature.adoc"] != "= Feature\nOriginal behaviour.\n" {
		t.Fatal("historical input was replaced with current content")
	}
	current := restored.Specifications["demo:feature"]
	if current.Revisions[current.Current].Files["specs/feature.adoc"] != "= Feature\nRevised behaviour.\n" {
		t.Fatal("current specification lost during Git recovery")
	}
	if err := Restore(target, bytes.NewReader(raw)); err == nil {
		t.Fatal("restore overwrote an existing destination")
	}
}
