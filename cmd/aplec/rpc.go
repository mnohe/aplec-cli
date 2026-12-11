package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/storepaths"
)

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

var rpcActions = map[string]bool{}

func init() {
	for _, action := range []string{"store.configure", "task.create", "task.update", "task.state", "task.tag", "task.note", "task.planned", "task.claim", "task.resume", "task.wait", "task.answer", "task.resolve", "task.park", "task.unpark", "task.submit", "task.verify", "task.complete", "task.cancel", "task.reopen", "task.step", "task.steps", "task.output", "task.admit", "task.release", "task.normalize", "task.settle", "task.retire", "task.defer", "task.withdraw", "task.reverify", "task.rework", "task.resources", "task.review", "task.environment", "task.pr", "task.merge", "task.verification.skip", "task.decide", "task.decide.close", "task.perform", "task.action.check", "task.action.waive", "queue.add", "queue.remove", "queue.move", "queue.focus.set", "queue.focus.amend", "queue.focus.release", "resource.observe", "assessment.record", "assessment.disposition", "assessment.plan", "assessment.materialize"} {
		rpcActions[action] = true
	}
}
func rpcCommand(o options, in io.Reader, out io.Writer) error {
	path, err := storepaths.One(o["store"])
	if err != nil {
		return err
	}
	if _, err = core.ReadSnapshot(path); err != nil {
		return err
	}
	scan := bufio.NewScanner(in)
	scan.Buffer(make([]byte, 4096), 8*1024*1024)
	enc := json.NewEncoder(out)
	for scan.Scan() {
		var m rpcMessage
		id := json.RawMessage("null")
		code := -32600
		var result any
		err := json.Unmarshal(scan.Bytes(), &m)
		if err != nil {
			code = -32700
		}
		if err == nil {
			id = m.ID
			if len(id) == 0 {
				id = json.RawMessage("null")
			}
			if m.JSONRPC != "2.0" {
				err = fmt.Errorf("jsonrpc must be 2.0")
			} else {
				switch m.Method {
				case "resource.create", "resource.update", "resource.delete", "resource.acquire", "resource.release", "resource.status":
					code = -32602
					result, err = resourceRPC(m.Method, path, m.Params)
				case "store.inspect":
					if len(m.Params) > 0 && !bytes.Equal(m.Params, []byte("null")) && !bytes.Equal(m.Params, []byte("{}")) {
						code = -32602
						err = fmt.Errorf("store.inspect takes no parameters")
					} else {
						var s core.Snapshot
						s, err = core.ReadSnapshot(path)
						if err == nil {
							result, err = storeObservation(s)
						}
					}
				case "operation.execute":
					code = -32602
					var r core.Request
					d := json.NewDecoder(bytes.NewReader(m.Params))
					d.DisallowUnknownFields()
					err = d.Decode(&r)
					if err == nil {
						err = validateFinalRPCPayload(m.Params)
					}
					if err == nil && !rpcActions[r.Action] {
						err = fmt.Errorf("unsupported action %q", r.Action)
					}
					if err == nil && strings.TrimSpace(r.OperationID) == "" {
						err = fmt.Errorf("operation.execute requires durable operation_id distinct from correlation id")
					}
					if err == nil {
						code = -32000
						var store *core.Store
						store, err = core.Open(path)
						if err == nil {
							result, err = store.Apply(r)
							store.Close()
						}
					}
				default:
					code = -32601
					err = fmt.Errorf("unsupported method %q", m.Method)
				}
			}
		}
		response := map[string]any{"jsonrpc": "2.0", "id": id}
		if err != nil {
			response["error"] = map[string]any{"code": code, "message": err.Error()}
		} else {
			response["result"] = result
		}
		if err = enc.Encode(response); err != nil {
			return err
		}
	}
	return scan.Err()
}
