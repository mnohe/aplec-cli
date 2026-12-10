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

const resourceRunUsage = "aplec resource run --context PATH --resource NAME -- COMMAND [ARG ...]"

func resourceRunCommand(args []string, in io.Reader, out, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, err := io.WriteString(out, resourceRunUsage+"\n")
		return err
	}
	contextPath, resource, argv, err := resourceRunArgs(args)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	return resourceRunResult(runner.RunResourceOperation(ctx, contextPath, resource, argv, in, out, stderr), stderr)
}

func resourceRunResult(err error, stderr io.Writer) error {
	var retry *runner.ResourceRetryError
	if errors.As(err, &retry) {
		message := map[string]any{
			"ok": false, "error": retry.Error(),
			"wait_gate": map[string]any{"kind": "resource", "value": retry.Resource, "operation": retry.Operation},
		}
		if writeErr := json.NewEncoder(stderr).Encode(message); writeErr != nil {
			return writeErr
		}
		return &externalExitError{code: retry.ExitCode()}
	}
	return err
}

func resourceRunArgs(args []string) (contextPath, resource string, argv []string, err error) {
	separator := slices.Index(args, "--")
	if separator < 0 || separator == len(args)-1 {
		return "", "", nil, errors.New(resourceRunUsage)
	}
	flags := flag.NewFlagSet("resource run", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&contextPath, "context", "", "worker context path")
	flags.StringVar(&resource, "resource", "", "declared resource")
	if err := flags.Parse(args[:separator]); err != nil {
		return "", "", nil, err
	}
	if flags.NArg() != 0 || contextPath == "" || resource == "" {
		return "", "", nil, errors.New(resourceRunUsage)
	}
	return contextPath, resource, args[separator+1:], nil
}
