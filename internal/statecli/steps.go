package statecli

import (
	"fmt"
	"io"
	"os"

	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
)

func readStepPlan(path string, in io.Reader) (*core.StepPlan, error) {
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		in = file
	}
	raw, err := io.ReadAll(io.LimitReader(in, 1024*1024+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > 1024*1024 {
		return nil, fmt.Errorf("implementation plan exceeds one MiB")
	}
	var plan core.StepPlan
	if err := configfile.Decode(raw, &plan, true); err != nil {
		return nil, err
	}
	if plan.Steps == nil {
		return nil, fmt.Errorf("implementation plan requires steps; use [] to clear them")
	}
	return &plan, nil
}
