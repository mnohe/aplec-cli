package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/mnohe/aplec/internal/runner"
)

func TestParseRequiresExactBindingAndCommand(t *testing.T) {
	contextPath, resource, argv, err := parse([]string{"--context", `C:\runtime\worker.json`, "--resource", "lab", "--", "pwsh", "-File", "check.ps1"})
	if err != nil {
		t.Fatal(err)
	}
	if contextPath != `C:\runtime\worker.json` || resource != "lab" || len(argv) != 3 || argv[0] != "pwsh" {
		t.Fatalf("unexpected adapter binding: %q %q %q", contextPath, resource, argv)
	}
	for _, args := range [][]string{
		{"--resource", "lab", "--", "pwsh"},
		{"--context", "worker.json", "--", "pwsh"},
		{"--context", "worker.json", "--resource", "lab"},
	} {
		if _, _, _, err := parse(args); err == nil {
			t.Fatalf("accepted incomplete binding %q", args)
		}
	}
}

func TestResultEmitsTypedOperationWait(t *testing.T) {
	var stderr bytes.Buffer
	code := result(&runner.ResourceRetryError{Resource: "lab", Reason: "busy", Operation: true}, &stderr)
	if code != 75 {
		t.Fatalf("exit code = %d", code)
	}
	var message struct {
		OK       bool `json:"ok"`
		WaitGate struct {
			Kind      string `json:"kind"`
			Value     string `json:"value"`
			Operation bool   `json:"operation"`
		} `json:"wait_gate"`
	}
	if err := json.Unmarshal(stderr.Bytes(), &message); err != nil {
		t.Fatal(err)
	}
	if message.OK || message.WaitGate.Kind != "resource" || message.WaitGate.Value != "lab" || !message.WaitGate.Operation {
		t.Fatalf("unexpected result: %+v", message)
	}
}
