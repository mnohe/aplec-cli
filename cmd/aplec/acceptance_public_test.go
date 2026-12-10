package main

import (
	"encoding/json"
	"fmt"
	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func acceptanceWriteJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	acceptanceWrite(t, path, string(raw))
}
func acceptanceWrite(t *testing.T, path, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestAcceptanceVersionZeroComposition(t *testing.T) {
	acceptanceBinary(t)
	root := t.TempDir()
	store := filepath.Join(root, "store")
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(root, "discovery"))
	acceptanceStore(t, root, store, "TEST")
	for _, id := range []string{"TEST-000002", "TEST-000001"} {
		body := fmt.Sprintf("id: %s\ntitle: Composition fixture\nscope: Exercise the actual CLI\nacceptance_criteria: [Records the result]\n", id)
		acceptanceCommand(t, root, body, true, "task", "create", "--store", store, "--file", "-")
	}
	acceptanceCommand(t, root, "", true, "task", "TEST-*", "tag", "--add", "purpose:acceptance", "--add", "purpose:composition", "--store", store)
	ids := acceptanceCommand(t, root, "", true, "task", "list", "--tag", "purpose:composition", "--format", "ids", "--store", store)
	if ids != "TEST-000001\nTEST-000002\n" {
		t.Fatalf("deterministic ID stream: %q", ids)
	}
	acceptanceCommand(t, root, "", true, "task", "TEST-*", "state", "planned", "--store", store)
	queued := acceptanceCommand(t, root, ids, true, "queue", "add", "--stdin", "--operation-id", "composition-admission", "--store", store)
	replay := acceptanceCommand(t, root, ids, true, "queue", "add", "--stdin", "--operation-id", "composition-admission", "--store", store)
	if queued != replay {
		t.Fatal("queue retry changed its receipt")
	}
	before := acceptanceSnapshot(t, root, store)
	acceptanceCommand(t, root, "", false, "queue", "add", "--stdin", "--store", store)
	acceptanceCommand(t, root, "TEST-000001\nunknown\n", false, "queue", "add", "--stdin", "--store", store)
	acceptanceCommand(t, root, "", false, "task", "missing*", "state", "cancelled", "--store", store)
	if after := acceptanceSnapshot(t, root, store); after.Revision != before.Revision {
		t.Fatal("invalid selection or empty stdin mutated the store")
	}
	for _, args := range [][]string{{"show"}, {"apply"}, {"board"}, {"monitor"}, {"state"}, {"plan"}, {"stage"}, {"project"}, {"policy", "set"}, {"backup"}, {"restore"}, {"spec", "commit"}, {"spec", "update"}, {"spec", "schedule"}, {"spec", "reassess"}, {"resource", "run"}, {"store", "backup"}, {"store", "restore"}, {"store", "skill"}} {
		acceptanceCommand(t, root, "", false, append(args, "--store", store)...)
	}
	response := acceptanceCommand(t, root, "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"operation.execute\",\"params\":{\"action\":\"task.note\",\"task_id\":\"TEST-000001\",\"reason\":\"Correlation does not grant durable identity\"}}\n", true, "rpc", "--store", store)
	if !strings.Contains(response, "durable operation_id") {
		t.Fatal("RPC correlation was accepted as an operation ID", response)
	}
}
func TestAcceptanceDurableResourceReservations(t *testing.T) {
	acceptanceBinary(t)
	root := t.TempDir()
	store := filepath.Join(root, "store")
	acceptanceStore(t, root, store, "RES")
	config := filepath.Join(root, "daemon.yaml")
	raw, err := configfile.Encode(runner.Config{Stores: []string{store}, ResourceDirectory: filepath.Join(root, "physical_pool")})
	if err != nil {
		t.Fatal(err)
	}
	acceptanceWrite(t, config, string(raw))
	acceptanceCommand(t, root, "name: fixture\ncapacity: 1\n", true, "resource", "fixture", "create", "--file", "-", "--reason", "Register isolated fixture", "--store", store)
	request := []string{"resource", "fixture", "acquire", "--config", config, "--store", store, "--reason", "Reserve fixture", "--operation-id", "acquire"}
	first := acceptanceCommand(t, root, "", true, request...)
	if first != acceptanceCommand(t, root, "", true, request...) {
		t.Fatal("acquisition retry changed identity")
	}
	var lock runner.Reservation
	if err := json.Unmarshal([]byte(first), &lock); err != nil || lock.LockID == "" {
		t.Fatal("missing fenced lock", err)
	}
	acceptanceCommand(t, root, "", false, "resource", "fixture", "acquire", "--config", config, "--store", store, "--reason", "Concurrent caller")
	status := acceptanceCommand(t, root, "", true, "resource", "fixture", "status", "--config", config, "--store", store)
	if !strings.Contains(status, lock.LockID) || !strings.Contains(status, "reserved") {
		t.Fatal("CLI exit lost reservation")
	}
	acceptanceCommand(t, root, "", true, "resource", "fixture", "release", lock.LockID, "--config", config, "--store", store, "--reason", "Finished fixture", "--operation-id", "release")
	replacement := acceptanceCommand(t, root, "", true, "resource", "fixture", "acquire", "--config", config, "--store", store, "--reason", "Replacement", "--operation-id", "replacement")
	acceptanceCommand(t, root, "", true, "resource", "fixture", "release", lock.LockID, "--config", config, "--store", store, "--reason", "Finished fixture", "--operation-id", "release")
	var next runner.Reservation
	_ = json.Unmarshal([]byte(replacement), &next)
	status = acceptanceCommand(t, root, "", true, "resource", "fixture", "status", "--config", config, "--store", store)
	if !strings.Contains(status, next.LockID) {
		t.Fatal("delayed release freed replacement")
	}
	acceptanceCommand(t, root, "", true, "resource", "fixture", "release", next.LockID, "--config", config, "--store", store, "--reason", "Finished replacement")
}

var _ core.Snapshot
