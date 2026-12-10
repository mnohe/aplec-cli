package statecli

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestOutputPublicationAndClaimFenceCLI(t *testing.T) {
	path := fixture(t)
	call(t, path, "DEMO-000001", "claim", "--session", "implementation")
	claimed, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	claim := claimed.Tasks["DEMO-000001"].Claim.OperationID
	bad := []string{"DEMO-000001", "submit", "--store", path, "--expected-claim", "obsolete", "--evidence", "Fixture checked"}
	if err = Run(bad, strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("CLI omitted the expected claim fence")
	}
	call(t, path, "DEMO-000001", "submit", "--expected-claim", claim, "--evidence", "Fixture checked")
	snapshot, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	ref := `{"kind":"sha256","value":"` + strings.Repeat("a", 64) + `"}`
	args := []string{"DEMO-000001", "output", "--store", path, "--operation-id", "publish-output", "--expected-revision", fmt.Sprint(snapshot.Revision), "--expected-commit", snapshot.AuthorityCommit, "--reason", "Publish checked fixture", "--evidence", "Digest recorded from submitted artifact", "--file", "-"}
	var first, retry bytes.Buffer
	if err = Run(args, strings.NewReader(ref), &first); err != nil {
		t.Fatal(err)
	}
	if err = Run(args, strings.NewReader(ref), &retry); err != nil {
		t.Fatal(err)
	}
	if first.String() != retry.String() {
		t.Fatal("exact publication retry changed its receipt")
	}
	after, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision != snapshot.Revision+1 || after.Tasks["DEMO-000001"].Output == nil || after.Tasks["DEMO-000001"].Output.Value != strings.Repeat("a", 64) {
		t.Fatal("output was not published once")
	}
}
