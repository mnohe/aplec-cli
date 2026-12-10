package main

import (
	"fmt"
	"github.com/mnohe/aplec/internal/diagnostics"
	"github.com/mnohe/aplec/internal/runner"
	"io"
)

// diagnosticError preserves machine-readable status after the complete report is emitted.
type diagnosticError struct{ code int }

func (e diagnosticError) Error() string {
	return fmt.Sprintf("diagnostic findings require attention (exit %d)", e.code)
}
func (e diagnosticError) ExitCode() int { return e.code }

func doctorCommand(opts options, out io.Writer) error { return diagnosticCommand("doctor", opts, out) }
func reportCommand(opts options, out io.Writer) error { return diagnosticCommand("report", opts, out) }
func diagnosticCommand(kind string, opts options, out io.Writer) error {
	format := opts.get("format")
	if format != "" && format != "text" && format != "json" {
		return fmt.Errorf("%s format must be text or json", kind)
	}
	args := diagnostics.Options{Stores: opts["store"]}
	if path := opts.get("config"); path != "" {
		var config runner.Config
		if err := diagnostics.ReadConfig(path, &config); err != nil {
			result := diagnostics.ConfigurationFailure(kind, path)
			if err := diagnostics.Render(out, result, format); err != nil {
				return err
			}
			return diagnosticError{2}
		}
		args.Config = &config
	}
	result := diagnostics.Inspect(kind, args)
	if err := diagnostics.Render(out, result, format); err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return diagnosticError{result.ExitCode}
	}
	return nil
}
