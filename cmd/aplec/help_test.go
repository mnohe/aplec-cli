package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestCommandHelpDoesNotAccessStore(t *testing.T) {
	for _, c := range helpCommands {
		var expected string
		for _, args := range [][]string{{"help", c.name}, {c.name, "--help"}, {c.name, "-h"}} {
			var out bytes.Buffer
			if err := run(args, strings.NewReader(""), &out); err != nil {
				t.Fatalf("%v: %v", args, err)
			}
			if !strings.Contains(out.String(), c.summary) {
				t.Fatal(out.String())
			}
			if expected != "" && expected != out.String() {
				t.Fatalf("different help for %s", c.name)
			}
			expected = out.String()
		}
	}
}
func TestHelpOverviewOnlyListsTopLevelCommands(t *testing.T) {
	text := invoke(t, "", "help")
	for _, c := range helpCommands {
		if !strings.Contains(text, c.name) {
			t.Fatal(c.name)
		}
	}
	if strings.Contains(text, "--store") {
		t.Fatal(text)
	}
}
func TestUnknownHelpCommandAndWriterFailure(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"help", "missing"}, strings.NewReader(""), &out); err == nil || out.Len() != 0 {
		t.Fatal(err)
	}
	want := errors.New("write failed")
	for _, args := range [][]string{{"help"}, {"help", "task"}} {
		if err := run(args, strings.NewReader(""), failingHelpWriter{want}); !errors.Is(err, want) {
			t.Fatalf("lost writer error %v", err)
		}
	}
}

type failingHelpWriter struct{ err error }

func (w failingHelpWriter) Write([]byte) (int, error) { return 0, w.err }
