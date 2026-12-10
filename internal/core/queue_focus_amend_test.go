package core

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestQueueFocusAmendmentKeepsTheOriginalReleaseContract(t *testing.T) {
	revision := int64(7)
	focus := &QueueFocus{ActivationOperationID: "focus-start", Milestone: "PROJ-000001", AdditionalRoots: []string{"PROJ-000002"},
		MilestoneCriterion: "milestone-go", ReleaseCriteria: []string{"milestone-go", "gate-reopened"},
		Evidence: []Evidence{{Summary: "Original focus", Reference: "source:initial"}}}
	snapshot := Snapshot{QueueFocus: focus, Tasks: map[string]Task{
		"PROJ-000001": {ID: "PROJ-000001"}, "PROJ-000002": {ID: "PROJ-000002"}, "PROJ-000003": {ID: "PROJ-000003"},
	}}
	base := Request{Action: "queue.focus.amend", OperationID: "focus-amend", ExecutionKey: "owner", ExpectedFocusID: focus.ActivationOperationID,
		ExpectedRevision: &revision, ExpectedCommit: strings.Repeat("a", 40), Reason: "Add the separately recorded independent check",
		QueueFocus: &QueueFocus{AdditionalRoots: []string{"PROJ-000002", "PROJ-000003"}}, Evidence: []Evidence{{Summary: "Recorded temporary exception", Reference: "source:exception"}}}
	for _, change := range []func(*Request){
		func(r *Request) { r.ExpectedFocusID = "stale-focus" },
		func(r *Request) { r.ExpectedRevision = nil },
		func(r *Request) { r.ExpectedCommit = "" },
		func(r *Request) { r.Evidence = nil },
		func(r *Request) { r.Evidence = []Evidence{{Summary: "Unreferenced assertion"}} },
		func(r *Request) { r.QueueFocus.Milestone = "PROJ-000003" },
		func(r *Request) { r.QueueFocus.ReleaseCriteria = []string{} },
		func(r *Request) { r.QueueFocus.MilestoneCriterion = "changed" },
		func(r *Request) { r.QueueFocus.HistoricalDependencies = map[string][]string{} },
		func(r *Request) { r.QueueFocus.ActivationOperationID = "replacement" },
		func(r *Request) { r.QueueFocus.AdditionalRoots = []string{"missing"} },
		func(r *Request) { r.QueueFocus.AdditionalRoots = []string{"PROJ-000002"} },
	} {
		request := base
		proposed := *base.QueueFocus
		request.QueueFocus = &proposed
		change(&request)
		observed := snapshot
		if err := editQueueFocus(&observed, request); err == nil || observed.QueueFocus != focus {
			t.Fatalf("invalid amendment changed the policy: %+v, %v", request, err)
		}
	}
	observed := snapshot
	if err := editQueueFocus(&observed, base); err != nil {
		t.Fatal(err)
	}
	if observed.QueueFocus == focus || observed.QueueFocus.ActivationOperationID != focus.ActivationOperationID || observed.QueueFocus.Milestone != focus.Milestone ||
		!slices.Equal(observed.QueueFocus.ReleaseCriteria, focus.ReleaseCriteria) || observed.QueueFocus.MilestoneCriterion != focus.MilestoneCriterion ||
		len(focus.AdditionalRoots) != 1 || len(focus.Evidence) != 1 || len(observed.QueueFocus.Evidence) != 2 {
		t.Fatal("amendment replaced the original focus, release contract or activation receipt")
	}
	clear := base
	clear.QueueFocus = &QueueFocus{AdditionalRoots: []string{}}
	if err := editQueueFocus(&observed, clear); err != nil || len(observed.QueueFocus.AdditionalRoots) != 0 || observed.QueueFocus.Milestone != focus.Milestone {
		t.Fatalf("explicit empty roots did not retain the milestone focus: %v", err)
	}
	if _, err := requestDigest(clear); err != nil {
		t.Fatal(err)
	}
	clear.QueueFocus = &QueueFocus{}
	if _, err := requestDigest(clear); !errors.Is(err, ErrInvalid) {
		t.Fatalf("omitted roots could replay an explicit clear: %v", err)
	}
	for _, change := range []func(*QueueFocus){
		func(f *QueueFocus) { f.HistoricalDependencies = map[string][]string{} },
		func(f *QueueFocus) { f.ReleaseCriteria = []string{} },
		func(f *QueueFocus) { f.Evidence = []Evidence{} },
	} {
		request := base
		proposed := *base.QueueFocus
		request.QueueFocus = &proposed
		change(&proposed)
		if _, err := requestDigest(request); !errors.Is(err, ErrInvalid) {
			t.Fatalf("forbidden empty field could replay an amendment: %v", err)
		}
	}
}

