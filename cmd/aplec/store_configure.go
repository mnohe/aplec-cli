package main

import (
	"fmt"
	"io"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/storepaths"
)

func configureStore(o options, in io.Reader, out io.Writer) error {
	path, err := storepaths.One(o["store"])
	if err != nil {
		return err
	}
	var payload struct {
		AgentHarness *string `json:"agent_harness"`
	}
	if err := readJSON(o.get("file"), in, &payload); err != nil {
		return err
	}
	if payload.AgentHarness == nil {
		return fmt.Errorf("store configure requires agent_harness; use an empty string to inherit")
	}
	req, err := requestFromOptions(o)
	if err != nil {
		return err
	}
	req.Action, req.AgentHarness = "store.configure", payload.AgentHarness
	store, err := core.Open(path)
	if err != nil {
		return err
	}
	defer store.Close()
	result, err := store.Apply(req)
	if err != nil {
		return err
	}
	return encode(out, result)
}
