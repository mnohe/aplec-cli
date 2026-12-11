package main

import (
	"fmt"
	"io"
	"strings"
)

type helpCommand struct{ name, summary, usage, notes string }

var helpCommands = []helpCommand{
	{"spec", "Assess and reconcile specification obligations.", "aplec spec list|validate --store STORE\naplec spec SELECTOR inspect|diff|coverage|impact --store STORE\naplec spec SELECTOR reconcile --update product|spec [--dry-run] --store STORE\naplec spec SELECTOR reconcile --plan ID --store STORE\naplec spec SELECTOR finding FINDING challenge|dismiss --reason TEXT --store STORE", "Diff requires --config FILE and accepts --format json|jsonl. Use - as the assessment stdin selector. Full-product selection requires quoted '*'."},
	{"task", "Author and inspect tasks.", "aplec task list [--spec SELECTOR] [--tag TAG] [--fields FIELD,...] [--format json|jsonl|ids]\naplec task create --file FILE\naplec task SELECTOR inspect|validate\naplec task SELECTOR update --file FILE\naplec task SELECTOR state planning|planned|done|cancelled\naplec task SELECTOR tag [--add TAG] [--remove TAG]\naplec task SELECTOR note TEXT", "Use --store STORE. Repeated tag filters intersect. Tags are arbitrary nonblank strings. Repeated add/remove flags edit a set. Exact IDs or quoted '*' patterns resolve in stable ID order before mutation."},
	{"queue", "Inspect and order execution intent.", "aplec queue list --store STORE\naplec queue add SELECTOR --store STORE\naplec queue add --stdin --store STORE\naplec queue remove SELECTOR --store STORE\naplec queue move TASK --first|--last|--before TASK|--after TASK --store STORE", "Stdin contains one exact task ID per line. Empty input fails. All IDs are validated before admission."},
	{"store", "Initialize and inspect datastore authority.", "aplec store init --product PRODUCT --store DESTINATION\naplec store register PATH\naplec store inspect|validate --store STORE\naplec store configure --store STORE --file FILE --expected-revision REV --expected-commit COMMIT", "Inspection reports datastore identity, schema, format and authority guards."},
	{"status", "Inspect system activity.", "aplec status [--tui|--watch] --store STORE [--format text|json]", ""},
	{"resource", "Manage resources and durable reservations.", "aplec resource list --store STORE\naplec resource RESOURCE create --file FILE --reason TEXT --store STORE\naplec resource RESOURCE update --file FILE --reason TEXT --config FILE --store STORE\naplec resource RESOURCE delete --reason TEXT --config FILE --store STORE\naplec resource RESOURCE inspect --store STORE\naplec resource RESOURCE status --config FILE --store STORE\naplec resource RESOURCE acquire [--task ID --expected-claim CLAIM] --reason TEXT --config FILE --store STORE\naplec resource RESOURCE release LOCK --reason TEXT --config FILE --store STORE", "Reservations use the configured admission authority and survive CLI exit."},
	{"daemon", "Coordinate one datastore lifecycle.", "aplec daemon start|stop|restart|status --config FILE\naplec daemon log --config FILE [--follow]", "Stop drains by default. Windows helpers remain hidden."},
	{"work", "Execute one exact provider attempt.", "aplec work --context FILE [--config FILE]", "Retains session, outcome and usage provenance against exact claimed inputs."},
	{"worker", "Run standalone execution jobs.", "aplec worker COMMAND [ARGUMENT ...]", "Passes arguments directly to aplec-worker."},
	{"rpc", "Coordinate through newline JSON-RPC 2.0.", "aplec rpc --store STORE", "Methods: store.inspect, operation.execute, resource.create, resource.update, resource.delete, resource.acquire, resource.release, resource.status. Mutations require a durable operation_id, separate from the correlation ID, and original domain guards."},
	{"report", "Produce read-only forecasts.", "aplec report forecast --as-of TIME --store STORE [OPTIONS]", "Uses the Go planner and retained observations."},
	{"log", "Read retained execution logs.", "aplec log --store STORE [--task ID] [--session ID] [--follow]", ""},
	{"doctor", "Diagnose store configuration.", "aplec doctor --store STORE", ""},
	{"worktree", "Manage explicit Git worktrees.", "aplec worktree list|create|diff|remove --source REPOSITORY", ""},
	{"version", "Display executable version.", "aplec version", ""},
	{"help", "Show command help.", "aplec help [COMMAND]", ""},
}

func commandHelp(words []string, in io.Reader, out io.Writer) error {
	if len(words) == 0 {
		if _, err := fmt.Fprintln(out, "Aplec - specification-driven execution\n\nUsage: aplec COMMAND [options]\n\nCommands:"); err != nil {
			return err
		}
		for _, c := range helpCommands {
			if _, err := fmt.Fprintf(out, "  %-12s %s\n", c.name, c.summary); err != nil {
				return err
			}
		}
		return nil
	}
	if len(words) != 1 {
		return fmt.Errorf("use help COMMAND")
	}
	for _, c := range helpCommands {
		if c.name == words[0] {
			_, err := fmt.Fprintln(out, strings.TrimSpace(c.summary+"\n\nUsage:\n"+c.usage+"\n\n"+c.notes))
			return err
		}
	}
	return fmt.Errorf("unknown command %q", words[0])
}
