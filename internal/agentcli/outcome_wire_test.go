package agentcli

import (
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestFreshProviderSchemaFailurePreservesClaim(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			cfg, worker, path, marker := fixture(t, provider)
			before := task(t, worker)
			t.Setenv("AGENTCLI_FAKE_MODE", "wire-missing")
			if err := Run(context.Background(), cfg, path, io.Discard); err == nil || !strings.Contains(err.Error(), "output is required") {
				t.Fatalf("missing schema field did not fail at provider boundary: %v", err)
			}
			if after := task(t, worker); !reflect.DeepEqual(before, after) {
				t.Fatal("invalid fresh document changed original task/claim")
			}
			if len(calls(t, marker)) != 1 {
				t.Fatal("schema refusal retried provider")
			}
		})
	}
}

const completeOutcomeWire = `{"outcome":"submitted","summary":"implemented","evidence":["test receipt"],"wait_gate":null,"step_plan":{"steps":["implement"],"step_resources":[{"step":0,"resources":["tool"]}],"current_step":0},"output":{"kind":"git_commit","value":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"assessments":null,"checks":[{"summary":"checked","reference":"receipt","check":{"spec_id":"SPEC-000001","revision_id":"REV-000001","unit":{"requirement":"REQ-000001","variant":"main"},"artifact":{"kind":"sha256","value":"abc"},"name":"test","environment":"win32","outcome":"passed"}}]}`

func TestFreshProviderWireEnforcesAuthoritativeSchema(t *testing.T) {
	// This exercises the wire shape independently of role/domain semantics.
	var accepted Outcome
	if err := decodeFreshOutcome([]byte(completeOutcomeWire), &accepted); err != nil {
		t.Fatal(err)
	}
	var complete map[string]any
	if err := json.Unmarshal([]byte(completeOutcomeWire), &complete); err != nil {
		t.Fatal(err)
	}
	var checkMissing func(map[string]any, *wireSchema, string)
	checkMissing = func(object map[string]any, schema *wireSchema, path string) {
		for _, key := range schema.Required {
			previous := object[key]
			delete(object, key)
			raw, _ := json.Marshal(complete)
			if decodeFreshOutcome(raw, &Outcome{}) == nil {
				t.Fatalf("accepted missing %s.%s", path, key)
			}
			object[key] = previous
		}
		for key, value := range object {
			switch value := value.(type) {
			case map[string]any:
				checkMissing(value, schema.Properties[key], path+"."+key)
			case []any:
				for _, item := range value {
					if obj, ok := item.(map[string]any); ok {
						checkMissing(obj, schema.Properties[key].Items, path+"."+key+"[]")
					}
				}
			}
		}
	}
	checkMissing(complete, &outcomeWireContract.schema, "$")
	validWait := `{"outcome":"waiting","summary":"input needed","evidence":[],"wait_gate":{"kind":"question","value":"Which input?","operation":null},"step_plan":null,"output":null,"checks":null,"assessments":null}`
	if err := decodeFreshOutcome([]byte(validWait), &accepted); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		strings.Replace(validWait, `"evidence":[]`, `"evidence":null`, 1),
		strings.Replace(validWait, `"evidence":[]`, `"evidence":"receipt"`, 1),
		strings.Replace(validWait, `"operation":null`, `"operation":"false"`, 1),
		strings.Replace(validWait, `"operation":null`, `"operation":null,"id":"invented"`, 1),
		strings.Replace(completeOutcomeWire, `"current_step":0`, `"current_step":-1`, 1),
		strings.Replace(completeOutcomeWire, `"step":0`, `"step":0.5`, 1),
		strings.Replace(completeOutcomeWire, `aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa`, `not-an-immutable-object`, 1),
	} {
		if decodeFreshOutcome([]byte(raw), &Outcome{}) == nil {
			t.Fatalf("accepted invalid wire %s", raw)
		}
	}
	// The old retained representation is still decoded independently. It must
	// never be accepted as a fresh provider document merely because it replays.
	legacy := []byte(`{"outcome":"question","summary":"original question","evidence":null,"checks":null,"assessments":null}`)
	accepted = Outcome{}
	if err := strict(legacy, &accepted); err != nil {
		t.Fatal(err)
	}
	if err := validateOutcome(accepted, "implementer"); err != nil {
		t.Fatal(err)
	}
	if decodeFreshOutcome(legacy, &Outcome{}) == nil {
		t.Fatal("legacy journal became fresh wire authority")
	}
}
