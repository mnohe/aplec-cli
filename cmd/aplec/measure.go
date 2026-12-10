package main

import (
	"context"
	"fmt"
	"io"
	"math"

	"github.com/mnohe/aplec/internal/agentcli"
	"github.com/mnohe/aplec/internal/core"
)

func measureCommand(words []string, opts options, in io.Reader, out io.Writer) error {
	if len(words) > 1 || len(words) == 1 && words[0] != "fill" {
		return fmt.Errorf("measure [fill] accepts --store, optional --task and --config PRICING.yaml")
	}
	snapshot, err := core.ReadSnapshot(opts.get("store"))
	if err != nil {
		return err
	}
	if len(words) == 1 {
		count, err := agentcli.FillUsage(context.Background(), opts.get("store"), snapshot)
		if err != nil {
			return err
		}
		return encode(out, map[string]int{"filled": count})
	}
	records, err := agentcli.ReadUsage(context.Background(), opts.get("store"), snapshot)
	if err != nil {
		return err
	}
	var pricing agentcli.Pricing
	if opts.get("config") != "" {
		if err := readJSON(opts.get("config"), in, &pricing); err != nil {
			return err
		}
	}
	var selected []agentcli.UsageRecord
	var tokens int64
	var cost *float64
	unknown := 0
	for _, record := range records {
		if opts.get("task") != "" && snapshot.ResolveTaskID(opts.get("task")) != record.TaskID {
			continue
		}
		if record.Tokens > math.MaxInt64-tokens {
			return fmt.Errorf("token total overflow")
		}
		tokens += record.Tokens
		value, err := agentcli.EstimateCost(record, pricing)
		if err != nil {
			return err
		}
		if value == nil {
			unknown++
		} else {
			if cost == nil {
				cost = new(float64)
			}
			*cost += *value
		}
		selected = append(selected, record)
	}
	return encode(out, map[string]any{"records": selected, "tokens": tokens, "estimated_cost": cost, "currency": pricing.Currency, "unpriced_invocations": unknown})
}
