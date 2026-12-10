package core

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestHistoricalSubmissionAdmissionAndIndependentVerification(t *testing.T) {
	store, err := OpenProduct(filepath.Join(t.TempDir(), "migration"), "PROJ")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	apply(t, store, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, ExpectedRevision: revision(t, store)})
	const sourceText = "Original implementation handoff and boundary question retained as source evidence."
	handoff := ImportedHandoff{StoreID: "source", TaskID: "OLD-0001", Revision: strings.Repeat("a", 40), Path: "tasks/original.adoc", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(sourceText)))}
	provenance, _ := json.Marshal(map[string]any{"store_id": "source", "records": []map[string]string{{"path": handoff.Path, "sha256": handoff.SHA256, "content": sourceText}}})
	historical := Task{ID: handoff.TaskID, Project: "old", Title: "Completed source implementation", Scope: "Keep the original handoff", Steps: []string{"Apply the historical change"}, AcceptanceCriteria: []string{"Check the result"},
		Dependencies: []string{"OLD-0002"}, Unresolved: []string{"source handoff review", "source identity review"}, State: "waiting", Submitted: true,
		Verification: "passed", VerificationWaived: true, Review: "passed", ImportedHandoff: &handoff, Provenance: provenance,
		WaitGate: &WaitGate{ID: "source-question", Kind: "question", Value: "Confirm source boundary"}, History: []Event{{Action: "source.submit", Reason: "Original source handoff"}}}
	input := Snapshot{SchemaVersion: SchemaVersion, Tasks: map[string]Task{historical.ID: historical, "OLD-0002": {ID: "OLD-0002", Title: "Historical prerequisite", State: "done"}},
		Resources: map[string]Resource{"bench": {Name: "bench", Capacity: 1, RequiresObservation: true, Observation: &ResourceObservation{Available: true}}}}
	imported := apply(t, store, Request{Action: "import", OperationID: "source-import", Snapshot: &input, ExpectedRevision: revision(t, store)})
	source := snap(t, store)
	task := source.Tasks[historical.ID]
	projection := imported.ImportedSubmissionBaselines[historical.ID]
	if task.State != "planning" || task.Claim != nil || task.WaitGate != nil || !task.Submitted || task.SubmissionOrigin != "" || task.VerificationWaived || task.Review != "" || len(task.Implementers) != 0 ||
		source.Resources["bench"].Observation != nil || projection.Scope != historical.Scope || projection.Verification != "" || projection.History != nil || len(task.History) != 2 || string(task.Provenance) != string(provenance) {
		t.Fatalf("import manufactured authority or lost source evidence: %+v", task)
	}
	rejects(t, store, Request{Action: "task.claim", TaskID: task.ID, Role: "verifier", SessionID: "unadmitted"})
	apply(t, store, Request{Action: "ids.migrate", ExpectedRevision: &source.Revision, Reason: "Assign native product identities", IDMigration: &IDMigrationPlan{Tasks: map[string]string{"OLD-0001": "PROJ-100001", "OLD-0002": "PROJ-100002"}}})
	current := snap(t, store)
	partial := Request{Action: "task.admit", OperationID: "partial-admission", TaskID: "PROJ-100001", ExpectedRevision: &current.Revision, ExpectedCommit: current.AuthorityCommit, Reason: "Review source handoff", Evidence: []Evidence{{Summary: "Compared original source record"}}, Admission: &TaskAdmission{ResolvedIssues: []string{"source handoff review"}}}
	duplicate := partial
	duplicate.OperationID = "duplicate-issue"
	duplicate.Admission = &TaskAdmission{ResolvedIssues: []string{"source handoff review", "source handoff review"}}
	rejects(t, store, duplicate)
	unknown := partial
	unknown.OperationID = "unknown-issue"
	unknown.Admission = &TaskAdmission{ResolvedIssues: []string{"unknown"}}
	rejects(t, store, unknown)
	admitted := apply(t, store, partial)
	if !slices.Equal(admitted.Task.Unresolved, []string{"source identity review"}) || admitted.Task.SubmissionOrigin != "" || admitted.Task.SpecificationState == "planned" {
		t.Fatal("partial issue review activated the imported handoff")
	}
	current = snap(t, store)
	final := partial
	final.OperationID = "final-admission"
	final.ExpectedRevision, final.ExpectedCommit = &current.Revision, current.AuthorityCommit
	final.Admission = &TaskAdmission{State: "ready", ResolvedIssues: []string{"source identity review"}, Handoff: &handoff}
	wrong := final
	wrong.OperationID = "wrong-source"
	badHandoff := handoff
	badHandoff.Revision = strings.Repeat("b", 40)
	wrong.Admission = &TaskAdmission{State: "ready", ResolvedIssues: final.Admission.ResolvedIssues, Handoff: &badHandoff}
	rejects(t, store, wrong)
	result := apply(t, store, final)
	if result.Task.SpecificationState != "planned" || result.Task.SubmissionOrigin != final.OperationID || result.Task.Verification != "pending" || result.Task.Scope != historical.Scope ||
		!slices.Equal(result.Task.Dependencies, []string{"PROJ-100002"}) || len(result.Task.Unresolved) != 0 || QueuePosition(snap(t, store), result.Task.ID) != 0 {
		t.Fatal("explicit admission lost intent, input lineage, or queued work implicitly")
	}
	apply(t, store, Request{Action: "queue.add", TaskID: result.Task.ID})
	claim(t, store, result.Task.ID, "checker", "verifier")
	apply(t, store, Request{Action: "task.verify", TaskID: result.Task.ID, ExecutionKey: "checker", Outcome: "passed", Evidence: []Evidence{{Summary: "Checked the retained implementation"}}})
	settleFixture(t, store, result.Task.ID)
	completed := apply(t, store, Request{Action: "task.complete", TaskID: result.Task.ID})
	if completed.Task.State != "done" || len(completed.Task.Implementers) != 0 {
		t.Fatal("completion fabricated an implementation attempt")
	}
}

