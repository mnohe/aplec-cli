package core

import (
	"testing"
	"time"
)

func TestResourceActivityPolicyResetsObservationAndSurvivesReceiptReplay(t *testing.T) {
	store, _ := newStore(t)
	define := func(p *ResourceActivityProof, requires bool) Request {
		s := snap(t, store)
		return Request{Action: "resource.define", Resource: &Resource{Name: "fixture", Capacity: 1, RequiresObservation: requires, ActivityProof: p}, ExpectedRevision: &s.Revision, ExpectedCommit: s.AuthorityCommit, Reason: "Configure synthetic resource"}
	}
	p := ResourceActivityProof{IdleWhenProbeAvailable: true, GraceSeconds: 180}
	rejects(t, store, define(&p, false))
	rejects(t, store, define(&ResourceActivityProof{}, true))
	rejects(t, store, define(&ResourceActivityProof{IdleWhenProbeAvailable: true, GraceSeconds: -1}, true))
	req := define(&p, true)
	req.OperationID = "resource-with-activity-policy"
	first := apply(t, store, req)
	s := snap(t, store)
	at := time.Now().UTC()
	observe := Request{Action: "resource.observe", Resource: &Resource{Name: "fixture", Observation: &ResourceObservation{Available: true, At: at.Format(time.RFC3339Nano), ExpiresAt: at.Add(time.Hour).Format(time.RFC3339Nano), Evidence: []Evidence{{Summary: "Synthetic observation"}}}}, ExpectedRevision: &s.Revision, ExpectedCommit: s.AuthorityCommit, Reason: "Record known idle fixture"}
	apply(t, store, observe)
	reset := apply(t, store, define(&ResourceActivityProof{IdleWhenProbeAvailable: true, GraceSeconds: 0}, true))
	replay := apply(t, store, req)
	if !sameSemantic(replay, first) || *replay.Resource.ActivityProof != p || reset.Resource.DefinitionID == first.Resource.DefinitionID || reset.Resource.Observation != nil {
		t.Fatal("policy change or replay lost the original policy, epoch, or observation isolation")
	}
}

func TestObservedResourceCapacityAndAdmission(t *testing.T) {
	store, _ := newStore(t)
	observe := func(action string, resource Resource) Request {
		snapshot := snap(t, store)
		return Request{Action: action, Resource: &resource, ExpectedRevision: &snapshot.Revision, ExpectedCommit: snapshot.AuthorityCommit, Reason: "Configure a disposable test resource"}
	}
	apply(t, store, observe("resource.define", Resource{Name: "test-pool", Capacity: 2, RequiresObservation: true}))
	for _, id := range []string{"PROJ-009000", "PROJ-009001", "PROJ-009002"} {
		apply(t, store, Request{Action: "task.create", Task: &Task{ID: id, Project: "PROJ", Title: "Test a resource", Scope: "Inspect the fixture", Steps: []string{"Inspect"}, AcceptanceCriteria: []string{"Inspection recorded"}, State: "ready", RequiredResources: []string{"test-pool"}}})
	}
	rejects(t, store, Request{Action: "task.claim", TaskID: "PROJ-009000", ExecutionKey: "worker", SessionID: "before-observation"})
	now := time.Now().UTC()
	request := observe("resource.observe", Resource{Name: "test-pool", Observation: &ResourceObservation{Available: true, At: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano), Evidence: []Evidence{{Summary: "Disposable fixture is reachable"}}}})
	request.OperationID = "observe-test-pool"
	apply(t, store, request)
	claim(t, store, "PROJ-009000", "worker", "implementer")
	claim(t, store, "PROJ-009001", "other", "implementer")
	rejects(t, store, Request{Action: "task.claim", TaskID: "PROJ-009002", ExecutionKey: "checker", SessionID: "capacity-exceeded"})
	if result := apply(t, store, request); result.Resource == nil || !result.Resource.Observation.Available {
		t.Fatal("original observation receipt was not replayed exactly")
	}
	// An availability change blocks future admission without dropping live leases.
	newer := time.Now().UTC()
	request = observe("resource.observe", Resource{Name: "test-pool", Observation: &ResourceObservation{Available: false, At: newer.Format(time.RFC3339Nano), ExpiresAt: newer.Add(time.Hour).Format(time.RFC3339Nano), Evidence: []Evidence{{Summary: "Fixture is temporarily unavailable"}}}})
	apply(t, store, request)
	for _, earlier := range []time.Time{newer.Add(-time.Millisecond), newer} {
		stale := observe("resource.observe", Resource{Name: "test-pool", Observation: &ResourceObservation{
			Available: true, At: earlier.Format(time.RFC3339Nano), ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano),
			Evidence: []Evidence{{Summary: "Earlier successful access"}},
		}})
		rejects(t, store, stale)
	}
	if snapshot := snap(t, store); snapshot.Tasks["PROJ-009000"].Claim == nil || snapshot.Tasks["PROJ-009001"].Claim == nil {
		t.Fatal("observation discarded active lease ownership")
	} else if snapshot.Resources["test-pool"].Observation.Available {
		t.Fatal("earlier observation overrode a newer unavailable fact")
	}
	rejects(t, store, observe("resource.define", Resource{Name: "test-pool", Capacity: 3}))
}

