package runner

import (
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestCompletionCandidateRejectsStructurallyImpossibleWork(t *testing.T) {
	claim := &core.Claim{}
	gate := &core.WaitGate{}
	tests := []struct {
		name string
		task core.Task
		want bool
	}{
		{name: "ready submission", task: core.Task{State: "ready", Submitted: true}, want: true},
		{name: "waiting submission without gate", task: core.Task{State: "waiting", Submitted: true}, want: true},
		{name: "unsubmitted", task: core.Task{State: "ready"}},
		{name: "claimed", task: core.Task{State: "ready", Submitted: true, Claim: claim}},
		{name: "waiting on gate", task: core.Task{State: "waiting", Submitted: true, WaitGate: gate}},
		{name: "terminal", task: core.Task{State: "done", Submitted: true}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := completionCandidate(test.task); got != test.want {
				t.Fatalf("completionCandidate() = %v, want %v", got, test.want)
			}
		})
	}
}
