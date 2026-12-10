package core

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func portableGitFixture(t *testing.T) ([]byte, Snapshot, Request, Result) {
	t.Helper()
	store, path := newStore(t)
	apply(t, store, Request{Action: "task.create", Task: &Task{ID: "PROJ-000001", Title: "Historical", Scope: "Original multiline purpose\nwith a second line.\n"}})
	req := Request{OperationID: "original-note", Action: "task.note", TaskID: "PROJ-000001", Reason: "Original receipt"}
	result, err := store.Apply(req)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "native.json")
	if err := Backup(path, target); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	return raw, snap(t, store), req, result
}

type inspectedBackup struct {
	Format   string
	Snapshot Snapshot
	Files    map[string]canonicalFile
}

func readPortableBackup(t *testing.T, path string) inspectedBackup {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := decodeBackup(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	if err := unpackBackup(repo, b); err != nil {
		t.Fatal(err)
	}
	authority, files, _ := authorityFiles(t, repo)
	return inspectedBackup{b.Format, authority.Snapshot, files}
}
func TestCanonicalBackupPreservesExactBodiesResourcesAndRetry(t *testing.T) {
	legacy, _, req, expected := portableGitFixture(t)
	source := filepath.Join(t.TempDir(), "canonical-store")
	if err := Restore(source, bytes.NewReader(legacy)); err != nil {
		t.Fatal(err)
	}
	publishTestFiles(t, source, func(files map[string]canonicalFile) {
		name := taskRecordPath(Task{ID: "PROJ-000001", Project: "OLD"})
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
	if b.Format != "aplec-backup/1" || !sameSemantic(files, b.Files) {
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
	newTask(t, store, "PROJ-000001")
	before, files, _ := authorityFiles(t, path)
	taskPath := taskRecordPath(before.Snapshot.Tasks["PROJ-000001"])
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
	for _, kind := range []string{"absent", "empty", "legacy-file", "unsupported", "development-format"} {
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
			case "unsupported", "development-format":
				store, err := OpenProduct(source, "BACKUP")
				if err != nil {
					t.Fatal(err)
				}
				store.Close()
				publishTestFiles(t, source, func(files map[string]canonicalFile) {
					f := files[markerPath]
					version := "format_version: 99"
					if kind == "development-format" {
						version = "format_version: 1"
					}
					f.Data = bytes.Replace(f.Data, []byte("format_version: 2"), []byte(version), 1)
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
	legacy, _, _, _ := portableGitFixture(t)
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
func TestRestoreRejectsSnapshotEnvelopeWithoutCreatingDestination(t *testing.T) {
	raw := []byte(`{"format":"aplec-backup/1","snapshot":{"schema_version":1}}`)
	destination := filepath.Join(t.TempDir(), "not-created")
	if err := Restore(destination, bytes.NewReader(raw)); err == nil {
		t.Fatal("snapshot envelope accepted")
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatal("refused backup created destination")
	}
}
