package main

import (
	"strings"
	"testing"
)

func TestCommandHelpRendering(t *testing.T) {
	for _, tc := range []struct {
		name string
		want []string
	}{{"task", []string{"task SELECTOR inspect", "--fields", "--add", "--remove"}}, {"resource", []string{"acquire", "release LOCK", "--config"}}, {"rpc", []string{"operation.execute", "operation_id"}}, {"store", []string{"inspect", "validate"}}} {
		text := invoke(t, "", "help", tc.name)
		for _, want := range tc.want {
			if !strings.Contains(text, want) {
				t.Fatalf("%s missing %s", tc.name, want)
			}
		}
	}
}
