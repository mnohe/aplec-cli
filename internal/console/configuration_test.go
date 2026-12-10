package console

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/configfile"
)

func TestBoardYAMLPreferencesRoundTrip(t *testing.T) {
	selected := filepath.Join(t.TempDir(), "board.yaml")
	original := newCardBoard(syntheticBoard(2), nil)
	original.setLayout("lanes")
	original.grouped = true
	original.states["planning"] = false
	if err := original.saveSettings(selected); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(selected)
	if err != nil || json.Valid(raw) {
		t.Fatal("presentation preferences must be YAML", err)
	}
	current := newCardBoard(syntheticBoard(2), nil)
	if err := current.restoreSettings(selected); err != nil {
		t.Fatal(err)
	}
	if current.layout != original.layout || current.grouped != original.grouped || !reflect.DeepEqual(current.states, original.states) {
		t.Fatal("YAML round trip changed presentation")
	}
	var settings boardSettings
	if err := configfile.Decode(raw, &settings, true); err != nil || settings.Layout != "lanes" {
		t.Fatalf("canonical preferences: %v", err)
	}
}

func TestMalformedYAMLPreferencesWarnWithoutFallbackOrOverwrite(t *testing.T) {
	dir := t.TempDir()
	canonical, legacy := filepath.Join(dir, "board.yaml"), filepath.Join(dir, "board.json")
	bad := []byte("layout: [malformed\n")
	legacyBytes := []byte(`{"version":1,"layout":"graph","grouped":true,"card_width":30}`)
	for path, raw := range map[string][]byte{canonical: bad, legacy: legacyBytes} {
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	b := newCardBoard(syntheticBoard(2), nil)
	originalLayout := b.layout
	selected := b.restorePresentationSettings(canonical)
	if selected != "" || b.layout != originalLayout || b.grouped || !strings.Contains(b.actionNotice, "automatic saving disabled") {
		t.Fatal("malformed YAML blocked default inspection, loaded legacy values, or enabled saving")
	}
	if err := b.saveSettings(selected); err != nil {
		t.Fatal(err)
	}
	for path, raw := range map[string][]byte{canonical: bad, legacy: legacyBytes} {
		retained, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(retained, raw) {
			t.Fatal("invalid canonical preferences or unused legacy data were overwritten")
		}
	}
}

func TestInvalidSelectedPreferencesAreRetained(t *testing.T) {
	for name, raw := range map[string][]byte{
		"version": []byte("version: 999\nlayout: lanes\ncard_width: 30\n"),
		"width":   []byte("version: 1\nlayout: lanes\ncard_width: 0\n"),
		"tools":   []byte("worktree: {name: '', executable: code}\n"),
	} {
		t.Run(name, func(t *testing.T) {
			selected := filepath.Join(t.TempDir(), "preferences.yaml")
			if err := os.WriteFile(selected, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if name == "tools" {
				if _, err := LoadBoardTools(selected, nil); err == nil {
					t.Fatal("invalid tools accepted")
				}
			} else {
				b := newCardBoard(syntheticBoard(2), nil)
				if chosen := b.restorePresentationSettings(selected); chosen != "" || !strings.Contains(b.actionNotice, "automatic saving disabled") {
					t.Fatal("invalid settings enabled saving")
				}
			}
			retained, err := os.ReadFile(selected)
			if err != nil || !bytes.Equal(retained, raw) {
				t.Fatal("invalid selected file was replaced")
			}
		})
	}
}
