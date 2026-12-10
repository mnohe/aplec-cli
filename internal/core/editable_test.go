package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func editWorkflowFile(t *testing.T, s *Store, path, id string, edit func(string) string) string {
	t.Helper()
	file := filepath.Join(path, TaskRecordPath(snap(t, s).Tasks[id]))
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(edit(string(data))), 0644); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestWorkflowEditableDispatchAndConcurrentEdits(t *testing.T) {
	s, path := newStore(t)
	migrateWorkflow(t, s)
	const id = "PROJ-000011"
	newTask(t, s, id)
	file := editWorkflowFile(t, s, path, id, func(text string) string {
		return strings.Replace(text, "Deliver a checked result", "Deliver the revised result", 1)
	})
	observed := snap(t, s)
	if observed.Tasks[id].Scope != "Deliver the revised result" {
		t.Fatal("snapshot ignored authored edit")
	}
	apply(t, s, Request{Action: "task.planned", TaskID: id})
	editWorkflowFile(t, s, path, id, func(text string) string { return text + "\n== Additional context\n\nKeep this authored explanation.\n" })
	apply(t, s, Request{Action: "queue.add", TaskID: id})
	if data, err := os.ReadFile(file); err != nil || !strings.Contains(string(data), "Keep this authored explanation.") {
		t.Fatal("publication lost authored prose", err)
	}
	claim(t, s, id, "worker", "implementer")
	if got := snap(t, s).Tasks[id]; got.Claim == nil || got.Scope != "Deliver the revised result" {
		t.Fatal("claim ignored edited specification")
	}
	// An edit made after evaluation must survive publication of the result.
	s.beforeMaterialize = func() {
		data, _ := os.ReadFile(file)
		_ = os.WriteFile(file, []byte(strings.Replace(string(data), "revised result", "newest result", 1)), 0644)
	}
	apply(t, s, Request{Action: "task.note", TaskID: id, Reason: "Observing progress"})
	s.beforeMaterialize = nil
	got := snap(t, s)
	if got.Tasks[id].Scope != "Deliver the newest result" || got.Tasks[id].Claim == nil || ClaimDependencyProblem(got, got.Tasks[id]) == "" {
		t.Fatal("concurrent edit lost or custody/evidence not fenced")
	}
	apply(t, s, Request{Action: "task.retire", TaskID: id, ExecutionKey: "worker", ExpectedClaim: got.Tasks[id].Claim.OperationID})
	apply(t, s, Request{Action: "task.settle", TaskID: id, ExecutionKey: "worker", ExpectedClaim: got.Tasks[id].Claim.OperationID})
	if got := snap(t, s); got.Tasks[id].Claim != nil || len(got.TaskProblems[id]) > 0 {
		t.Fatalf("settlement failed: %#v", got.TaskProblems)
	}
	claim(t, s, id, "worker", "implementer")
	rejects(t, s, Request{Action: "task.submit", TaskID: id, ExecutionKey: "worker", Evidence: []Evidence{{Summary: "Unbound late outcome"}}})
	rejects(t, s, Request{Action: "task.submit", TaskID: id, ExecutionKey: "worker", ExpectedClaim: got.Tasks[id].Claim.OperationID, Evidence: []Evidence{{Summary: "Outcome from the retired attempt"}}})
}

func TestWorkflowEditedRequirementsRetainOriginalResourceCustody(t *testing.T) {
	owner := Task{ID: "PROJ-000011", RequiredResources: []string{"new-device"}, Claim: &Claim{ResourcesBound: true, Resources: []string{"original-device"}}}
	snapshot := Snapshot{Tasks: map[string]Task{owner.ID: owner}}
	contender := Task{ID: "PROJ-000012"}
	if !resourceCapacityFull(snapshot, contender, "original-device") || resourceCapacityFull(snapshot, contender, "new-device") {
		t.Fatal("authoring transferred an unsettled resource binding")
	}
	owner.Claim.Resources = nil
	snapshot.Tasks[owner.ID] = owner
	if resourceCapacityFull(snapshot, contender, "new-device") {
		t.Fatal("an explicitly empty binding fell back to editable requirements")
	}
}

