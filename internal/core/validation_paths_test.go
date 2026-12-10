package core

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/mnohe/aplec/internal/processutil"
)

func validationDirectoryLink(t *testing.T, link, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		command := exec.Command("cmd.exe", "/c", "mklink", "/J", link, target)
		processutil.HideWindow(command)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("native junction fixture unavailable: %v %s", err, output)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(link); err != nil {
			t.Error(err)
		}
	})
}

func TestValidationFileRejectsLinkedAncestor(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "records"), 0700); err != nil {
		t.Fatal(err)
	}
	ordinary := []byte("ordinary validation fixture\n")
	if err := os.WriteFile(filepath.Join(root, "records", "ordinary.yaml"), ordinary, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readValidationFile(root, "records/ordinary.yaml")
	if err != nil || !bytes.Equal(got, ordinary) {
		t.Fatalf("normal bounded validation file failed: %v", err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "fixture.yaml"), []byte("inert outside fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linked")
	validationDirectoryLink(t, link, outside)
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("native linked-directory mode=%s is_directory=%v", info.Mode(), info.IsDir())
	if _, err := readValidationFile(root, "linked/fixture.yaml"); err == nil {
		t.Fatal("validation accepted a linked directory ancestor")
	}
}

func TestTaskFileRejectsLinkedAncestor(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "tasks"), 0700); err != nil {
		t.Fatal(err)
	}
	current := Task{ID: "TEST-0001", Title: "ordinary task fixture", State: "planning"}
	snapshot := fresh()
	snapshot.Tasks[current.ID] = current
	raw, err := renderDocument(current, "task", current.ID, current.Title, nil)
	if err != nil {
		t.Fatal(err)
	}
	filename := filepath.Base(TaskRecordPath(current))
	if err := os.WriteFile(filepath.Join(root, "tasks", filename), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if task, data, err := ReadTaskFile(root, snapshot, current.ID); err != nil || task.ID != current.ID || task.Title != current.Title || !bytes.Equal(data, raw) {
		t.Fatalf("normal task record failed: %v", err)
	}
	malformed := []byte("not a canonical task record\n")
	if err := os.WriteFile(filepath.Join(root, "tasks", filename), malformed, 0600); err != nil {
		t.Fatal(err)
	}
	if _, data, err := ReadTaskFile(root, snapshot, current.ID); err == nil || !bytes.Equal(data, malformed) {
		t.Fatal("task decode failure lost original raw content or was accepted")
	}
	linkedRoot := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, filename), raw, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(linkedRoot, "tasks")
	validationDirectoryLink(t, link, outside)
	if _, _, err := ReadTaskFile(linkedRoot, snapshot, current.ID); err == nil {
		t.Fatal("task inspection accepted a linked directory ancestor")
	}
}

func TestMigrationRejectsLinkedRuntimeRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	snapshot := fresh()
	store := &Store{path: root}
	release, _, err := store.guardStoppedRuntime(Request{}, snapshot)
	if release != nil {
		release()
	}
	if err != nil || release == nil {
		t.Fatalf("normal runtime root failed: %v", err)
	}
	linkedStore := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(linkedStore, 0700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	validationDirectoryLink(t, linkedStore+".runtime", outside)
	store.path = linkedStore
	release, _, err = store.guardStoppedRuntime(Request{}, snapshot)
	if release != nil {
		release()
	}
	if err == nil {
		t.Fatal("migration accepted a linked runtime root")
	}
	if _, err := os.Lstat(filepath.Join(outside, "monitor.lock")); !os.IsNotExist(err) {
		t.Fatal("linked runtime root was touched before refusal")
	}
}

func TestExecutionContactIgnoresLinkedRuntimeRoot(t *testing.T) {
	snapshot := fresh()
	claim := &Claim{OperationID: "fixture-claim", SessionID: "fixture-session"}
	current := Task{ID: "TEST-0001", Title: "contact fixture", ExecutionState: "stalled", Claim: claim}
	snapshot.Tasks[current.ID] = current
	snapshot.Queue.Tasks = []string{current.ID}
	originalClaim := *claim
	record, err := json.Marshal(map[string]string{"store_id": snapshot.StoreID, "task_id": current.ID, "claim_operation_id": claim.OperationID, "status": "running"})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(root+".runtime", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root+".runtime", claim.SessionID+".session.json"), record, 0600); err != nil {
		t.Fatal(err)
	}
	observeExecutionContact(root, &snapshot)
	if snapshot.Tasks[current.ID].ExecutionState != "ongoing" || !reflect.DeepEqual(snapshot.Tasks[current.ID].Claim, &originalClaim) {
		t.Fatal("normal matching contact failed or changed its claim")
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, claim.SessionID+".session.json"), record, 0600); err != nil {
		t.Fatal(err)
	}
	linkedRoot := filepath.Join(t.TempDir(), "store")
	validationDirectoryLink(t, linkedRoot+".runtime", outside)
	snapshot.Tasks[current.ID] = current
	observeExecutionContact(linkedRoot, &snapshot)
	if snapshot.Tasks[current.ID].ExecutionState != "stalled" || !reflect.DeepEqual(snapshot.Tasks[current.ID].Claim, &originalClaim) {
		t.Fatal("linked runtime root supplied contactability or changed the claim")
	}
}
