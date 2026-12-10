package agentcli

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/mnohe/aplec/internal/core"
)

func TestUsageBreakdownAndExplicitPricing(t *testing.T) {
	detail := UsageRecord{Provider: "codex", Model: "synthetic"}
	e := &events{provider: "codex", measurement: &detail, recordUsage: func(int64) {}}
	for _, line := range []string{`{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":2}}`, `{"type":"turn.completed","usage":{"input_tokens":6,"cached_input_tokens":1,"output_tokens":3}}`} {
		if err := e.line([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if detail.Input != 16 || detail.Output != 5 || detail.CacheRead != 5 || e.tokens != 21 {
		t.Fatalf("usage double-counted: %+v", detail)
	}
	input, output, cached := 1.0, 2.0, 0.5
	cost, err := EstimateCost(detail, Pricing{Currency: "TEST", Models: map[string]Rate{"codex/synthetic": {Input: &input, Output: &output, CacheRead: &cached}}})
	if err != nil || cost == nil || math.Abs(*cost-23.5e-6) > 1e-12 {
		t.Fatalf("cost: %v, %v", cost, err)
	}
	if cost, err := EstimateCost(detail, Pricing{}); err != nil || cost != nil {
		t.Fatal("unknown pricing became free usage")
	}
}

func TestHistoricalUsageFillDoesNotRewriteTotalsOrInventIntervals(t *testing.T) {
	store := filepath.Join(t.TempDir(), "store")
	root := store + ".runtime"
	if err := os.MkdirAll(filepath.Join(root, "token-usage"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "session.agent"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(root, "token-usage", "invocation.json"), usageReceipt{"store", "OLD-1", "invocation", 12}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(root, "session.agent", "native.json"), nativeState{Provider: "claude", StoreID: "store", TaskID: "OLD-1", ExecutionKey: "checker", Role: "verifier", SessionID: "session"}); err != nil {
		t.Fatal(err)
	}
	data := []byte("{\"type\":\"system\",\"model\":\"synthetic\"}\n{\"type\":\"result\",\"usage\":{\"input_tokens\":3,\"output_tokens\":4,\"cache_read_input_tokens\":5}}\n")
	if err := os.WriteFile(filepath.Join(root, "session.agent", "invocation.stdout.jsonl"), data, 0600); err != nil {
		t.Fatal(err)
	}
	snapshot := core.Snapshot{StoreID: "store", Tasks: map[string]core.Task{"NEW-1": {ID: "NEW-1"}}, IDMigrations: []core.IDMigration{{Tasks: map[string]string{"OLD-1": "NEW-1"}}}}
	n, err := FillUsage(context.Background(), store, snapshot)
	if err != nil || n != 1 {
		t.Fatalf("fill: %d, %v", n, err)
	}
	records, err := ReadUsage(context.Background(), store, snapshot)
	if err != nil || len(records) != 1 || records[0].TaskID != "NEW-1" || records[0].Tokens != 12 || records[0].WallSeconds != nil || records[0].CacheRead != 5 {
		t.Fatalf("filled record: %+v, %v", records, err)
	}
	if n, err := FillUsage(context.Background(), store, snapshot); err != nil || n != 0 {
		t.Fatalf("fill repeated: %d, %v", n, err)
	}
}
