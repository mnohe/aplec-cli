package main

import (
	"strings"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestWholeStoreRequestLimitIsSpecificToNativeImport(t *testing.T) {
	padding := strings.Repeat("x", 9*1024*1024)
	for _, action := range []string{"import", "task.note"} {
		input := `{"action":"` + action + `","reason":"` + padding + `"}`
		var request core.Request
		err := readRequest("-", strings.NewReader(input), &request)
		if action == "import" && err != nil {
			t.Fatal(err)
		}
		if action != "import" && (err == nil || !strings.Contains(err.Error(), "8 MiB")) {
			t.Fatalf("ordinary request escaped record limit: %v", err)
		}
		if readJSON("-", strings.NewReader(input), new(core.Request)) == nil {
			t.Fatal("ordinary record reader accepted oversized input")
		}
	}
	if err := readRequest("-", strings.NewReader(`{"action":"import","unknown":true}`), new(core.Request)); err == nil {
		t.Fatal("migration reader accepted unknown fields")
	}
	if err := readRequest("-", strings.NewReader(strings.Repeat(" ", 64*1024*1024+1)), new(core.Request)); err == nil || !strings.Contains(err.Error(), "64 MiB") {
		t.Fatalf("unbounded import request: %v", err)
	}
}
