package core

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestResourceReceiptsDistinguishExplicitClearAndOmission(t *testing.T) {
	empty := map[string][]string{}
	populated := map[string][]string{"verifier": {"lab"}}
	none := Request{Action: "task.resources", OperationID: "one", TaskID: "TASK-0001"}
	old := none
	old.RoleResources = empty
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	oldDigest := fmt.Sprintf("%x", sha256.Sum256(raw))
	encoded, err := requestDigest(old)
	if err != nil || encoded != oldDigest {
		t.Fatalf("standalone role clear lost its original receipt: %q, %v", encoded, err)
	}
	if _, err := requestDigest(none); !errors.Is(err, ErrInvalid) {
		t.Fatalf("omitted request could replay an accepted legacy clear: %v", err)
	}
	seen := map[string]bool{}
	for _, roles := range []map[string][]string{nil, empty, populated} {
		for _, admissions := range []map[string][]string{nil, empty, populated} {
			if roles == nil && admissions == nil {
				continue
			}
			req := none
			req.RoleResources, req.AdmissionResources = roles, admissions
			h, err := requestDigest(req)
			if err != nil || seen[h] {
				t.Fatalf("indistinguishable role/admission edits: %#v/%#v: %s %v", roles, admissions, h, err)
			}
			seen[h] = true
			saved := []receipt{{ID: req.OperationID, Digest: h, Result: json.RawMessage(`{"operation_id":"one"}`)}}
			if result, found, err := replayReceipt(saved, req.OperationID, h); !found || err != nil || result.OperationID != req.OperationID {
				t.Fatal("exact retry failed", result, found, err)
			}
			if h != oldDigest {
				if _, _, err := replayReceipt(saved, req.OperationID, oldDigest); !errors.Is(err, ErrConflict) {
					t.Fatal("different clear replayed the same receipt", err)
				}
			}
		}
	}
}