func TestSubmissionBaselineRequiresActualReceiptsAndAuditedAliases(t *testing.T) {
	original := Task{ID: "OLD-0001", Project: "OLDP", Title: "Delivered", Scope: "Original",
		Dependencies: []string{"OLD-0002"}, State: "ready", Submitted: true}
	current := original
	current.ID, current.Project, current.Dependencies = "NEXT-0001", "NEXT", []string{"NEXT-0002"}
	current.History = []Event{{TaskID: original.ID, OperationID: "submit", Action: "task.submit", Revision: 5}}
	migration := IDMigration{OperationID: "rename", Revision: 6, ExecutionKey: "owner", Reason: "Rename",
		Tasks: map[string]string{"OLD-0001": "NEXT-0001", "OLD-0002": "NEXT-0002"}}
	snapshot := Snapshot{
		StoreID: "store",
		Tasks: map[string]Task{
			current.ID:  current,
			"NEXT-0002": {ID: "NEXT-0002", State: "done"},
		},
		IDMigrations: []IDMigration{migration},
	}
	encode := func(result Result) receipt {
		t.Helper()
		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		return receipt{ID: result.OperationID, Result: raw}
	}
	submission := encode(Result{StoreID: snapshot.StoreID, OperationID: "submit", Action: "task.submit", Revision: 5, Task: &original})
	alias := Result{StoreID: snapshot.StoreID, OperationID: "rename", Action: "ids.migrate", Revision: 6,
		IDMigration: &IDMigrationPlan{Tasks: migration.Tasks}}
	if p := submissionProblems(snapshot, []receipt{submission, encode(alias)}); len(p) > 0 {
		t.Fatalf("ordinary submission was invalidated by an audited pure ID migration: %v", p)
	}
	if p := submissionProblems(snapshot, []receipt{submission}); len(p) == 0 {
		t.Fatal("an unattested migration rebased the submission")
	}
	alias.IDMigration = &IDMigrationPlan{Tasks: map[string]string{"OLD-0001": "NEXT-1111"}}
	if p := submissionProblems(snapshot, []receipt{submission, encode(alias)}); len(p) == 0 {
		t.Fatal("a migration audit inconsistent with its receipt rebased the submission")
	}
	alias.IDMigration = nil
	snapshot.History = []Event{{OperationID: migration.OperationID, Action: alias.Action, Revision: migration.Revision, ExecutionKey: migration.ExecutionKey, Reason: migration.Reason}}
	if p := submissionProblems(snapshot, []receipt{submission, encode(alias)}); len(p) > 0 {
		t.Fatalf("retained legacy migration receipt and journal did not rebase its submission: %v", p)
	}
	current.Scope = "Changed after migration"
	snapshot.Tasks[current.ID] = current
	err := submissionFreshness(snapshot, []receipt{submission, encode(alias)}, Request{Action: "task.verify", TaskID: current.ID})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), missingSubmissionBaseline) {
		t.Fatalf("changed task content retained submission freshness: %v", err)
	}
}
