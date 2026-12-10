package core

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdoptedSubmissionAndOneShotVerificationWait(t *testing.T) {
	s, err := OpenProduct(filepath.Join(t.TempDir(), "authority"), "PROJ")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	apply(t, s, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"implementer", "verifier"}, ExpectedRevision: revision(t, s)})
	const parent = "OLD-0001"
	const child = "OLD-0002"
	const independent = "OLD-0003"
	content := "Closed handoff at exact source revision"
	h := ImportedHandoff{StoreID: "source", TaskID: parent, Revision: strings.Repeat("a", 40), Path: "docs/parent.adoc", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(content)))}
	provenance, _ := json.Marshal(map[string]any{"store_id": "source", "records": []map[string]string{{"path": h.Path, "sha256": h.SHA256, "content": content}}})
	makeTask := func(id string) Task {
		return Task{ID: id, Project: "old", Title: id, Scope: "Scoped work", AcceptanceCriteria: []string{"Acceptance"}, State: "ready"}
	}
	p, c, other := makeTask(parent), makeTask(child), makeTask(independent)
	p.Submitted, p.ImportedHandoff, p.Provenance = true, &h, provenance
	c.Dependencies, c.DependencyMilestones, c.VerificationDependencies = []string{parent}, map[string]string{parent: "submitted"}, []string{parent}
	other.Dependencies, other.DependencyMilestones = []string{parent}, map[string]string{parent: "submitted"}
	base := Snapshot{SchemaVersion: SchemaVersion, Tasks: map[string]Task{parent: p, child: c, independent: other}}
	apply(t, s, Request{Action: "import", Snapshot: &base, ExpectedRevision: revision(t, s)})
	apply(t, s, Request{Action: "ids.migrate", ExpectedRevision: revision(t, s), Reason: "Canonical IDs", IDMigration: &IDMigrationPlan{Tasks: map[string]string{parent: "PROJ-100001", child: "PROJ-100002", independent: "PROJ-100003"}}})
	now := snap(t, s)
	if len(DependencyReasonsForRole(now, now.Tasks["PROJ-100002"], "implementer")) == 0 {
		t.Fatal("unadopted import released submitted edge")
	}
	adopt := Request{Action: "task.admit", TaskID: "PROJ-100001", ExecutionKey: "human", OperationID: "adopt-source", ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit, Reason: "Adopt exact original handoff", Evidence: []Evidence{{Summary: "Reviewed original source record and scope"}}, Admission: &TaskAdmission{State: "ready", Handoff: &h}}
	bad := adopt
	wrong := h
	wrong.Revision = strings.Repeat("b", 40)
	bad.OperationID = "wrong-pin"
	bad.Admission = &TaskAdmission{State: "ready", Handoff: &wrong}
	rejects(t, s, bad)
	adopted := apply(t, s, adopt).Task
	if adopted.Output != nil || adopted.SubmissionOrigin != adopt.OperationID || adopted.Verification != "pending" || len(adopted.Implementers) != 0 {
		t.Fatalf("adoption fabricated output or work: %+v", adopted)
	}
	if got := apply(t, s, adopt).Task.SubmissionOrigin; got != adopt.OperationID {
		t.Fatal("retry replaced generation")
	}
	claim(t, s, "PROJ-100002", "worker", "implementer")
	current := snap(t, s).Tasks["PROJ-100002"].Claim
	if current.DependencyInputs["PROJ-100001"].Origin != adopt.OperationID || RetainedTaskSession(snap(t, s).Tasks["PROJ-100002"], "worker", "implementer") == "" {
		t.Fatal("child did not bind adopted source")
	}
	now = snap(t, s)
	attached := apply(t, s, Request{Action: "task.output", TaskID: "PROJ-100001", Output: &OutputReference{Kind: "git_commit", Value: strings.Repeat("c", 40)}, ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit, Reason: "Product independently published its actual revision", Evidence: []Evidence{{Summary: "Original source handoff maps to the product commit"}}})
	if attached.Task.SubmissionOrigin != adopt.OperationID {
		t.Fatal("attaching actual output replaced submission generation")
	}
	apply(t, s, Request{Action: "task.submit", TaskID: "PROJ-100002", ExecutionKey: "worker", ExpectedClaim: current.OperationID, Evidence: []Evidence{{Summary: "Implementation complete"}}})
	settleFixture(t, s, "PROJ-100002")
	now = snap(t, s)
	if len(DependencyReasonsForRole(now, now.Tasks["PROJ-100003"], "verifier")) != 0 || len(DependencyReasonsForRole(now, now.Tasks["PROJ-100002"], "verifier")) == 0 {
		t.Fatal("ordinary submitted edge and verifier-only wait were conflated")
	}
	rejects(t, s, Request{Action: "task.claim", TaskID: "PROJ-100002", ExecutionKey: "checker", Role: "verifier", SessionID: "blocked"})
	claim(t, s, "PROJ-100001", "checker", "verifier")
	pass := apply(t, s, Request{Action: "task.verify", ExecutionKey: "checker", TaskID: "PROJ-100001", Outcome: "passed", Evidence: []Evidence{{Summary: "Independent pass"}}})
	settleFixture(t, s, "PROJ-100001")
	v := apply(t, s, Request{Action: "task.claim", TaskID: "PROJ-100002", ExecutionKey: "checker", Role: "verifier", SessionID: "actual"})
	if len(v.Task.VerificationDependencies) != 0 || v.Task.Claim.VerificationPasses["PROJ-100001"] != pass.OperationID || v.Task.Claim.ContractDigest != AuthoredTaskDigest(*v.Task) {
		t.Fatal("claim failed to consume the exact pass")
	}
	apply(t, s, Request{Action: "task.release", TaskID: "PROJ-100002", ExecutionKey: "checker", ExpectedClaim: v.OperationID, Reason: "Verifier checkpoint"})
	settleFixture(t, s, "PROJ-100002")
	now = snap(t, s)
	if !contains(now.Tasks["PROJ-100002"].VerificationDependencies, "PROJ-100001") {
		t.Fatal("unfinished verification lost its wait")
	}
	oldAttempt := v.OperationID
	apply(t, s, Request{Action: "task.reverify", TaskID: "PROJ-100001", ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit, Reason: "Independently recheck", Evidence: []Evidence{{Summary: "Review the original handoff again"}}})
	rejects(t, s, Request{Action: "task.resume", TaskID: "PROJ-100002", ExecutionKey: "checker", Role: "verifier"})
	claim(t, s, "PROJ-100001", "checker", "verifier")
	pass = apply(t, s, Request{Action: "task.verify", ExecutionKey: "checker", TaskID: "PROJ-100001", Outcome: "passed", Evidence: []Evidence{{Summary: "Independently passed again"}}})
	settleFixture(t, s, "PROJ-100001")
	v = apply(t, s, Request{Action: "task.resume", TaskID: "PROJ-100002", ExecutionKey: "checker", Role: "verifier"})
	if v.Task.Claim.SessionID != "actual" || v.Task.Claim.VerificationPasses["PROJ-100001"] != pass.OperationID {
		t.Fatal("same-session verifier lost its consumed wait")
	}
	rejects(t, s, Request{Action: "task.verify", TaskID: "PROJ-100002", ExecutionKey: "checker", ExpectedClaim: oldAttempt, Outcome: "passed", Evidence: []Evidence{{Summary: "Stale old invocation"}}})
	checked := apply(t, s, Request{Action: "task.verify", ExecutionKey: "checker", TaskID: "PROJ-100002", Outcome: "passed", ExpectedClaim: v.OperationID, Evidence: []Evidence{{Summary: "Checked child"}}})
	settleFixture(t, s, "PROJ-100002")
	if checked.Task.History[len(checked.Task.History)-1].VerificationPasses["PROJ-100001"] != pass.OperationID {
		t.Fatal("verdict lost the prerequisite receipt")
	}
	now = snap(t, s)
	if now.Tasks["PROJ-100001"].SubmissionOrigin != adopt.OperationID {
		t.Fatal("verification replaced adopted generation")
	}
	apply(t, s, Request{Action: "task.complete", TaskID: "PROJ-100001"})
	apply(t, s, Request{Action: "task.reopen", TaskID: "PROJ-100001", Reason: "Replace implementation"})
	now = snap(t, s)
	adopt.OperationID = "resurrect"
	adopt.ExpectedRevision = &now.Revision
	adopt.ExpectedCommit = now.AuthorityCommit
	rejects(t, s, adopt)
	rejects(t, s, Request{Action: "task.complete", TaskID: "PROJ-100002"})
}

