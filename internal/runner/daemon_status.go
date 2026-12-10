package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// DaemonStatus is a read-only observation of a managed daemon. It never grants
// custody; the OS-held store lock remains the execution authority.
type DaemonStatus struct {
	PID        int    `json:"pid"`
	Running    *bool  `json:"running,omitempty"`
	Draining   bool   `json:"draining"`
	Immediate  bool   `json:"immediate,omitempty"`
	Restarting bool   `json:"restarting,omitempty"`
	Problem    string `json:"problem,omitempty"`
}

// CurrentProcessIdentity identifies this OS process incarnation for liveness
// checks. It is not a durable application identity or authorisation token.
func CurrentProcessIdentity() string { return processIdentity(os.Getpid()) }

// ObserveDaemon reads bounded managed-daemon metadata and checks its process
// incarnation. Missing metadata means no managed daemon has been observed.
func ObserveDaemon(store, storeID string) *DaemonStatus {
	path := filepath.Join(store+".runtime", "daemon.json")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	status := &DaemonStatus{}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1024*1024 {
		status.Problem = "daemon metadata is unavailable or invalid"
		return status
	}
	data, err := os.ReadFile(path)
	var owner struct {
		PID             int    `json:"pid"`
		Token           string `json:"token"`
		StoreID         string `json:"store_id"`
		ProcessIdentity string `json:"process_identity"`
	}
	if err != nil || json.Unmarshal(data, &owner) != nil || owner.StoreID != storeID || owner.Token == "" {
		status.Problem = "daemon metadata does not identify this store"
		return status
	}
	status.PID = owner.PID
	alive := processAlive(owner.PID)
	current := processIdentity(owner.PID)
	if !alive || owner.ProcessIdentity != "" && current != "" {
		running := alive && current == owner.ProcessIdentity
		status.Running = &running
	} else {
		status.Problem = "daemon process incarnation cannot be verified"
	}
	var control struct {
		Token   string `json:"token"`
		Now     bool   `json:"now"`
		Restart bool   `json:"restart"`
	}
	if data, err := os.ReadFile(filepath.Join(store+".runtime", "daemon-control.json")); err == nil && len(data) <= 1024*1024 && json.Unmarshal(data, &control) == nil && control.Token == owner.Token {
		status.Draining, status.Immediate, status.Restarting = true, control.Now, control.Restart
	}
	return status
}