func TestCanonicalResourceSpellingCannotBypassAvailability(t *testing.T) {
	s := fresh()
	s.Resources = map[string]Resource{"bench": {Name: "bench", Capacity: 1, RequiresObservation: true}}
	task := Task{ID: "PROJ-000001", State: "ready", RoleResources: map[string][]string{"implementer": {"Bench"}}}
	if err := validateResourceSpelling(task, s.Resources); err == nil || UnavailableResource(s, task) != "Bench" {
		t.Fatal("the resource catalog spelling could be bypassed")
	}
	for _, state := range []string{"done", "planning"} {
		task.State = state
		if err := validateResourceSpelling(task, s.Resources); err != nil {
			t.Fatalf("%s record lost its spelling: %v", state, err)
		}
	}
	task.State = "ready"
	task.RoleResources["implementer"] = []string{"legacy-phone"}
	if err := validateResourceSpelling(task, s.Resources); err != nil || UnavailableResource(s, task) != "" ||
		ResourceCapacity(s, "legacy-phone") != 1 {
		t.Fatal("undeclared legacy resource lost its exclusive-lease behavior")
	}
	s.Resources["Bench"] = Resource{Name: "Bench", Capacity: 1}
	if err := ValidateSnapshot(s); err == nil {
		t.Fatal("two spellings could create separate capacity pools")
	}
}

func TestResourceObservationIsBoundToLogicalTime(t *testing.T) {
	at := time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC)
	resource := Resource{Name: "fixture", Capacity: 1, RequiresObservation: true, Observation: &ResourceObservation{Available: true, At: at.Format(time.RFC3339Nano), ExpiresAt: at.Add(time.Minute).Format(time.RFC3339Nano), Evidence: []Evidence{{Summary: "Historical simulation input"}}}}
	snapshot := Snapshot{Resources: map[string]Resource{"fixture": resource}}
	if got := ResourceAvailability(snapshot, "fixture", at.Add(time.Second)); got != "" {
		t.Fatal(got)
	}
	for _, outside := range []time.Time{at.Add(-time.Second), at.Add(time.Minute)} {
		if ResourceAvailability(snapshot, "fixture", outside) == "" {
			t.Fatal("future or expired observation authorized admission")
		}
	}
	snapshot.Tasks = map[string]Task{}
	snapshot.evaluationAt = at.Add(time.Second)
	if UnavailableResource(snapshot, Task{RequiredResources: []string{"fixture"}}) != "" {
		t.Fatal("historical operation incorrectly used the machine's present clock")
	}
	// An explicitly observed outage applies even to a local lease without a
	// continuous probe. It ceases at its declared expiry.
	local := resource
	local.RequiresObservation = false
	observation := *resource.Observation
	observation.Available = false
	local.Observation = &observation
	snapshot.Resources["fixture"] = local
	if ResourceAvailability(snapshot, "fixture", at.Add(time.Second)) == "" {
		t.Fatal("explicit local resource outage ignored")
	}
	if ResourceAvailability(snapshot, "fixture", at.Add(time.Minute)) != "" {
		t.Fatal("expired optional outage did not return to local lease behavior")
	}
}