func TestHistoricalAdoptionPreservesOriginalTransitiveInputs(t *testing.T) {
	record := "Original pending source handoff"
	h := ImportedHandoff{StoreID: "source", TaskID: "A-0003", Revision: strings.Repeat("a", 40), Path: "child.adoc", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(record)))}
	provenance, _ := json.Marshal(map[string]any{"store_id": h.StoreID, "records": []map[string]string{{"path": h.Path, "sha256": h.SHA256, "content": record}}})
	grandparent := Task{ID: "A-0001", State: "done"}
	parent := Task{ID: "A-0002", State: "done", Dependencies: []string{grandparent.ID}}
	child := Task{ID: h.TaskID, State: "planning", Submitted: true, Dependencies: []string{parent.ID}, ImportedHandoff: &h, Provenance: provenance}
	imported := Event{OperationID: "original-import", Revision: 5, Action: "import"}
	s := Snapshot{StoreID: "native", Revision: imported.Revision, History: []Event{imported}, Tasks: map[string]Task{grandparent.ID: grandparent, parent.ID: parent, child.ID: child}}
	receipt := Result{StoreID: s.StoreID, OperationID: imported.OperationID, Action: imported.Action, Revision: imported.Revision, ImportedSubmissionBaselines: recordImportedSubmissions(&s, imported)}
	find := func(id string) (Result, bool) { return receipt, id == receipt.OperationID }
	check := func() error { return checkImportHandoff(s, s.Tasks[child.ID], h, find) }
	if err := check(); err != nil {
		t.Fatal(err)
	}
	// Both parents are done again. The parent's new verification explicitly
	// covers the replacement grandparent, after the child's retained handoff.
	for _, step := range []struct{ id, action string }{{grandparent.ID, "task.reopen"}, {grandparent.ID, "task.submit"}, {grandparent.ID, "task.complete"}, {parent.ID, "task.reverify"}, {parent.ID, "task.verify"}, {parent.ID, "task.complete"}} {
		s.Revision++
		e := Event{OperationID: fmt.Sprintf("event-%d", s.Revision), Revision: s.Revision, TaskID: step.id, Action: step.action}
		s.History = append(s.History, e)
		task := s.Tasks[step.id]
		task.History = append(task.History, e)
		s.Tasks[step.id] = task
	}
	if err := check(); err == nil || !strings.Contains(err.Error(), "lineage changed since import") {
		t.Fatalf("historical child admitted against a replacement input: %v", err)
	}
}

