package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func portableLegacy(t *testing.T) ([]byte, Snapshot, Request, Result) {
	t.Helper()
	task := Task{ID: "OLD-1", ProjectID: "OLD", Title: "Historical", State: "planning", Scope: "Original multiline purpose\nwith a second line.\n"}
	req := Request{OperationID: "legacy-note", Action: "task.note", ActorID: "owner", TaskID: task.ID, Reason: "Original receipt"}
	event := Event{OperationID: req.OperationID, Action: req.Action, ActorID: req.ActorID, TaskID: task.ID, Reason: req.Reason, Revision: 1}
	task.History = []Event{event}
	s := Snapshot{SchemaVersion: 1, StoreID: "legacy-store", Revision: 1, Projects: map[string]Project{"OLD": {ID: "OLD", Title: "Legacy"}}, Stages: map[string]Stage{}, Tasks: map[string]Task{task.ID: task}, Actors: map[string]Actor{"owner": {ID: "owner", Kind: "human"}}, History: []Event{event}}
	result := Result{OperationID: req.OperationID, StoreID: s.StoreID, Revision: s.Revision, Action: req.Action, Task: &task}
	encoded, _ := json.Marshal(req)
	sum := sha256.Sum256(encoded)
	resultRaw, _ := json.Marshal(result)
	raw, _ := json.Marshal(backup{Format: "aplec-backup/1", Snapshot: s, Receipts: []receipt{{ID: req.OperationID, Digest: hex.EncodeToString(sum[:]), Result: resultRaw}}})
	return raw, s, req, result
}
func readPortableBackup(t *testing.T, path string) backup {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var b backup
	if err = json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	return b
}
func TestCanonicalBackupPreservesExactBodiesResourcesAndRetry(t *testing.T) {
	legacy, _, req, expected := portableLegacy(t)
	source := filepath.Join(t.TempDir(), "canonical-store")
	if err := Restore(source, bytes.NewReader(legacy)); err != nil {
		t.Fatal(err)
	}
	publishTestFiles(t, source, func(files map[string]canonicalFile) {
		name := taskRecordPath(Task{ID: "OLD-1", ProjectID: "OLD"})
		f := files[name]
		f.Data = append(f.Data, []byte("\n== Human research\n\nKeep these notes byte for byte.\n")...)
		files[name] = f
		files["research/data.bin"] = canonicalFile{"100755", []byte{0, 1, 2, 255}}
		files["research/direction.adoc"] = canonicalFile{"100644", []byte("= Project direction\n\nUnmanaged research.\n")}
	})
	before, files, _ := authorityFiles(t, source)
	indexBefore, _ := os.ReadFile(filepath.Join(source, ".git", "index"))
	target := filepath.Join(t.TempDir(), "backup.json")
	if err := Backup(source, target); err != nil {
		t.Fatal(err)
	}
	b := readPortableBackup(t, target)
	if b.Format != "aplec-backup/2" || !sameSemantic(files, b.Files) {
		t.Fatal("backup lost opaque blobs, modes or exact bodies")
	}
	raw, _ := os.ReadFile(target)
	restored := filepath.Join(t.TempDir(), "restored")
	if err := Restore(restored, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	_, restoredFiles, _ := authorityFiles(t, restored)
	if !sameSemantic(files, restoredFiles) {
		t.Fatal("restore changed canonical blob evidence")
	}
	store, err := Open(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	got, err := store.Apply(req)
	if err != nil || !sameSemantic(got, expected) {
		t.Fatalf("legacy original receipt did not replay: %+v %v", got, err)
	}
	after, afterFiles, _ := authorityFiles(t, source)
	indexAfter, _ := os.ReadFile(filepath.Join(source, ".git", "index"))
	if before.Commit != after.Commit || !sameSemantic(files, afterFiles) || !bytes.Equal(indexBefore, indexAfter) {
		t.Fatal("backup changed source authority or index")
	}
}
func TestCanonicalBackupIgnoresDirtyWorktreeAndOtherBranches(t *testing.T) {
	store, path := newStore(t)
	newTask(t, store, "PROJ-0001")
	before, files, _ := authorityFiles(t, path)
	taskPath := taskRecordPath(before.Snapshot.Tasks["PROJ-0001"])
	if err := os.WriteFile(filepath.Join(path, filepath.FromSlash(taskPath)), []byte("Uncommitted human text"), 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "snapshot.json")
	if err := Backup(path, output); err != nil {
		t.Fatal(err)
	}
	b := readPortableBackup(t, output)
	if !sameSemantic(files, b.Files) || !sameSemantic(before.Snapshot, b.Snapshot) {
		t.Fatal("worktree edits replaced committed backup state")
	}
	after, _ := os.ReadFile(filepath.Join(path, filepath.FromSlash(taskPath)))
	if string(after) != "Uncommitted human text" {
		t.Fatal("backup overwrote dirty body")
	}
}
func TestCanonicalBackupRejectsInvalidSourcesWithoutWriting(t *testing.T) {
	for _, kind := range []string{"absent", "empty", "legacy-file", "unsupported"} {
		t.Run(kind, func(t *testing.T) {
			source := filepath.Join(t.TempDir(), "source")
			var before []byte
			switch kind {
			case "empty":
				if err := os.Mkdir(source, 0700); err != nil {
					t.Fatal(err)
				}
			case "legacy-file":
				before = []byte("SQLite format 3\x00historical")
				if err := os.WriteFile(source, before, 0600); err != nil {
					t.Fatal(err)
				}
			case "unsupported":
				store, err := Open(source)
				if err != nil {
					t.Fatal(err)
				}
				store.Close()
				publishTestFiles(t, source, func(files map[string]canonicalFile) {
					f := files[markerPath]
					f.Data = bytes.Replace(f.Data, []byte("format_version: 1"), []byte("format_version: 99"), 1)
					files[markerPath] = f
				})
			}
			target := filepath.Join(t.TempDir(), "backup.json")
			if err := Backup(source, target); err == nil {
				t.Fatal("invalid source accepted")
			}
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Fatal("failed backup created output")
			}
			if kind == "absent" {
				if _, err := os.Stat(source); !os.IsNotExist(err) {
					t.Fatal("backup initialized source")
				}
			}
			if kind == "legacy-file" {
				after, _ := os.ReadFile(source)
				if !bytes.Equal(before, after) {
					t.Fatal("legacy evidence mutated")
				}
			}
		})
	}
}
func TestCanonicalBackupNeverOverwritesAndRestoreRefusesRace(t *testing.T) {
	store, path := newStore(t)
	target := filepath.Join(t.TempDir(), "existing.json")
	sentinel := []byte("Existing backup")
	if err := os.WriteFile(target, sentinel, 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.Backup(target); err == nil {
		t.Fatal("backup overwrote existing destination")
	}
	after, _ := os.ReadFile(target)
	if !bytes.Equal(after, sentinel) {
		t.Fatal("existing output changed")
	}
	if err := Backup(path, path); err == nil {
		t.Fatal("backup overwrote source directory")
	}
	legacy, _, _, _ := portableLegacy(t)
	destination := filepath.Join(t.TempDir(), "race")
	err := restore(destination, bytes.NewReader(legacy), func(stage string) {
		if stage == "before_publish" {
			if err := os.Mkdir(destination, 0700); err != nil {
				t.Fatal(err)
			}
		}
	})
	if err == nil {
		t.Fatal("restore replaced concurrently-created empty directory")
	}
	entries, _ := os.ReadDir(destination)
	if len(entries) != 0 {
		t.Fatal("concurrent destination changed")
	}
}
func TestLegacyBackupWithExecutionBindingsRequiresExplicitMigration(t *testing.T) {
	raw, snapshot, _, _ := portableLegacy(t)
	var b backup
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	task := snapshot.Tasks["OLD-1"]
	task.SessionID = "retained-native"
	task.Sessions = map[string]string{"owner": "retained-native"}
	b.Snapshot.Tasks[task.ID] = task
	raw, _ = json.Marshal(b)
	destination := filepath.Join(t.TempDir(), "not-created")
	if err := Restore(destination, bytes.NewReader(raw)); err == nil {
		t.Fatal("legacy continuation silently rebound")
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatal("refused migration created destination")
	}
}
