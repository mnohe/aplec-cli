package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/mnohe/aplec/internal/core"
)

func resourceRPC(method, store string, raw json.RawMessage) (any, error) {
	var params struct {
		Resource         string         `json:"resource"`
		Config           string         `json:"config,omitempty"`
		OperationID      string         `json:"operation_id,omitempty"`
		TaskID           string         `json:"task_id,omitempty"`
		ExpectedClaim    string         `json:"expected_claim,omitempty"`
		LockID           string         `json:"lock_id,omitempty"`
		Reason           string         `json:"reason,omitempty"`
		ExpectedRevision *int64         `json:"expected_revision,omitempty"`
		ExpectedCommit   string         `json:"expected_commit,omitempty"`
		Definition       *core.Resource `json:"definition,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&params); err != nil {
		return nil, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("resource RPC requires one parameter object")
	}
	operation := strings.TrimPrefix(method, "resource.")
	if strings.TrimSpace(params.Resource) == "" {
		return nil, fmt.Errorf("resource RPC requires one exact resource")
	}
	mutation := operation == "create" || operation == "update" || operation == "delete"
	if !mutation && operation != "status" && operation != "acquire" && operation != "release" {
		return nil, fmt.Errorf("unsupported resource method %q", method)
	}
	if operation != "status" && strings.TrimSpace(params.OperationID) == "" {
		return nil, fmt.Errorf("resource mutation requires durable operation_id distinct from correlation ID")
	}
	opts := options{"store": {store}}
	add := func(key, value string) {
		if value != "" {
			opts[key] = []string{value}
		}
	}
	add("config", params.Config)
	add("operation-id", params.OperationID)
	add("reason", params.Reason)
	var input io.Reader = strings.NewReader("")
	if mutation {
		if params.TaskID != "" || params.ExpectedClaim != "" || params.LockID != "" {
			return nil, fmt.Errorf("resource definition mutation does not accept task, claim or lock fields")
		}
		if params.ExpectedRevision == nil || strings.TrimSpace(params.ExpectedCommit) == "" {
			return nil, fmt.Errorf("resource definition mutation requires original expected_revision and expected_commit")
		}
		opts["expected-revision"] = []string{strconv.FormatInt(*params.ExpectedRevision, 10)}
		opts["expected-commit"] = []string{params.ExpectedCommit}
		if operation == "create" && params.Config != "" {
			return nil, fmt.Errorf("resource.create does not accept config")
		}
		if operation != "create" && strings.TrimSpace(params.Config) == "" {
			return nil, fmt.Errorf("resource.%s requires daemon config", operation)
		}
		if operation == "delete" {
			if params.Definition != nil {
				return nil, fmt.Errorf("resource.delete does not accept definition")
			}
		} else {
			if params.Definition == nil {
				return nil, fmt.Errorf("resource.%s requires definition", operation)
			}
			body, err := json.Marshal(params.Definition)
			if err != nil {
				return nil, err
			}
			input = bytes.NewReader(body)
			opts["file"] = []string{"-"}
		}
	} else {
		if params.ExpectedRevision != nil || params.ExpectedCommit != "" || params.Definition != nil {
			return nil, fmt.Errorf("resource.%s does not accept definition or observation guards", operation)
		}
		if strings.TrimSpace(params.Config) == "" {
			return nil, fmt.Errorf("resource RPC requires daemon config")
		}
		if operation == "status" && (params.OperationID != "" || params.LockID != "" || params.ExpectedClaim != "" || params.TaskID != "" || params.Reason != "") {
			return nil, fmt.Errorf("resource.status accepts only resource and config")
		}
		if operation == "acquire" && params.LockID != "" || operation == "release" && params.LockID == "" {
			return nil, fmt.Errorf("resource lock selector does not match operation")
		}
		add("task", params.TaskID)
		add("expected-claim", params.ExpectedClaim)
	}
	words := []string{params.Resource, operation}
	if operation == "release" {
		words = append(words, params.LockID)
	}
	var output bytes.Buffer
	if err := resourceCommand(words, opts, input, &output); err != nil {
		return nil, err
	}
	var result any
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		return nil, err
	}
	return result, nil
}
