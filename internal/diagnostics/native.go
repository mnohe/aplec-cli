package diagnostics

import (
	"encoding/hex"
	"github.com/mnohe/aplec/internal/agentcli"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// These read-only projections follow agentcli's on-disk v1 contract. Keep them
// private: an observed record is never authority to replay a request.
type nativeRecord struct {
	Version         int    `json:"version"`
	Provider        string `json:"provider"`
	ConfigDigest    string `json:"config_digest"`
	StoreID         string `json:"store_id"`
	TaskID          string `json:"task_id"`
	ExecutionKey    string `json:"execution_key"`
	Role            string `json:"role"`
	SessionID       string `json:"session_id"`
	Directory       string `json:"directory"`
	NativeSessionID string `json:"native_session_id,omitempty"`
	NativeObserved  bool   `json:"native_observed,omitempty"`
	Invocation      string `json:"invocation,omitempty"`
}
type invocationRecord struct {
	ID                        string            `json:"id"`
	ClaimRevision             int64             `json:"claim_revision"`
	SupersededByClaimRevision int64             `json:"superseded_by_claim_revision,omitempty"`
	ContentDigest             string            `json:"content_digest"`
	NativeSessionID           string            `json:"native_session_id,omitempty"`
	Status                    string            `json:"status"`
	StartedAt                 string            `json:"started_at"`
	Outcome                   *agentcli.Outcome `json:"outcome,omitempty"`
	Requests                  []core.Request    `json:"requests,omitempty"`
	Receipt                   *core.Result      `json:"receipt,omitempty"`
	Error                     string            `json:"error,omitempty"`
}

func validIdentifier(v string) bool {
	if len(v) == 0 || len(v) > 200 {
		return false
	}
	for _, r := range v {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}
func validDigest(v string) bool { b, err := hex.DecodeString(v); return err == nil && len(b) == 32 }
func inspectNative(r *Result, st inspected) {
	dir := st.path + ".runtime"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	} // Session discovery already diagnoses this.
	seen := map[string]bool{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".agent") {
			continue
		}
		sid := strings.TrimSuffix(e.Name(), ".agent")
		seen[sid] = true
		path := filepath.Join(dir, e.Name())
		var native nativeRecord
		readErr := readMetadata(filepath.Join(path, "native.json"), &native)
		if e.IsDir() && readErr == nil && native.StoreID == st.snap.StoreID && native.SessionID == sid && retiredBinding(st.snap, native.TaskID, native.ExecutionKey, sid) {
			r.add("info", "native_retired", path, "Explicitly retired native runtime evidence is historical and inert; original task and provider bindings are preserved and cannot authorize continuation.")
			continue
		}
		s, ok := st.sessions[sid]
		if !e.IsDir() {
			r.add("error", "native_foreign", path, "Native runtime directory has no valid runner session at this store path.")
			continue
		}
		if !ok {
			task, exists := st.snap.Tasks[native.TaskID]
			if readErr != nil || !exists || native.StoreID != st.snap.StoreID || native.SessionID != sid || native.Version != 1 || !oneOf(native.Provider, "codex", "claude") || !validDigest(native.ConfigDigest) || native.ExecutionKey == "" || !oneOf(native.Role, "implementer", "verifier") || !filepath.IsAbs(native.Directory) {
				r.add("error", "native_foreign", path, "Native runtime metadata does not match a current task or an explicitly retired binding in this store.")
				continue
			}
			if (task.Sessions[native.ExecutionKey] == sid || task.Claim != nil && task.Claim.SessionID == sid) && intendedMonitoredContinuation(st, task, native.ExecutionKey, native.Role, sid) {
				r.add("error", "native_runner_missing", path, "Configured monitored native continuation has no valid runner record; inspect matching metadata before monitor resumption.")
			} else {
				r.add("info", "native_monitoring_unknown", path, "Native evidence has no runner observation; standalone/manual execution remains valid and monitored ownership is unknown.")
			}
			// Validate native evidence using its own qualified identity. This does
			// not create a runner observation or supply a dispatchable session.
			s = runner.Session{StoreID: native.StoreID, TaskID: native.TaskID, ExecutionKey: native.ExecutionKey, Role: native.Role, SessionID: native.SessionID, Directory: native.Directory}
		}
		inspectNativeSession(r, st, s, path)
	}
	var ids []string
	for id := range st.sessions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		s := st.sessions[id]
		if !seen[id] && len(s.Args) > 0 && s.Args[0] == "worker" {
			r.add("error", "native_missing", filepath.Join(dir, id+".agent"), "Built-in worker has no retained native binding; provider initialization and safe continuation cannot be established.")
		}
	}
}
func inspectNativeSession(r *Result, st inspected, s runner.Session, dir string) {
	path := filepath.Join(dir, "native.json")
	var native nativeRecord
	if err := readMetadata(path, &native); err != nil {
		r.add("error", "native_malformed", path, "Native binding is missing, unreadable, oversized or malformed.")
		return
	}
	if native.Version != 1 || !oneOf(native.Provider, "codex", "claude") || !validDigest(native.ConfigDigest) || native.StoreID != st.snap.StoreID || native.TaskID != s.TaskID || native.ExecutionKey != s.ExecutionKey || native.Role != s.Role || native.SessionID != s.SessionID || filepath.Clean(native.Directory) != filepath.Clean(s.Directory) || (!validIdentifier(native.NativeSessionID) && native.NativeSessionID != "") || (!validIdentifier(native.Invocation) && native.Invocation != "") {
		r.add("error", "native_foreign", path, "Native binding does not match the retained store/task/actor/role/session/directory or its v1 schema; safe continuation is unproven.")
		return
	}
	if native.Invocation != "" && (native.NativeSessionID == "" || !native.NativeObserved) {
		r.add("error", "native_unconfirmed", path, "An invocation exists without a confirmed provider-native session; inspect retained events before attempting continuation.")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		r.add("error", "invocation_unreadable", dir, "Cannot inspect retained invocation records.")
		return
	}
	found := false
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") || name == "native.json" || name == "outcome.schema.json" || strings.HasSuffix(name, ".result.json") {
			continue
		}
		file := filepath.Join(dir, name)
		var inv invocationRecord
		if err := readMetadata(file, &inv); err != nil {
			r.add("error", "invocation_malformed", file, "Invocation record is unreadable, oversized or malformed.")
			continue
		}
		if !validIdentifier(inv.ID) || name != inv.ID+".json" || inv.ClaimRevision < 0 || inv.ClaimRevision > st.snap.Revision || !validDigest(inv.ContentDigest) || (!validIdentifier(inv.NativeSessionID) && inv.NativeSessionID != "") || !oneOf(inv.Status, "starting", "running", "error", "final", "pending", "applied", "superseded") {
			r.add("error", "invocation_foreign", file, "Invocation filename, claim revision, digest or status is invalid for this source store.")
			continue
		}
		if inv.ID == native.Invocation {
			found = true
			if inv.NativeSessionID != native.NativeSessionID {
				r.add("error", "invocation_native_mismatch", file, "Current invocation and retained native-session binding disagree.")
			}
		}
		if inv.Status == "superseded" && (inv.SupersededByClaimRevision <= inv.ClaimRevision || inv.SupersededByClaimRevision > st.snap.Revision) {
			r.add("error", "invocation_supersession", file, "Superseded invocation has no valid newer claim revision.")
		}
		if inv.Status == "error" {
			r.add("warning", "invocation_failed", file, "Retained historical provider invocation failed; inspect its raw output. Failure does not establish task completion.")
		}
		for _, req := range inv.Requests {
			if req.OperationID != "worker:"+inv.ID || req.ExecutionKey != s.ExecutionKey || req.TaskID != s.TaskID || req.ExpectedRevision == nil || *req.ExpectedRevision < 0 {
				r.add("error", "invocation_request_binding", file, "Retained outcome request does not match its invocation, task, actor or CAS revision.")
				break
			}
		}
		if inv.Receipt != nil {
			receipt := inv.Receipt
			matched := false
			for _, event := range st.snap.Tasks[s.TaskID].History {
				if event.OperationID == receipt.OperationID && event.Revision == receipt.Revision && event.Action == receipt.Action && event.ExecutionKey == s.ExecutionKey {
					matched = true
					break
				}
			}
			if receipt.StoreID != st.snap.StoreID || receipt.OperationID != "worker:"+inv.ID || receipt.Revision > st.snap.Revision || receipt.Task == nil || receipt.Task.ID != s.TaskID || !matched {
				r.add("error", "invocation_receipt_binding", file, "Retained receipt lacks matching authoritative store/task history; provider success cannot establish a canonical outcome.")
			} else {
				r.add("info", "invocation_receipt_observed", file, "Retained invocation receipt matches authoritative task history; the task's current state remains authoritative.")
			}
		} else if inv.Status == "applied" {
			r.add("error", "invocation_receipt_missing", file, "Applied invocation is missing its outcome receipt.")
		} else if inv.Outcome != nil {
			r.add("warning", "invocation_outcome_pending", file, "Retained provider outcome has no receipt in this record; diagnostic inspection did not replay it or claim a canonical outcome.")
		}
	}
	if native.Invocation != "" && !found {
		r.add("error", "invocation_missing", path, "Native binding references a missing or invalid invocation record.")
	}
}
