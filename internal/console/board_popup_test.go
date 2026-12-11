package console

import (
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/mnohe/aplec/internal/tasktools"
	"github.com/mnohe/tuingo"
	"github.com/rivo/tview"
)

func TestBoardPopupSelectionRemainsReadable(t *testing.T) {
	options := []tuingo.Option{{Key: "one", Label: "First option"}, {Key: "two", Label: "Second option"}}
	selection := tuingo.NewSelection(nil, nil)
	selection.Show("Select", options, "one")
	choice := tuingo.NewChoice(nil, nil)
	choice.Show("Choose", options, "one")
	checklist := tuingo.NewChecklist(nil, nil)
	checklist.Show("Check", []tuingo.Row{{Key: "one", Label: "First option"}, {Key: "two", Label: "Second option"}}, nil)
	for _, popup := range []struct {
		name string
		item tview.Primitive
	}{{"selection", selection}, {"choice", choice}, {"checklist", checklist}} {
		t.Run(popup.name, func(t *testing.T) {
			b := newCardBoard(syntheticBoard(1), nil)
			b.openOverlay(popup.item)
			screen := tcell.NewSimulationScreen("")
			if err := screen.Init(); err != nil {
				t.Fatal(err)
			}
			defer screen.Fini()
			screen.SetSize(40, 8)
			popup.item.SetRect(0, 0, 40, 8)
			for row := 0; row < 2; row++ {
				popup.item.Draw(screen)
				// Locate the label itself, beyond any radio/check mark.
				want := []string{"F", "S"}[row]
				var ch string
				var style tcell.Style
				for column := 1; column < 39; column++ {
					ch, style, _ = screen.Get(column, 1+row)
					if ch == want {
						break
					}
				}
				fg, bg, _ := style.Decompose()
				if ch != want || fg == tcell.ColorDefault || bg == tcell.ColorDefault || fg == bg {
					t.Fatalf("selected label has ambiguous colours: rune=%q foreground=%v background=%v", ch, fg, bg)
				}
				fr, fgreen, fb := fg.RGB()
				br, bgreen, bb := bg.RGB()
				if fr+fgreen+fb > br+bgreen+bb-500 {
					t.Fatalf("selected label lacks dark-on-light contrast: foreground=%v background=%v", fg, bg)
				}
				popup.item.InputHandler()(tcell.NewEventKey(tcell.KeyDown, 0, 0), func(p tview.Primitive) { b.app.SetFocus(p) })
			}
		})
	}
}

func TestBoardDetailsOfferOnlyConfiguredTaskTools(t *testing.T) {
	f := syntheticBoard(1)
	b := newCardBoard(f, nil)
	key := rowKey(f.view.Tasks[0])
	for _, configured := range []bool{false, true} {
		b.tools.Tools = nil
		if configured {
			b.tools.Tools = []tasktools.Spec{{Name: "Inspect", Kind: "inspection"}}
		}
		found := false
		for _, action := range b.detailKeys(key) {
			found = found || action.Rune == 'u'
		}
		if found != configured {
			t.Fatalf("Task tools action visible=%v with configured=%v", found, configured)
		}
	}
}
