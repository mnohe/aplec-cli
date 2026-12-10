// Package telemetry publishes registered product observations from the daemon.
package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/runner"
	"go.opentelemetry.io/otel/codes"
)

type planProduct struct {
	Product  string               `json:"product"`
	Revision int64                `json:"revision"`
	Commit   string               `json:"commit,omitempty"`
	Tasks    map[string]core.Task `json:"tasks"`
}
type planRequest struct {
	Version  int           `json:"version"`
	AsOf     time.Time     `json:"as_of"`
	Products []planProduct `json:"products"`
}
type scheduled struct {
	Product string    `json:"product"`
	Task    string    `json:"task"`
	Finish  time.Time `json:"finish"`
}
type planResponse struct {
	Version   int         `json:"version"`
	Scheduled []scheduled `json:"scheduled"`
}
type projectKey struct{ product, project string }
type forecast struct{ count, finish int64 }

type limitedOutput struct{ buf bytes.Buffer }

func (b *limitedOutput) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > 8<<20 {
		return 0, fmt.Errorf("forecast exceeds 8 MiB")
	}
	return b.buf.Write(p)
}

func (p *Publisher) forecast(ctx context.Context, exe string, req planRequest) (map[projectKey]forecast, error) {
	if p.traces == nil {
		return readForecast(ctx, exe, req)
	}
	ctx, span := p.traces.Tracer("aplec.daemon").Start(ctx, "aplec.planner.forecast")
	defer span.End()
	result, err := readForecast(ctx, exe, req)
	if err != nil {
		span.SetStatus(codes.Error, "forecast failed")
	}
	return result, err
}

func readForecast(ctx context.Context, exe string, req planRequest) (map[projectKey]forecast, error) {
	if !filepath.IsAbs(exe) {
		return nil, fmt.Errorf("planner executable must be an absolute path")
	}
	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.Command(exe, "forecast", "--protocol", "1")
	cmd.Stdin = bytes.NewReader(data)
	var output limitedOutput
	cmd.Stdout = &output
	if err = runner.ExecuteContained(ctx, cmd); err != nil {
		return nil, fmt.Errorf("planner: %w", err)
	}
	var response planResponse
	if err = json.Unmarshal(output.buf.Bytes(), &response); err != nil {
		return nil, fmt.Errorf("invalid planner response: %w", err)
	}
	if response.Version != 1 || response.Scheduled == nil {
		return nil, fmt.Errorf("invalid planner response version or missing scheduled array")
	}
	products := map[string]planProduct{}
	for _, p := range req.Products {
		products[p.Product] = p
	}
	type taskKey struct{ product, task string }
	seen := map[taskKey]bool{}
	result := map[projectKey]forecast{}
	for _, row := range response.Scheduled {
		task, ok := products[row.Product].Tasks[row.Task]
		key := taskKey{row.Product, row.Task}
		if !ok || seen[key] || task.State == "done" || task.State == "cancelled" || row.Finish.IsZero() {
			return nil, fmt.Errorf("invalid or duplicate scheduled task %q in %q", row.Task, row.Product)
		}
		seen[key] = true
		project := projectKey{row.Product, task.Project}
		f := result[project]
		f.count++
		f.finish = max(f.finish, row.Finish.Unix())
		result[project] = f
	}
	return result, nil
}
