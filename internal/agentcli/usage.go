package agentcli

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/mnohe/aplec/internal/core"
)

// Each provider invocation owns one replaceable receipt, including resumed sessions.
type usageReceipt struct {
	Store      string `json:"store_id"`
	Task       string `json:"task_id"`
	Invocation string `json:"invocation"`
	Tokens     int64  `json:"tokens"`
}

type providerUsage struct {
	CachedInput int64  `json:"cached_input_tokens"`
	Input       *int64 `json:"input_tokens"`
	Output      *int64 `json:"output_tokens"`
	CacheRead   int64  `json:"cache_read_input_tokens"`
	CacheWrite  int64  `json:"cache_creation_input_tokens"`
}

func (e *events) observeUsage(raw json.RawMessage) {
	if e.recordUsage == nil {
		return
	}
	var u providerUsage
	if json.Unmarshal(raw, &u) != nil {
		return
	}
	n, ok := u.total(e.provider)
	if !ok {
		return
	}
	if e.provider == "codex" {
		if n > math.MaxInt64-e.tokens {
			return
		}
		n += e.tokens
	}
	e.tokens = n
	e.observeCounts(u)
	e.recordUsage(n)
}

func (u providerUsage) total(provider string) (int64, bool) {
	if u.Input == nil || u.Output == nil {
		return 0, false
	}
	counts := []int64{*u.Input, *u.Output}
	if provider == "claude" {
		counts = append(counts, u.CacheRead, u.CacheWrite)
	}
	var n int64
	for _, count := range counts {
		if count < 0 || count > math.MaxInt64-n {
			return 0, false
		}
		n += count
	}
	return n, true
}

// TokenTotals reads attributable usage retained since receipt collection began.
func TokenTotals(ctx context.Context, store string, s core.Snapshot) (map[string]int64, error) {
	totals := map[string]int64{}
	path := filepath.Join(store+".runtime", "token-usage")
	entries, err := os.ReadDir(path)
	if os.IsNotExist(err) {
		return totals, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() > 4096 {
			return nil, fmt.Errorf("invalid token receipt %q", entry.Name())
		}
		data, err := os.ReadFile(filepath.Join(path, entry.Name()))
		if err != nil {
			return nil, err
		}
		var r usageReceipt
		if json.Unmarshal(data, &r) != nil || r.Store != s.StoreID || r.Invocation+".json" != entry.Name() || r.Tokens < 0 {
			return nil, fmt.Errorf("invalid token receipt %q", entry.Name())
		}
		id := r.Task
		for _, migration := range s.IDMigrations {
			if next, ok := migration.Tasks[id]; ok {
				id = next
			}
		}
		task, ok := s.Tasks[id]
		if !ok {
			return nil, fmt.Errorf("token receipt has unknown task %q", id)
		}
		if r.Tokens > math.MaxInt64-totals[task.Project] {
			return nil, fmt.Errorf("token count overflow")
		}
		totals[task.Project] += r.Tokens
	}
	return totals, nil
}
