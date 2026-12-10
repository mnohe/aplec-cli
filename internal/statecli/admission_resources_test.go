package statecli

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestAdmissionResourceEditPreservesCurrentCLIClaim(t *testing.T) {
	path := fixture(t)
	store, err := core.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	before, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Apply(core.Request{Action: "resource.define", OperationID: "lab-definition", ExecutionKey: "owner", Resource: &core.Resource{Name: "lab", Capacity: 1}, ExpectedRevision: &before.Revision, ExpectedCommit: before.AuthorityCommit, Reason: "Private fixture"})
	if err != nil {
		t.Fatal(err)
	}
	call(t, path, "DEMO-000001", "claim", "--session", "retained")
	before, err = store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"DEMO-000001", "resources", "--store", path, "--expected-revision", fmt.Sprint(before.Revision), "--expected-commit", before.AuthorityCommit, "--reason", "Clarify admission only", "--file", "-"}
	if err = Run(args, strings.NewReader(`{"admission_resources":{"implementer":["lab"]}}`), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	after, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	left, right := before.Tasks["DEMO-000001"], after.Tasks["DEMO-000001"]
	if !reflect.DeepEqual(left.Claim, right.Claim) || len(core.TaskResources(right)) != 0 || !reflect.DeepEqual(right.AdmissionResources["implementer"], []string{"lab"}) {
		t.Fatal("CLI changed custody or converted admission to a reservation")
	}
}
