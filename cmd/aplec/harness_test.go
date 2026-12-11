package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestSharedHarnessPublicProductAndTaskConfiguration(t *testing.T) {
	store := filepath.Join(t.TempDir(), "store")
	invoke(t, "", "store", "init", "--store", store, "--product", "DEMO")
	before, err := core.ReadSnapshot(store)
	if err != nil {
		t.Fatal(err)
	}
	invoke(t, "agent_harness: product-profile\n", "store", "configure", "--store", store, "--file", "-", "--expected-revision", fmt.Sprint(before.Revision), "--expected-commit", before.AuthorityCommit, "--operation-id", "set-harness")
	observation := invoke(t, "", "store", "inspect", "--store", store)
	var product map[string]any
	if err := json.Unmarshal([]byte(observation), &product); err != nil || product["agent_harness"] != "product-profile" {
		t.Fatalf("product selection missing: %s %v", observation, err)
	}
	invoke(t, `{"id":"DEMO-000001","title":"Selection","scope":"Fixture","acceptance_criteria":["Named selection retained"],"agent_harness":"task-profile"}`, "task", "create", "--store", store, "--file", "-")
	selected := invoke(t, "", "task", "DEMO-000001", "inspect", "--store", store, "--fields", "id,agent_harness")
	if !strings.Contains(selected, `"agent_harness": "task-profile"`) {
		t.Fatal("task selection missing from public inspection", selected)
	}
	current, err := core.ReadSnapshot(store)
	if err != nil {
		t.Fatal(err)
	}
	request := fmt.Sprintf(`{"jsonrpc":"2.0","id":"clear","method":"operation.execute","params":{"action":"store.configure","operation_id":"clear-harness","expected_revision":%d,"expected_commit":%q,"agent_harness":""}}`, current.Revision, current.AuthorityCommit)
	result := invoke(t, request+"\n", "rpc", "--store", store)
	if strings.Contains(result, `"error"`) {
		t.Fatal("guarded product RPC refused", result)
	}
	after, err := core.ReadSnapshot(store)
	if err != nil || after.AgentHarness != "" {
		t.Fatal("product default was not cleared", after.AgentHarness, err)
	}
	if err := run([]string{"store", "configure", "--store", store, "--file", "-"}, strings.NewReader("agent_harness: profile\nexecutable: injected\n"), &bytes.Buffer{}); err == nil {
		t.Fatal("product configuration accepted a machine executable")
	}
}
