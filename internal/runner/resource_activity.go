package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

// ResourceActivity describes observed workspace occupancy. FreeSlots counts
// physical slots only and is zero if the pool cannot be inspected.
type ResourceActivity struct {
	StoreID       string           `json:"store_id"`
	StorePath     string           `json:"store_path"`
	Resource      string           `json:"resource"`
	State         string           `json:"state"`
	Capacity      int              `json:"capacity"`
	FreeSlots     int              `json:"free_slots"`
	ObservationAt string           `json:"observation_at,omitempty"`
	Reason        string           `json:"reason,omitempty"`
	Holders       []ResourceHolder `json:"holders"`
}

type ResourceHolder struct {
	Slot                  int    `json:"slot"`
	Kind                  string `json:"kind"` // role, operation or unknown
	TaskID                string `json:"task_id,omitempty"`
	SessionID             string `json:"session_id,omitempty"`
	ClaimOperation        string `json:"claim_operation_id,omitempty"`
	AcquiredAt            string `json:"acquired_at,omitempty"`
	ActivityContradiction bool   `json:"activity_contradiction"`
	Reason                string `json:"reason,omitempty"`
}

// InspectResourceActivity only reads the configured pool, retained sessions
// and the supplied committed state. Paths from holder records are never opened.
func InspectResourceActivity(storePath, directory string, s core.Snapshot, sessions map[string]Session, now time.Time) []ResourceActivity {
	var names []string
	for name, resource := range s.Resources {
		if resource.ActivityProof != nil {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var rows []ResourceActivity
	for _, name := range names {
		r := s.Resources[name]
		row := ResourceActivity{StoreID: s.StoreID, StorePath: storePath, Resource: name, Capacity: r.Capacity, Holders: []ResourceHolder{}}
		if r.Observation != nil {
			row.ObservationAt = r.Observation.At
		}
		if !filepath.IsAbs(directory) || operationPhysicalPath(directory) != nil {
			row.State, row.Reason = "unknown", "Physical resource directory is unavailable."
			rows = append(rows, row)
			continue
		}
		cfg := Config{ResourceDirectory: directory}
		base := resourceLockPath(cfg, nil, name)
		var capacity resourceCapacityContract
		err := readOperationJSON(base+".capacity.json", &capacity)
		switch {
		case os.IsNotExist(err): // A missing physical contract permits only legacy slot zero.
			capacity = resourceCapacityContract{Name: name, Capacity: 1}
		case err != nil:
			capacity = resourceCapacityContract{}
		}
		if capacity.Name != name || capacity.Capacity != r.Capacity {
			row.State, row.Reason = "unknown", "Physical capacity is unconfirmed or differs from the committed catalog."
			rows = append(rows, row)
			continue
		}
		row.State = "free"
		for slot := 0; slot < capacity.Capacity; slot++ {
			path := resourceSlotPath(cfg, nil, name, slot)
			h := inspectActivitySlot(path, directory, storePath+".runtime", slot, r, s, sessions)
			if h == nil {
				row.FreeSlots++
				continue
			}
			acquired, err := time.Parse(time.RFC3339Nano, h.AcquiredAt)
			if h.Reason == "" && (err != nil || acquired.After(now)) {
				h.Reason = "Acquisition time is unavailable or in the future."
			}
			if h.Reason == "" && freshProbeObservation(r.Observation, now) && r.Observation.Available {
				at, _ := time.Parse(time.RFC3339Nano, r.Observation.At)
				h.ActivityContradiction = !at.Before(acquired.Add(time.Duration(r.ActivityProof.GraceSeconds) * time.Second))
			}
			if h.ActivityContradiction || h.Reason != "" {
				row.State = "attention"
			} else if row.State == "free" {
				row.State = "held"
			}
			row.Holders = append(row.Holders, *h)
		}
		rows = append(rows, row)
	}
	return rows
}

func inspectActivitySlot(path, directory, stateDir string, slot int, r core.Resource, s core.Snapshot, sessions map[string]Session) *ResourceHolder {
	h := &ResourceHolder{Slot: slot, Kind: "unknown"}
	held, err := observeSlotLock(path)
	if err != nil {
		h.Reason = "Physical slot ownership cannot be observed."
		return h
	}
	var g operationResidency
	err = readOperationJSON(operationGuardPath(path), &g)
	if err == nil {
		if !held || !operationHash(g.ID, 16) || !operationHash(g.Machine, 32) || g.PID <= 0 || g.ProcessIdentity == "" || (g.Domain != directOperationDomain && g.Domain != sandboxOperationDomain) || g.StoreID != s.StoreID || g.Resource != r.Name {
			h.Reason = "Operation residency is unconfirmed or quarantined."
			return h
		}
		session, ok := sessions[g.SessionID]
		task := s.Tasks[g.TaskID]
		if !ok || !currentActivitySession(session, task, s.StoreID, directory) || session.TaskID != g.TaskID || session.ClaimOperationID != g.ClaimOperation {
			h.Reason = "Operation residency has no matching current task, session and claim."
			return h
		}
		acquired := g.AcquiredAt
		if roleSlot, owned := session.ResourceSlots[r.Name]; owned {
			// A retained role slot stays locked even when the operation wrapper
			// dies. Its distinct operation mutex must still be held.
			if session.OperationProtocol == 0 && (!filepath.IsAbs(stateDir) || operationPhysicalPath(stateDir) != nil || !filepath.IsLocal(session.SessionID) || filepath.Base(session.SessionID) != session.SessionID) {
				h.Reason = "Legacy operation mutex location is unconfirmed."
				return h
			}
			mutex := retainedOperationMutex(path, stateDir, r.Name, session.SessionID, session.OperationProtocol)
			if running, e := observeSlotLock(mutex); e != nil || !running || roleSlot != slot || !slices.Contains(session.Resources, r.Name) || !slices.Contains(core.TaskResources(task), r.Name) {
				h.Reason = "Retained slot has an unconfirmed operation residency."
				return h
			}
			// A command does not restart the startup grace of its enclosing role lease.
			acquired = session.StartedAt
		}
		h.Kind, h.TaskID, h.SessionID, h.ClaimOperation, h.AcquiredAt = "operation", g.TaskID, g.SessionID, g.ClaimOperation, acquired
		return h
	}
	if !os.IsNotExist(err) {
		h.Reason = "Operation residency is unreadable."
		return h
	}
	if !held {
		return nil
	}
	for _, session := range sessions {
		task := s.Tasks[session.TaskID]
		ownedSlot, ok := session.ResourceSlots[r.Name]
		if !ok || ownedSlot != slot || !currentActivitySession(session, task, s.StoreID, directory) || !slices.Contains(session.Resources, r.Name) || !slices.Contains(core.TaskResources(task), r.Name) {
			continue
		}
		if h.SessionID != "" {
			return &ResourceHolder{Slot: slot, Kind: "unknown", Reason: "Multiple session records identify this slot."}
		}
		h.Kind, h.TaskID, h.SessionID, h.ClaimOperation, h.AcquiredAt = "role", session.TaskID, session.SessionID, session.ClaimOperationID, session.StartedAt
	}
	if h.SessionID == "" {
		h.Reason = fmt.Sprintf("Occupied slot %d has no confirmed local holder.", slot)
	}
	return h
}

func currentActivitySession(session Session, task core.Task, storeID, directory string) bool {
	return session.Status == "running" && session.StoreID == storeID && session.TaskID == task.ID && sameOperationPath(directory, session.ResourceDirectory) && session.ClaimOperationID != "" && matching(task, &session) && task.Claim.OperationID == session.ClaimOperationID &&
		session.PID > 0 && session.ProcessIdentity != "" && processAlive(session.PID) && processIdentity(session.PID) == session.ProcessIdentity
}
