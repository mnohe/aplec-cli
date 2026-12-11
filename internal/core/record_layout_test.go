package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRecordLayoutSeparatesGrowingStateAndReconstructsReservations(t *testing.T) {
	s := fresh()
	s.ProductID = "PROJ"
	s.Tasks["PROJ-000001"] = Task{ID: "PROJ-000001", Title: "Retained task"}
	s.History = []Event{{Action: "retained.import", TaskID: "PROJ-000002"}}
	s.RemediationPlans = map[string]RemediationPlan{"preview": {ID: "preview", Tasks: []Task{{ID: "PROJ-000003", Title: "Reserved preview"}}}}
	s.Reconciliations = map[string]AppliedSpecReconciliation{"applied": {OperationID: "applied", Packages: []PlannedSpecWork{{TaskID: "PROJ-000004"}}}}
	s.IssuedTaskIDs = map[string]bool{"PROJ-000001": true, "PROJ-000002": true, "PROJ-000003": true, "PROJ-000004": true, "PROJ-000005": true}
	files, err := renderFiles(s, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := unmarshalYAML(files[markerPath].Data, &meta); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"tasks", "receipts", "issued_task_ids", "history", "id_migrations", "remediation_plans", "reconciliations"} {
		if _, ok := meta[key]; ok {
			t.Errorf("growing collection %s retained in marker", key)
		}
	}
	raw, _ := json.Marshal(meta["additional_task_reservations"])
	if string(raw) != `{"PROJ-000005":true}` {
		t.Fatalf("additional reservations: %s", raw)
	}
	for _, name := range []string{taskRecordPath(s.Tasks["PROJ-000001"]), taskHistoryPath("PROJ-000001"), "histories/store/events.yaml", "remediation_plans/preview.yaml", "reconciliations/applied.yaml"} {
		if _, ok := files[name]; !ok {
			t.Errorf("missing dedicated record %s", name)
		}
	}
	restored, _, err := readRecordLayout(files)
	if err != nil {
		t.Fatal(err)
	}
	reserveIDs(&restored)
	for id := range s.IssuedTaskIDs {
		if !restored.IssuedTaskIDs[id] {
			t.Errorf("lost permanent reservation %s", id)
		}
	}
}