func TestNativeQueueFocusExceptionAdmitsOnlyUntilRemoved(t *testing.T) {
	store, _ := newStore(t)
	const milestone, outside = "PROJ-000001", "PROJ-000002"
	newTask(t, store, milestone)
	newTask(t, store, outside)
	ready(t, store, outside)
	observed := func(request Request) Request {
		now := snap(t, store)
		request.ExpectedRevision, request.ExpectedCommit = &now.Revision, now.AuthorityCommit
		return request
	}
	activation := apply(t, store, observed(Request{Action: "queue.focus.set", ExecutionKey: "human", Reason: "Preserve the milestone gate",
		QueueFocus: &QueueFocus{Milestone: milestone, ReleaseCriteria: []string{"milestone-go", "gate-reopened"}},
		Evidence:   []Evidence{{Summary: "Initial source directive", Reference: "source:initial"}}}))
	apply(t, store, Request{Action: "queue.remove", TaskID: outside})
	wait := apply(t, store, observed(Request{Action: "task.wait", ExecutionKey: "worker", TaskID: outside, Role: "implementer", Schedule: true,
		WaitGate: &WaitGate{Kind: "resource", Value: queueFocusPrefix + activation.OperationID}, Reason: "Wait on the exclusive focus"}))
	add := observed(Request{Action: "queue.focus.amend", OperationID: "temporary-root", ExecutionKey: "human", ExpectedFocusID: activation.OperationID,
		QueueFocus: &QueueFocus{AdditionalRoots: []string{outside}}, Reason: "Record a bounded source exception",
		Evidence: []Evidence{{Summary: "Additional root approved", Reference: "source:temporary"}}})
	amended := apply(t, store, add)
	if amended.QueueFocus == nil || apply(t, store, add).Revision != amended.Revision {
		t.Fatal("amendment retry changed its receipt")
	}
	if QueuePosition(snap(t, store), outside) != 0 {
		t.Fatal("amending milestone roots silently admitted execution")
	}
	apply(t, store, Request{Action: "queue.add", TaskID: outside})
	claim := apply(t, store, Request{Action: "task.claim", ExecutionKey: "worker", TaskID: outside, Role: "implementer", SessionID: "retained-check", GateID: wait.OperationID})
	remove := observed(Request{Action: "queue.focus.amend", OperationID: "retire-temporary-root", ExecutionKey: "human", ExpectedFocusID: activation.OperationID,
		QueueFocus: &QueueFocus{AdditionalRoots: []string{}}, Reason: "Retire the explicit exception",
		Evidence: []Evidence{{Summary: "Exception removed by Supervisor", Reference: "source:retired"}}})
	end := apply(t, store, remove)
	if end.QueueFocus == nil || end.QueueFocus.ActivationOperationID != activation.OperationID || apply(t, store, remove).Revision != end.Revision {
		t.Fatal("removing an exception released the original focus")
	}
	omitted := remove
	omitted.QueueFocus = &QueueFocus{}
	if _, err := store.Apply(omitted); !errors.Is(err, ErrInvalid) {
		t.Fatalf("omission replayed the empty amendment: %v", err)
	}
	// Metadata amendments do not rewrite explicit queue intent or active custody.
	if task := snap(t, store).Tasks[outside]; task.Claim == nil || task.Claim.OperationID != claim.OperationID || QueuePosition(snap(t, store), outside) == 0 {
		t.Fatal("metadata amendment changed dispatch intent or custody")
	}
	apply(t, store, Request{Action: "queue.remove", TaskID: outside})
	settleFixture(t, store, outside)
	if _, err := store.Apply(Request{OperationID: "outside-after-removal", Action: "task.claim", TaskID: outside, ExecutionKey: "checker", Role: "implementer", SessionID: "not-started"}); err == nil || !strings.Contains(err.Error(), "queue focus") {
		t.Fatalf("removed exception admitted new work: %v", err)
	}
	current := snap(t, store)
	if err := validateFocusReceipt(current, end); err != nil {
		t.Fatalf("amended policy lost its latest native receipt: %v", err)
	}
}
