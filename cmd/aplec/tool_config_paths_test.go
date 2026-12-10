package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func toolConfigDirectoryAlias(t *testing.T, alias, target string) {
	t.Helper()
	if err := os.Symlink(target, alias); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		output, linkErr := exec.Command("cmd.exe", "/c", "mklink", "/J", alias, target).CombinedOutput()
		if linkErr != nil {
			t.Fatalf("create native directory alias: %v %s", linkErr, output)
		}
	}
}

func TestExternalToolConfigurationUsesPhysicalBoundaries(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store")
	runtimeRoot := store + ".runtime"
	outside := filepath.Join(root, "outside")
	for _, directory := range []string{store, runtimeRoot, outside} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "tools.yaml"), []byte("tools: []\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []struct {
		name, path string
		allowed    bool
	}{
		{"store", store, false}, {"runtime", runtimeRoot, false}, {"outside", outside, true},
	} {
		t.Run(target.name, func(t *testing.T) {
			physical := filepath.Join(target.path, "tools.yaml")
			if err := validateExternalToolConfig(physical, store); (err == nil) != target.allowed {
				t.Fatalf("ordinary configuration boundary: %v", err)
			}
			alias := filepath.Join(root, target.name+"-alias")
			toolConfigDirectoryAlias(t, alias, target.path)
			if err := validateExternalToolConfig(filepath.Join(alias, "tools.yaml"), store); (err == nil) != target.allowed {
				t.Fatalf("aliased configuration boundary: %v", err)
			}
		})
	}
}
