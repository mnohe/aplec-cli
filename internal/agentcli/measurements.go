package agentcli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mnohe/aplec/internal/core"
)

// UsageRecord distinguishes reported counts from unavailable historical facts.
// WallSeconds is an invocation interval; concurrent intervals are not deduplicated.
type UsageRecord struct {
	StoreID            string   `json:"store_id"`
	TaskID             string   `json:"task_id"`
	Invocation         string   `json:"invocation"`
	Provider           string   `json:"provider,omitempty"`
	Model              string   `json:"model,omitempty"`
	Role               string   `json:"role,omitempty"`
	Actor              string   `json:"actor,omitempty"`
	Session            string   `json:"session,omitempty"`
	Tokens             int64    `json:"tokens"`
	CountsKnown        bool     `json:"counts_known"`
	Input              int64    `json:"input_tokens,omitempty"`
	Output             int64    `json:"output_tokens,omitempty"`
	CacheRead          int64    `json:"cache_read_tokens,omitempty"`
	CacheWrite         int64    `json:"cache_write_tokens,omitempty"`
	InputIncludesCache bool     `json:"input_includes_cache,omitempty"`
	ToolCalls          int64    `json:"tool_calls,omitempty"`
	Delegations        int64    `json:"delegations,omitempty"`
	StartedAt          string   `json:"started_at,omitempty"`
	WallSeconds        *float64 `json:"wall_seconds,omitempty"`
}

func (e *events) observeMeasurement(line []byte) {
	if e.measurement == nil {
		return
	}
	var event struct {
		Type  string `json:"type"`
		Model string `json:"model"`
		Item  struct {
			Type string `json:"type"`
		} `json:"item"`
		Message struct {
			Content []struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &event) != nil {
		return
	}
	if event.Model != "" {
		e.measurement.Model = event.Model
	}
	if e.provider == "codex" && event.Type == "item.completed" {
		switch event.Item.Type {
		case "command_execution", "mcp_tool_call", "web_search", "file_change":
			e.measurement.ToolCalls++
		case "collab_tool_call":
			e.measurement.ToolCalls++
			e.measurement.Delegations++
		}
	}
	if e.provider == "claude" && event.Type == "assistant" {
		for _, item := range event.Message.Content {
			if item.Type == "tool_use" {
				e.measurement.ToolCalls++
				if item.Name == "Agent" || item.Name == "Task" {
					e.measurement.Delegations++
				}
			}
		}
	}
}

func (e *events) observeCounts(u providerUsage) {
	if e.measurement == nil || u.Input == nil || u.Output == nil {
		return
	}
	read := u.CacheRead
	if e.provider == "codex" {
		read = u.CachedInput
		if read < 0 || read > *u.Input {
			return
		}
	}
	if read < 0 || u.CacheWrite < 0 {
		return
	}
	r := e.measurement
	if e.provider == "codex" {
		r.Input += *u.Input
		r.Output += *u.Output
		r.CacheRead += read
	} else {
		r.Input, r.Output, r.CacheRead, r.CacheWrite = *u.Input, *u.Output, read, u.CacheWrite
	}
	r.CountsKnown, r.InputIncludesCache = true, e.provider == "codex"
}

// ReadUsage includes legacy totals even when provider/model/breakdown is unknown.
func ReadUsage(ctx context.Context, store string, snapshot core.Snapshot) ([]UsageRecord, error) {
	root := filepath.Join(store+".runtime", "token-usage")
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var records []UsageRecord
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
			return nil, fmt.Errorf("invalid usage receipt %s", entry.Name())
		}
		data, err := os.ReadFile(filepath.Join(root, entry.Name()))
		if err != nil {
			return nil, err
		}
		var legacy usageReceipt
		if json.Unmarshal(data, &legacy) != nil || legacy.Store != snapshot.StoreID || legacy.Invocation+".json" != entry.Name() || legacy.Tokens < 0 {
			return nil, fmt.Errorf("invalid usage receipt %s", entry.Name())
		}
		record := UsageRecord{StoreID: legacy.Store, TaskID: legacy.Task, Invocation: legacy.Invocation, Tokens: legacy.Tokens}
		detail := filepath.Join(store+".runtime", "usage-details", entry.Name())
		if info, e := os.Stat(detail); e == nil {
			if !info.Mode().IsRegular() || info.Size() > 65536 {
				return nil, fmt.Errorf("invalid usage detail %s", entry.Name())
			}
			data, e := os.ReadFile(detail)
			if e != nil {
				return nil, e
			}
			if json.Unmarshal(data, &record) != nil || record.StoreID != legacy.Store || record.TaskID != legacy.Task || record.Invocation != legacy.Invocation {
				return nil, fmt.Errorf("usage detail identity/total mismatch: %s", entry.Name())
			}
			if record.Tokens != legacy.Tokens {
				record = UsageRecord{StoreID: legacy.Store, TaskID: legacy.Task, Invocation: legacy.Invocation, Tokens: legacy.Tokens}
			}
		} else if !os.IsNotExist(e) {
			return nil, e
		}
		for _, migration := range snapshot.IDMigrations {
			if next, ok := migration.Tasks[record.TaskID]; ok {
				record.TaskID = next
			}
		}
		if _, ok := snapshot.Tasks[record.TaskID]; !ok {
			return nil, fmt.Errorf("usage receipt has unknown task %s", record.TaskID)
		}
		if record.Input < 0 || record.Output < 0 || record.CacheRead < 0 || record.CacheWrite < 0 || record.ToolCalls < 0 || record.Delegations < 0 || record.InputIncludesCache && record.CacheRead > record.Input {
			return nil, fmt.Errorf("invalid usage counters")
		}
		if record.WallSeconds != nil && (*record.WallSeconds < 0 || math.IsNaN(*record.WallSeconds) || math.IsInf(*record.WallSeconds, 0)) {
			return nil, fmt.Errorf("invalid usage interval")
		}
		records = append(records, record)
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].TaskID != records[j].TaskID {
			return records[i].TaskID < records[j].TaskID
		}
		return records[i].Invocation < records[j].Invocation
	})
	return records, nil
}

