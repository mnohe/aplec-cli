package agentcli

import (
	"path/filepath"
	"testing"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
)

func TestProviderOutcomesCannotAnswerOperatorQuestions(t *testing.T) {
	for _, role := range []string{"implementer", "verifier"} {
		if err := validateOutcome(Outcome{Outcome: "answered", Summary: "Provider claims to have answered", Evidence: []string{"An invented answer"}}, role); err == nil {
			t.Fatal("provider supplied an operator-only answer")
		}
	}
	for _, raw := range []string{
		`{"outcome":"waiting","summary":"Question","answer":"Invented answer"}`,
		`{"outcome":"waiting","summary":"Question","actor_id":"owner"}`,
	} {
		var result Outcome
		if err := strict([]byte(raw), &result); err == nil {
			t.Fatal("provider protocol accepted invented operator authority", raw)
		}
	}
}

func TestNewProviderResultsRejectLegacyWaitOutcomes(t *testing.T) {
	for _, name := range []string{"question", "blocked"} {
		result := Outcome{Outcome: name, Summary: "Retained historical outcome"}
		if err := validateFreshOutcome(result, "implementer"); err == nil {
			t.Fatal("new provider input bypassed the typed outcome schema")
		}
		if err := validateOutcome(result, "implementer"); err != nil {
			t.Fatal("accepted historical journal could no longer be decoded", err)
		}
	}
}

type historicalOutcomeStore struct {
	applies int
	found   bool
}

func (s *historicalOutcomeStore) Snapshot() (core.Snapshot, error) {
	return core.Snapshot{StoreID: "fixture-store"}, nil
}
func (s *historicalOutcomeStore) Apply(core.Request) (core.Result, error) {
	s.applies++
	return core.Result{}, nil
}
func (s *historicalOutcomeStore) Replay(request core.Request) (core.Result, bool, error) {
	return core.Result{OperationID: request.OperationID, Action: request.Action, Revision: 2}, s.found, nil
}

func TestLegacyOutcomeJournalsCanOnlyReplayAcceptedReceipts(t *testing.T) {
	for _, saved := range []bool{false, true} {
		for _, found := range []bool{false, true} {
			directory := t.TempDir()
			worker := runner.WorkerContext{StoreID: "fixture-store", Role: "implementer", Task: core.Task{ID: "PROJ-000001"}}
			invocation := invocation{ID: "historical-turn", Outcome: &Outcome{Outcome: "question", Summary: "Retained historical question"}}
			if saved {
				revision := int64(1)
				invocation.Requests = []core.Request{outcomeRequest(worker, &invocation, filepath.Join(directory, invocation.ID+".json"), &revision, "original-committed-observation")}
			}
			store := &historicalOutcomeStore{found: found}
			err := applyPending(store, worker, &invocation, directory)
			if store.applies != 0 {
				t.Fatal("an unsupported legacy result reached a new state-changing operation")
			}
			if saved && found {
				if err != nil || invocation.Receipt == nil || invocation.Status != "applied" {
					t.Fatal("an already accepted exact historical receipt could not be replayed", err)
				}
			} else if err == nil {
				t.Fatal("uncommitted legacy journal became a new outcome")
			}
		}
	}
}
