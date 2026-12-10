package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func operationTestJunction(t *testing.T, alias, target string) {
	t.Helper()
	command := exec.Command("cmd.exe", "/c", "mklink", "/J", alias, target)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create native junction fixture: %v %s", err, output)
	}
	if info, err := os.Stat(alias); err != nil || !info.IsDir() {
		t.Fatalf("native junction fixture is not a usable directory: %v", err)
	}
}

func TestResourceOperationRejectsWindowsJunctionBindingsAndEscape(t *testing.T) {
	root := t.TempDir()
	physical := filepath.Join(root, "worker")
	nested := filepath.Join(physical, "nested")
	outside := filepath.Join(root, "outside")
	for _, directory := range []string{nested, outside} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(root, "alias")
	operationTestJunction(t, alias, physical)
	t.Run("ordinary-directory", func(t *testing.T) {
		if err := operationPhysicalPath(physical); err != nil {
			t.Fatal(err)
		}
	})
	for name, directory := range map[string]string{"leaf-directory": alias, "ancestor-directory": filepath.Join(alias, "nested")} {
		t.Run(name, func(t *testing.T) {
			if err := operationPhysicalPath(directory); err == nil {
				t.Fatal("junction binding was accepted as a physical worker directory")
			}
		})
	}
	// These are lookup-only fixtures. No command returned by operationCommand
	// is started, including the deliberately out-of-directory executable.
	for _, directory := range []string{physical, nested, outside} {
		if err := os.WriteFile(filepath.Join(directory, "probe.exe"), []byte("not executed"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	operationTestJunction(t, filepath.Join(physical, "external"), outside)
	operationTestJunction(t, filepath.Join(physical, "internal"), nested)
	t.Run("relative-program-escape", func(t *testing.T) {
		if command, err := operationCommand(physical, []string{filepath.Join("external", "probe.exe")}); err == nil || command != nil {
			t.Fatal("relative executable escaped its physical worker directory")
		}
	})
	for _, relative := range []string{"." + string(filepath.Separator) + "probe.exe", filepath.Join("nested", "probe.exe"), filepath.Join("internal", "probe.exe")} {
		t.Run("allowed-"+relative, func(t *testing.T) {
			command, err := operationCommand(physical, []string{relative})
			if err != nil || command == nil || !operationPathWithin(physical, command.Path) {
				t.Fatalf("in-directory executable refused: %v", err)
			}
		})
	}
}
