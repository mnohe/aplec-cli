package agentcli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestUsageAcrossTurnsReceiptsAndIdentityMigration(t *testing.T) {
	store := filepath.Join(t.TempDir(), "store")
	dir := filepath.Join(store+".runtime", "token-usage")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	capture := func(provider, id string) *events {
		return &events{provider: provider, recordUsage: func(n int64) {
			if err := writeJSON(filepath.Join(dir, id+".json"), usageReceipt{"store", "OLD-1", id, n}); err != nil {
				t.Fatal(err)
			}
		}}
	}
	codex := capture("codex", "first")
	for _, line := range []string{`{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":9,"output_tokens":5}}`, `{"type":"turn.completed","usage":{"input_tokens":2,"output_tokens":1}}`} {
		if err := codex.line([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	claude := capture("claude", "second")
	_ = claude.line([]byte(`{"type":"result","is_error":true,"usage":{"input_tokens":2,"output_tokens":3,"cache_read_input_tokens":4,"cache_creation_input_tokens":5}}`))
	snapshot := core.Snapshot{StoreID: "store", Tasks: map[string]core.Task{"NEW-1": {Project: "NEW"}}, IDMigrations: []core.IDMigration{{Tasks: map[string]string{"OLD-1": "NEW-1"}}}}
	for range 2 {
		totals, err := TokenTotals(context.Background(), store, snapshot)
		if err != nil || totals["NEW"] != 32 {
			t.Fatal(totals, err)
		}
	}
}
