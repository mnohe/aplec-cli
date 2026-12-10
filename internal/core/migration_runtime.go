package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// guardStoppedRuntime holds the monitor and applicable provider locks until the
// transaction finishes. Runtime evidence is inspected without rewriting it.
func (s *Store) guardStoppedRuntime(req Request, snap Snapshot) (func(), map[string][]string, error) {
	operation := "identifier migration"
	if req.Action == "ids.reconcile" {
		operation = "issued ID reconciliation"
	}
	if req.Recovery != nil {
		operation = "retained submission recovery"
	}
	path, err := filepath.Abs(s.path)
	if err != nil {
		return nil, nil, err
	}
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		// Current Go versions mark junctions as irregular reparse points,
		// rather than symlinks, so EvalSymlinks alone does not resolve them.
		// Inspect every component before deriving a separate runtime root.
		for component := path; ; component = filepath.Dir(component) {
			info, statErr := os.Lstat(component)
			if statErr != nil {
				return nil, nil, fmt.Errorf("resolve datastore path for %s: %w", operation, statErr)
			}
			if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
				if _, linkErr := os.Readlink(component); linkErr != nil {
					return nil, nil, fmt.Errorf("resolve datastore path for %s: ambiguous reparse component %q: %w", operation, component, linkErr)
				}
				return nil, nil, fmt.Errorf("%s requires the original absolute datastore path, not a symlink or junction alias", operation)
			}
			if filepath.Dir(component) == component {
				break
			}
		}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve datastore path for %s: %w", operation, err)
	}
	resolved = filepath.Clean(resolved)
	same := path == resolved
	if runtime.GOOS == "windows" {
		same = strings.EqualFold(path, resolved)
	}
	if !same {
		return nil, nil, fmt.Errorf("%s requires the original absolute datastore path, not a symlink or junction alias", operation)
	}
	root := path + ".runtime"
	if info, statErr := os.Lstat(root); statErr == nil {
		if !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return nil, nil, fmt.Errorf("%s requires the original unlinked runtime directory", operation)
		}
	} else if !os.IsNotExist(statErr) {
		return nil, nil, fmt.Errorf("inspect runtime directory for %s: %w", operation, statErr)
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return nil, nil, err
	}
	var locks []*os.File
	release := func() {
		for i := len(locks) - 1; i >= 0; i-- {
			_ = locks[i].Close()
		}
	}
	fail := func(err error) (func(), map[string][]string, error) { release(); return nil, nil, err }
	retired := map[string][]string{}
	collect := func(taskID, sessionID string) {
		if req.IDMigration == nil {
			return
		}
		_, ok := snap.Tasks[taskID]
		if !ok {
			return
		}
		_, taskMapped := req.IDMigration.Tasks[taskID]
		if !taskMapped {
			return
		}
		for _, id := range retired[taskID] {
			if id == sessionID {
				return
			}
		}
		retired[taskID] = append(retired[taskID], sessionID)
	}
	lock, err := migrationLock(filepath.Join(root, "monitor.lock"))
	if err != nil {
		return nil, nil, fmt.Errorf("%s requires stopped monitors: %w", operation, err)
	}
	locks = append(locks, lock)
	entries, err := os.ReadDir(root)
	if err != nil {
		return fail(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".session.json") && !strings.HasSuffix(name, ".agent") {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fail(fmt.Errorf("%s refuses linked runtime evidence %s", operation, name))
		}
		if strings.HasSuffix(name, ".session.json") {
			if entry.IsDir() {
				return fail(fmt.Errorf("invalid runtime session %s", name))
			}
			data, e := os.ReadFile(filepath.Join(root, name))
			if e != nil {
				return fail(e)
			}
			var record struct {
				StoreID         string `json:"store_id"`
				TaskID          string `json:"task_id"`
				SessionID       string `json:"session_id"`
				Status          string `json:"status"`
				PID             int    `json:"pid"`
				ProcessIdentity string `json:"process_identity"`
			}
			if e = json.Unmarshal(data, &record); e != nil {
				return fail(fmt.Errorf("invalid runtime session %s: %w", name, e))
			}
			if record.StoreID != snap.StoreID || record.TaskID == "" || record.SessionID+".session.json" != name {
				return fail(fmt.Errorf("foreign or invalid runtime session %s", name))
			}
			if req.Recovery != nil && snap.ResolveTaskID(record.TaskID) != snap.ResolveTaskID(req.TaskID) {
				if record.SessionID == req.Recovery.SessionID {
					return fail(fmt.Errorf("retained session belongs to another task"))
				}
				continue
			}
			switch record.Status {
			case "exited", "recovered", "unclaimed":
			default:
				return fail(fmt.Errorf("%s requires resolved runtime session %s (status %s); inspect and recover first", operation, record.SessionID, record.Status))
			}
			if migrationProcessAlive(record.PID, record.ProcessIdentity) {
				return fail(fmt.Errorf("%s refuses live or uninspectable worker for session %s", operation, record.SessionID))
			}
			collect(record.TaskID, record.SessionID)
			continue
		}
		if !entry.IsDir() {
			return fail(fmt.Errorf("invalid provider runtime directory %s", name))
		}
		dir := filepath.Join(root, name)
		if req.Recovery != nil && name != req.Recovery.SessionID+".agent" {
			// A provider session permanently binds one store, task and session.
			// An unrelated, identified session does not block this transaction.
			var owner struct {
				StoreID   string `json:"store_id"`
				TaskID    string `json:"task_id"`
				SessionID string `json:"session_id"`
			}
			raw, err := os.ReadFile(filepath.Join(dir, "native.json"))
			if err == nil && json.Unmarshal(raw, &owner) == nil && owner.StoreID == snap.StoreID && owner.TaskID != "" &&
				owner.SessionID+".agent" == name && snap.ResolveTaskID(owner.TaskID) != snap.ResolveTaskID(req.TaskID) {
				continue
			}
		}
		lock, e := migrationLock(filepath.Join(dir, "session.lock"))
		if e != nil {
			return fail(fmt.Errorf("%s requires stopped provider session %s: %w", operation, name, e))
		}
		locks = append(locks, lock)
		data, e := os.ReadFile(filepath.Join(dir, "native.json"))
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return fail(e)
		}
		var native struct {
			StoreID    string `json:"store_id"`
			TaskID     string `json:"task_id"`
			SessionID  string `json:"session_id"`
			Invocation string `json:"invocation"`
		}
		if e = json.Unmarshal(data, &native); e != nil {
			return fail(fmt.Errorf("invalid provider runtime %s: %w", name, e))
		}
		if native.StoreID != snap.StoreID || native.TaskID == "" || native.SessionID+".agent" != name {
			return fail(fmt.Errorf("foreign or invalid provider runtime %s", name))
		}
		if req.Recovery != nil && native.SessionID == req.Recovery.SessionID && snap.ResolveTaskID(native.TaskID) != snap.ResolveTaskID(req.TaskID) {
			return fail(fmt.Errorf("retained provider session belongs to another task"))
		}
		collect(native.TaskID, native.SessionID)
		if native.Invocation == "" {
			continue
		}
		if filepath.Base(native.Invocation) != native.Invocation || strings.ContainsAny(native.Invocation, "\\/\x00") {
			return fail(fmt.Errorf("invalid provider invocation in %s", name))
		}
		data, e = os.ReadFile(filepath.Join(dir, native.Invocation+".json"))
		if e != nil {
			return fail(e)
		}
		var invocation struct {
			ID      string          `json:"id"`
			Status  string          `json:"status"`
			Receipt json.RawMessage `json:"receipt"`
			Outcome json.RawMessage `json:"outcome"`
		}
		if e = json.Unmarshal(data, &invocation); e != nil {
			return fail(e)
		}
		if invocation.ID != native.Invocation {
			return fail(fmt.Errorf("provider invocation identity differs in %s", name))
		}
		if len(invocation.Outcome) > 0 && string(invocation.Outcome) != "null" && (len(invocation.Receipt) == 0 || string(invocation.Receipt) == "null") && invocation.Status != "superseded" {
			return fail(fmt.Errorf("%s refuses unreceipted provider outcome in %s; resolve retained outcome first", operation, name))
		}
		switch invocation.Status {
		case "error", "superseded":
		case "applied":
			if len(invocation.Receipt) == 0 || string(invocation.Receipt) == "null" {
				return fail(fmt.Errorf("provider outcome lacks receipt in %s", name))
			}
		default:
			return fail(fmt.Errorf("%s refuses pending provider invocation %s (status %s); resolve retained outcome first", operation, native.Invocation, invocation.Status))
		}
	}
	if len(retired) > 0 && !req.IDMigration.RetireContinuations {
		return fail(fmt.Errorf("saved runtime sessions require explicit retire_continuations"))
	}
	for taskID := range retired {
		sort.Strings(retired[taskID])
	}
	return release, retired, nil
}