func TestPausedVerifierWithoutRestoredWaitList(t *testing.T) {
	child := Task{ID: "A-0002", State: "ready", Submitted: true, Verification: "pending", Sessions: map[string]string{"checker": "prior"}}
	parent := Task{ID: "A-0001", State: "ready", Submitted: true, Verification: "pending"}
	s := Snapshot{Revision: 3, Tasks: map[string]Task{child.ID: child, parent.ID: parent}, History: []Event{
		{TaskID: child.ID, Revision: 2, Action: "task.claim", OperationID: "prior-claim", ExecutionKey: "checker", VerificationPasses: map[string]string{parent.ID: "original-pass"}},
		{TaskID: child.ID, Revision: 3, Action: "task.release", OperationID: "checkpoint", ExecutionKey: "checker"},
	}}
	if ids := VerificationAdmissionDependencies(s, child); len(ids) != 1 || ids[0] != parent.ID || len(DependencyReasonsForRole(s, child, "verifier")) == 0 {
		t.Fatal("old checkpoint lost its revoked prerequisite")
	}
	child.Claim = &Claim{OperationID: "new-claim", Role: "verifier", VerificationPasses: map[string]string{parent.ID: "fresh-pass"}}
	s.Tasks[child.ID] = child
	if err := guardDependencyDecision(s, Request{Action: "task.verify", TaskID: child.ID, Outcome: "passed"}); err == nil {
		t.Fatal("verifier-only wait accepted a verdict without binding its exact attempt")
	}
}
