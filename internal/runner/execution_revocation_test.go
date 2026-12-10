package runner

import (
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestExecutionRevocationDistinguishesExternalResetFromCooperativeExit(t *testing.T) {
	session := &Session{ExecutionKey: "worker", Role: "verifier", SessionID: "retained", ClaimRevision: 10}
	claim := &core.Claim{ExecutionKey: session.ExecutionKey, Role: session.Role, SessionID: session.SessionID}
	edit := core.Event{Action: "task.update", ExecutionKey: "operator", Revision: 12}
	note := core.Event{Action: "task.note", ExecutionKey: "operator", Revision: 13}
	for _, tc := range []struct {
		name    string
		task    core.Task
		revoked bool
	}{
		{"external edit revokes a cleared claim", core.Task{State: "ready", History: []core.Event{edit, note}}, true},
		{"active claim survives a plan edit", core.Task{State: "ongoing", Claim: claim, History: []core.Event{edit}}, false},
		{"older edit belongs to another attempt", core.Task{State: "ready", History: []core.Event{{Action: "task.update", ExecutionKey: "operator", Revision: 9}, note}}, false},
		{"external release revokes even after a note", core.Task{State: "ready", History: []core.Event{{Action: "task.release", ExecutionKey: "operator", Revision: 11}, note}}, true},
		{"later answer does not hide external wait", core.Task{State: "ready", History: []core.Event{{Action: "task.wait", ExecutionKey: "operator", Revision: 11}, {Action: "task.answer", ExecutionKey: "operator", Revision: 12}}}, true},
		{"cooperative submit can finish publishing after an edit", core.Task{State: "ready", History: []core.Event{{Action: "task.submit", ExecutionKey: "worker", Revision: 11}, edit}}, false},
		{"cooperative verifier can finish its journal", core.Task{State: "ready", History: []core.Event{{Action: "task.verify", ExecutionKey: "worker", Revision: 11}, note}}, false},
		{"ordinary step does not mask an external reset", core.Task{State: "ready", History: []core.Event{{Action: "task.step", ExecutionKey: "worker", Revision: 11}, edit}}, true},
		{"cooperative step wait can finish its journal", core.Task{State: "waiting", WaitGate: &core.WaitGate{Kind: "resource", ID: "step"}, History: []core.Event{{Action: "task.step", ExecutionKey: "worker", Revision: 11, OperationID: "step", WaitGate: &core.WaitGate{Kind: "resource", ID: "step"}}}}, false},
		{"Superseding attempt ended before this scan", core.Task{State: "ready", History: []core.Event{{Action: "task.resume", ExecutionKey: "worker", Revision: 11}, {Action: "task.submit", ExecutionKey: "worker", Revision: 12}}}, true},
		{"Supervisor rework revokes a residual process", core.Task{State: "ready", History: []core.Event{{Action: "task.wait", ExecutionKey: "worker", Revision: 11}, {Action: "task.rework", ExecutionKey: "operator", Revision: 12}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := executionRevoked(tc.task, session); got != tc.revoked {
				t.Fatalf("execution revoked = %t, want %t", got, tc.revoked)
			}
		})
	}
}