func TestRecordLayoutPreservesReceiptFileAndStructuredHistory(t *testing.T) {
	s := fresh()
	s.ProductID = "PROJ"
	s.Tasks["PROJ-000001"] = Task{ID: "PROJ-000001", Title: "Original narrative", Scope: "Preserved prose"}
	s.History = []Event{{Action: "store.application", TaskID: "PROJ-000001", Reason: "Retained application event", Evidence: []Evidence{{Kind: "import-source", Summary: "Structured imported provenance", Reference: "original/source"}}}}
	task := s.Tasks["PROJ-000001"]
	task.History = []Event{{Action: "imported.history", TaskID: task.ID, RelatedTasks: []string{task.ID}, Reason: "Original imported event", Evidence: []Evidence{{Kind: "source-history", Summary: "Original domain payload", Reference: "imported/event"}}}}
	s.Tasks[task.ID] = task
	s.Revision = 1
	reserveIDs(&s)
	resultJSON, _ := json.Marshal(Result{OperationID: "original", StoreID: s.StoreID, Revision: 1})
	retainedReceipt := receipt{ID: "original", Digest: strings.Repeat("a", 64), Result: resultJSON}
	old, err := renderFiles(s, []receipt{retainedReceipt}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := receiptRecordPath(retainedReceipt.ID)
	prior := old[p]
	// Noncanonical but supported YAML spelling must survive intact.
	prior.Data = append([]byte("# Immutable original receipt file\n\n"), []byte(strings.Replace(string(prior.Data), "id: original\n", "id: \"original\"\n", 1))...)
	old[p] = prior
	if _, _, err := decodeFiles(old); err != nil {
		t.Fatalf("valid current layout: %v", err)
	}
	converted, err := renderFiles(s, []receipt{retainedReceipt}, old)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(converted[p].Data, prior.Data) {
		t.Fatalf("rendering altered immutable receipt file: before %q after %q", prior.Data, converted[p].Data)
	}
	if _, ok := converted["history.yaml"]; ok {
		t.Fatal("unexpected shared journal")
	}
	if !bytes.Equal(converted[taskRecordPath(s.Tasks["PROJ-000001"])].Data, old[taskRecordPath(s.Tasks["PROJ-000001"])].Data) {
		t.Fatal("rendering altered task narrative")
	}
	s.Revision = 2
	secondResult, _ := json.Marshal(Result{OperationID: "later", StoreID: s.StoreID, Revision: 2})
	convertedAgain, err := renderFiles(s, []receipt{retainedReceipt, {ID: "later", Digest: strings.Repeat("b", 64), Result: secondResult}}, converted)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(convertedAgain[p].Data, prior.Data) {
		t.Fatal("later operation altered original receipt file bytes")
	}
	decoded, _, err := decodeFiles(converted)
	if err != nil {
		t.Fatalf("retained records unreadable: %v", err)
	}
	if !reflect.DeepEqual(decoded.History, s.History) || !reflect.DeepEqual(decoded.Tasks[task.ID].History, task.History) {
		t.Fatal("round trip changed structured store/task/imported event payloads")
	}
	for name, mutate := range map[string]func(map[string]canonicalFile){
		"task filename": func(f map[string]canonicalFile) {
			f["tasks/wrong.adoc"] = f[taskRecordPath(s.Tasks["PROJ-000001"])]
			delete(f, taskRecordPath(s.Tasks["PROJ-000001"]))
		},
		"receipt filename": func(f map[string]canonicalFile) { f["receipts/wrong.yaml"] = f[p]; delete(f, p) },
		"orphan history": func(f map[string]canonicalFile) {
			f[taskHistoryPath("PROJ-000002")] = canonicalFile{"100644", []byte("[]\n")}
		},
		"unexpected file": func(f map[string]canonicalFile) {
			f["histories/notes.txt"] = canonicalFile{"100644", []byte("unexpected")}
		},
		"receipt unknown field": func(f map[string]canonicalFile) {
			entry := f[p]
			entry.Data = append(entry.Data, []byte("unknown: true\n")...)
			f[p] = entry
		},
		"receipt invalid digest": func(f map[string]canonicalFile) {
			var document receiptDocument
			if err := DecodeYAML(f[p].Data, &document); err != nil {
				t.Fatal(err)
			}
			document.Digest = "bad"
			raw, _ := marshalYAML(document)
			f[p] = canonicalFile{"100644", raw}
		},
		"false additional reservation": func(f map[string]canonicalFile) {
			var marker map[string]any
			_ = unmarshalYAML(f[markerPath].Data, &marker)
			marker["additional_task_reservations"] = map[string]bool{"PROJ-000002": false}
			raw, _ := marshalYAML(marker)
			f[markerPath] = canonicalFile{"100644", raw}
		},
		"unsafe additional reservation": func(f map[string]canonicalFile) {
			var marker map[string]any
			_ = unmarshalYAML(f[markerPath].Data, &marker)
			marker["additional_task_reservations"] = map[string]bool{"../bad": true}
			raw, _ := marshalYAML(marker)
			f[markerPath] = canonicalFile{"100644", raw}
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := maps.Clone(converted)
			mutate(changed)
			if _, _, err := decodeFiles(changed); err == nil {
				t.Fatal("invalid reserved record accepted")
			}
		})
	}
}

func TestRecordLayoutAllocationChecksCommittedRecordsAndSavedPlans(t *testing.T) {
	s := fresh()
	s.ProductID = "PROJ"
	s.Tasks["PROJ-010203"] = Task{ID: "PROJ-010203"}
	s.RemediationPlans = map[string]RemediationPlan{"preview": {ID: "preview", Tasks: []Task{{ID: "PROJ-040506"}}}}
	id, err := allocateTaskID(s, bytes.NewReader([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9}))
	if err != nil || id != "PROJ-070809" {
		t.Fatalf("committed/plan reservation collision: %s %v", id, err)
	}
	for _, path := range []string{"tasks/../outside.adoc", "tasks/legacy-616263.adoc", "tasks/CON.adoc", "tasks/nested/task.adoc"} {
		if _, err := taskIDFromRecordPath(path); err == nil {
			t.Errorf("accepted noncanonical path %s", path)
		}
	}
	id, err = taskIDFromRecordPath("tasks/legacy-434f4e.adoc")
	if err != nil || !strings.EqualFold(id, "CON") {
		t.Fatalf("imported reserved filename: %s %v", id, err)
	}
}

