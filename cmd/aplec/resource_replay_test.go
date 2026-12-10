package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
)

func resourceReplayFixture(t *testing.T) (string, string, runner.Config, []byte) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "store")
	invoke(t, "", "store", "init", "--store", path, "--product", "QA")
	c := runner.Config{Stores: []string{path}, ResourceDirectory: filepath.Join(root, "pool")}
	raw, err := configfile.Encode(c)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, "daemon.yaml")
	if err = os.WriteFile(config, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return path, config, c, raw
}
func resourceMutationArgs(t *testing.T, path, config, operation, id string) []string {
	t.Helper()
	s, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"resource", "pool", operation, "--store", path, "--operation-id", id, "--expected-revision", strconv.FormatInt(s.Revision, 10), "--expected-commit", s.AuthorityCommit, "--reason", "Operator decision"}
	if operation != "create" {
		args = append(args, "--config", config)
	}
	if operation != "delete" {
		args = append(args, "--file", "-")
	}
	return args
}
func TestResourceCRUDReplaysBeforeNewEffectChecks(t *testing.T) {
	path, config, c, raw := resourceReplayFixture(t)
	create := resourceMutationArgs(t, path, config, "create", "create-pool")
	body := `{"name":"pool","capacity":1}`
	created := invoke(t, body, create...)
	if retry := invoke(t, body, create...); retry != created {
		t.Fatal("create retry changed receipt")
	}
	acquired, err := runner.AcquireReservation(c, path, runner.ReservationRequest{OperationID: "pin-pool", Resource: "pool", Reason: "Establish authority"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runner.ReleaseReservation(c, path, runner.ReservationRequest{OperationID: "unpin-use", Resource: "pool", LockID: acquired.LockID, Reason: "Reservation settled"}); err != nil {
		t.Fatal(err)
	}
	update := resourceMutationArgs(t, path, config, "update", "update-pool")
	updatedBody := `{"name":"pool","capacity":2}`
	updated := invoke(t, updatedBody, update...)
	held, err := runner.AcquireReservation(c, path, runner.ReservationRequest{OperationID: "hold-pool", Resource: "pool", Reason: "Later reservation"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if retry := invoke(t, updatedBody, update...); retry != updated {
		t.Fatal("update replay depended on new custody or missing configuration")
	}
	if _, err = runner.ReleaseReservation(c, path, runner.ReservationRequest{OperationID: "release-later", Resource: "pool", LockID: held.LockID, Reason: "Reservation settled"}); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(config, raw, 0600); err != nil {
		t.Fatal(err)
	}
	deletion := resourceMutationArgs(t, path, config, "delete", "delete-pool")
	deleted := invoke(t, "", deletion...)
	if err = os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if retry := invoke(t, "", deletion...); retry != deleted {
		t.Fatal("delete replay depended on current existence/config")
	}
	var out bytes.Buffer
	changed := append([]string{}, create...)
	for i := range changed {
		if changed[i] == "Operator decision" {
			changed[i] = "Different decision"
		}
	}
	if err = run(changed, strings.NewReader(body), &out); err == nil {
		t.Fatal("changed request reused a durable ID")
	}
}
func TestResourceRPCDefinitionsUsePhysicalGuard(t *testing.T) {
	path, config, c, _ := resourceReplayFixture(t)
	s, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"resource": "pool", "operation_id": "rpc-create", "expected_revision": s.Revision, "expected_commit": s.AuthorityCommit, "reason": "Define pool", "definition": map[string]any{"name": "pool", "capacity": 1}}
	call := func(method string, params any) map[string]json.RawMessage {
		t.Helper()
		request, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		response := invoke(t, string(request), "rpc", "--store", path)
		var decoded map[string]json.RawMessage
		if err := json.Unmarshal([]byte(response), &decoded); err != nil {
			t.Fatal(err)
		}
		return decoded
	}
	first := call("resource.create", params)
	if first["error"] != nil {
		t.Fatal(string(first["error"]))
	}
	if replay := call("resource.create", params); !bytes.Equal(first["result"], replay["result"]) {
		t.Fatal("RPC create replay changed")
	}
	held, err := runner.AcquireReservation(c, path, runner.ReservationRequest{OperationID: "rpc-reservation", Resource: "pool", Reason: "Unresolved custody"})
	if err != nil {
		t.Fatal(err)
	}
	s, err = core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	params = map[string]any{"resource": "pool", "config": config, "operation_id": "rpc-update", "expected_revision": s.Revision, "expected_commit": s.AuthorityCommit, "reason": "Change pool", "definition": map[string]any{"name": "pool", "capacity": 2}}
	if result := call("resource.update", params); result["error"] == nil || !bytes.Contains(result["error"], []byte("custody")) {
		t.Fatalf("RPC update did not report retained physical custody: %s", result["error"])
	}
	if result := call("operation.execute", map[string]any{"action": "resource.define", "operation_id": "raw-define", "expected_revision": s.Revision, "expected_commit": s.AuthorityCommit, "reason": "Change pool", "resource": map[string]any{"name": "pool", "capacity": 2}}); result["error"] == nil {
		t.Fatal("raw resource.define remained callable")
	}
	current, err := core.ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if current.AuthorityCommit != s.AuthorityCommit {
		t.Fatal("refused mutations changed authority")
	}
	if _, err = runner.ReleaseReservation(c, path, runner.ReservationRequest{OperationID: "rpc-release", Resource: "pool", LockID: held.LockID, Reason: "Cleanup complete"}); err != nil {
		t.Fatal(err)
	}
}
