package tasktools

import (
	"path/filepath"
	"testing"
)

func TestArtifactParentContainment(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "checkout")
	for _, test := range []struct {
		name, parent string
		within       bool
	}{
		{"root", root, true},
		{"nested", filepath.Join(root, "src", "nested"), true},
		{"parent", base, false},
		{"sibling", filepath.Join(base, "other"), false},
		{"shared-prefix", root + "-other", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := artifactParentWithin(root, test.parent); got != test.within {
				t.Fatalf("physical parent membership = %v, want %v", got, test.within)
			}
		})
	}
}
