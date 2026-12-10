package main

import (
	"fmt"
	"io"
)

// statusCommand selects a presentation of the same operational snapshot. A plain
// status is predictable text even when stdout is an interactive terminal.
func statusCommand(opts options, out io.Writer) error {
	copy := options{}
	for key, values := range opts {
		copy[key] = append([]string(nil), values...)
	}
	switch copy.get("format") {
	case "tui":
		if copy.get("watch") == "true" {
			return fmt.Errorf("status --format tui already refreshes; omit --watch")
		}
		delete(copy, "format")
		copy["tui"] = []string{"true"}
	case "", "text", "json":
		if copy.get("tui") != "true" && copy.get("format") == "" {
			copy["format"] = []string{"text"}
		}
	default:
		return fmt.Errorf("status format must be text, json or tui")
	}
	return board(copy, out)
}
