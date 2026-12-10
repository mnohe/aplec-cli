package telemetry

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mnohe/aplec/internal/agentcli"
	"github.com/mnohe/aplec/internal/core"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// Store is a daemon registration bound to one product and datastore identity.
type Store struct {
	Product string `json:"product_id"`
	Store   string `json:"store_id"`
	Path    string `json:"path"`
}

type counts struct{ open, done, created, completed int64 }

// Publish reads committed snapshots, runs one portfolio forecast, and publishes
// absolute observations. Recollecting an unchanged revision never increments totals.
func (p *Publisher) Publish(ctx context.Context, stores []Store, planner string) (result error) {
	if p.metrics == nil {
		return nil
	}
	if p.traces != nil {
		traceCtx, span := p.traces.Tracer("aplec.daemon").Start(ctx, "aplec.portfolio.collect")
		ctx = traceCtx
		defer func() {
			if result != nil {
				span.SetStatus(codes.Error, "partial collection")
			}
			span.End()
		}()
	}
	plannerState := "unconfigured"
	if planner != "" {
		plannerState = "skipped"
	}
	defer func() { p.logCycle(ctx, len(stores), plannerState, result) }()
	now := time.Now().UTC()
	request := planRequest{Version: 1, AsOf: now}
	projects := map[projectKey]counts{}
	points := map[string][]metricdata.DataPoint[int64]{}
	add := func(name string, k projectKey, value int64, extra ...attribute.KeyValue) {
		attrs := []attribute.KeyValue{attribute.String("product", k.product), attribute.String("project", k.project)}
		points[name] = append(points[name], metricdata.DataPoint[int64]{Attributes: attribute.NewSet(append(attrs, extra...)...), Time: now, Value: value})
	}
	var problems []error
	for _, store := range stores {
		authority, err := core.ReadAuthorityContext(ctx, store.Path)
		if err != nil {
			problems = append(problems, fmt.Errorf("read %s: %w", store.Product, err))
			continue
		}
		s := authority.Snapshot
		if s.StoreID != store.Store || s.ProductID != store.Product {
			problems = append(problems, fmt.Errorf("registered identity changed for %s", store.Product))
			continue
		}
		request.Products = append(request.Products, planProduct{s.ProductID, s.Revision, authority.Commit, s.Tasks})
		if len(s.Tasks) == 0 {
			projects[projectKey{s.ProductID, ""}] = counts{}
		}
		for _, t := range s.Tasks {
			k := projectKey{s.ProductID, t.Project}
			n := projects[k]
			switch core.TaskOutcome(s, t) {
			case "done":
				n.done++
			case "cancelled":
			default:
				n.open++
			}
			for _, event := range t.History {
				switch event.Action {
				case "task.create":
					n.created++
				case "task.complete":
					n.completed++
				}
			}
			projects[k] = n
		}
		queue := map[projectKey]map[string]int64{}
		if s.Queue != nil {
			for _, taskID := range s.Queue.Tasks {
				t, ok := s.Tasks[taskID]
				if !ok || core.TaskOutcome(s, t) != "" {
					continue
				}
				k := projectKey{s.ProductID, t.Project}
				if queue[k] == nil {
					queue[k] = map[string]int64{}
				}
				state := "ready"
				if t.Claim != nil {
					state = "active"
				} else if len(core.TaskBlockers(s, t)) > 0 {
					state = "blocked"
				}
				queue[k][state]++
			}
		}
		for k := range projects {
			if k.product != s.ProductID {
				continue
			}
			for _, state := range []string{"ready", "blocked", "active"} {
				add("aplec.queue.tasks", k, queue[k][state], attribute.String("state", state))
			}
		}
		usage, err := agentcli.TokenTotals(ctx, store.Path, s)
		if err != nil {
			problems = append(problems, fmt.Errorf("usage for %s: %w", store.Product, err))
		}
		for project, total := range usage {
			add("aplec.tokens", projectKey{s.ProductID, project}, total)
		}
	}
	var predicted map[projectKey]forecast
	if planner != "" && len(request.Products) > 0 && len(request.Products) == len(stores) {
		var err error
		predicted, err = p.forecast(ctx, planner, request)
		plannerState = "ok"
		if err != nil {
			plannerState = "failed"
			problems = append(problems, err)
		}
	}
	for k, n := range projects {
		add("aplec.tasks", k, n.open, attribute.String("state", "open"))
		add("aplec.tasks", k, n.done, attribute.String("state", "done"))
		add("aplec.task.creations", k, n.created)
		add("aplec.task.completions", k, n.completed)
		f := predicted[k]
		add("aplec.plan.scheduled.tasks", k, f.count)
		if f.count > 0 {
			add("aplec.plan.finish.timestamp.seconds", k, f.finish)
		}
	}
	if p.metrics != nil && len(points) > 0 {
		scope := metricdata.ScopeMetrics{Scope: instrumentation.Scope{Name: "aplec.daemon"}}
		for name, data := range points {
			m := metricdata.Metrics{Name: name, Data: metricdata.Gauge[int64]{DataPoints: data}}
			switch name {
			case "aplec.tokens", "aplec.task.creations", "aplec.task.completions":
				m.Data = metricdata.Sum[int64]{DataPoints: data, Temporality: metricdata.CumulativeTemporality, IsMonotonic: true}
			}
			scope.Metrics = append(scope.Metrics, m)
		}
		batch := metricdata.ResourceMetrics{Resource: p.resource, ScopeMetrics: []metricdata.ScopeMetrics{scope}}
		exportCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := p.metrics.Export(exportCtx, &batch)
		cancel()
		if err != nil {
			problems = append(problems, fmt.Errorf("export portfolio metrics failed"))
		}
	}
	return errors.Join(append(problems, p.exportRuntime(ctx))...)
}
