package console

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/agentcli"
	"github.com/mnohe/aplec/internal/core"
)

// boardSession is local launch metadata, never task authority. Interactive
// sessions are explicit: an unattended worker's native ID is not attachable.
type boardSession struct {
	ExecutableArgs  []string `json:"executable_args,omitempty"`
	Harness         string   `json:"agent_harness,omitempty"`
	HarnessDigest   string   `json:"harness_digest,omitempty"`
	StoreID         string   `json:"store_id"`
	Project         string   `json:"project,omitempty"`
	TaskID          string   `json:"task_id"`
	SessionID       string   `json:"session_id"`
	WorkerSessionID string   `json:"worker_session_id,omitempty"`
	NativeSessionID string   `json:"native_session_id,omitempty"`
	Interactive     bool     `json:"interactive"`
	Provider        string   `json:"provider"`
	Executable      string   `json:"executable"`
	Model           string   `json:"model"`
	Reasoning       string   `json:"reasoning"`
	Directory       string   `json:"directory"`
	StartedAt       string   `json:"started_at"`
	Args            []string `json:"args,omitempty"`
}

func boardUUID() (string, error) {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	data[6] = (data[6] & 15) | 64
	data[8] = (data[8] & 63) | 128
	h := hex.EncodeToString(data[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}

func boardSessionPath(r Row) string {
	key := sha256.Sum256([]byte(rowKey(r)))
	return filepath.Join(r.StorePath+".runtime", "board-chats", hex.EncodeToString(key[:])+".json")
}

func writeBoardJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".board-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}

func readBoardSession(r Row, snap core.Snapshot) (boardSession, error) {
	data, err := os.ReadFile(boardSessionPath(r))
	if os.IsNotExist(err) {
		return boardSession{}, nil
	}
	if err != nil {
		return boardSession{}, err
	}
	var s boardSession
	if err = json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("invalid board session: %w", err)
	}
	if s.StoreID != r.StoreID || s.Project != r.Project || snap.ResolveTaskID(s.TaskID) != r.TaskID {
		return s, fmt.Errorf("board session belongs to another task or datastore")
	}
	if s.WorkerSessionID != r.SessionID {
		return boardSession{}, nil
	}
	return s, nil
}

func workerBoardSession(r Row, snap core.Snapshot) (boardSession, error) {
	files, err := filepath.Glob(filepath.Join(r.StorePath+".runtime", "*.session.json"))
	if err != nil {
		return boardSession{}, err
	}
	var candidates []boardSession
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return boardSession{}, err
		}
		var s boardSession
		if json.Unmarshal(data, &s) != nil {
			continue
		}
		if s.StoreID != r.StoreID || snap.ResolveTaskID(s.TaskID) != r.TaskID || filepath.Base(file) != s.SessionID+".session.json" {
			continue
		}
		if r.SessionID != "" && r.SessionID != s.SessionID {
			continue
		}
		candidates = append(candidates, s)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].StartedAt > candidates[j].StartedAt })
	if len(candidates) == 0 {
		return boardSession{}, nil
	}
	s := candidates[0]
	if !validBoardSessionID(s.SessionID) {
		return s, fmt.Errorf("invalid worker session ID")
	}
	var native struct{ StoreID, TaskID, SessionID, Provider, NativeSessionID, ConfigDigest string }
	// These fields use the provider's JSON names; read only its identity metadata.
	var n map[string]json.RawMessage
	data, err := os.ReadFile(filepath.Join(r.StorePath+".runtime", s.SessionID+".agent", "native.json"))
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err = json.Unmarshal(data, &n); err != nil {
		return s, err
	}
	for key, dest := range map[string]*string{"store_id": &native.StoreID, "task_id": &native.TaskID, "session_id": &native.SessionID, "provider": &native.Provider, "native_session_id": &native.NativeSessionID, "config_digest": &native.ConfigDigest} {
		if data := n[key]; data != nil {
			if err = json.Unmarshal(data, dest); err != nil {
				return s, err
			}
		}
	}
	if native.StoreID != r.StoreID || snap.ResolveTaskID(native.TaskID) != r.TaskID || native.SessionID != s.SessionID {
		return s, fmt.Errorf("worker native identity mismatch")
	}
	s.Provider, s.NativeSessionID = native.Provider, native.NativeSessionID
	var p agentcli.SessionProfile
	data, err = os.ReadFile(filepath.Join(r.StorePath+".runtime", s.SessionID+".agent", "profile.json"))
	if err == nil {
		if err = json.Unmarshal(data, &p); err != nil {
			return s, err
		}
		if p.StoreID != r.StoreID || snap.ResolveTaskID(p.TaskID) != r.TaskID || p.SessionID != s.SessionID || p.Provider != s.Provider {
			return s, fmt.Errorf("worker profile identity mismatch")
		}
	} else if os.IsNotExist(err) {
		configPath := ""
		for i, arg := range s.Args {
			if arg == "--config" && i+1 < len(s.Args) {
				configPath = s.Args[i+1]
			}
			if value, ok := strings.CutPrefix(arg, "--config="); ok {
				configPath = value
			}
		}
		if configPath == "" {
			return s, fmt.Errorf("worker session has no retained provider profile")
		}
		if !filepath.IsAbs(configPath) {
			configPath = filepath.Join(s.Directory, configPath)
		}
		p, err = agentcli.ReadBoundProfile(configPath, native.ConfigDigest)
		if err != nil {
			return s, err
		}
	} else {
		return s, err
	}
	s.Executable, s.Model, s.Reasoning = p.Executable, p.Model, p.Reasoning
	return s, nil
}

func validBoardSessionID(id string) bool {
	if id == "" || len(id) > 200 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func sessionStarted() string { return time.Now().UTC().Format(time.RFC3339Nano) }
