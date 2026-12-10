package statecli

import (
	"fmt"
	"io"
	"os"

	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
)

func readOutput(path string, in io.Reader) (*core.OutputReference, error) {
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
		return nil, fmt.Errorf("output reference exceeds one MiB")
	}
	var ref core.OutputReference
	if err := configfile.Decode(raw, &ref, true); err != nil {
		return nil, err
	}
	return &ref, nil
}
