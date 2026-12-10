package statecli

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestResourceCommandIsGuardedAndUsesAnExplicitMap(t *testing.T) {
	path := fixture(t)
	before, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"DEMO-000001", "resources", "--store", path, "--file", "-", "--reason", "Separate verification device", "--expected-revision", fmt.Sprint(before.Revision), "--expected-commit", before.AuthorityCommit, "--operation-id", "assign-resources"}
	var output bytes.Buffer
	if err := Run(args, strings.NewReader(`{"implementer":["host"],"verifier":["device"]}`), &output); err != nil {
		t.Fatal(err)
	}
	after, err := core.ReadSnapshot(path)
	if err != nil || after.Tasks["DEMO-000001"].RoleResources["verifier"][0] != "device" {
		t.Fatalf("resource map did not survive canonical persistence: %v", err)
	}
	for _, bad := range []string{"null", `{} {}`, `{"verifier":"device"}`} {
		if _, err := readRoleResources("-", strings.NewReader(bad)); err == nil {
			t.Fatalf("invalid map accepted: %s", bad)
		}
	}
}
