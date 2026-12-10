package guard

import "testing"

func TestGuardMatchesReferencesAndPreservesLongerIDs(t *testing.T) {
	findings := Check("π Product change\nFix DEMO-000001 and demo-000001.\nKeep DEMO-000001FF separate.\nfeature/DEMO-000001-fix", []string{"DEMO-000001"})
	if len(findings) != 3 || findings[0].Line != 2 || findings[2].Line != 4 {
		t.Fatalf("reference boundaries: %+v", findings)
	}
}

func TestGuardAllowsRemovingAnOldReference(t *testing.T) {
	diff := "--- a/file\n+++ b/file\n-Old DEMO-000001 reference\n+Portable description\n"
	if found := Check(AddedContent(diff), []string{"DEMO-000001"}); len(found) != 0 {
		t.Fatalf("cleanup blocked: %+v", found)
	}
}
