package logs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func put(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}
func textFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}
func sourceTree(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	result := map[string][32]byte{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			result[relative+"/"] = [32]byte{}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		result[relative] = sha256.Sum256(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func fixture(t *testing.T) (string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store")
	s, err := core.OpenProduct(path, "DEMO")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, req := range []core.Request{{OperationID: "task", ExecutionKey: "owner", Action: "task.create", Task: &core.Task{ID: "DEMO-000001", Project: "DEMO", Title: "Fixture task"}}} {
		if _, err = s.Apply(req); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return path, snapshot.StoreID
}
func provider(t *testing.T, path, storeID, session, role, name, inv string) {
	t.Helper()
	root := path + ".runtime"
	put(t, filepath.Join(root, session+".session.json"), runner.Session{StoreID: storeID, TaskID: "DEMO-000001", Project: "DEMO", SessionID: session, Role: role, ExecutionKey: "owner", Attempt: 1, Status: "exited", LogPath: filepath.Join(root, session+".1.log")})
	textFile(t, filepath.Join(root, session+".1.log"), "runner retained output\n")
	dir := filepath.Join(root, session+".agent")
	put(t, filepath.Join(dir, "native.json"), nativeRecord{Version: 1, StoreID: storeID, TaskID: "DEMO-000001", SessionID: session, Role: role, ExecutionKey: "owner", Provider: name, Invocation: inv})
	put(t, filepath.Join(dir, inv+".json"), invocationRecord{ID: inv, Status: "complete"})
	textFile(t, filepath.Join(dir, inv+".stdout.jsonl"), "")
	textFile(t, filepath.Join(dir, inv+".stderr.log"), "")
}
func contains(events []Event, part string) bool {
	for _, e := range events {
		if strings.Contains(e.Message, part) {
			return true
		}
	}
	return false
}

func TestBothProvidersHistoricalFailuresAndCanonicalSeparation(t *testing.T) {
	path, id := fixture(t)
	provider(t, path, id, "codex-session", "implementer", "codex", "first")
	provider(t, path, id, "claude-session", "verifier", "claude", "verify")
	codex := filepath.Join(path+".runtime", "codex-session.agent")
	textFile(t, filepath.Join(codex, "first.stdout.jsonl"), "{\"type\":\"item.completed\",\"item\":{\"type\":\"command_execution\",\"command\":\"go test ./...\",\"exit_code\":1,\"aggregated_output\":\"historical failure\"}}\n{\"type\":\"turn.completed\"}\n{\"type\":\"future.kind\",\"message\":\"unknown retained\"}\n")
	claude := filepath.Join(path+".runtime", "claude-session.agent")
	textFile(t, filepath.Join(claude, "verify.stdout.jsonl"), "{\"type\":\"user\",\"message\":{\"content\":[{\"type\":\"tool_result\",\"is_error\":true,\"content\":\"permission denied\"}]}}\n{\"type\":\"result\",\"subtype\":\"success\",\"structured_output\":{\"outcome\":\"passed\",\"summary\":\"later passed\"}}\n")
	textFile(t, filepath.Join(claude, "verify.stderr.log"), "provider stderr remains visible\n")
	events, err := Read(Options{Stores: []string{path}, Tail: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"historical failure", "permission denied", "later passed", "provider stderr", "unknown retained", "task.create"} {
		if !contains(events, want) {
			t.Fatalf("missing %s: %+v", want, events)
		}
	}
	for _, e := range events {
		if e.Kind == "codex.turn.completed" && e.Canonical {
			t.Fatal("provider success labelled canonical completion")
		}
		if e.Canonical && (e.Role != "" || e.SessionID != "") {
			t.Fatal("invented canonical session binding")
		}
	}
	filtered, err := Read(Options{Stores: []string{path}, Roles: []string{"verifier"}, Sessions: []string{"claude-session"}, Tail: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if contains(filtered, "historical failure") || !contains(filtered, "permission denied") || !contains(filtered, "task.create") {
		t.Fatal("selector intersection or unbound canonical history incorrect")
	}
}

func TestQualifiedCopiesForeignMetadataAndExpectedIdentity(t *testing.T) {
	path, id := fixture(t)
	provider(t, path, id, "session", "implementer", "codex", "inv")
	portable := filepath.Join(t.TempDir(), "copy.json")
	if err := core.Backup(path, portable); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(portable)
	copyPath := filepath.Join(t.TempDir(), "restored")
	if err := core.Restore(copyPath, bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	provider(t, copyPath, id, "session", "implementer", "codex", "inv")
	textFile(t, filepath.Join(path+".runtime", "session.agent", "inv.stderr.log"), "original only\n")
	textFile(t, filepath.Join(copyPath+".runtime", "session.agent", "inv.stderr.log"), "restored only\n")
	events, err := Read(Options{Stores: []string{copyPath}, ExpectedStoreIDs: map[string]string{copyPath: id}, Tail: 1000})
	if err != nil || contains(events, "original only") || !contains(events, "restored only") {
		t.Fatalf("restored identity routing: %v %+v", err, events)
	}
	wrong, err := Read(Options{Stores: []string{copyPath}, ExpectedStoreIDs: map[string]string{copyPath: "replaced"}, Tail: 1000})
	if !errors.Is(err, ErrInspection) || contains(wrong, "restored only") {
		t.Fatal("expected identity ignored")
	}
	put(t, filepath.Join(copyPath+".runtime", "foreign.session.json"), runner.Session{StoreID: "foreign", TaskID: "DEMO-000001", Project: "DEMO", SessionID: "foreign", Role: "implementer", Attempt: 1})
	partial, err := Read(Options{Stores: []string{copyPath, path}, Tail: 1000})
	if !errors.Is(err, ErrInspection) || !contains(partial, "foreign") || !contains(partial, "original only") {
		t.Fatalf("bad metadata hid healthy sources: %v", err)
	}
}

func TestFollowPartialNewInvocationReplacementAndCancellation(t *testing.T) {
	path, id := fixture(t)
	provider(t, path, id, "session", "implementer", "codex", "one")
	root := filepath.Join(path+".runtime", "session.agent")
	output := filepath.Join(root, "one.stdout.jsonl")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan Event, 256)
	done := make(chan error, 1)
	ready := make(chan struct{})
	go func() {
		done <- observe(ctx, Options{Stores: []string{path}, Follow: true, Tail: 0, PollInterval: 10 * time.Millisecond, onReady: func() { close(ready) }}, func(e Event) error { events <- e; return nil })
	}()
	// Each scan reads the Git authority before tailing files. Allow for Git
	// contention during subscription and delivery in the full integration suite.
	const scanTimeout = 30 * time.Second
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("follow ended before subscription: %v", err)
	case <-time.After(scanTimeout):
		t.Fatal("follow subscription did not initialize")
	}
	appendOutput := func(text string) {
		f, err := os.OpenFile(output, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(text)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	appendOutput("{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"partial arrived\"")
	time.Sleep(40 * time.Millisecond)
	for len(events) > 0 {
		e := <-events
		if strings.Contains(e.Message, "partial arrived") {
			t.Fatal("parsed incomplete JSON")
		}
	}
	appendOutput("}}\n")
	await := func(want string) {
		t.Helper()
		timeout := time.NewTimer(scanTimeout)
		defer timeout.Stop()
		for {
			select {
			case e := <-events:
				if strings.Contains(e.Message, want) {
					return
				}
			case err := <-done:
				t.Fatalf("follow ended before emitting %q: %v", want, err)
			case <-timeout.C:
				t.Fatalf("follow did not emit %s", want)
			}
		}
	}
	await("partial arrived")
	textFile(t, output, "{\"type\":\"error\",\"message\":\"truncated replacement\"}\n")
	await("truncated replacement")
	put(t, filepath.Join(root, "two.json"), invocationRecord{ID: "two", Status: "error", Error: "new invocation timeout"})
	textFile(t, filepath.Join(root, "two.stdout.jsonl"), "{\"type\":\"turn.failed\",\"message\":\"new invocation failed\"}\n")
	textFile(t, filepath.Join(root, "two.stderr.log"), "")
	await("new invocation failed")
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation blocked")
	}
}

func TestPartialProviderJSONWaitsForItsNewlineAcrossReads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	textFile(t, path, `{"type":"item.completed","item":{"type":"agent_message","text":"split provider event"`)
	src := source{base: Event{SourcePath: path, Provider: "codex", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}, json: true}
	state := fileState{}
	first := state.read(context.Background(), src, false, true, 10, false)
	if len(first) != 0 {
		t.Fatalf("incomplete JSON was emitted: %+v", first)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("}}\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	second := state.read(context.Background(), src, false, true, 10, false)
	if len(second) != 1 || second[0].Partial || !strings.Contains(second[0].Message, "split provider event") {
		t.Fatalf("split event was lost or parsed too early: %+v", second)
	}
}

func TestBoundsTailPartialAndReadOnlyFailures(t *testing.T) {
	path, id := fixture(t)
	provider(t, path, id, "session", "implementer", "codex", "one")
	file := filepath.Join(path+".runtime", "session.agent", "one.stdout.jsonl")
	textFile(t, file, strings.Repeat("x", MaxLineBytes+1)+"\n{\"type\":\"turn.completed\"}\n{\"type\":\"error\",\"message\":\"unterminated\"}")
	before := sourceTree(t, filepath.Dir(path))
	sourceBefore, _ := os.ReadFile(file)
	events, err := Read(Options{Stores: []string{path}, Tail: 1000})
	if err == nil || !contains(events, "exceeds") || !contains(events, "unterminated") {
		t.Fatalf("bounded errors invisible: %v %+v", err, events)
	}
	partial := false
	for _, e := range events {
		partial = partial || e.Partial
	}
	if !partial {
		t.Fatal("unterminated final line not labelled")
	}
	after := sourceTree(t, filepath.Dir(path))
	sourceAfter, _ := os.ReadFile(file)
	if !reflect.DeepEqual(before, after) || !bytes.Equal(sourceBefore, sourceAfter) {
		t.Fatal("inspection changed evidence")
	}
	if _, err = os.Stat(filepath.Join(path+".runtime", "monitor.lock")); !os.IsNotExist(err) {
		t.Fatal("inspection acquired or created monitor ownership")
	}
	small, err := Read(Options{Stores: []string{path}, Tail: 1})
	if !errors.Is(err, ErrInspection) {
		t.Fatal("source bound not reported")
	}
	regular := 0
	for _, e := range small {
		if e.Kind != "diagnostic" {
			regular++
		}
	}
	if regular != 1 {
		t.Fatalf("tail not global: %d", regular)
	}
	missing := filepath.Join(t.TempDir(), "absent")
	if _, err = Read(Options{Stores: []string{missing}, Tail: 10}); !errors.Is(err, ErrInspection) {
		t.Fatal("missing store hidden")
	}
	if _, err = os.Stat(missing + ".runtime"); !os.IsNotExist(err) {
		t.Fatal("inspection created runtime directory")
	}
}

func TestInvalidSelectorsAndTerminalControls(t *testing.T) {
	for _, o := range []Options{{Tail: 10}, {Stores: []string{"x"}, Tail: -1}, {Stores: []string{"x"}, Tail: 10001}, {Stores: []string{"x"}, Roles: []string{"supervisor"}}, {Stores: []string{"x"}, Projects: []string{""}}, {Stores: []string{"x"}, Format: "html"}} {
		if _, err := Read(o); err == nil {
			t.Fatalf("accepted %+v", o)
		}
	}
	var output bytes.Buffer
	e := Event{StorePath: "source\x1b[2J", TaskID: "task\nspoof", Message: "denied\x1b[31m\rspoof", SourcePath: "log", Kind: "provider.stderr", Level: "error"}
	if err := render(&output, Options{Format: "text"}, e); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(output.String(), "\x1b\r") {
		t.Fatal("terminal controls leaked")
	}
	if fmt.Sprint(ErrInspection) == "" {
		t.Fatal("inspection error lacks explanation")
	}
}

func TestImmutableAuthorityIdentityAndMissingRefAreVisibleAndReadOnly(t *testing.T) {
	path, id := fixture(t)
	events, err := Read(Options{Stores: []string{path}, Tail: 1000})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Canonical {
			found = true
			if event.StoreID != id || event.AuthorityRef != core.AuthorityRef || event.AuthorityCommit == "" || event.SnapshotRevision < event.Revision {
				t.Fatalf("canonical observation lacks immutable authority: %+v", event)
			}
		}
	}
	if !found {
		t.Fatal("fixture has no canonical history")
	}
	if output, err := exec.Command("git", "-C", path, "update-ref", "-d", core.AuthorityRef).CombinedOutput(); err != nil {
		t.Fatalf("remove disposable authority ref: %v %s", err, output)
	}
	before := sourceTree(t, filepath.Dir(path))
	events, err = Read(Options{Stores: []string{path}, Tail: 1000})
	if !errors.Is(err, ErrInspection) || !contains(events, "read datastore") {
		t.Fatalf("missing authority appeared healthy: %v %+v", err, events)
	}
	if !reflect.DeepEqual(before, sourceTree(t, filepath.Dir(path))) {
		t.Fatal("failed authority inspection changed store files")
	}
}

func TestExpectedIdentityKeysAreCanonicalized(t *testing.T) {
	path, _ := fixture(t)
	spelling := path + string(filepath.Separator) + ".." + string(filepath.Separator) + filepath.Base(path)
	_, err := Read(Options{Stores: []string{path}, ExpectedStoreIDs: map[string]string{spelling: "foreign"}, Tail: 1000})
	if !errors.Is(err, ErrInspection) {
		t.Fatal("equivalent expected-identity path bypassed StoreID restriction")
	}
}

func TestUncommittedProjectionDoesNotReplaceCanonicalLogHistory(t *testing.T) {
	path, id := fixture(t)
	if err := os.WriteFile(filepath.Join(path, "store.yaml"), []byte("uncommitted replacement\n"), 0600); err != nil {
		t.Fatal(err)
	}
	before := sourceTree(t, filepath.Dir(path))
	events, err := Read(Options{Stores: []string{path}, Tail: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(events, "task.create") || !contains(events, "checkout") {
		t.Fatalf("projection warning or canonical history lost: %+v", events)
	}
	for _, event := range events {
		if event.Canonical && event.StoreID != id {
			t.Fatal("local projection supplied canonical identity")
		}
	}
	if !reflect.DeepEqual(before, sourceTree(t, filepath.Dir(path))) {
		t.Fatal("logs repaired or changed local projection")
	}
}

func TestReadContextHonorsCancellationWithoutFilesystemWork(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "unselected-store")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	events, err := ReadContext(ctx, Options{Stores: []string{missing}, Tail: 10})
	if !errors.Is(err, context.Canceled) || len(events) != 0 {
		t.Fatalf("canceled snapshot produced observations: %v %+v", err, events)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("canceled inspection touched the filesystem", err)
	}
}
