// Command aplec-resource-operation is the private execution adapter for a
// retained Aplec worker attempt. It is not part of the public aplec CLI.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/signal"
	"slices"

	"github.com/mnohe/aplec/internal/runner"
)

const usage = "aplec-resource-operation --context PATH --resource NAME -- COMMAND [ARG ...]"

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = io.WriteString(stdout, usage+"\n")
		return 0
	}
	contextPath, resource, argv, err := parse(args)
	if err != nil {
		return result(err, stderr)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	return result(runner.RunResourceOperation(ctx, contextPath, resource, argv, stdin, stdout, stderr), stderr)
}

func result(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	message := map[string]any{"ok": false, "error": err.Error()}
	code := 1
	var retry *runner.ResourceRetryError
	if errors.As(err, &retry) {
		message["wait_gate"] = map[string]any{"kind": "resource", "value": retry.Resource, "operation": retry.Operation}
		code = retry.ExitCode()
	}
	if encodeErr := json.NewEncoder(stderr).Encode(message); encodeErr != nil {
		return 1
	}
	return code
}

func parse(args []string) (contextPath, resource string, argv []string, err error) {
	separator := slices.Index(args, "--")
	if separator < 0 || separator == len(args)-1 {
		return "", "", nil, errors.New(usage)
	}
	flags := flag.NewFlagSet("aplec-resource-operation", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&contextPath, "context", "", "worker context path")
	flags.StringVar(&resource, "resource", "", "declared resource")
	if err := flags.Parse(args[:separator]); err != nil {
		return "", "", nil, err
	}
	if flags.NArg() != 0 || contextPath == "" || resource == "" {
		return "", "", nil, errors.New(usage)
	}
	return contextPath, resource, args[separator+1:], nil
}
