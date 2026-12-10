package agentcli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
)

func dependencySnapshot(t *testing.T, store *core.Store) core.Snapshot {
	t.Helper()
	snapshot, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestChangedEarlyInputFencesPendingOutcomeAndResumesSameSession(t *testing.T) {
	cfg, parent, contextPath, marker := fixture(t, "codex")
	store, err := core.Open(parent.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	parentID, childID := parent.Task.ID, "DEMO-000002"
	first := &core.OutputReference{Kind: "git_commit", Value: strings.Repeat("a", 40)}
	evidence := []core.Evidence{{Summary: "Checked the upstream fixture"}}
	applyTest(t, store, core.Request{Action: "task.submit", ExecutionKey: parent.ExecutionKey, TaskID: parentID,
		ExpectedClaim: parent.Task.Claim.OperationID, Output: first, Evidence: evidence})
	applyTest(t, store, core.Request{Action: "task.settle", TaskID: parentID, ExpectedClaim: parent.Task.Claim.OperationID, Reason: "Synthetic upstream fixture has no running process"})
	applyTest(t, store, core.Request{Action: "task.create", ExecutionKey: "operator", Task: &core.Task{
		ID: childID, Project: parent.Task.Project, SpecificationState: "planned", Title: "Use upstream output",
		Scope: "Build the downstream fixture", AcceptanceCriteria: []string{"Upstream integration passes"},
		Dependencies: []string{parentID}, DependencyMilestones: map[string]string{parentID: "implementation_finished"},
	}})
	applyTest(t, store, core.Request{Action: "queue.add", TaskID: childID})
	w := parent
	w.SessionID = "dependent-session"
	w.Task = *applyTest(t, store, core.Request{Action: "task.claim", ExecutionKey: w.ExecutionKey, TaskID: childID, Role: w.Role, SessionID: w.SessionID}).Task
	if err := writeJSON(contextPath, w); err != nil {
		t.Fatal(err)
	}
	inv := invocation{ID: uuid(), ClaimRevision: claimRevision(w.Task), ClaimOperationID: w.Task.Claim.OperationID,
		ContentDigest: authored(w.Task), ContentDigestVersion: contentDigestVersion, DependencyInputs: w.Task.Claim.DependencyInputs,
		NativeSessionID: "native-thread-abc", Status: "pending",
		Outcome: &Outcome{Outcome: "submitted", Summary: "Prepared using the first artifact", Evidence: []string{"Original integration checks"}},
	}
	before, _, err := current(store, w, &inv)
	if err != nil {
		t.Fatalf("current early input was rejected: %v", err)
	}
	dir, nativePath := statePaths(w)
	journal := filepath.Join(dir, inv.ID+".json")
	original := outcomeRequest(w, &inv, journal, &before.Revision, before.AuthorityCommit)
	inv.Requests = []core.Request{original}
	updated := before.Tasks[parentID]
	updated.Scope = "Build the replacement upstream fixture"
	applyTest(t, store, core.Request{Action: "task.update", ExecutionKey: "operator", TaskID: parentID, Task: &updated,
		ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit})
	replacementClaim := applyTest(t, store, core.Request{Action: "task.resume", ExecutionKey: parent.ExecutionKey, TaskID: parentID, Role: parent.Role}).Task.Claim
	replacement := &core.OutputReference{Kind: "git_commit", Value: strings.Repeat("b", 40)}
	applyTest(t, store, core.Request{Action: "task.submit", ExecutionKey: parent.ExecutionKey, TaskID: parentID,
		ExpectedClaim: replacementClaim.OperationID, Output: replacement, Evidence: evidence})
	applyTest(t, store, core.Request{Action: "task.settle", TaskID: parentID, ExpectedClaim: replacementClaim.OperationID, Reason: "Synthetic replacement upstream fixture has no running process"})
	changed := dependencySnapshot(t, store)
	if err := Run(context.Background(), cfg, contextPath, io.Discard); err == nil || !strings.Contains(err.Error(), "dependency handoff changed") {
		t.Fatalf("stale current invocation was not rejected by the dependency fence: %v", err)
	}
	if err := applyPending(store, w, &inv, dir); !errors.Is(err, errStaleOutcome) || inv.Receipt != nil || len(inv.Requests) != 1 {
		t.Fatalf("stale pending invocation was refreshed or applied: %v", err)
	}
	after := dependencySnapshot(t, store)
	if after.AuthorityCommit != changed.AuthorityCommit || after.Tasks[childID].Submitted || len(calls(t, marker)) != 0 {
		t.Fatal("stale input caused a committed transition or a provider launch")
	}

	if err := config(&cfg); err != nil {
		t.Fatal(err)
	}
	binding := cfg
	binding.TimeoutSeconds, binding.MaxOutputBytes = 0, 0
	native := nativeState{Version: 1, Provider: cfg.Provider, ConfigDigest: digest(binding), StoreID: w.StoreID,
		TaskID: childID, ExecutionKey: w.ExecutionKey, Role: w.Role, SessionID: w.SessionID, Directory: w.Directory,
		NativeSessionID: inv.NativeSessionID, NativeObserved: true, Invocation: inv.ID}
	if err := writeJSON(journal, inv); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(nativePath, native); err != nil {
		t.Fatal(err)
	}
	applyTest(t, store, core.Request{Action: "task.release", ExecutionKey: w.ExecutionKey, TaskID: childID, ExpectedClaim: inv.ClaimOperationID,
		Reason: "Saved the work and conversation after upstream replacement"})
	applyTest(t, store, core.Request{Action: "task.settle", TaskID: childID, ExpectedClaim: inv.ClaimOperationID, Reason: "Original provider fixture has stopped"})
	w.Task = *applyTest(t, store, core.Request{Action: "task.resume", ExecutionKey: w.ExecutionKey, TaskID: childID, Role: w.Role}).Task
	if w.Task.Claim.SessionID != w.SessionID || w.Task.Claim.OperationID == inv.ClaimOperationID {
		t.Fatal("authorized resume lost the original session or reused its old claim")
	}
	if err := writeJSON(contextPath, w); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), cfg, contextPath, io.Discard); err != nil {
		t.Fatal(err)
	}
	now, resumed, _ := loadJournal(t, w)
	launches := calls(t, marker)
	if len(launches) != 1 || now.NativeSessionID != native.NativeSessionID || resumed.ClaimOperationID != w.Task.Claim.OperationID ||
		resumed.Receipt == nil || resumed.Receipt.Task == nil || !resumed.Receipt.Task.Submitted ||
		len(resumed.Requests) != 1 || resumed.Requests[0].ExpectedClaim != w.Task.Claim.OperationID {
		t.Fatalf("resumed attempt did not commit once on its new claim: %+v", resumed)
	}
	prompt, _ := launches[0]["prompt"].(string)
	if !strings.Contains(prompt, first.Value) || !strings.Contains(prompt, replacement.Value) {
		t.Fatal("resumed provider did not receive previous and replacement inputs")
	}
	var saved invocation
	raw, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	if err := strict(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Status != "superseded" || saved.ClaimOperationID != original.ExpectedClaim || saved.Receipt != nil {
		t.Fatalf("old outcome was not retained as uncommitted evidence: %+v", saved)
	}
}

func TestReceiptRecoveryUsesOriginalClaimAfterSameSessionResume(t *testing.T) {
	cfg, w, contextPath, marker := fixture(t, "codex")
	t.Setenv("AGENTCLI_FAKE_MODE", "question")
	if err := Run(context.Background(), cfg, contextPath, io.Discard); err != nil {
		t.Fatal(err)
	}
	oldNative, old, journal := loadJournal(t, w)
	claimID := w.Task.Claim.OperationID
	if old.Receipt == nil || len(old.Requests) != 1 || old.ClaimOperationID != claimID || old.Requests[0].ExpectedClaim != claimID {
		t.Fatal("waiting receipt omitted the original exact claim")
	}
	operationID := old.Receipt.OperationID
	old.Receipt, old.Status = nil, "pending"
	if err := writeJSON(journal, old); err != nil {
		t.Fatal(err)
	}
	store, err := core.Open(w.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	answerSavedQuestion(t, store, w.Task.ID)
	w.Task = *applyTest(t, store, core.Request{Action: "task.resume", ExecutionKey: w.ExecutionKey, TaskID: w.Task.ID, Role: w.Role}).Task
	if w.Task.Claim.OperationID == claimID || w.Task.Claim.SessionID != w.SessionID {
		t.Fatal("fixture did not create a new claim on the same session")
	}
	if err := writeJSON(contextPath, w); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTCLI_FAKE_MODE", "submitted")
	if err := Run(context.Background(), cfg, contextPath, io.Discard); err != nil {
		t.Fatal(err)
	}
	native, newest, _ := loadJournal(t, w)
	if native.NativeSessionID != oldNative.NativeSessionID || len(calls(t, marker)) != 2 || newest.Receipt == nil ||
		len(newest.Requests) != 1 || newest.Requests[0].ExpectedClaim != w.Task.Claim.OperationID {
		t.Fatal("new attempt did not continue the original conversation exactly once")
	}
	data, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	var recovered invocation
	if err := strict(data, &recovered); err != nil {
		t.Fatal(err)
	}
	if recovered.Status != "applied" || recovered.Receipt == nil || recovered.Receipt.OperationID != operationID || recovered.ClaimOperationID != claimID {
		t.Fatalf("old outcome was superseded instead of recovering its receipt: %+v", recovered)
	}
}

func TestDependencyOutputSchemaAndRequestStayBoundToInvocation(t *testing.T) {
	var schema struct {
		Properties map[string]json.RawMessage
		Required   []string
	}
	if err := json.Unmarshal([]byte(outcomeSchema), &schema); err != nil {
		t.Fatal(err)
	}
	var output struct {
		Type       []string
		Required   []string
		Properties map[string]struct{ Enum []string }
	}
	if err := json.Unmarshal(schema.Properties["output"], &output); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(schema.Required, "output") || !slices.Equal(output.Type, []string{"object", "null"}) ||
		!slices.Equal(output.Required, []string{"kind", "value"}) || !slices.Equal(output.Properties["kind"].Enum, []string{"git_commit", "sha256"}) ||
		schema.Properties["expected_claim"] != nil {
		t.Fatalf("wrong provider output schema or provider can pick a claim: %s", schema.Properties["output"])
	}
	artifact := &core.OutputReference{Kind: "sha256", Value: strings.Repeat("d", 64)}
	inv := invocation{ID: "turn", ClaimOperationID: "original-claim", Outcome: &Outcome{
		Outcome: "submitted", Summary: "Published the artifact", Evidence: []string{"Checked its digest"}, Output: artifact,
	}}
	if err := validateOutcome(*inv.Outcome, "implementer"); err != nil {
		t.Fatal(err)
	}
	w := runner.WorkerContext{ExecutionKey: "worker", Task: core.Task{ID: "DEMO-000001", Claim: &core.Claim{OperationID: "new-claim"}}}
	revision := int64(11)
	request := outcomeRequest(w, &inv, "journal.json", &revision, "observed-commit")
	if request.Action != "task.submit" || request.ExpectedClaim != "original-claim" || request.Output == nil || *request.Output != *artifact ||
		request.ExpectedRevision == nil || *request.ExpectedRevision != revision || request.ExpectedCommit != "observed-commit" {
		t.Fatalf("outcome lost its artifact or original claim binding: %+v", request)
	}
	for _, o := range []Outcome{
		{Outcome: "passed", Summary: "Verifier supplied an output", Evidence: []string{"check"}, Output: artifact},
		{Outcome: "waiting", Summary: "Wait with output", WaitGate: &core.WaitGate{Kind: "resource", Value: "fixture"}, Output: artifact},
	} {
		role := "verifier"
		if o.Outcome == "waiting" {
			role = "implementer"
		}
		if err := validateOutcome(o, role); err == nil {
			t.Fatalf("%s published implementation output with %s", role, o.Outcome)
		}
	}
}
