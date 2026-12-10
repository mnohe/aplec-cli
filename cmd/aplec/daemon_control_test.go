package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"github.com/mnohe/aplec/internal/storepaths"
)

func TestManagedDaemonsAreStoreScopedAndDrain(t *testing.T) {
	t.Setenv("APLEC_DAEMON_DIR", filepath.Join(t.TempDir(), "daemon-configurations"))
	for _, immediate := range []bool{false, true} {
		t.Run(map[bool]string{false: "drain", true: "immediate"}[immediate], func(t *testing.T) {
			t.Setenv("APLEC_DAEMON_DIR", filepath.Join(t.TempDir(), "daemon-configurations"))
			store := filepath.Join(t.TempDir(), "store")
			invoke(t, "", "store", "init", "--product", "DEMO", "--store", store)
			invoke(t, `{"id":"DEMO-000001","tags":["project:DEMO"],"title":"Example","scope":"Scope","acceptance_criteria":["Result"]}`, "task", "create", "--store", store, "--file", "-")
			s, _ := core.Open(store)
			for i, r := range []core.Request{{Action: "task.planned", TaskID: "DEMO-000001"}, {Action: "queue.add", TaskID: "DEMO-000001"}} {
				r.ExecutionKey = "owner"
				r.OperationID = []string{"plan", "queue"}[i]
				if _, err := s.Apply(r); err != nil {
					t.Fatal(err)
				}
			}
			cfg := runner.Config{Stores: []string{store}, CoordinatorKey: "owner", IntervalSeconds: 0.01}
			config := filepath.Join(t.TempDir(), "daemon.json")
			data, _ := json.Marshal(cfg)
			if err := os.WriteFile(config, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(store+".runtime", 0700); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- serveDaemon(cfg, config, store, &bytes.Buffer{}) }()
			deadline := time.NewTimer(90 * time.Second)
			defer deadline.Stop()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				if _, err := readDaemonOwner(filepath.Join(store+".runtime", "daemon.json")); err == nil {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("startup: %v", err)
				case <-deadline.C:
					t.Fatal("daemon did not acquire store")
				case <-ticker.C:
				}
			}
			opts := options{"config": {config}}
			if immediate {
				opts["now"] = []string{"true"}
			}
			if err := managedDaemonCommand([]string{"start"}, opts, strings.NewReader(""), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "PID") {
				t.Fatalf("duplicate start: %v", err)
			}
			if err := managedDaemonCommand([]string{"stop"}, opts, strings.NewReader(""), &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if discovered, err := storepaths.One(nil); err != nil || discovered != store {
				t.Fatalf("stopped daemon configuration was not discoverable: %s / %v", discovered, err)
			}
			v, err := s.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if queued := core.QueuePosition(v, "DEMO-000001") > 0; queued == immediate {
				t.Fatalf("stop mode lost membership contract: immediate=%v queued=%v", immediate, queued)
			}
		})
	}
}
