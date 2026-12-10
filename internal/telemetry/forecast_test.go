package telemetry

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
)

func TestMain(m *testing.M) {
	if slices.Equal(os.Args[1:], []string{"forecast", "--protocol", "1"}) {
		var req planRequest
		if json.NewDecoder(os.Stdin).Decode(&req) != nil || req.Version != 1 || len(req.Products) != 2 {
			os.Exit(2)
		}
		finish := req.AsOf.Add(time.Hour)
		rows := []scheduled{{"A", "T", finish}, {"B", "T", finish.Add(time.Hour)}}
		if os.Getenv("APLEC_TEST_DUPLICATE") == "1" {
			rows = append(rows, rows[0])
		}
		if json.NewEncoder(os.Stdout).Encode(planResponse{1, rows}) != nil {
			os.Exit(3)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}
func TestPortfolioForecastProcess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	req := planRequest{Version: 1, AsOf: time.Now()}
	for _, p := range []string{"A", "B"} {
		req.Products = append(req.Products, planProduct{Product: p, Tasks: map[string]core.Task{"T": {ID: "T", Project: "P", State: "ready"}}})
	}
	got, err := readForecast(context.Background(), exe, req)
	if err != nil || len(got) != 2 || got[projectKey{"B", "P"}].finish != req.AsOf.Add(2*time.Hour).Unix() {
		t.Fatal(got, err)
	}
	t.Setenv("APLEC_TEST_DUPLICATE", "1")
	if _, err := readForecast(context.Background(), exe, req); err == nil {
		t.Fatal("accepted duplicate")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readForecast(ctx, exe, req); err == nil {
		t.Fatal("ignored cancellation")
	}
}
