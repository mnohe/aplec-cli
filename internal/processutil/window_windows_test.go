//go:build windows

package processutil

import (
	"encoding/json"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestHiddenConsoleChild(t *testing.T) {
	if os.Getenv("APLEC_HIDDEN_CONSOLE_CHILD") != "1" {
		return
	}
	window, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetConsoleWindow").Call()
	visible, _, _ := syscall.NewLazyDLL("user32.dll").NewProc("IsWindowVisible").Call(window)
	_ = json.NewEncoder(os.Stdout).Encode(struct {
		Console bool `json:"console"`
		Visible bool `json:"visible"`
	}{window != 0, visible != 0})
	os.Exit(0)
}

func TestHideWindowPreservesAttributesAndHidesChildConsole(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-test.run=^TestHiddenConsoleChild$")
	command.Env = append(os.Environ(), "APLEC_HIDDEN_CONSOLE_CHILD=1")
	// Force a new console so this check cannot pass merely because the parent
	// already has an invisible console. The child must keep a hidden console.
	attributes := &syscall.SysProcAttr{CreationFlags: 0x00000010}
	command.SysProcAttr = attributes
	HideWindow(command)
	if command.SysProcAttr != attributes || attributes.CreationFlags != 0x00000010 || !attributes.HideWindow {
		t.Fatal("existing process attributes were replaced or changed")
	}
	output, err := command.Output()
	if err != nil {
		t.Fatalf("hidden child: %v", err)
	}
	var observation struct {
		Console bool `json:"console"`
		Visible bool `json:"visible"`
	}
	if err := json.Unmarshal(output, &observation); err != nil {
		t.Fatalf("child observation %q: %v", output, err)
	}
	if !observation.Console || observation.Visible {
		t.Fatalf("child did not retain a hidden console: %+v", observation)
	}
	plain := exec.Command(executable)
	HideWindow(plain)
	if plain.SysProcAttr == nil || !plain.SysProcAttr.HideWindow || plain.SysProcAttr.CreationFlags != 0 {
		t.Fatal("default attributes do not hide the console without creation flags")
	}
}
