package console

import (
	"encoding/json"

	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/tuingo"
)

func TestDependencyProjectionKeepsStoreIdentityHiddenEdgesAndCycles(t *testing.T) {
	base := Row{StorePath: "/one", StoreID: "same", Project: "ONE", TaskID: "ONE-0001", State: "ready", Status: "ready"}
	parent := base
	parent.Project = "TWO"
	parent.TaskID = "TWO-0002"
	hidden := base
	hidden.TaskID = "ONE-0003"
	child := base
	child.Dependencies = []string{parent.TaskID, hidden.TaskID}
	copyParent := parent
	copyParent.StorePath = "/copy"
	roots, other := graphRows([]Row{child, parent, copyParent}, []Row{child, parent, hidden, copyParent}, false)
	if len(roots) != 2 || other[rowKey(child)] != 1 {
		t.Fatalf("lost hidden dependency or copy: %d %+v", len(roots), other)
	}
	seen := map[string]bool{}
	var walk func(*tuingo.Node)
	walk = func(n *tuingo.Node) {
		if seen[n.ID] {
			t.Fatalf("duplicate/cycle %s", n.ID)
		}
		seen[n.ID] = true
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, n := range roots {
		walk(n)
	}
	if len(seen) != 3 {
		t.Fatal("lost graph node")
	}
	roots, _ = graphRows([]Row{child, parent}, []Row{child, parent, hidden}, true)
	if len(roots) != 2 {
		t.Fatal("grouped view attached task to another project")
	}
	parent.Dependencies = []string{child.TaskID}
	roots, _ = graphRows([]Row{child, parent}, []Row{child, parent}, false)
	seen = map[string]bool{}
	for _, n := range roots {
		walk(n)
	}
	if len(seen) != 2 {
		t.Fatal("cycle erased task")
	}
}

func TestTaskctlBaselineDefaultsAndDistinctVerifierStatus(t *testing.T) {
	f := syntheticBoard(5)
	row := f.view.Tasks[1]
	row.Role = "verifier"
	row.Status = "ongoing"
	f.view.Tasks[1] = row
	b := newCardBoard(f, nil)
	b.taskctlDefaults()
	if b.layout != "lanes" || len(b.panes) != 5 || b.laneOrder[0] != "Needs attention" || b.laneOrder[1] != "Pending" {
		t.Fatal("board baseline diverged")
	}
	if b.states["planning"] || b.states["cancelled"] || b.visible(f.view.Tasks[2]) {
		t.Fatal("focused defaults expose hidden history/planning")
	}
	if laneName(row) != "In progress" {
		t.Fatal("verifier got a separate lane")
	}
	c := b.card(row, map[string]int{tuple(row.StorePath, row.StoreID): 1}, "")
	if c.Glyph != "V" || !strings.Contains(c.Text, "Verification") {
		t.Fatal("verifier distinction lost")
	}
	b.extraKey(tcell.NewEventKey(tcell.KeyRune, 'w', 0))
	for _, r := range f.view.Tasks {
		if !b.visible(r) {
			t.Fatal("show-all lost a record")
		}
	}
}

func TestStaleVerificationVisibleInDoneLaneAndRespectsFilter(t *testing.T) {
	f := syntheticBoard(5)
	row := f.view.Tasks[2]
	row.VerificationStale = true
	f.view.Tasks[2] = row
	b := newCardBoard(f, nil)
	b.taskctlDefaults()
	if !b.visible(row) || laneName(row) != "Done" {
		t.Fatal("stale completed verification is missing from the focused Done lane")
	}
	b.states["done"] = false
	if b.visible(row) {
		t.Fatal("stale completed verification ignored the explicit state filter")
	}
}

func TestGraphProjectionPreservesLongAcyclicChains(t *testing.T) {
	f := syntheticBoard(160)
	rows := f.view.Tasks[:160]
	for i := 1; i < len(rows); i++ {
		rows[i].Dependencies = []string{rows[i-1].TaskID}
	}
	roots, _ := graphRows(rows, rows, false)
	if len(roots) != 1 {
		t.Fatalf("acyclic chain split into %d roots", len(roots))
	}
	seen := map[string]bool{}
	var walk func(*tuingo.Node, int)
	walk = func(n *tuingo.Node, d int) {
		if d >= len(rows) {
			t.Fatalf("cycle in graph: %d", d)
		}
		if seen[n.ID] {
			t.Fatal("duplicate")
		}
		seen[n.ID] = true
		for _, c := range n.Children {
			walk(c, d+1)
		}
	}
	for _, n := range roots {
		walk(n, 0)
	}
	if len(seen) != len(rows) {
		t.Fatal("bounded projection lost tasks")
	}
}

func TestBoardSettingsOnlyRememberPresentationAndPinAttention(t *testing.T) {
	b := newCardBoard(syntheticBoard(5), nil)
	b.setLayout("lanes")
	b.grouped = true
	b.focused = true
	b.statesOn = true
	b.states["planning"] = false
	b.laneOrder = []string{"Needs attention", "Finished", "Pending"}
	path := filepath.Join(t.TempDir(), "board.json")
	if err := b.saveSettings(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "/first") || strings.Contains(string(data), "same") {
		t.Fatal("remembered datastore identity")
	}
	next := newCardBoard(syntheticBoard(3), nil)
	if err := next.restoreSettings(path); err != nil {
		t.Fatal(err)
	}
	if next.layout != "lanes" || !next.focused || next.states["planning"] || next.laneOrder[0] != "Needs attention" || len(next.panes) != len(stateLanes) {
		t.Fatal("bad settings restore")
	}
	var s boardSettings
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	s.Version = 999
	data, _ = json.Marshal(s)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := next.restoreSettings(path); err == nil {
		t.Fatal("unknown settings accepted")
	}
}

func TestSettingsNeverWriteInsideDatastoreOrRuntime(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "store")
	if err := os.MkdirAll(filepath.Join(store, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"store.yaml", "resources/notes.yaml", ".git/config"} {
		path := filepath.Join(store, filepath.FromSlash(name))
		if _, err := validateSettingsPath(path, []string{store}); err == nil {
			t.Fatalf("accepted protected destination %s", name)
		}
	}
	if _, err := validateSettingsPath(filepath.Join(store+".runtime", "board.yaml"), []string{store}); err == nil {
		t.Fatal("accepted runtime destination")
	}
	outside := filepath.Join(root, "board.yaml")
	if _, err := validateSettingsPath(outside, []string{store}); err != nil {
		t.Fatal(err)
	}
	ordinaryNested := filepath.Join(root, "preferences", "new", "board.yaml")
	if got, err := validateSettingsPath(ordinaryNested, []string{store}); err != nil || got != ordinaryNested {
		t.Fatalf("ordinary nested settings path changed or refused: %q %v", got, err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(store, alias); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatalf("symlink creation unavailable: %v", err)
		}
		output, linkErr := exec.Command("cmd.exe", "/c", "mklink", "/J", alias, store).CombinedOutput()
		if linkErr != nil {
			t.Fatalf("native directory alias creation failed: %v %s", linkErr, output)
		}
	}
	if _, err := validateSettingsPath(filepath.Join(alias, "new", "board.yaml"), []string{store}); err == nil {
		t.Fatal("accepted symlink parent into store")
	}
	if runtime.GOOS == "windows" {
		for _, position := range []string{"leaf", "ancestor", "outside"} {
			t.Run("junction-"+position, func(t *testing.T) {
				link := filepath.Join(t.TempDir(), "junction")
				target := store
				suffix := filepath.Join("new", "board.yaml")
				if position == "ancestor" {
					target = root
					suffix = filepath.Join("store", suffix)
				}
				if position == "outside" {
					target = filepath.Join(root, "preferences")
					if err := os.MkdirAll(target, 0700); err != nil {
						t.Fatal(err)
					}
				}
				output, err := exec.Command("cmd.exe", "/c", "mklink", "/J", link, target).CombinedOutput()
				if err != nil {
					t.Fatalf("native junction creation failed: %v %s", err, output)
				}
				got, err := validateSettingsPath(filepath.Join(link, suffix), []string{store})
				if position == "outside" {
					want := filepath.Join(target, suffix)
					if err != nil || got != want {
						t.Fatalf("allowed outside alias changed or refused: %q want %q: %v", got, want, err)
					}
				} else if err == nil {
					t.Fatal("accepted junction parent into store")
				}
			})
		}
	}
}

func TestGraphHiddenCompletedPrerequisiteUsesRetainedSnapshot(t *testing.T) {
	f := syntheticBoard(3)
	parent := f.view.Tasks[2]
	child := f.view.Tasks[0]
	child.Dependencies = []string{parent.TaskID}
	child.State = "ready"
	child.Status = "ready"
	snap := f.snapshots[tuple(child.StorePath, child.StoreID)]
	task := snap.Tasks[child.TaskID]
	task.Dependencies = child.Dependencies
	snap.Tasks[task.ID] = task
	f.snapshots[tuple(child.StorePath, child.StoreID)] = snap
	f.view.Tasks = []Row{child}
	_, other := graphRows(f.view.Tasks, f.dependencyRows(), false)
	if other[rowKey(child)] != 0 {
		t.Fatal("hidden completed prerequisite shown as unmet")
	}
}

func TestBoardNewViewsAndFilterModalRemainUsableAcrossRefresh(t *testing.T) {
	f := syntheticBoard(5)
	h := startBoard(t, f, func() (boardFrame, error) { return f, nil }, time.Hour)
	h.rune(t, 'v')
	h.rune(t, 'v')
	h.b.app.QueueUpdateDraw(func() {
		if h.b.layout != "graph" || len(h.b.panes) != 1 {
			t.Error("view switch")
		}
	})
	h.next(t, func(boardObservation) bool { return true })
	o := h.rune(t, 'f')
	if o.mode != "filters" {
		t.Fatal("filters did not open")
	}
	selectFilter := func(label string) {
		h.b.app.QueueUpdateDraw(func() {
			c := h.b.overlay.(*tuingo.Checklist)
			for i := 0; i < c.GetItemCount(); i++ {
				text, _ := c.GetItemText(i)
				if strings.Contains(text, label) {
					c.SetCurrentItem(i)
					return
				}
			}
			t.Errorf("filter row %q is missing", label)
		})
	}
	selectFilter("Filter states")
	h.key(t, tcell.KeyRune, ' ')
	selectFilter("Planning")
	h.key(t, tcell.KeyRune, ' ')
	h.rune(t, 'r')
	h.next(t, func(boardObservation) bool { return true })
	h.b.app.QueueUpdateDraw(func() {
		if h.b.mode != "filters" || !h.b.host.Modal() {
			t.Error("refresh dismissed modal")
		}
	})
	h.next(t, func(boardObservation) bool { return true })
	h.key(t, tcell.KeyEscape, 0)
	h.b.app.QueueUpdateDraw(func() {
		for _, row := range h.b.rows[0] {
			if row.State == "planning" {
				t.Error("planning filter ignored")
			}
		}
	})
	h.next(t, func(boardObservation) bool { return true })
	o = h.rune(t, 'd')
	if o.mode != "display" {
		t.Fatal("display dialog")
	}
	h.key(t, tcell.KeyDown, 0)
	h.key(t, tcell.KeyRune, ' ')
	h.key(t, tcell.KeyEscape, 0)
	h.b.app.QueueEvent(tcell.NewEventKey(tcell.KeyRune, 'q', 0))
	h.finish(t)
}
