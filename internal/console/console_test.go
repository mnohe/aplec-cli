package console

import (
	"aplec/internal/core"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func store(t *testing.T, p, title string) {
	t.Helper()
	s, e := core.Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	requests := []core.Request{
		{Action: "actor.register", ActorID: "operator", Actor: &core.Actor{ID: "operator", Kind: "human"}},
		{Action: "project.create", ActorID: "operator", Project: &core.Project{ID: "DEMO", Title: "Repeated project"}},
		{Action: "task.create", ActorID: "operator", Task: &core.Task{ID: "DEMO-0001", ProjectID: "DEMO", Title: title}},
	}
	for i, r := range requests {
		r.OperationID = string(rune('a' + i))
		if _, e = s.Apply(r); e != nil {
			t.Fatal(e)
		}
	}
}
func TestAggregatePreservesSourceAndDeterministicOrder(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.db"), filepath.Join(dir, "b.db")
	store(t, a, "first")
	store(t, b, "second")
	v, e := Snapshot([]string{b, a, a})
	if e != nil {
		t.Fatal(e)
	}
	if len(v.Stores) != 2 || len(v.Tasks) != 2 || v.Tasks[0].StorePath != a || v.Tasks[1].StorePath != b || v.Tasks[0].StoreID == v.Tasks[1].StoreID {
		t.Fatalf("source identity lost: %+v", v)
	}
	var before, after bytes.Buffer
	if e = Render(&before, v, true); e != nil {
		t.Fatal(e)
	}
	v, e = Snapshot([]string{a, b})
	if e != nil {
		t.Fatal(e)
	}
	if e = Render(&after, v, true); e != nil {
		t.Fatal(e)
	}
	if before.String() != after.String() {
		t.Fatal("JSON depends on input ordering")
	}
	before.Reset()
	if e = Render(&before, v, false); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(before.String(), a) || !strings.Contains(before.String(), b) {
		t.Fatal("text view omitted store qualification")
	}
}
func TestMissingDatastoreIsNotCreated(t *testing.T) {
	p := filepath.Join(t.TempDir(), "missing.db")
	if _, e := Snapshot([]string{p}); e == nil {
		t.Fatal("missing store accepted")
	}
	if _, e := os.Stat(p); !os.IsNotExist(e) {
		t.Fatal("read created a datastore")
	}
}
func TestPlainTextSanitizesTerminalControls(t *testing.T) {
	var out bytes.Buffer
	if e := Render(&out, View{Tasks: []Row{{StorePath: "source", ProjectID: "DEMO", TaskID: "1", Title: "bad\x1b[2J\nnew row"}}}, false); e != nil {
		t.Fatal(e)
	}
	if strings.ContainsRune(out.String(), '\x1b') || strings.Contains(out.String(), "\nnew row") {
		t.Fatal("untrusted task can control terminal")
	}
}
