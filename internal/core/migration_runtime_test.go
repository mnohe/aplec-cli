package core

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func migrationRuntimeFile(t *testing.T, path string, value any) []byte {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestIdentifierMigrationRejectsSymlinkRuntimeAlias(t *testing.T) {
	s, path := newStore(t)
	alias := filepath.Join(filepath.Dir(path), "alias.db")
	if err := os.Symlink(path, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	other := *s
	other.path = alias
	release, _, err := other.guardIDMigration(Request{}, snap(t, s))
	if release != nil {
		release()
	}
	if err == nil || !strings.Contains(err.Error(), "alias") {
		t.Fatalf("aliased store did not fail before choosing a different runtime root: %v", err)
	}
}

func TestProjectOnlyMigrationRetiresOlderNativeSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	apply(t, s, Request{Action: "actor.register", Actor: &Actor{ID: "human", Kind: "human"}})
	apply(t, s, Request{Action: "actor.register", Actor: &Actor{ID: "worker", Kind: "agent"}})
	imported := fresh()
	imported.Projects = map[string]Project{"OLD": {ID: "OLD", Title: "Legacy project"}}
	imported.Tasks = map[string]Task{"NEXT-0001": {ID: "NEXT-0001", ProjectID: "OLD", Title: "Existing task", State: "planning", Scope: "Bounded work", Steps: []string{"implement"}, AcceptanceCriteria: []string{"checked"}}}
	apply(t, s, Request{Action: "import", ExpectedRevision: revision(t, s), Snapshot: &imported})
	snapshot := snap(t, s)
	root := path + ".runtime"
	migrationRuntimeFile(t, filepath.Join(root, "older-session.agent", "native.json"), map[string]any{"store_id": snapshot.StoreID, "task_id": "NEXT-0001", "session_id": "older-session"})
	apply(t, s, Request{Action: "ids.migrate", ExpectedRevision: &snapshot.Revision, Reason: "Explicitly retire all old continuations", IDMigration: &IDMigrationPlan{Projects: map[string]string{"OLD": "NEXT"}, RetireContinuations: true}})
	after := snap(t, s)
	if after.Tasks["NEXT-0001"].ProjectID != "NEXT" || !retiredSession(after, "older-session") {
		t.Fatal("project-only migration failed to retire older runtime identity")
	}
	ready(t, s, "NEXT-0001")
	_, err = s.Apply(Request{OperationID: "stale-native-session", Action: "task.claim", TaskID: "NEXT-0001", ActorID: "worker", SessionID: "older-session", Role: "implementer"})
	if err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("old native session could be reclaimed after project-only migration: %v", err)
	}
	apply(t, s, Request{Action: "task.claim", TaskID: "NEXT-0001", ActorID: "worker", SessionID: "fresh-explicit-session", Role: "implementer"})
}

func TestIdentifierMigrationRuntimeQuiescence(t *testing.T) {
	for _, mode := range []string{"monitor-lock", "provider-lock", "running", "uncertain", "foreign", "live-exited", "pending-outcome", "unreceipted-error", "closed"} {
		t.Run(mode, func(t *testing.T) {
			s, path := newStore(t)
			newTask(t, s, "PROJ-0001")
			snapshot := snap(t, s)
			req := Request{OperationID: "migrate-runtime", Action: "ids.migrate", ActorID: "human", ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit, Reason: "reviewed stopped-work migration", IDMigration: &IDMigrationPlan{Projects: map[string]string{"PROJ": "NEXT"}, Tasks: map[string]string{"PROJ-0001": "NEXT-ABCD"}, RetireContinuations: true}}
			root := path + ".runtime"
			if err := os.MkdirAll(root, 0700); err != nil {
				t.Fatal(err)
			}
			record := map[string]any{"store_id": snapshot.StoreID, "task_id": "PROJ-0001", "session_id": "saved-session", "status": "exited", "pid": 0}
			switch mode {
			case "running", "uncertain":
				record["status"] = mode
			case "foreign":
				record["store_id"] = "different-store"
			case "live-exited":
				record["pid"] = os.Getpid()
			}
			sessionPath := filepath.Join(root, "saved-session.session.json")
			originalSession := migrationRuntimeFile(t, sessionPath, record)
			agentDir := filepath.Join(root, "saved-session.agent")
			migrationRuntimeFile(t, filepath.Join(agentDir, "native.json"), map[string]any{"store_id": snapshot.StoreID, "task_id": "PROJ-0001", "session_id": "saved-session", "invocation": "saved-invocation"})
			invocation := map[string]any{"id": "saved-invocation", "status": "applied", "receipt": map[string]any{"operation_id": "original-operation"}}
			if mode == "pending-outcome" {
				invocation["status"] = "final"
				delete(invocation, "receipt")
				invocation["outcome"] = map[string]any{"outcome": "submitted"}
			}
			if mode == "unreceipted-error" {
				invocation["status"] = "error"
				delete(invocation, "receipt")
				invocation["outcome"] = map[string]any{"outcome": "submitted"}
			}
			invocationPath := filepath.Join(agentDir, "saved-invocation.json")
			originalInvocation := migrationRuntimeFile(t, invocationPath, invocation)
			var held *os.File
			var err error
			if mode == "monitor-lock" {
				held, err = migrationLock(filepath.Join(root, "monitor.lock"))
			}
			if mode == "provider-lock" {
				held, err = migrationLock(filepath.Join(agentDir, "session.lock"))
			}
			if err != nil {
				t.Fatal(err)
			}
			if held != nil {
				defer held.Close()
			}
			result, err := s.Apply(req)
			if mode == "closed" {
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := snap(t, s).Tasks["NEXT-ABCD"]; !ok {
					t.Fatal("quiescent migration did not apply")
				}
				if !retiredSession(snap(t, s), "saved-session") {
					t.Fatal("older runtime session absent from task pointers was not retired")
				}
				// Receipt-first replay still works while a later monitor owns the runtime.
				lock, e := migrationLock(filepath.Join(root, "monitor.lock"))
				if e != nil {
					t.Fatal(e)
				}
				defer lock.Close()
				again, e := s.Apply(req)
				if e != nil {
					t.Fatal(e)
				}
				a, _ := json.Marshal(result)
				b, _ := json.Marshal(again)
				if !bytes.Equal(a, b) {
					t.Fatal("migration retry changed original receipt")
				}
			} else {
				expected := map[string]string{
					"monitor-lock": "stopped monitors", "provider-lock": "stopped provider session",
					"running": "resolved runtime session", "uncertain": "resolved runtime session",
					"foreign": "foreign or invalid runtime session", "live-exited": "live or uninspectable worker",
					"pending-outcome": "unreceipted provider outcome", "unreceipted-error": "unreceipted provider outcome",
				}[mode]
				if err == nil || !strings.Contains(err.Error(), expected) {
					t.Fatalf("expected %s runtime guard, got %v", expected, err)
				}
				after := snap(t, s)
				if after.Revision != snapshot.Revision {
					t.Fatal("failed preflight committed state")
				}
				if _, ok := after.Tasks["PROJ-0001"]; !ok {
					t.Fatal("failed preflight changed identity")
				}
			}
			current, e := os.ReadFile(sessionPath)
			if e != nil || !bytes.Equal(originalSession, current) {
				t.Fatal("migration rewrote saved session evidence")
			}
			current, e = os.ReadFile(invocationPath)
			if e != nil || !bytes.Equal(originalInvocation, current) {
				t.Fatal("migration rewrote saved provider outcome")
			}
		})
	}
}
