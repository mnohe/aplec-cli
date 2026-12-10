package storepaths

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestConfiguredPathsDeduplicatePhysicalDirectoryAliases(t *testing.T) {
	root := t.TempDir()
	physical := filepath.Join(root, "store")
	if err := os.Mkdir(physical, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "store-alias")
	if err := os.Symlink(physical, alias); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		output, linkErr := exec.Command("cmd.exe", "/c", "mklink", "/J", alias, physical).CombinedOutput()
		if linkErr != nil {
			t.Fatalf("create native directory alias: %v %s", linkErr, output)
		}
	}
	paths, err := ConfiguredPaths(filepath.Join(root, "daemon.yaml"), []string{physical, alias, "store-alias"})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != physical && !(runtime.GOOS == "windows" && strings.EqualFold(paths[0], physical)) {
		t.Fatalf("one physical store became multiple configured authorities: %v", paths)
	}
	if _, err := ConfiguredPaths(filepath.Join(root, "daemon.yaml"), []string{"missing"}); err == nil {
		t.Fatal("missing configured store accepted")
	}
}
