package console

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/mnohe/aplec/internal/core"
	"golang.org/x/sys/windows"
)

// TestAcceptanceWindowsTerminalActions uses the real Windows console API and
// built executable, independently of the simulated-screen component tests.
func TestAcceptanceWindowsTerminalActions(t *testing.T) {
	if os.Getenv("APLEC_ACCEPTANCE_TERMINAL") != "1" {
		t.Skip("requires an explicitly selected native Windows pseudoconsole lane")
	}
	binary := os.Getenv("APLEC_ACCEPTANCE_BINARY")
	if binary == "" {
		t.Fatal("APLEC_ACCEPTANCE_BINARY is required")
	}
	t.Setenv("OTEL_SDK_DISABLED", "true")
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(t.TempDir(), "registrations"))
	root := t.TempDir()
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	if err := os.WriteFile(filepath.Join(root, "tools.json"), []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{first, second} {
		s, err := core.OpenProduct(path, "DEMO")
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Apply(core.Request{Action: "task.create", OperationID: "terminal-task", Task: &core.Task{
			ID: "DEMO-000001", Title: "Qualified terminal task", Project: "DEMO", Scope: "Observe this authority",
			AcceptanceCriteria: []string{"Record only the displayed authority"}, SpecificationState: "planned"}})
		s.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	terminal := startAcceptanceTerminal(t, binary, root, "board", "--tui", "--store", first, "--store", second,
		"--state", "planned", "--interval", "1h", "--settings", filepath.Join(root, "settings.json"), "--config", filepath.Join(root, "tools.json"))
	terminal.wait(t, 0, "Qualified terminal task")
	terminal.send(t, "\r")
	terminal.wait(t, 0, "Task details")
	terminal.send(t, "n")
	terminal.wait(t, 0, "answer or reason")
	terminal.send(t, "Native terminal note\r")
	terminal.wait(t, 0, "y Yes")
	terminal.send(t, "y")
	terminal.wait(t, 0, "task.note recorded")
	var selected string
	for _, path := range []string{first, second} {
		snapshot, err := core.ReadSnapshot(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range snapshot.Tasks["DEMO-000001"].History {
			if event.Reason == "Native terminal note" {
				if selected != "" {
					t.Fatal("one terminal action mutated equal task identities in two authorities")
				}
				selected = path
			}
		}
	}
	if selected == "" {
		t.Fatal("native terminal note was not committed")
	}
	offset := terminal.length()
	terminal.send(t, "n")
	terminal.wait(t, offset, "answer or reason")
	terminal.send(t, "Stale terminal note\r")
	terminal.wait(t, offset, "y Yes")
	s, err := core.Open(selected)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Apply(core.Request{Action: "task.note", OperationID: "concurrent-terminal-writer", TaskID: "DEMO-000001", Reason: "Concurrent writer"})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	before, _ := core.ReadSnapshot(selected)
	terminal.send(t, "y")
	terminal.wait(t, offset, "Action failed")
	after, err := core.ReadSnapshot(selected)
	if err != nil || after.Revision != before.Revision {
		t.Fatalf("stale native terminal action changed authority: %v", err)
	}
	if err := windows.ResizePseudoConsole(terminal.console, windows.Coord{X: 120, Y: 40}); err != nil {
		t.Fatal(err)
	}
	terminal.send(t, "\x03")
	if state, err := windows.WaitForSingleObject(terminal.process, 10000); err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatalf("native terminal did not stop cleanly: %d %v", state, err)
	}
	var exit uint32
	if err := windows.GetExitCodeProcess(terminal.process, &exit); err != nil || exit != 0 {
		t.Fatalf("native terminal exit: %d %v", exit, err)
	}
	t.Logf("Native Windows terminal recorded one qualified note, refused a stale write, resized and exited; bytes=%d", terminal.length())
}

type acceptanceTerminal struct {
	console, process windows.Handle
	input            *os.File
	mu               sync.Mutex
	output           bytes.Buffer
}

func startAcceptanceTerminal(t *testing.T, binary, directory string, args ...string) *acceptanceTerminal {
	t.Helper()
	inputRead, inputWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inputRead.Close()
	outputRead, outputWrite, err := os.Pipe()
	if err != nil {
		inputWrite.Close()
		t.Fatal(err)
	}
	defer outputWrite.Close()
	terminal := &acceptanceTerminal{input: inputWrite}
	if err = windows.CreatePseudoConsole(windows.Coord{X: 140, Y: 48}, windows.Handle(inputRead.Fd()), windows.Handle(outputWrite.Fd()), 0, &terminal.console); err != nil {
		inputWrite.Close()
		outputRead.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if terminal.process != 0 {
			if state, _ := windows.WaitForSingleObject(terminal.process, 0); state != windows.WAIT_OBJECT_0 {
				windows.TerminateProcess(terminal.process, 1)
				windows.WaitForSingleObject(terminal.process, 5000)
			}
			windows.CloseHandle(terminal.process)
		}
		windows.ClosePseudoConsole(terminal.console)
		inputWrite.Close()
		outputRead.Close()
	})
	go func() {
		buffer := make([]byte, 8192)
		for {
			n, err := outputRead.Read(buffer)
			terminal.mu.Lock()
			if terminal.output.Len()+n < 4<<20 {
				terminal.output.Write(buffer[:n])
			}
			terminal.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		t.Fatal(err)
	}
	defer attributes.Delete()
	// This attribute takes the console handle value, rather than a pointer to
	// a handle. Keep the system call numeric to avoid retaining a fake Go pointer.
	update := windows.NewLazySystemDLL("kernel32.dll").NewProc("UpdateProcThreadAttribute")
	if ok, _, err := update.Call(uintptr(unsafe.Pointer(attributes.List())), 0, windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE,
		uintptr(terminal.console), unsafe.Sizeof(terminal.console), 0, 0); ok == 0 {
		t.Fatal(err)
	}
	startup := windows.StartupInfoEx{ProcThreadAttributeList: attributes.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	startup.Flags = windows.STARTF_USESHOWWINDOW
	var quoted []string
	for _, arg := range append([]string{binary}, args...) {
		quoted = append(quoted, windows.EscapeArg(arg))
	}
	command, err := windows.UTF16PtrFromString(strings.Join(quoted, " "))
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := windows.UTF16PtrFromString(directory)
	if err != nil {
		t.Fatal(err)
	}
	var process windows.ProcessInformation
	if err = windows.CreateProcess(nil, command, nil, nil, false, windows.EXTENDED_STARTUPINFO_PRESENT, nil, cwd, &startup.StartupInfo, &process); err != nil {
		t.Fatal(err)
	}
	terminal.process = process.Process
	windows.CloseHandle(process.Thread)
	return terminal
}

func (terminal *acceptanceTerminal) length() int {
	terminal.mu.Lock()
	defer terminal.mu.Unlock()
	return terminal.output.Len()
}

func (terminal *acceptanceTerminal) send(t *testing.T, input string) {
	t.Helper()
	if _, err := terminal.input.WriteString(input); err != nil {
		t.Fatal(err)
	}
}

func (terminal *acceptanceTerminal) wait(t *testing.T, offset int, expected string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		terminal.mu.Lock()
		text := terminal.output.String()
		terminal.mu.Unlock()
		if offset <= len(text) && strings.Contains(acceptanceTerminalText(text[offset:]), expected) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	terminal.mu.Lock()
	defer terminal.mu.Unlock()
	text := acceptanceTerminalText(terminal.output.String())
	if len(text) > 16000 {
		text = text[len(text)-16000:]
	}
	t.Fatalf("native terminal did not show %q:\n%s", expected, text)
}

var terminalAdvance = regexp.MustCompile("\x1b+\\[[0-9]*C")
var terminalControl = regexp.MustCompile("\x1b+\\[[0-?]*[ -/]*[@-~]")

func acceptanceTerminalText(text string) string {
	text = terminalAdvance.ReplaceAllString(text, " ")
	text = terminalControl.ReplaceAllString(text, "")
	return strings.ReplaceAll(text, "\x1b", "")
}
