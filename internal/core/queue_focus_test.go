package core

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestQueueFocusHistoricalAndCurrentDependencyClosure(t *testing.T) {
	s := Snapshot{Tasks: map[string]Task{
		"M":     {ID: "M", Dependencies: []string{"history"}, VerificationDependencies: []string{"verify-only"}},
		"extra": {ID: "extra"}, "history": {ID: "history"}, "archived": {ID: "archived"},
		"added": {ID: "added"}, "verify-only": {ID: "verify-only"},
	}}
	focus := QueueFocus{Milestone: "M", AdditionalRoots: []string{"extra"}, HistoricalDependencies: map[string][]string{"history": {"archived"}},
		ReleaseCriteria: []string{"go", "reopened"}, MilestoneCriterion: "go", Evidence: []Evidence{{Summary: "Original focus", Reference: "commit:focus"}}}
	if err := activateQueueFocus(&s, Request{OperationID: "import"}, focus); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"M", "extra", "history", "archived"} {
		if got := QueueFocusResource(s, s.Tasks[id]); got != "" {
			t.Fatalf("omitted %s from closure: %s", id, got)
		}
	}
	for _, id := range []string{"added", "verify-only"} {
		if got := QueueFocusResource(s, s.Tasks[id]); got != "queue-focus:import" {
			t.Fatalf("unexpected eligibility for %s: %s", id, got)
		}
	}
	old := s.Tasks["history"]
	edited := old
	edited.Dependencies = []string{"added"}
	replaceFocusDependencies(&s, edited, old, false)
	s.Tasks[edited.ID] = edited
	if QueueFocusResource(s, s.Tasks["added"]) != "" || QueueFocusResource(s, s.Tasks["archived"]) == "" || len(focus.HistoricalDependencies["history"]) != 1 {
		t.Fatal("native graph replacement did not supersede just the historical fallback")
	}
	renamed := migrateQueueFocus(&focus, map[string]string{"M": "renamed", "history": "old-history", "archived": "old-task"})
	if renamed.Milestone != "renamed" || renamed.HistoricalDependencies["old-history"][0] != "old-task" || focus.Milestone != "M" {
		t.Fatal("ID migration did not preserve the original focus receipt")
	}
}

func TestQueueFocusMilestoneDecisionBelongsToCurrentSubmission(t *testing.T) {
	s := Snapshot{StoreID: "store", QueueFocus: &QueueFocus{ActivationOperationID: "focus", MilestoneCriterion: "go"}}
	goDecision := Evidence{Kind: "go", Summary: "GO", Reference: "pinned:decision"}
	note := Event{OperationID: "note", Action: "task.note", ExecutionKey: "supervisor", TaskID: "M", Revision: 8, MilestoneDecisionFocusID: "focus", Evidence: []Evidence{goDecision}}
	old := Task{ID: "M", SubmissionOrigin: "first-submit", History: []Event{note}}
	r := Result{OperationID: "note", Action: "task.note", StoreID: "store", Revision: 8, Task: &old}
	find := func(id string) (Result, bool) { return r, id == r.OperationID }
	check := func(task Task, e Evidence) error {
		return milestoneDecisionReceipt(s, task, []Event{note}, []Evidence{e}, find)
	}
	if err := check(old, goDecision); err != nil {
		t.Fatal(err)
	}
	replacement := old
	replacement.SubmissionOrigin = "second-submit"
	if check(replacement, goDecision) == nil {
		t.Fatal("prior GO survived replacement of the milestone submission")
	}
	wrong := goDecision
	wrong.Reference = "pinned:different"
	if check(old, wrong) == nil {
		t.Fatal("release changed the milestone decision reference")
	}
}

