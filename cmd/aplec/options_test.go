package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestFinalOptionsRejectIrrelevantFlagsBeforeStoreAccess(t *testing.T) {
	for _, args := range [][]string{
		{"version", "--store", "absent"},
		{"store", "inspect", "--product", "DEMO"},
		{"resource", "pool", "acquire", "--file", "absent"},
		{"daemon", "status", "--now"},
		{"work", "--file", "absent"},
		{"rpc", "--reason", "unexpected"},
		{"status", "--file", "absent"},
		{"doctor", "--task", "DEMO-000001"},
		{"log", "--full"},
		{"worktree", "list", "--branch", "wrong"},
		{"task", "DEMO-000001", "tag", "--format", "json"},
	} {
		var out bytes.Buffer
		err := run(args, strings.NewReader(""), &out)
		if err == nil || !strings.Contains(err.Error(), "does not accept") {
			t.Fatalf("%v: %v", args, err)
		}
		if out.Len() != 0 {
			t.Fatal("invalid options wrote results")
		}
	}
	for _, args := range [][]string{{"version", "--json"}, {"daemon", "start", "--once"}, {"task", "list", "--spec", ""}, {"task", "list", "--format", "json", "--format", "ids"}} {
		if err := run(args, strings.NewReader(""), &bytes.Buffer{}); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
func TestRetiredPublicPayloadFieldsAreRejected(t *testing.T) {
	for _, input := range []string{`{"project":"group"}`, `{"stage_id":"stage"}`, `{"policy":null}`} {
		var task core.Task
		if err := readAuthoredTask("-", strings.NewReader(input), &task); err == nil || !strings.Contains(err.Error(), "unsupported") {
			t.Fatalf("%s: %v", input, err)
		}
	}
}
