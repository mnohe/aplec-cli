package core

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"
)

type zeroRandom struct{}

func (zeroRandom) Read(b []byte) (int, error) { clear(b); return len(b), nil }

func TestImportedTaskReferenceIsIndependentOfGrouping(t *testing.T) {
	s := Snapshot{ProductID: "IR"}
	for _, label := range []string{"", "Commercial Android", "Observability"} {
		task := Task{ID: "SOURCE-1234", Project: label, IDProfile: "imported-v1"}
		s.Tasks = map[string]Task{task.ID: task}
		if s.TaskReference(task) != task.ID || s.ResolveTaskID(task.ID) != task.ID {
			t.Fatal("grouping changed retained source identity")
		}
	}
}

func TestNativeIDsAndAtomicReceiptAllocation(t *testing.T) {
	s, _ := newStore(t)
	for _, id := range []string{"PROJ-1", "PROJ-abcd", "PROJ-12345", "NOPE-ABCDEF", "PROJ-G00000"} {
		rejects(t, s, Request{Action: "task.create", ExecutionKey: "human", Task: &Task{ID: id, Title: "Invalid"}})
	}
	first := apply(t, s, Request{Action: "task.create", Task: &Task{ID: "PROJ-000000", Title: "Reserved"}})
	apply(t, s, Request{Action: "task.cancel", TaskID: first.Task.ID, Reason: "Retain the permanent ID"})
	s.taskIDRandom = bytes.NewReader([]byte{0, 0, 0, 0, 0, 1})
	req := Request{OperationID: "allocated-retry", ExecutionKey: "human", Action: "task.create", Task: &Task{Title: "Allocated"}}
	got := apply(t, s, req)
	if got.Task.ID != "PROJ-000001" || req.Task.ID != "" {
		t.Fatal("collision retry or caller isolation failed")
	}
	apply(t, s, Request{Action: "task.note", TaskID: got.Task.ID, Reason: "Later change"})
	if again := apply(t, s, req); !reflect.DeepEqual(got, again) {
		t.Fatal("exact retry changed the allocation receipt")
	}
	state := snap(t, s)
	delete(state.Tasks, first.Task.ID)
	if _, err := allocateTaskID(state, zeroRandom{}); err == nil {
		t.Fatal("an absent record released its permanently issued ID")
	}
	apply(t, s, Request{Action: "task.create", Task: &Task{ID: "PROJ-0123456", Title: "Longer explicit identity"}})
}

func TestConcurrentAutomaticCreates(t *testing.T) {
	s, path := newStore(t)
	const writers = 8
	var wg sync.WaitGroup
	results := make(chan Result, writers)
	failures := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			store, err := Open(path)
			if err != nil {
				failures <- err
				return
			}
			defer store.Close()
			store.taskIDRandom = rand.Reader
			result, err := store.Apply(Request{OperationID: fmt.Sprintf("create-%d", i), ExecutionKey: "human", Action: "task.create", Task: &Task{Title: "Concurrent work"}})
			if err != nil {
				failures <- err
			} else {
				results <- result
			}
		}(i)
	}
	wg.Wait()
	close(results)
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	seen := map[string]bool{}
	for result := range results {
		if seen[result.Task.ID] {
			t.Fatal("duplicate published identity")
		}
		seen[result.Task.ID] = true
	}
	if len(seen) != writers || len(snap(t, s).Tasks) != writers {
		t.Fatal("concurrent creation lost work")
	}
}

func TestMigrationPreservesEvidenceAndRewritesCurrentReferences(t *testing.T) {
	s, _ := newStore(t)
	create := Request{OperationID: "original-create", ExecutionKey: "human", Action: "task.create", Task: &Task{ID: "PROJ-000001", Title: "Original"}}
	receipt := apply(t, s, create)
	newTask(t, s, "PROJ-000002", "PROJ-000001")
	before := snap(t, s)
	history, _ := json.Marshal(before.Tasks["PROJ-000001"].History)
	result := apply(t, s, Request{OperationID: "rename", Action: "ids.migrate", ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Reviewed source identity alignment", IDMigration: &IDMigrationPlan{Tasks: map[string]string{"PROJ-000001": "PROJ-100001"}}})
	after := snap(t, s)
	retained, _ := json.Marshal(after.Tasks["PROJ-100001"].History)
	if !bytes.Equal(history, retained) || after.Tasks["PROJ-000002"].Dependencies[0] != "PROJ-100001" || !after.IssuedTaskIDs["PROJ-000001"] || result.IDMigration == nil {
		t.Fatal("identity mapping changed history or lost references/reservations")
	}
	if replay := apply(t, s, create); !reflect.DeepEqual(receipt, replay) {
		t.Fatal("historical receipt was rewritten")
	}
	rejects(t, s, Request{Action: "task.create", ExecutionKey: "human", Task: &Task{ID: "PROJ-000001", Title: "Reuse"}})
}

func TestRetirementDoesNotCollideWithActorNames(t *testing.T) {
	s := fresh()
	s.ProductID = "PROJ"

	s.Tasks["PROJ-000001"] = Task{ID: "PROJ-000001", Title: "Retire", Sessions: map[string]string{"$last": "older-session", "worker": "recent-session"}, SessionID: "recent-session"}
	reserveIDs(&s)
	revision := s.Revision
	err := migrateIDs(&s, Request{OperationID: "retire", ExecutionKey: "human", ExpectedRevision: &revision, ExpectedCommit: "observed", Reason: "Explicit retirement", IDMigration: &IDMigrationPlan{Tasks: map[string]string{"PROJ-000001": "PROJ-100001"}, RetireContinuations: true}})
	if err != nil || !retiredSession(s, "older-session") || !retiredSession(s, "recent-session") {
		t.Fatal("actor name concealed a retired session", err)
	}
}

func TestMalformedIDLedgerAndMigrationAuditAreRejected(t *testing.T) {
	s := fresh()
	s.ProductID = "PROJ"
	s.Revision = 1
	s.IssuedTaskIDs = map[string]bool{"OLD-1": true, "PROJ-100001": true}
	s.IDMigrations = []IDMigration{{OperationID: "rename", ExecutionKey: "human", Reason: "Reviewed", Revision: 1, Tasks: map[string]string{"OLD-1": "PROJ-100001"}}}
	if err := validateIDLedger(s); err != nil {
		t.Fatal(err)
	}
	for name, modify := range map[string]func(*Snapshot){
		"false reservation":   func(s *Snapshot) { s.IssuedTaskIDs["OLD-1"] = false },
		"unsafe identity":     func(s *Snapshot) { s.IssuedTaskIDs["../bad"] = true },
		"missing reservation": func(s *Snapshot) { delete(s.IssuedTaskIDs, "OLD-1") },
		"invalid target":      func(s *Snapshot) { s.IDMigrations[0].Tasks["OLD-1"] = "OTHER-100001" },
		"future audit":        func(s *Snapshot) { s.IDMigrations[0].Revision = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			raw, _ := json.Marshal(s)
			var changed Snapshot
			json.Unmarshal(raw, &changed)
			modify(&changed)
			if validateIDLedger(changed) == nil {
				t.Fatal("corrupt ledger accepted")
			}
		})
	}
}
