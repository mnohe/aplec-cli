package planner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mnohe/aplec/internal/configfile"
)

func TestPlannerConfigurationYAMLAndJSONHaveIdenticalMeaning(t *testing.T) {
	want := config{Schema: 1, Workers: map[string]int{"implementer": 2}, Tags: []string{"group one"}, VerificationMode: "policy", TaskBaseURL: "https://example.invalid/tasks/{id}"}
	legacy, _ := json.Marshal(want)
	yaml, err := configfile.Encode(want)
	if err != nil {
		t.Fatal(err)
	}
	for extension, raw := range map[string][]byte{"json": legacy, "yaml": yaml} {
		path := filepath.Join(t.TempDir(), "planner."+extension)
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := loadConfig(path)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s meaning changed: %+v %v", extension, got, err)
		}
	}
	path := filepath.Join(t.TempDir(), "resources.yaml")
	if err := os.WriteFile(path, []byte("resources: []\nsource_probe: never-executed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var selected struct {
		Resources []Resource `json:"resources"`
	}
	if err := readConfigFile(path, &selected, false); err != nil || selected.Resources == nil {
		t.Fatalf("compatible resource input: %v", err)
	}
	if err := readConfigFile(path, &selected, true); err == nil {
		t.Fatal("strict YAML configuration ignored an unknown field")
	}
}