// FillUsage reconstructs missing detail from retained native transcripts. It
// never changes the original total, invents wall time, or executes a provider.
func FillUsage(ctx context.Context, store string, snapshot core.Snapshot) (int, error) {
	records, err := ReadUsage(ctx, store, snapshot)
	if err != nil {
		return 0, err
	}
	filled := 0
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return filled, err
		}
		if record.CountsKnown {
			continue
		}
		if !validNativeID(record.Invocation) {
			return filled, fmt.Errorf("invalid invocation identifier")
		}
		sources, err := filepath.Glob(filepath.Join(store+".runtime", "*.agent", record.Invocation+".stdout.jsonl"))
		if err != nil {
			return filled, err
		}
		if len(sources) == 0 {
			continue
		}
		if len(sources) != 1 {
			return filled, fmt.Errorf("ambiguous retained invocation %s", record.Invocation)
		}
		var native nativeState
		data, err := os.ReadFile(filepath.Join(filepath.Dir(sources[0]), "native.json"))
		if err != nil {
			return filled, err
		}
		if json.Unmarshal(data, &native) != nil {
			return filled, fmt.Errorf("invalid retained native identity")
		}
		nativeTask := native.TaskID
		for _, migration := range snapshot.IDMigrations {
			if next, ok := migration.Tasks[nativeTask]; ok {
				nativeTask = next
			}
		}
		if native.StoreID != snapshot.StoreID || snapshot.ResolveTaskID(nativeTask) != record.TaskID || (native.Provider != "codex" && native.Provider != "claude") {
			return filled, fmt.Errorf("retained usage source identity mismatch")
		}
		originalData, err := os.ReadFile(filepath.Join(store+".runtime", "token-usage", record.Invocation+".json"))
		if err != nil {
			return filled, err
		}
		var original usageReceipt
		if json.Unmarshal(originalData, &original) != nil {
			return filled, fmt.Errorf("invalid original usage total")
		}
		file, err := os.Open(sources[0])
		if err != nil {
			return filled, err
		}
		detail := UsageRecord{StoreID: snapshot.StoreID, TaskID: original.Task, Invocation: record.Invocation, Provider: native.Provider, Actor: native.ExecutionKey, Role: native.Role, Session: native.SessionID}
		event := &events{provider: native.Provider, measurement: &detail, recordUsage: func(int64) {}}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 64<<10), 1<<20)
		for scanner.Scan() {
			if err := ctx.Err(); err != nil {
				_ = file.Close()
				return filled, err
			}
			line := scanner.Bytes()
			if len(line) == 0 {
				continue
			}
			var envelope struct {
				Type  string          `json:"type"`
				Usage json.RawMessage `json:"usage"`
			}
			if json.Unmarshal(line, &envelope) != nil {
				_ = file.Close()
				return filled, fmt.Errorf("malformed retained usage event")
			}
			event.observeMeasurement(line)
			if envelope.Type == "turn.completed" || envelope.Type == "result" {
				event.observeUsage(envelope.Usage)
			}
		}
		err = scanner.Err()
		_ = file.Close()
		if err != nil {
			return filled, err
		}
		if !detail.CountsKnown {
			continue
		}
		if event.tokens != record.Tokens {
			return filled, fmt.Errorf("retained usage differs from original total for %s", record.Invocation)
		}
		detail.Tokens = event.tokens
		root := filepath.Join(store+".runtime", "usage-details")
		if err := os.MkdirAll(root, 0700); err != nil {
			return filled, err
		}
		if err := writeJSON(filepath.Join(root, record.Invocation+".json"), detail); err != nil {
			return filled, err
		}
		filled++
	}
	return filled, nil
}

// Rate is an explicitly supplied price per million tokens. Missing categories
// stay unknown; no current provider prices are embedded or guessed.
type Rate struct {
	Input      *float64 `json:"input,omitempty"`
	Output     *float64 `json:"output,omitempty"`
	CacheRead  *float64 `json:"cache_read,omitempty"`
	CacheWrite *float64 `json:"cache_write,omitempty"`
}
type Pricing struct {
	Currency string          `json:"currency"`
	Models   map[string]Rate `json:"models"`
}

func EstimateCost(record UsageRecord, pricing Pricing) (*float64, error) {
	if !record.CountsKnown || record.Provider == "" || record.Model == "" {
		return nil, nil
	}
	rate, ok := pricing.Models[record.Provider+"/"+record.Model]
	if !ok {
		return nil, nil
	}
	if pricing.Currency == "" {
		return nil, fmt.Errorf("pricing requires a currency")
	}
	input := record.Input
	if record.InputIncludesCache {
		input -= record.CacheRead
	}
	total := 0.0
	for _, pair := range []struct {
		count int64
		rate  *float64
	}{{input, rate.Input}, {record.Output, rate.Output}, {record.CacheRead, rate.CacheRead}, {record.CacheWrite, rate.CacheWrite}} {
		if pair.rate == nil {
			if pair.count != 0 {
				return nil, nil
			}
			continue
		}
		if *pair.rate < 0 || math.IsNaN(*pair.rate) || math.IsInf(*pair.rate, 0) {
			return nil, fmt.Errorf("invalid model price")
		}
		total += float64(pair.count) * *pair.rate / 1e6
	}
	if math.IsInf(total, 0) || math.IsNaN(total) {
		return nil, fmt.Errorf("estimated cost overflow")
	}
	return &total, nil
}