func TestQueueFocusImportAndReceiptIntegrity(t *testing.T) {
	s := fresh()
	s.ProductID = "PROJ"

	source := fresh()
	for _, id := range []string{"milestone", "archive", "leaf", "other"} {
		source.Tasks[id] = Task{ID: id, Project: "PROJ", State: "planning", Title: id}
	}
	m := source.Tasks["milestone"]
	m.Dependencies = []string{"archive"}
	source.Tasks[m.ID] = m
	source.QueueFocus = &QueueFocus{Milestone: m.ID, HistoricalDependencies: map[string][]string{"archive": {"leaf"}},
		ReleaseCriteria: []string{"owner-decision"}, Evidence: []Evidence{{Summary: "Original focus", Reference: "source:revision:path"}}}
	rev := s.Revision
	r := Request{Action: "import", ExecutionKey: "human", OperationID: "native-import", ExpectedRevision: &rev, ExpectedCommit: "observed", Snapshot: &source}
	got, err := evaluateAt(&s, r, nil, nil, "2026-12-06T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if got.QueueFocus.ActivationOperationID != r.OperationID || source.QueueFocus.ActivationOperationID != "" ||
		len(s.Queue.Tasks) != 0 || !slices.Equal(s.QueueFocus.HistoricalDependencies["archive"], []string{"leaf"}) {
		t.Fatal("import did not bind the exact historical closure to its own receipt")
	}
	if err := validateFocusReceipt(s, got); err != nil {
		t.Fatal(err)
	}
	if s.SchemaVersion != SchemaVersion || source.SchemaVersion != SchemaVersion {
		t.Fatal("focused import did not selectively promote the native schema")
	}
	downgraded := s
	downgraded.SchemaVersion = SchemaVersion + 1
	if ValidateSnapshot(downgraded) == nil {
		t.Fatal("active focus accepted under the older store schema")
	}
	downgraded.QueueFocus = nil
	if ValidateSnapshot(downgraded) == nil {
		t.Fatal("prior focus history accepted under the older store schema")
	}
	edited := *s.QueueFocus
	edited.AdditionalRoots = []string{"other"}
	s.QueueFocus = &edited
	if validateFocusReceipt(s, got) == nil {
		t.Fatal("edited roots accepted without a native policy receipt")
	}
	s.QueueFocus = nil
	if validateFocusReceipt(s, got) == nil {
		t.Fatal("removed policy accepted without a release receipt")
	}
}

func TestQueueFocusSchemaRestoreAndExplicitEmptyHistoricalDependencies(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenProduct(filepath.Join(dir, "store"), "PROJ")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	roundTrip := func(schema int) Snapshot {
		t.Helper()
		base := t.TempDir()
		archive := filepath.Join(base, "backup.json")
		if err := store.Backup(archive); err != nil {
			t.Fatal(err)
		}
		reader, err := os.Open(archive)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		restored := filepath.Join(base, "restored")
		if err := Restore(restored, reader); err != nil {
			t.Fatal(err)
		}
		s, err := ReadSnapshot(restored)
		if err != nil || s.SchemaVersion != schema {
			t.Fatalf("restore schema %d: %v", s.SchemaVersion, err)
		}
		return s
	}
	before := roundTrip(SchemaVersion)
	source := fresh()
	source.SchemaVersion = SchemaVersion
	for _, id := range []string{"root", "archive", "leaf"} {
		source.Tasks[id] = Task{ID: id, Project: "DEMO", Title: id, State: "planning"}
	}
	source.QueueFocus = &QueueFocus{Milestone: "root", HistoricalDependencies: map[string][]string{"root": {"archive"}, "archive": {"leaf"}},
		ReleaseCriteria: []string{"approved"}, Evidence: []Evidence{{Summary: "Original focus", Reference: "fixture:focus"}}}
	apply(t, store, Request{Action: "import", OperationID: "import-focus", ExpectedRevision: &before.Revision, Snapshot: &source})
	restored := roundTrip(SchemaVersion)
	if restored.QueueFocus.ActivationOperationID != "import-focus" || len(restored.Queue.Tasks) != 0 || !slices.Equal(restored.QueueFocus.HistoricalDependencies["archive"], []string{"leaf"}) {
		t.Fatal("restore lost the focused historical closure")
	}
	now := snap(t, store)
	task := now.Tasks["archive"]
	task.Dependencies = []string{}
	clear := Request{Action: "task.update", ExecutionKey: "human", OperationID: "clear-edges", ExpectedRevision: &now.Revision, ExpectedCommit: now.AuthorityCommit,
		ExpectedFocusID: "import-focus", Task: &task, Reason: "Replace historical dependencies with their current empty list"}
	first := apply(t, store, clear)
	if replay := apply(t, store, clear); replay.Revision != first.Revision || first.QueueFocus == nil || len(first.QueueFocus.HistoricalDependencies["root"]) != 1 {
		t.Fatal("explicit empty replacement or exact receipt retry changed the wrong focus data")
	}
	omitted := task
	omitted.Dependencies = nil
	invalid := clear
	invalid.Task = &omitted
	if _, err := store.Apply(invalid); !errors.Is(err, ErrInvalid) {
		t.Fatalf("omitted list recovered an explicit-empty receipt: %v", err)
	}
	invalid = clear
	invalid.ExpectedFocusID = "another-focus"
	if _, err := store.Apply(invalid); !errors.Is(err, ErrConflict) {
		t.Fatalf("different activation recovered an explicit-empty receipt: %v", err)
	}
	now = snap(t, store)
	if len(now.QueueFocus.HistoricalDependencies["archive"]) != 0 || len(now.Queue.Tasks) != 0 {
		t.Fatal("explicit empty list did not narrow the closure")
	}
}

func TestQueueFocusNativeAdmissionAndExplicitRelease(t *testing.T) {
	store, _ := newStore(t)
	const milestone, outside = "PROJ-000001", "PROJ-000002"
	newTask(t, store, milestone)
	newTask(t, store, outside)
	ready(t, store, milestone)
	ready(t, store, outside)
	apply(t, store, Request{Action: "policy.set", Policy: &Policy{Verification: Bool(true)}, AgentCLIs: []string{"first", "second"}, ExpectedRevision: revision(t, store)})
	claim(t, store, outside, "worker", "implementer")
	observed := func(r Request) Request {
		now := snap(t, store)
		r.ExpectedRevision, r.ExpectedCommit = &now.Revision, now.AuthorityCommit
		return r
	}
	decision := Evidence{Kind: "milestone-go", Summary: "Recorded milestone GO", Reference: "git:decision"}
	reopen := Evidence{Kind: "gate-reopened", Summary: "Production gate explicitly reopened", Reference: "git:reopen"}
	set := Request{Action: "queue.focus.set", OperationID: "focus-activation", ExecutionKey: "human", Reason: "Limit new work",
		QueueFocus: &QueueFocus{Milestone: milestone, MilestoneCriterion: decision.Kind, ReleaseCriteria: []string{decision.Kind, reopen.Kind}},
		Evidence:   []Evidence{{Summary: "Approved focus directive", Reference: "git:focus"}}}
	wrong := observed(set)
	wrong.OperationID, wrong.ExpectedCommit = "unobserved-activation", "unobserved"
	rejects(t, store, wrong)
	set = observed(set)
	first := apply(t, store, set)
	rejects(t, store, observed(Request{Action: "queue.policy", ExecutionKey: "human", QueueFocusMode: Bool(false)}))
	if first.QueueFocus.ActivationOperationID != set.OperationID || apply(t, store, set).Revision != first.Revision {
		t.Fatal("activation retry changed the policy")
	}
	// The original active implementation can integrate its result. Neither
	// the retained implementer nor a fresh verifier can start a new phase.
	submit(t, store, outside)
	apply(t, store, Request{Action: "queue.remove", TaskID: outside})
	for _, r := range []Request{
		{Action: "task.resume", ExecutionKey: "worker", Role: "implementer"}, {Action: "task.claim", ExecutionKey: "checker", Role: "verifier", SessionID: "new"},
	} {
		r.OperationID, r.TaskID = "outside-"+r.Role, outside
		if _, err := store.Apply(r); err == nil || !strings.Contains(err.Error(), "queue focus") {
			t.Fatalf("outside admission returned %v", err)
		}
	}
	gate := apply(t, store, observed(Request{Schedule: true, Action: "task.wait", ExecutionKey: "checker", TaskID: outside, Role: "verifier",
		WaitGate: &WaitGate{Kind: "resource", Value: queueFocusPrefix + first.OperationID}, Reason: "Excluded from focus"}))
	if len(gate.Task.RequestedResources) != 0 {
		t.Fatal("focus wait acquired a physical resource")
	}
	rejects(t, store, Request{Action: "task.resolve", ExecutionKey: "checker", TaskID: outside, GateID: gate.OperationID, Role: "verifier"})
	claim(t, store, milestone, "worker", "implementer")
	submit(t, store, milestone)
	release := Request{Action: "queue.focus.release", ExecutionKey: "human", ExpectedFocusID: set.OperationID, Reason: "Release recorded focus", Evidence: []Evidence{decision, reopen}}
	rejects(t, store, observed(release))
	claim(t, store, milestone, "checker", "verifier")
	apply(t, store, Request{Action: "task.verify", ExecutionKey: "checker", TaskID: milestone, Outcome: "passed", Evidence: []Evidence{{Summary: "Checked current submission independently"}}})
	settleFixture(t, store, milestone)
	rejects(t, store, observed(release))
	note := Request{Action: "task.note", ExecutionKey: "worker", TaskID: milestone, Reason: "Record the GO artifact", Evidence: []Evidence{decision}}
	note.ExpectedCommit = "unobserved"
	rejects(t, store, note)
	note.ExpectedCommit = ""
	note.ExecutionKey = "human"
	apply(t, store, observed(note))
	missing := release
	missing.Evidence = []Evidence{decision}
	rejects(t, store, observed(missing))
	wrong = release
	wrong.ExpectedFocusID = "other-activation"
	rejects(t, store, observed(wrong))
	wrong = release
	wrong.ExpectedCommit = "unobserved"
	rejects(t, store, wrong)
	// A persisted metadata change cannot silently release the active policy.
	current := snap(t, store)
	current.QueueFocus = nil
	if err := validateFocusReceipt(current, first); err == nil {
		t.Fatal("lost focus metadata accepted")
	}
	release.OperationID = "release-focus"
	release = observed(release)
	end := apply(t, store, release)
	if end.ReleasedFocusID != set.OperationID || apply(t, store, release).Revision != end.Revision {
		t.Fatal("release lost the original activation identity")
	}
	if now := snap(t, store); now.SchemaVersion != SchemaVersion || now.QueueFocus != nil || now.Queue.Focus {
		t.Fatal("releasing focus downgraded the store")
	}
	// Releasing the protected milestone enables refill; it doesn't discard
	// other selected work or admit a task that was never placed on the queue.
	apply(t, store, Request{Action: "queue.place", TaskID: outside})
	apply(t, store, Request{Action: "task.claim", TaskID: outside, Role: "verifier", ExecutionKey: "checker", SessionID: "fresh-check", GateID: gate.OperationID})
}
