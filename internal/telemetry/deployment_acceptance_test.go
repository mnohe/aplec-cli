package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/core"
	logs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	metrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	traces "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestAcceptanceBuiltDaemonTelemetry(t *testing.T) {
	binary := os.Getenv("APLEC_ACCEPTANCE_BINARY")
	if binary == "" {
		t.Skip("requires an explicitly built public executable")
	}
	var mu sync.Mutex
	received := map[string]int{}
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		var message proto.Message
		switch r.URL.Path {
		case "/v1/metrics":
			message = &metrics.ExportMetricsServiceRequest{}
		case "/v1/logs":
			message = &logs.ExportLogsServiceRequest{}
		case "/v1/traces":
			message = &traces.ExportTraceServiceRequest{}
		default:
			t.Errorf("unexpected receiver path: %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err != nil || proto.Unmarshal(data, message) != nil {
			t.Error("invalid actual OTLP protobuf payload", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		received[r.URL.Path]++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	root := t.TempDir()
	if retained := os.Getenv("APLEC_ACCEPTANCE_EVIDENCE_DIRECTORY"); retained != "" {
		var err error
		root, err = os.MkdirTemp(retained, "built-daemon-")
		if err != nil {
			t.Fatal(err)
		}
	}
	store, configuration := filepath.Join(root, "store"), filepath.Join(root, "daemon.json")
	childEnvironment := func(disabled bool) []string {
		var environment []string
		for _, entry := range os.Environ() {
			name, _, _ := strings.Cut(entry, "=")
			if !strings.HasPrefix(strings.ToUpper(name), "OTEL_") && name != "APLEC_DAEMON_DIR" {
				environment = append(environment, entry)
			}
		}
		environment = append(environment, "APLEC_DAEMON_DIR="+filepath.Join(root, "registrations"),
			"OTEL_EXPORTER_OTLP_ENDPOINT="+receiver.URL, "OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf",
			"OTEL_SERVICE_NAME=aplec-built-daemon-acceptance")
		if disabled {
			environment = append(environment, "OTEL_SDK_DISABLED=true")
		}
		return environment
	}
	run := func(disabled bool, args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		command := exec.CommandContext(ctx, binary, args...)
		command.Env = childEnvironment(disabled)
		var output bytes.Buffer
		command.Stdout, command.Stderr = &output, &output
		if err := command.Run(); err != nil {
			return fmt.Errorf("%v: %w\n%s", args, err, output.String())
		}
		return nil
	}
	if err := run(true, "store", "init", "--store", store, "--product", "OTEL"); err != nil {
		t.Fatal(err)
	}
	if err := run(true, "status", "--store", store); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	disabledRequests := len(received)
	mu.Unlock()
	if disabledRequests != 0 {
		t.Fatal("disabled built commands constructed an exporter")
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal(map[string]any{"stores": []string{store}, "interval_seconds": 0.02,
		"commands": []map[string]any{{"name": "unused-acceptance", "store": store, "role": "implementer", "executable": program, "directory": root, "args": []string{"-test.run=^$"}}}})
	if err := os.WriteFile(configuration, config, 0600); err != nil {
		t.Fatal(err)
	}
	before, err := core.ReadSnapshot(store)
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	startedPID := 0
	ownerPath := filepath.Join(store+".runtime", "daemon.json")
	readPID := func() int {
		data, _ := os.ReadFile(ownerPath)
		var owner struct {
			PID int `json:"pid"`
		}
		if json.Unmarshal(data, &owner) != nil {
			return 0
		}
		return owner.PID
	}
	t.Cleanup(func() {
		if stopped || startedPID == 0 {
			return
		}
		if observed := readPID(); observed != startedPID {
			t.Errorf("original scratch daemon custody is not confirmed (original=%d observed=%d); retained state: %s", startedPID, observed, root)
			return
		}
		if err := run(true, "daemon", "stop", "--config", configuration, "--now"); err != nil {
			t.Error("cleanup scratch daemon", err)
		}
	})
	startError := run(false, "daemon", "start", "--config", configuration)
	if startError != nil {
		matched := regexp.MustCompile(`startup of PID ([0-9]+) is unconfirmed`).FindStringSubmatch(startError.Error())
		if len(matched) != 2 {
			t.Fatal(startError)
		}
		startedPID, _ = strconv.Atoi(matched[1])
		// Observe the original uncertain launch. Never repeat start or replace
		// its authority simply because readiness exceeded the client's bound.
		deadline := time.Now().Add(2 * time.Minute)
		for readPID() != startedPID && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if readPID() != startedPID {
			t.Fatalf("original uncertain daemon never established custody: %v; retained state: %s", startError, root)
		}
	} else {
		startedPID = readPID()
		if startedPID == 0 {
			t.Fatal("successful start did not identify its daemon")
		}
	}
	if err := run(false, "daemon", "status", "--config", configuration); err != nil {
		t.Fatal(err)
	}
	if err := run(false, "daemon", "stop", "--config", configuration); err != nil {
		t.Fatal(err)
	}
	stopped = true
	mu.Lock()
	defer mu.Unlock()
	for _, path := range []string{"/v1/metrics", "/v1/logs", "/v1/traces"} {
		if received[path] == 0 {
			t.Errorf("built daemon did not deliver %s at startup/shutdown", path)
		}
	}
	after, err := core.ReadSnapshot(store)
	if err != nil || before.Revision != after.Revision || before.AuthorityCommit != after.AuthorityCommit {
		t.Fatalf("telemetry lifecycle changed canonical work: %v", err)
	}
	t.Logf("Actual disabled and managed built-command telemetry; receiver request counts=%v", received)
}

// TestAcceptanceConfiguredTelemetryDeployment checks a real configured sender
// separately from authenticated backend readback. It never provisions services.
func TestAcceptanceConfiguredTelemetryDeployment(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("APLEC_ACCEPTANCE_OBSERVABILITY") != "1" {
		t.Skip("requires the explicitly selected provisioned work1 sender and observability backends")
	}
	binary := os.Getenv("APLEC_ACCEPTANCE_BINARY")
	if binary == "" {
		t.Fatal("an immutable APLEC_ACCEPTANCE_BINARY is required")
	}
	directory := t.TempDir()
	if retained := os.Getenv("APLEC_ACCEPTANCE_EVIDENCE_DIRECTORY"); retained != "" {
		var err error
		directory, err = os.MkdirTemp(retained, "telemetry-deployment-")
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "verify_telemetry_deployment.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	program, err := exec.LookPath("pwsh.exe")
	if err != nil {
		t.Fatal("the provisioned Windows telemetry lane requires PowerShell 7", err)
	}
	command := exec.CommandContext(ctx, program, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script,
		"-Binary", binary, "-EvidenceDirectory", directory)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("configured telemetry acceptance: %v\n%s\nEvidence: %s", err, output, directory)
	}
	data, err := os.ReadFile(filepath.Join(directory, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		BinarySHA256 string `json:"binary_sha256"`
		Metrics      bool   `json:"metrics_backend_readback"`
		Logs         bool   `json:"logs_backend_readback"`
		Traces       bool   `json:"trace_backend_readback"`
		TraceID      string `json:"trace_id"`
	}
	if err := json.Unmarshal(data, &result); err != nil || len(result.BinarySHA256) != 64 || len(result.TraceID) != 32 || !result.Metrics || !result.Logs || !result.Traces {
		t.Fatalf("incomplete sender/backend proof: %s (%v)", data, err)
	}
	t.Logf("Retained sender/backend observations: %s\n%s", directory, data)
}
