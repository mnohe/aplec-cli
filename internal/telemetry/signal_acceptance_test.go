package telemetry

import (
	"context"
	"net"
	"testing"

	logs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	traces "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type acceptanceLogsReceiver struct {
	logs.UnimplementedLogsServiceServer
	received chan string
}

func (receiver *acceptanceLogsReceiver) Export(ctx context.Context, request *logs.ExportLogsServiceRequest) (*logs.ExportLogsServiceResponse, error) {
	headers, _ := metadata.FromIncomingContext(ctx)
	if len(request.ResourceLogs) > 0 {
		receiver.received <- headers.Get("sender")[0]
	}
	return &logs.ExportLogsServiceResponse{}, nil
}

type acceptanceTracesReceiver struct {
	traces.UnimplementedTraceServiceServer
	received chan string
}

func (receiver *acceptanceTracesReceiver) Export(ctx context.Context, request *traces.ExportTraceServiceRequest) (*traces.ExportTraceServiceResponse, error) {
	headers, _ := metadata.FromIncomingContext(ctx)
	if len(request.ResourceSpans) > 0 {
		receiver.received <- headers.Get("sender")[0]
	}
	return &traces.ExportTraceServiceResponse{}, nil
}

func TestAcceptanceIndependentGRPCSignals(t *testing.T) {
	for _, signal := range []string{"LOGS", "TRACES"} {
		t.Run(signal, func(t *testing.T) {
			cleanConfig(t)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			server := grpc.NewServer()
			logReceiver := &acceptanceLogsReceiver{received: make(chan string, 8)}
			traceReceiver := &acceptanceTracesReceiver{received: make(chan string, 8)}
			logs.RegisterLogsServiceServer(server, logReceiver)
			traces.RegisterTraceServiceServer(server, traceReceiver)
			go server.Serve(listener)
			defer server.Stop()
			for _, name := range []string{"METRICS", "LOGS", "TRACES"} {
				t.Setenv("OTEL_"+name+"_EXPORTER", "none")
			}
			t.Setenv("OTEL_"+signal+"_EXPORTER", "otlp")
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
			t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
			t.Setenv("OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT", "http://"+listener.Addr().String())
			t.Setenv("OTEL_EXPORTER_OTLP_"+signal+"_PROTOCOL", "grpc")
			t.Setenv("OTEL_EXPORTER_OTLP_"+signal+"_HEADERS", "sender=aplec-acceptance")
			provider, err := New(t.Context())
			if err != nil || provider == nil {
				t.Fatal("independent signal failed to start", err)
			}
			if provider.MetricsEnabled() || provider.runtime != nil || signal == "LOGS" && provider.traces != nil || signal == "TRACES" && provider.logs != nil {
				t.Fatal("independent signal constructed another signal or metric collector")
			}
			if err := provider.Publish(t.Context(), []Store{{Path: "must-not-be-read"}}, "must-not-run"); err != nil {
				t.Fatal("independent signal scanned forecast/store state", err)
			}
			provider.Operation(t.Context(), "aplec.cli.status")(nil)
			if err := provider.Close(); err != nil {
				t.Fatal("independent export failed", err)
			}
			wanted, other := logReceiver.received, traceReceiver.received
			if signal == "TRACES" {
				wanted, other = other, wanted
			}
			if len(wanted) == 0 || len(other) != 0 {
				t.Fatalf("signal isolation: expected=%d other=%d", len(wanted), len(other))
			}
			if sender := <-wanted; sender != "aplec-acceptance" {
				t.Fatal("signal-specific sender headers were lost", sender)
			}
		})
	}
}
