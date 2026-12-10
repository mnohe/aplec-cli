package pathutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestResolvePhysicalPathsAndDirectoryAliases(t *testing.T) {
	root := t.TempDir()
	physical := filepath.Join(root, "actual directory")
	if err := os.MkdirAll(filepath.Join(physical, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(physical, "nested", "value.txt")
	if err := os.WriteFile(file, []byte("physical contents"), 0600); err != nil {
		t.Fatal(err)
	}
	assertPath := func(path, expected string) {
		t.Helper()
		resolved, err := Resolve(path)
		if err != nil {
			t.Fatal(err)
		}
		if resolved != expected && !(runtime.GOOS == "windows" && strings.EqualFold(resolved, expected)) {
			t.Fatalf("Resolve(%q) = %q, want %q", path, resolved, expected)
		}
	}
	assertPath(physical, physical)
	assertPath(file, file)
	alias := filepath.Join(root, "alias directory")
	if err := os.Symlink(physical, alias); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		output, linkErr := exec.Command("cmd.exe", "/c", "mklink", "/J", alias, physical).CombinedOutput()
		if linkErr != nil {
			t.Fatalf("create native junction: %v %s", linkErr, output)
		}
	}
	assertPath(alias, physical)
	assertPath(filepath.Join(alias, "nested", "value.txt"), file)
	if _, err := Resolve(filepath.Join(alias, "missing")); err == nil {
		t.Fatal("missing physical path accepted")
	}
}
