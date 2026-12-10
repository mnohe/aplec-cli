package runner

import (
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestDefinitionResetInvalidatesAnInFlightProbeBinding(t *testing.T) {
	before := core.Resource{Name: "fixture", Capacity: 1, RequiresObservation: true, DefinitionID: "old-definition", DefinedAt: "2026-01-02T08:00:00Z"}
	after := before
	after.DefinitionID = "reset-definition"
	after.DefinedAt = "2026-01-02T08:01:00Z"
	if sameProbeDefinition(before, after) {
		t.Fatal("a result from the prior definition can be published after an explicit reset")
	}
}