func TestWorkflowResultRetainsCustodyUntilSettled(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	v0 := snap(t, s)
	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"implementer-cli", "verifier-cli"}, ExpectedRevision: &v0.Revision, ExpectedCommit: v0.AuthorityCommit})
	const id = "PROJ-000011"
	newTask(t, s, id)
	apply(t, s, Request{Action: "task.planned", TaskID: id})
	apply(t, s, Request{Action: "queue.add", TaskID: id})
	claim(t, s, id, "worker", "implementer")
	apply(t, s, Request{Action: "task.submit", TaskID: id, ExecutionKey: "worker", Evidence: []Evidence{{Summary: "Unsettled fixture outcome"}}})
	v := snap(t, s)
	task := v.Tasks[id]
	if task.Claim == nil || !task.Claim.Yielded || task.ExecutionState != "ongoing" || len(v.TaskProblems[id]) > 0 {
		t.Fatalf("submission prematurely freed custody: %#v %#v", task, v.TaskProblems)
	}
	rejects(t, s, Request{Action: "task.claim", TaskID: id, ExecutionKey: "checker", Role: "verifier", SessionID: "verify"})
	apply(t, s, Request{Action: "task.settle", TaskID: id, ExecutionKey: "worker", ExpectedClaim: task.Claim.OperationID})
	claim(t, s, id, "checker", "verifier")
	apply(t, s, Request{Action: "task.verify", TaskID: id, ExecutionKey: "checker", Outcome: "passed", Evidence: []Evidence{{Summary: "Checked independently"}}})
	v = snap(t, s)
	task = v.Tasks[id]
	if task.Claim == nil || len(v.TaskProblems[id]) > 0 {
		t.Fatalf("verification custody or receipt lost: %#v", v.TaskProblems)
	}
	apply(t, s, Request{Action: "task.settle", TaskID: id, ExecutionKey: "checker", ExpectedClaim: task.Claim.OperationID})
	apply(t, s, Request{Action: "task.complete", TaskID: id})
	if got := snap(t, s).Tasks[id]; got.Outcome != "done" || got.ExecutionState != "" {
		t.Fatal("completion did not establish outcome")
	}
}

func TestWorkflowMultipleQuestionsResolveIndependently(t *testing.T) {
	s, _ := newStore(t)
	migrateWorkflow(t, s)
	const id = "PROJ-000011"
	apply(t, s, Request{Action: "task.create", Task: &Task{ID: id, Project: "PROJ", Title: "Several prerequisites", Scope: "Scope", AcceptanceCriteria: []string{"Checked"}, SpecificationState: "planned", Blockers: []Blocker{
		{ID: "format", Kind: "question", Reason: "Which format?", NeedsAttention: true},
		{ID: "destination", Kind: "question", Reason: "Which destination?", NeedsAttention: true},
	}}})
	apply(t, s, Request{Action: "queue.add", TaskID: id})
	apply(t, s, Request{Action: "task.answer", TaskID: id, GateID: "destination", Reason: "The agreed destination"})
	task := snap(t, s).Tasks[id]
	if len(task.Blockers) != 1 || task.Blockers[0].ID != "format" || task.ExecutionState != "blocked" {
		t.Fatalf("answer resolved another prerequisite: %#v", task)
	}
	apply(t, s, Request{Action: "task.answer", TaskID: id, GateID: "format", Reason: "JSON"})
	if got := snap(t, s); got.Tasks[id].ExecutionState != "ready" || QueuePosition(got, id) != 1 {
		t.Fatal("resolution changed queue intent or left a phantom blocker")
	}
}

func TestNewProductUsesExplicitWorkflowWithoutMigration(t *testing.T) {
	s, err := OpenProduct(filepath.Join(t.TempDir(), "store"), "QA")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := snap(t, s); got.SchemaVersion != SchemaVersion || len(QueueTaskIDs(got)) != 0 {
		t.Fatal("new product requires a lifecycle migration")
	}
}

func TestWorkflowUpgradeRequiresSettledCustody(t *testing.T) {
	s, _ := newStore(t)
	newTask(t, s, "PROJ-000011")
	ready(t, s, "PROJ-000011")
	claim(t, s, "PROJ-000011", "worker", "implementer")
	v := snap(t, s)
	rejects(t, s, Request{Action: "workflow.enable", ExecutionKey: "human", ExpectedRevision: &v.Revision, ExpectedCommit: v.AuthorityCommit, Reason: "Upgrade while custody is unsettled"})
	if got := snap(t, s); got.Tasks["PROJ-000011"].Claim == nil || got.SchemaVersion != SchemaVersion {
		t.Fatal("upgrade discarded unsettled legacy custody")
	}
}

func TestWorkflowMalformedEditBlocksAdmissionButAllowsSettlement(t *testing.T) {
	s, path := newStore(t)
	migrateWorkflow(t, s)
	const id = "PROJ-000011"
	newTask(t, s, id)
	apply(t, s, Request{Action: "task.planned", TaskID: id})
	apply(t, s, Request{Action: "queue.add", TaskID: id})
	claim(t, s, id, "worker", "implementer")
	claimID := snap(t, s).Tasks[id].Claim.OperationID
	file := editWorkflowFile(t, s, path, id, func(string) string { return "broken task" })
	if got := snap(t, s); got.Tasks[id].Claim == nil || len(got.TaskProblems[id]) == 0 {
		t.Fatal("malformed edit lost custody or was accepted")
	}
	apply(t, s, Request{Action: "task.retire", TaskID: id, ExecutionKey: "worker", ExpectedClaim: claimID})
	apply(t, s, Request{Action: "task.settle", TaskID: id, ExecutionKey: "worker", ExpectedClaim: claimID})
	data, _ := os.ReadFile(file)
	if string(data) != "broken task" {
		t.Fatal("cleanup overwrote invalid authored edit")
	}
	rejects(t, s, Request{Action: "task.claim", TaskID: id, ExecutionKey: "worker", Role: "implementer", SessionID: "new"})
}
