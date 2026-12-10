package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/pathutil"
	"github.com/mnohe/aplec/internal/runner"
	"github.com/mnohe/aplec/internal/storepaths"
)

func resourceCommand(words []string, o options, in io.Reader, out io.Writer) error {
	path, err := storepaths.One(o["store"])
	if err != nil {
		return err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	path, err = pathutil.Resolve(path)
	if err != nil {
		return err
	}
	s, err := core.ReadSnapshot(path)
	if err != nil {
		return err
	}
	if len(words) == 1 && words[0] == "list" {
		return encode(out, s.Resources)
	}
	if len(words) < 2 {
		return fmt.Errorf("use resource RESOURCE inspect|status|create|update|delete|acquire|release")
	}
	name, action := words[0], words[1]
	if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "*?[]{}") {
		return fmt.Errorf("resource operations require one exact resource name")
	}
	if action == "release" && len(words) != 3 || action != "release" && len(words) != 2 {
		return fmt.Errorf("resource operation has unexpected positional arguments")
	}
	switch action {
	case "create", "update", "delete":
		return resourceMutation(path, s, name, action, o, in, out)
	case "inspect", "status", "acquire", "release":
	default:
		return fmt.Errorf("unknown resource operation %q", action)
	}
	resource, exists := s.Resources[name]
	if (action == "inspect" || action == "status") && !exists {
		return fmt.Errorf("unknown resource %q", name)
	}
	if action == "inspect" {
		return encode(out, resource)
	}
	cfg, _, configured, err := daemonConfiguration(o, in)
	if err != nil {
		return err
	}
	if configured != path {
		return fmt.Errorf("resource configuration selects a different datastore")
	}
	if action == "status" {
		slots, err := runner.ObserveResourceSlots(cfg, path, name)
		if err != nil {
			return err
		}
		return encode(out, map[string]any{"resource": resource, "slots": slots, "admission_authority": cfg.ResourceDirectory})
	}
	r := runner.ReservationRequest{OperationID: o.get("operation-id"), Resource: name, TaskID: o.get("task"), ClaimID: o.get("expected-claim"), Reason: o.get("reason")}
	if r.OperationID == "" {
		r.OperationID = newID()
	}
	if action == "release" {
		r.LockID = words[2]
		reservation, err := runner.ReleaseReservation(cfg, path, r)
		if err != nil {
			return err
		}
		return encode(out, map[string]any{"released": true, "reservation": reservation, "operation_id": r.OperationID})
	}
	reservation, err := runner.AcquireReservation(cfg, path, r)
	if err != nil {
		return err
	}
	return encode(out, reservation)
}

// A retained result precedes checks that only govern creating a new effect.
func resourceMutation(path string, s core.Snapshot, name, action string, o options, in io.Reader, out io.Writer) error {
	request, err := requestFromOptions(o)
	if err != nil {
		return err
	}
	if o.get("operation-id") != "" && (o.get("expected-revision") == "" || o.get("expected-commit") == "") {
		return fmt.Errorf("resource definition retries require --expected-revision and --expected-commit from the original store inspection")
	}
	if (o.get("expected-revision") == "") != (o.get("expected-commit") == "") {
		return fmt.Errorf("expected-revision and expected-commit must be supplied together")
	}
	if request.ExpectedRevision == nil {
		request.ExpectedRevision, request.ExpectedCommit = &s.Revision, s.AuthorityCommit
	}
	if strings.TrimSpace(request.Reason) == "" {
		return fmt.Errorf("resource mutation requires --reason")
	}
	if action == "delete" {
		request.Action, request.Resource = "resource.delete", &core.Resource{Name: name}
	} else {
		var definition core.Resource
		if err := readJSON(o.get("file"), in, &definition); err != nil {
			return err
		}
		if definition.Name != name {
			return fmt.Errorf("resource selector disagrees with definition name")
		}
		request.Action, request.Resource = "resource.define", &definition
	}
	store, err := core.Open(path)
	if err != nil {
		return err
	}
	defer store.Close()
	prior, found, err := store.LookupReceipt(request)
	if err != nil {
		return err
	}
	if found {
		return encode(out, prior)
	}
	_, exists := s.Resources[name]
	if action == "create" && exists {
		return fmt.Errorf("resource %q already exists", name)
	}
	if action != "create" && !exists {
		return fmt.Errorf("unknown resource %q", name)
	}
	if action != "create" {
		cfg, _, configured, err := daemonConfiguration(o, in)
		if err != nil {
			return err
		}
		if configured != path {
			return fmt.Errorf("resource configuration selects a different datastore")
		}
		release, err := runner.GuardResourceDefinition(cfg, path, name)
		if err != nil {
			return err
		}
		defer release()
	}
	result, err := store.Apply(request)
	if err != nil {
		return err
	}
	return encode(out, result)
}
