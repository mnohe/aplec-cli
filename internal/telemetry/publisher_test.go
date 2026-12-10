package telemetry

import (
	"context"
	"net"
	"testing"

	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	collect "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type grpcCollector struct {
	collect.UnimplementedMetricsServiceServer
	received chan string
}

func (c *grpcCollector) Export(ctx context.Context, _ *collect.ExportMetricsServiceRequest) (*collect.ExportMetricsServiceResponse, error) {
	headers, _ := metadata.FromIncomingContext(ctx)
	sender := ""
	if values := headers.Get("sender"); len(values) > 0 {
		sender = values[0]
	}
	c.received <- sender
	return &collect.ExportMetricsServiceResponse{}, nil
}

func TestMetricEndpointAndProtocolOverride(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	receiver := &grpcCollector{received: make(chan string, 1)}
	collect.RegisterMetricsServiceServer(server, receiver)
	go server.Serve(listener)
	defer server.Stop()
	t.Setenv("OTEL_SDK_DISABLED", "false")
	t.Setenv("OTEL_METRICS_EXPORTER", "otlp")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_PROTOCOL", "grpc")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "http://"+listener.Addr().String())
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_HEADERS", "sender=aplec")
	p, err := New(t.Context())
	if err != nil || p == nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := p.metrics.Export(t.Context(), &metricdata.ResourceMetrics{Resource: p.resource}); err != nil {
		t.Fatal(err)
	}
	select {
	case sender := <-receiver.received:
		if sender != "aplec" {
			t.Fatal(sender)
		}
	default:
		t.Fatal("missing export")
	}
	t.Setenv("OTEL_SDK_DISABLED", "true")
	if p, err := New(t.Context()); p != nil || err != nil {
		t.Fatal("SDK disable ignored")
	}
}
