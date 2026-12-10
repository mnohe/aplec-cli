package statecli

import (
	"fmt"
	"github.com/mnohe/aplec/internal/core"
	"io"
	"os"
)

func readRoleResources(path string, in io.Reader) (map[string][]string, error) {
	plan, err := readResourcePlan(path, in)
	return plan.RoleResources, err
}

func readResourcePlan(path string, in io.Reader) (core.ResourcePlan, error) {
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return core.ResourcePlan{}, err
		}
		defer file.Close()
		in = file
	}
	raw, err := io.ReadAll(io.LimitReader(in, 1024*1024+1))
	if err != nil {
		return core.ResourcePlan{}, err
	}
	if len(raw) > 1024*1024 {
		return core.ResourcePlan{}, fmt.Errorf("role resource map exceeds one MiB")
	}
	return core.DecodeResourcePlan(raw)
}
