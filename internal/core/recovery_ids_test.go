package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestIssuedIDReconciliationAfterRestore(t *testing.T) {
	source, sourcePath := newStore(t)
	prior := Request{OperationID: "pre-backup-task", Action: "task.create", ExecutionKey: "human",
		Task: &Task{ID: "PROJ-001000", Project: "PROJ", Title: "Restored task"}}
	originalReceipt := apply(t, source, prior)

	directory := t.TempDir()
	baselineFile := filepath.Join(directory, "baseline.json")
	if err := source.Backup(baselineFile); err != nil {
		t.Fatal(err)
	}
	baseline, err := os.ReadFile(baselineFile)
	if err != nil {
		t.Fatal(err)
	}
	recoveryPath := filepath.Join(directory, "recovery")
	if err := Restore(recoveryPath, bytes.NewReader(baseline)); err != nil {
		t.Fatal(err)
	}
	target, err := Open(recoveryPath)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	apply(t, target, Request{Action: "task.create", Task: &Task{ID: "PROJ-002000", Project: "PROJ", Title: "Recovery-only ID"}})
	apply(t, source, Request{Action: "task.create", Task: &Task{ID: "PROJ-000000", Project: "PROJ", Title: "Later task"}})
	apply(t, source, Request{Action: "task.cancel", TaskID: "PROJ-000000", Reason: "Later cancellation"})
	apply(t, source, Request{Action: "task.create", Task: &Task{ID: "PROJ-10ABCD", Project: "LATE", Title: "Later task to migrate"}})
	migrationBase := snap(t, source)
	apply(t, source, Request{Action: "ids.migrate", Reason: "Rename later project", ExpectedRevision: &migrationBase.Revision, ExpectedCommit: migrationBase.AuthorityCommit,
		IDMigration: &IDMigrationPlan{Tasks: map[string]string{"PROJ-10ABCD": "PROJ-20ABCD"}}})
	sourceTip := snap(t, source)

	observed, err := ObserveRecoveryIDs(sourcePath, sourceTip.AuthorityCommit)
	if err != nil {
		t.Fatal(err)
	}
	latestFile := filepath.Join(directory, "latest.json")
	if err = source.Backup(latestFile); err != nil {
		t.Fatal(err)
	}
	latest, err := os.ReadFile(latestFile)
	if err != nil {
		t.Fatal(err)
	}
	detached, err := ReadRecoveryIDs(bytes.NewReader(latest), sourceTip.AuthorityCommit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRecoveryIDs(bytes.NewReader(latest), strings.Repeat("a", 40)); !errors.Is(err, ErrStale) {
		t.Fatalf("backup accepted a source commit absent from its authority: %v", err)
	}
	digest := sha256.Sum256(latest)
	if detached.SourceBackupSHA256 != hex.EncodeToString(digest[:]) {
		t.Fatalf("backup digest = %q", detached.SourceBackupSHA256)
	}
	observed.SourceBackupSHA256 = detached.SourceBackupSHA256
	if !reflect.DeepEqual(observed, detached) {
		t.Fatal("live and detached source ledgers differ")
	}
	badBackup, err := decodeBackup(bytes.NewReader(latest))
	if err != nil {
		t.Fatal(err)
	}
	badBackup.BundleSHA256 = strings.Repeat("0", 64)
	inconsistent, err := json.Marshal(badBackup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRecoveryIDs(bytes.NewReader(inconsistent), sourceTip.AuthorityCommit); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("inconsistent backup accepted or misdiagnosed: %v", err)
	}

	before := snap(t, target)
	req := Request{OperationID: "retain-later-identities", ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit,
		Action: "ids.reconcile", ExecutionKey: "human", Reason: "Retain issued IDs across rollback", IDReconciliation: &detached}
	result := apply(t, target, req)
	applied := snap(t, target)
	_, recoveredFiles, _ := authorityFiles(t, recoveryPath)
	var recoveredMetadata map[string]any
	if err := unmarshalYAML(recoveredFiles[markerPath].Data, &recoveredMetadata); err != nil {
		t.Fatal(err)
	}
	extra, ok := recoveredMetadata["additional_task_reservations"].(map[string]any)
	if !ok || len(extra) != 3 || extra["PROJ-000000"] != true || extra["PROJ-10ABCD"] != true || extra["PROJ-20ABCD"] != true {
		t.Fatalf("post-backup additional reservations: %#v", extra)
	}
	if _, exists := recoveredMetadata["issued_task_ids"]; exists {
		t.Fatal("full reservation index persisted")
	}
	for _, id := range []string{"PROJ-000000", "PROJ-10ABCD", "PROJ-20ABCD", "PROJ-001000", "PROJ-002000"} {
		if !applied.IssuedTaskIDs[id] {
			t.Errorf("missing reserved task %s", id)
		}
	}
	audit := applied.History[len(applied.History)-1]
	if audit.Action != req.Action || audit.ExecutionKey != req.ExecutionKey || audit.Reason != req.Reason || audit.OperationID != req.OperationID ||
		len(audit.Evidence) != 1 || audit.Evidence[0].Reference != sourceTip.AuthorityCommit || !strings.Contains(audit.Evidence[0].Summary, detached.SourceBackupSHA256) {
		t.Fatalf("missing source audit: %+v", audit)
	}
	reservationsOnly := applied
	reservationsOnly.History = applied.History[:len(applied.History)-1]
	reservationsOnly.Revision, reservationsOnly.AuthorityCommit = before.Revision, before.AuthorityCommit
	reservationsOnly.IssuedTaskIDs = before.IssuedTaskIDs
	if !reflect.DeepEqual(reservationsOnly, before) {
		t.Fatal("reconciliation changed other restored records")
	}
	if got := apply(t, target, prior); !reflect.DeepEqual(got, originalReceipt) {
		t.Fatal("existing receipt changed")
	}
	if got := apply(t, target, req); !reflect.DeepEqual(got, result) || snap(t, target).AuthorityCommit != applied.AuthorityCommit {
		t.Fatal("exact retry did not retain the receipt and authority")
	}
	changed := req
	changed.Reason += " changed"
	if _, err := target.Apply(changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed retry: %v", err)
	}
	rejects(t, target, Request{Action: "task.create", Task: &Task{ID: "PROJ-000000", Project: "PROJ", Title: "Reuse"}})
	for _, id := range []string{"LATE", "NEXT"} {
		rejects(t, target, Request{Action: "task.create", Task: &Task{ID: id, Title: "Reuse"}})
	}
	target.taskIDRandom = bytes.NewReader([]byte{0, 0, 0, 0, 0, 1})
	allocated := apply(t, target, Request{Action: "task.create", Task: &Task{Project: "PROJ", Title: "Fresh allocation"}})
	if allocated.Task.ID != "PROJ-000001" {
		t.Fatalf("reused a post-rollback ID: %s", allocated.Task.ID)
	}
	if snap(t, source).AuthorityCommit != sourceTip.AuthorityCommit {
		t.Fatal("source authority changed during recovery")
	}
}

func TestIssuedIDReconciliationGuards(t *testing.T) {
	target, path := newStore(t)
	newTask(t, target, "PROJ-000001")
	ready(t, target, "PROJ-000001")
	current := snap(t, target)
	oldRevision := current.Revision - 1
	oldCommit := strings.Repeat("a", 40)
	ref := recoveryIDs(current, current.AuthorityCommit)

	for _, test := range []struct {
		name string
		edit func(*Request, *IDReconciliation)
		want string
	}{
		{"missing revision", func(r *Request, _ *IDReconciliation) { r.ExpectedRevision = nil }, "expected_revision"},
		{"missing commit", func(r *Request, _ *IDReconciliation) { r.ExpectedCommit = "" }, "expected_commit"},
		{"stale revision", func(r *Request, _ *IDReconciliation) { r.ExpectedRevision = &oldRevision }, "stale revision"},
		{"stale commit", func(r *Request, _ *IDReconciliation) { r.ExpectedCommit = oldCommit }, "stale revision"},
		{"store", func(_ *Request, s *IDReconciliation) { s.SourceStoreID = "foreign" }, "different store or product"},
		{"product", func(_ *Request, s *IDReconciliation) { s.SourceProductID = "FOREIGN" }, "different store or product"},
		{"older source", func(_ *Request, s *IDReconciliation) { s.SourceRevision = oldRevision }, "predates recovery"},
		{"wrong ref", func(_ *Request, s *IDReconciliation) { s.SourceRef = "refs/heads/other" }, "full commit"},
		{"bad source commit", func(_ *Request, s *IDReconciliation) { s.SourceCommit = "short" }, "full commit"},
		{"invalid ID", func(_ *Request, s *IDReconciliation) { s.IssuedTaskIDs = map[string]bool{"../bad": true} }, "invalid issued task ID"},
		{"false reservation", func(_ *Request, s *IDReconciliation) { s.IssuedTaskIDs = map[string]bool{"PROJ-000001": false} }, "invalid issued task ID"},
		{"missing ledger", func(_ *Request, s *IDReconciliation) { s.IssuedTaskIDs = nil }, "include the task ledger"},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := ref
			req := Request{Action: "ids.reconcile", ExecutionKey: "human", OperationID: "reject-reconciliation-" + test.name,
				ExpectedRevision: &current.Revision, ExpectedCommit: current.AuthorityCommit, Reason: "Recovery", IDReconciliation: &input}
			test.edit(&req, &input)
			if _, err := target.Apply(req); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
	if _, err := ObserveRecoveryIDs(path, oldCommit); !errors.Is(err, ErrStale) {
		t.Fatalf("stale live source got %v", err)
	}
	if got := snap(t, target); got.AuthorityCommit != current.AuthorityCommit {
		t.Fatal("rejected reconciliation changed authority")
	}

	req := Request{Action: "ids.reconcile", ExecutionKey: "human", OperationID: "recovery-held-lock",
		ExpectedRevision: &current.Revision, ExpectedCommit: current.AuthorityCommit, Reason: "Recovery", IDReconciliation: &ref}
	if err := os.MkdirAll(path+".runtime", 0700); err != nil {
		t.Fatal(err)
	}
	monitor, err := migrationLock(filepath.Join(path+".runtime", "monitor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	_, lockErr := target.Apply(req)
	_ = monitor.Close()
	if lockErr == nil || !strings.Contains(lockErr.Error(), "stopped monitors") {
		t.Fatalf("reconciliation with monitor lock: %v", lockErr)
	}
	claim(t, target, "PROJ-000001", "worker", "implementer")
	claimed := snap(t, target)
	ref = recoveryIDs(claimed, claimed.AuthorityCommit)
	req.ExpectedRevision, req.ExpectedCommit = &claimed.Revision, claimed.AuthorityCommit
	if _, err := target.Apply(req); err == nil || !strings.Contains(err.Error(), "quiescent recovery store") {
		t.Fatalf("reconciliation with active claim: %v", err)
	}
	if snap(t, target).AuthorityCommit != claimed.AuthorityCommit {
		t.Fatal("failed runtime guard changed authority")
	}
}

func TestIssuedIDReconciliationPreservesRestoredVerificationState(t *testing.T) {
	snapshot := fresh()
	snapshot.ProductID = "DEMO"
	snapshot.AuthorityCommit = strings.Repeat("a", 40)

	task := Task{ID: "DEMO-000001", Project: "DEMO", Title: "Restored task", State: "planning", Submitted: true}
	snapshot.Tasks[task.ID] = task
	input := recoveryIDs(snapshot, strings.Repeat("b", 40))
	input.IssuedTaskIDs["DEMO-000002"] = true
	request := Request{Action: "ids.reconcile", ExecutionKey: "owner", OperationID: "preserve-verification",
		ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit, Reason: "Recover", IDReconciliation: &input}
	if _, err := evaluate(&snapshot, request, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(snapshot.Tasks[task.ID], task) {
		t.Fatal("ledger recovery reconciled verification fields on a restored task")
	}
}

func TestIssuedIDReconciliationPreservesOriginalRecordBytes(t *testing.T) {
	operation := "reserve-ids"
	digest := sha256.Sum256([]byte(operation))
	receiptPath := "receipts/" + hex.EncodeToString(digest[:]) + ".yaml"
	original := map[string]canonicalFile{
		markerPath:                        {"100644", []byte("prior marker")},
		"histories/store/events.yaml":     {"100644", []byte("prior history")},
		"projects/DEMO/index.adoc":        {"100644", []byte("reviewed front matter")},
		"projects/DEMO/tasks/DEMO-1.adoc": {"100644", []byte("reviewed task")},
		"receipts/original.yaml":          {"100644", []byte("retained receipt")},
	}
	rendered := map[string]canonicalFile{
		markerPath:                        {"100644", []byte("new ledgers")},
		"histories/store/events.yaml":     {"100644", []byte("appended event")},
		receiptPath:                       {"100644", []byte("new receipt")},
		"projects/DEMO/index.adoc":        {"100644", []byte("rendered front matter")},
		"projects/DEMO/tasks/DEMO-1.adoc": {"100644", []byte("rendered task")},
		"receipts/original.yaml":          {"100644", []byte("rendered receipt")},
	}
	got := recoveryIDFiles(original, rendered, operation)
	for path, previous := range original {
		if path == markerPath || path == "histories/store/events.yaml" {
			previous = rendered[path]
		}
		if !reflect.DeepEqual(got[path], previous) {
			t.Errorf("unexpected bytes for %s", path)
		}
	}
	if !reflect.DeepEqual(got[receiptPath], rendered[receiptPath]) {
		t.Fatal("new receipt did not accompany the ledger update")
	}
}
