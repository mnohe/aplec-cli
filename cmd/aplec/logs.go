package main

import (
	"context"
	"fmt"
	"github.com/mnohe/aplec/internal/logs"
	"io"
	"os"
	"os/signal"
	"strconv"
)

func logCommand(opts options, out io.Writer) error {
	tail := 10
	if value := opts.get("tail"); value != "" {
		number, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("tail must be an integer")
		}
		tail = number
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	return logs.Run(ctx, logs.Options{Compose: opts.get("compose") == "true", Stores: opts["store"], Projects: opts["project"], Tasks: opts["task"], Roles: opts["role"], Sessions: opts["session"], Tail: tail, Follow: opts.get("follow") == "true", Verbose: opts.get("verbose") == "true", Format: opts.get("format")}, out)
}