func TestRecordLayoutCommitBackupAndReceiptPreservation(t *testing.T) {
	store, path := newStore(t)
	newTask(t, store, "PROJ-000001")
	authority, retained, receipts := authorityFiles(t, path)
	receiptPath := receiptRecordPath(receipts[0].ID)
	original := retained[receiptPath]
	original.Data = append([]byte("# Retained original receipt\r\n\r\n"), []byte(strings.ReplaceAll(string(original.Data), "\n", "\r\n"))...)
	retained[receiptPath] = original
	oldCommit, err := publishTree(path, authority.Commit, retained, "test retained receipt spelling", "test")
	if err != nil {
		t.Fatal(err)
	}
	if warning := materialize(path, authority.Commit, oldCommit); warning != "" {
		t.Fatal(warning)
	}
	if snapshot := snap(t, store); snapshot.FormatVersion != CanonicalFormatVersion {
		t.Fatalf("observed version %d", snapshot.FormatVersion)
	}
	backupPath := filepath.Join(t.TempDir(), "current.json")
	if err := Backup(path, backupPath); err != nil {
		t.Fatal(err)
	}
	apply(t, store, Request{Action: "task.note", TaskID: "PROJ-000001", Reason: "Supported mutation retains existing receipt"})
	current, files, _ := authorityFiles(t, path)
	if current.Snapshot.FormatVersion != 2 || !bytes.Equal(files[receiptPath].Data, original.Data) {
		t.Fatal("guarded mutation lost format or immutable receipt")
	}
	oldFiles, err := readTree(context.Background(), path, oldCommit)
	if err != nil {
		t.Fatal(err)
	}
	historical, _, err := decodeFiles(oldFiles)
	if err != nil || historical.FormatVersion != CanonicalFormatVersion {
		t.Fatalf("historical commit unreadable after mutation: %d %v", historical.FormatVersion, err)
	}
	backup, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	restoredPath := filepath.Join(t.TempDir(), "restored")
	if err := Restore(restoredPath, bytes.NewReader(backup)); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(restoredPath)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if snapshot := snap(t, restored); snapshot.FormatVersion != CanonicalFormatVersion {
		t.Fatal("backup restore changed the format")
	}
	apply(t, restored, Request{Action: "task.note", TaskID: "PROJ-000001", Reason: "Update restored backup"})
	_, restoredFiles, _ := authorityFiles(t, restoredPath)
	if !bytes.Equal(restoredFiles[receiptPath].Data, original.Data) {
		t.Fatal("restore rendering altered receipt file bytes")
	}
}

func TestRecordLayoutReceiptOnlyReservations(t *testing.T) {
	s := fresh()
	s.ProductID = "PROJ"
	s.Revision = 1
	s.IssuedTaskIDs = map[string]bool{"PROJ-010203": true, "PROJ-040506": true, "PROJ-070809": true}
	raw, _ := json.Marshal(Result{OperationID: "receipt-only", StoreID: s.StoreID, Revision: 1,
		Task:            &Task{ID: "PROJ-010203", Dependencies: []string{"PROJ-FFFFFF"}},
		RelatedTasks:    map[string]Task{"PROJ-040506": {ID: "PROJ-040506"}},
		RemediationPlan: &RemediationPlan{ID: "retired-preview", Tasks: []Task{{ID: "PROJ-070809"}}}})
	receipts := []receipt{{ID: "receipt-only", Digest: strings.Repeat("a", 64), Result: raw}}
	files, err := renderFiles(s, receipts, nil)
	if err != nil {
		t.Fatal(err)
	}
	var marker map[string]any
	if err := unmarshalYAML(files[markerPath].Data, &marker); err != nil {
		t.Fatal(err)
	}
	if extra, exists := marker["additional_task_reservations"]; exists {
		t.Fatalf("receipt-backed reservations persisted as extras: %#v", extra)
	}
	restored, _, err := decodeFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	if restored.IssuedTaskIDs["PROJ-FFFFFF"] {
		t.Fatal("future dependency name was reserved")
	}
	id, err := allocateTaskID(restored, bytes.NewReader([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}))
	if err != nil || id != "PROJ-0A0B0C" {
		t.Fatalf("receipt-only collision: %s %v", id, err)
	}
}

func TestRecordLayoutRejectsUnsupportedFormats(t *testing.T) {
	files, err := renderFiles(fresh(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []int{1, 99} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			changed := maps.Clone(files)
			var meta map[string]any
			if err := unmarshalYAML(changed[markerPath].Data, &meta); err != nil {
				t.Fatal(err)
			}
			meta["format_version"] = version
			raw, err := marshalYAML(meta)
			if err != nil {
				t.Fatal(err)
			}
			changed[markerPath] = canonicalFile{"100644", raw}
			if _, _, err := decodeFiles(changed); err == nil {
				t.Fatal("unsupported format accepted")
			}
			if _, err := decodeStoreMetadata(raw); err == nil {
				t.Fatal("selected inspection accepted unsupported format")
			}
			if _, err := renderFiles(fresh(), nil, changed); err == nil {
				t.Fatal("unsupported format rewritten")
			}
		})
	}
}
