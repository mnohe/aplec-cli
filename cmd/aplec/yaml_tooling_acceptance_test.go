package main

import (
	"github.com/mnohe/aplec/internal/core"
	"strings"
	"testing"
)

func TestAcceptanceCanonicalYAMLInput(t *testing.T) {
	var task core.Task
	for _, raw := range []string{"title: literal\ntitle: duplicate\n", "title: &name value\n", "title: [broken\n", "title: okay\n---\ntitle: extra\n"} {
		if err := readJSON("-", strings.NewReader(raw), &task); err == nil {
			t.Fatal("invalid human configuration accepted", raw)
		}
	}
	if err := readJSON("-", strings.NewReader("title: >-\n  Folded\n  title\nscope: |\n  Exact line one\n  Exact line two\n"), &task); err != nil || task.Title != "Folded title" || task.Scope != "Exact line one\nExact line two\n" {
		t.Fatal("YAML text changed", err)
	}
}
