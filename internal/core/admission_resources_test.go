package core

import (
	"reflect"
	"testing"
	"time"
)

func TestAdmissionDeclarationsCheckHealthWithoutClaimCustody(t *testing.T) {
	store, _ := newStore(t)
	before := snap(t, store)
	apply(t, store, Request{Action: "resource.define", Resource: &Resource{Name: "lab", Capacity: 1, RequiresObservation: true}, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Private test lab"})
	for _, id := range []string{"PROJ-005100", "PROJ-005101", "PROJ-005102", "PROJ-005103"} {
		apply(t, store, Request{Action: "task.create", Task: &Task{ID: id, Project: "PROJ", Title: "Inspect output", Scope: "Private fixture", AcceptanceCriteria: []string{"Checked output"}, State: "ready", AdmissionResources: map[string][]string{"implementer": {"lab"}}}})
	}
	rejects(t, store, Request{Action: "task.claim", TaskID: "PROJ-005100", ExecutionKey: "worker", SessionID: "no-health"})
	before = snap(t, store)
	now := time.Now().UTC()
	apply(t, store, Request{Action: "resource.observe", Resource: &Resource{Name: "lab", Observation: &ResourceObservation{Available: true, At: now.Format(time.RFC3339Nano), ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano), Evidence: []Evidence{{Summary: "Private lab reachable"}}}}, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Private check"})
	claim(t, store, "PROJ-005100", "worker", "implementer")
	claim(t, store, "PROJ-005101", "other", "implementer")
	before = snap(t, store)
	if len(TaskResources(before.Tasks["PROJ-005100"])) != 0 {
		t.Fatal("availability declaration reserved a claim slot")
	}
	reservation := before.Tasks["PROJ-005102"]
	reservation.AdmissionResources = nil
	reservation.RequiredResources = []string{"lab"}
	apply(t, store, Request{Action: "task.update", Task: &reservation, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "This task reserves the lab"})
	claim(t, store, reservation.ID, "checker", "implementer")
	rejects(t, store, Request{Action: "task.claim", TaskID: "PROJ-005103", ExecutionKey: "worker", SessionID: "busy"})
	before = snap(t, store)
	original := before.Tasks["PROJ-005100"]
	apply(t, store, Request{Action: "task.resources", TaskID: original.ID, AdmissionResources: map[string][]string{"implementer": {}}, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Availability hint no longer needed"})
	after := snap(t, store).Tasks[original.ID]
	if !reflect.DeepEqual(original.Claim, after.Claim) || AuthoredTaskDigest(original) != AuthoredTaskDigest(after) {
		t.Fatal("scheduling declaration edit replaced a claim or acceptance contract")
	}
}

func TestOperationWaitDoesNotCreateWholeClaimReservation(t *testing.T) {
	s := Snapshot{Resources: map[string]Resource{"device": {Name: "device", Capacity: 1}}}
	for _, operation := range []bool{false, true} {
		task := Task{State: "ongoing", Claim: &Claim{ExecutionKey: "worker", Role: "implementer"}}
		r := Request{OperationID: "wait", Action: "task.wait", WaitGate: &WaitGate{Kind: "resource", Value: "device", Operation: operation}}
		if err := requestWait(s, &task, r, true, false); err != nil {
			t.Fatal(err)
		}
		if (len(task.RequestedResources) == 0) != operation {
			t.Fatalf("wrong resource custody for operation=%v", operation)
		}
	}
	for _, gate := range []WaitGate{{ID: "x", Kind: "question", Value: "device", Operation: true}, {ID: "x", Kind: "resource", Value: "unknown", Operation: true}} {
		if validateGate(s, gate) == nil {
			t.Fatal("invalid operation wait accepted")
		}
	}
}

func TestResourcePlanPreservesClearAndOmission(t *testing.T) {
	for _, raw := range []string{`{}`, `{"role_resources":{}}`, `{"admission_resources":{}}`, `{"implementer":["lab"]}`, `{"admission_resources":{"verifier":["device"]}}`} {
		if _, err := DecodeResourcePlan([]byte(raw)); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	for _, raw := range []string{`null`, `{"admission_resources":null}`, `{"admission_resources":{},"extra":1}`, `{"admission_resources":{"Supervisor":["lab"]}}`} {
		if _, err := DecodeResourcePlan([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
