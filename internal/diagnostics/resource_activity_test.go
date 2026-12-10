package diagnostics

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
)

func TestDoctorAndReportKeepUnconfirmedResourceGuardOccupied(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "store")
	pool := filepath.Join(root, "pool")
	s := snapshot()
	const name = "synthetic-bench"
	s.Resources = map[string]core.Resource{name: {Name: name, Capacity: 1, RequiresObservation: true, ActivityProof: &core.ResourceActivityProof{IdleWhenProbeAvailable: true, GraceSeconds: 180}}}
	storeFixture(t, path, s)
	if err := os.Mkdir(pool, 0700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(pool, fmt.Sprintf("%x.lock", sha256.Sum256([]byte(name))))
	if err := os.WriteFile(lock+".operation.json", []byte("{incomplete"), 0600); err != nil {
		t.Fatal(err)
	}
	opts := Options{Config: &runner.Config{Stores: []string{path}, ResourceDirectory: pool}, Now: time.Now()}
	before := tree(t, root)
	for _, kind := range []string{"doctor", "report"} {
		r := Inspect(kind, opts)
		if !hasFinding(r, "resource_holder_unconfirmed") || len(r.ResourceActivity) != 1 || r.ResourceActivity[0].State != "attention" || r.ResourceActivity[0].FreeSlots != 0 || len(r.ResourceActivity[0].Holders) != 1 || r.ResourceActivity[0].Holders[0].ActivityContradiction {
			t.Fatalf("%s lost quarantine: %+v %+v", kind, r.ResourceActivity, r.Findings)
		}
		for _, format := range []string{"text", "json"} {
			var b bytes.Buffer
			if err := Render(&b, r, format); err != nil || !strings.Contains(b.String(), name) || !strings.Contains(b.String(), "activity_contradiction") {
				t.Fatalf("%s %s: %v %s", kind, format, err, b.String())
			}
		}
	}
	if !reflect.DeepEqual(before, tree(t, root)) {
		t.Fatal("diagnostics modified the datastore, runtime, or physical pool")
	}
}