func TestHistoricalRetryCannotResumeBeforeItsLogicalDeadline(t *testing.T) {
	at := time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC)
	makeSnapshot := func() Snapshot {
		s := fresh()
		s.ProductID = "PROJ"
		s.Queue.Tasks = []string{"PROJ-009003"}

		s.Tasks["PROJ-009003"] = Task{ID: "PROJ-009003", Project: "PROJ", SpecificationState: "planned", Title: "Inspect", Scope: "Inspect the fixture", Steps: []string{"Inspect"}, AcceptanceCriteria: []string{"Recorded"}, State: "waiting", WaitGate: &WaitGate{ID: "retry", Kind: "resource", Value: "implementer"}, RetryAt: at.Add(time.Minute).Format(time.RFC3339Nano)}
		return s
	}
	req := Request{Action: "task.claim", ExecutionKey: "human", TaskID: "PROJ-009003", SessionID: "fixture", Role: "implementer", GateID: "retry", OperationID: "resume", Evidence: []Evidence{{Summary: "Historical scenario input"}}}
	before := makeSnapshot()
	if _, err := evaluateAt(&before, req, nil, nil, at.Format(time.RFC3339Nano)); err == nil {
		t.Fatal("present wall clock bypassed a historical retry deadline")
	}
	after := makeSnapshot()
	resumedAt := at.Add(time.Minute + time.Second)
	result, err := evaluateAt(&after, req, nil, nil, resumedAt.Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	if result.Task.Claim == nil || result.Task.Evidence[0].At != resumedAt.Format(time.RFC3339Nano) {
		t.Fatal("claim evidence did not use the operation's logical time")
	}
}

func TestAvailabilityBindingChangesPreserveExistingClaims(t *testing.T) {
	at := time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC)
	snapshot := fresh()
	snapshot.ProductID = "PROJ"

	snapshot.Resources = map[string]Resource{"pool": {Name: "pool", Capacity: 1}}
	snapshot.Tasks["PROJ-009004"] = Task{ID: "PROJ-009004", Project: "PROJ", Title: "Inspect", Scope: "Inspect the fixture", Steps: []string{"Inspect"}, AcceptanceCriteria: []string{"Recorded"}, State: "ongoing", RequiredResources: []string{"pool"}, Claim: &Claim{ExecutionKey: "worker", Role: "implementer", SessionID: "existing-session"}}
	revision := snapshot.Revision
	request := Request{Action: "resource.define", ExecutionKey: "owner", OperationID: "bind-observation", ExpectedRevision: &revision, ExpectedCommit: "observed-commit", Reason: "Bind a new readiness check for future admissions", Resource: &Resource{Name: "pool", Capacity: 1, RequiresObservation: true}}
	if _, err := evaluateAt(&snapshot, request, nil, nil, at.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if snapshot.Tasks["PROJ-009004"].Claim == nil || snapshot.Tasks["PROJ-009004"].Claim.SessionID != "existing-session" {
		t.Fatal("same-capacity readiness binding discarded a live claim")
	}
	if ResourceAvailability(snapshot, "pool", at) == "" {
		t.Fatal("future admission bypassed the newly required readiness check")
	}
	request = Request{Action: "resource.observe", ExecutionKey: "owner", OperationID: "old-fact", ExpectedRevision: &snapshot.Revision, ExpectedCommit: "observed-commit", Reason: "Attempt stale evidence after a definition reset", Resource: &Resource{Name: "pool", Observation: &ResourceObservation{Available: true, At: at.Add(-time.Minute).Format(time.RFC3339Nano), ExpiresAt: at.Add(time.Hour).Format(time.RFC3339Nano), Evidence: []Evidence{{Summary: "Earlier observation"}}}}}
	if _, err := evaluateAt(&snapshot, request, nil, nil, at.Add(time.Second).Format(time.RFC3339Nano)); err == nil {
		t.Fatal("pre-definition availability evidence was accepted")
	}
}
