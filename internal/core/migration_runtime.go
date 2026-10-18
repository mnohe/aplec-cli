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

// guardIDMigration holds the monitor and provider locks until the caller's
// transaction finishes. Runtime evidence is inspected, never rewritten.
func (s *Store) guardIDMigration(req Request, snap Snapshot) (func(), map[string][]string, error) {
	path, err := filepath.Abs(s.path)
	if err != nil {
		return nil, nil, err
	}
	path = filepath.Clean(path)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve migration datastore path: %w", err)
	}
	resolved = filepath.Clean(resolved)
	same := path == resolved
	if runtime.GOOS == "windows" {
		same = strings.EqualFold(path, resolved)
	}
	if !same {
		return nil, nil, fmt.Errorf("identifier migration requires the original absolute datastore path, not a symlink or junction alias")
	}
	root := path + ".runtime"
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
		task, ok := snap.Tasks[taskID]
		if !ok {
			return
		}
		_, taskMapped := req.IDMigration.Tasks[taskID]
		_, projectMapped := req.IDMigration.Projects[task.ProjectID]
		if !taskMapped && !projectMapped {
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
		return nil, nil, fmt.Errorf("identifier migration requires stopped monitors: %w", err)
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
			return fail(fmt.Errorf("identifier migration refuses linked runtime evidence %s", name))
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
			switch record.Status {
			case "exited", "recovered", "unclaimed":
			default:
				return fail(fmt.Errorf("identifier migration requires resolved runtime session %s (status %s); inspect and recover first", record.SessionID, record.Status))
			}
			if migrationProcessAlive(record.PID, record.ProcessIdentity) {
				return fail(fmt.Errorf("identifier migration refuses live or uninspectable worker for session %s", record.SessionID))
			}
			collect(record.TaskID, record.SessionID)
			continue
		}
		if !entry.IsDir() {
			return fail(fmt.Errorf("invalid provider runtime directory %s", name))
		}
		dir := filepath.Join(root, name)
		lock, e := migrationLock(filepath.Join(dir, "session.lock"))
		if e != nil {
			return fail(fmt.Errorf("identifier migration requires stopped provider session %s: %w", name, e))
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
			return fail(fmt.Errorf("identifier migration refuses unreceipted provider outcome in %s; resolve retained outcome first", name))
		}
		switch invocation.Status {
		case "error", "superseded":
		case "applied":
			if len(invocation.Receipt) == 0 || string(invocation.Receipt) == "null" {
				return fail(fmt.Errorf("provider outcome lacks receipt in %s", name))
			}
		default:
			return fail(fmt.Errorf("identifier migration refuses pending provider invocation %s (status %s); resolve retained outcome first", native.Invocation, invocation.Status))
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
