package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/planner"
	"github.com/mnohe/aplec/internal/queuecli"
	"github.com/mnohe/aplec/internal/storepaths"
)

const version = "0.1.1"

const defaultStorePath = "aplec-db"

func main() {
	core.SetLockWaitReporter(func(path string, waited time.Duration) {
		fmt.Fprintf(os.Stderr, "aplec: waiting for another Aplec process to release %s\n", path)
	})
	if err := runObservedCLI(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		var external *externalExitError
		if errors.As(err, &external) {
			os.Exit(external.ExitCode())
		}
		_ = json.NewEncoder(os.Stderr).Encode(map[string]any{"ok": false, "error": err.Error()})
		code := 1
		var status interface{ ExitCode() int }
		if errors.As(err, &status) {
			code = status.ExitCode()
		}
		os.Exit(code)
	}
}

type options map[string][]string

func (o options) get(k string) string {
	v := o[k]
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

func parse(args []string) ([]string, options, error) {
	o := options{}
	var words []string
	allowed := " product store file expected-revision expected-commit expected-claim operation-id state reason role session output source format config interval context task tail settings branch base at spec tag fields add remove update plan assessment "
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--help" || a == "-h" {
			return append([]string{"help"}, words...), o, nil
		}
		if a == "--watch" || a == "--tui" || a == "--follow" || a == "--verbose" || a == "--full" || a == "--now" || a == "--dry-run" {
			o[strings.TrimPrefix(a, "--")] = []string{"true"}
			continue
		}
		if !strings.HasPrefix(a, "--") {
			words = append(words, a)
			continue
		}
		k, value, hasValue := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		if !strings.Contains(allowed, " "+k+" ") {
			return nil, nil, fmt.Errorf("unknown option --%s", k)
		}
		if !hasValue {
			i++
			if i >= len(args) || strings.HasPrefix(args[i], "--") {
				return nil, nil, fmt.Errorf("--%s requires a value", k)
			}
			value = args[i]
		}
		if strings.TrimSpace(value) == "" {
			return nil, nil, fmt.Errorf("--%s requires a nonblank value", k)
		}
		if len(o[k]) > 0 && !strings.Contains(" store tag add remove state task role session ", " "+k+" ") {
			return nil, nil, fmt.Errorf("--%s must be supplied once", k)
		}
		o[k] = append(o[k], value)
	}
	return words, o, nil
}

func encode(out io.Writer, v any) error {
	e := json.NewEncoder(out)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

func readJSON(path string, in io.Reader, dest any) error {
	_, err := readStructured(path, in, dest, 8*1024*1024)
	return err
}

// Whole-store migration requests retain source evidence and can exceed the
// ordinary record bound. Only the native import transaction gets this limit.
func readRequest(path string, in io.Reader, dest *core.Request) error {
	size, err := readStructured(path, in, dest, 64*1024*1024)
	if err != nil {
		return err
	}
	if size > 8*1024*1024 && dest.Action != "import" {
		return errors.New("structured input exceeds 8 MiB")
	}
	return nil
}

func readStructured(path string, in io.Reader, dest any, limit int) (int, error) {
	if path == "" {
		return 0, errors.New("--file is required (use - for standard input)")
	}
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return 0, err
		}
		defer f.Close()
		in = f
	}
	raw, err := io.ReadAll(io.LimitReader(in, int64(limit)+1))
	if err != nil {
		return 0, err
	}
	if len(raw) > limit {
		return len(raw), fmt.Errorf("structured input exceeds %d MiB", limit/(1024*1024))
	}
	if err := configfile.DecodeWithLimit(raw, dest, true, limit); err != nil {
		return len(raw), err
	}
	return len(raw), nil
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func run(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 2 && (args[1] == "--help" || args[1] == "-h") {
		return commandHelp(args[:1], in, out)
	}
	if len(args) > 0 && args[0] == "help" {
		return commandHelp(args[1:], in, out)
	}
	if len(args) > 0 && args[0] == "worker" {
		return runExternal("worker", args[1:], in, out, os.Stderr)
	}
	if len(args) > 0 && args[0] == "queue" {
		return queuecli.RunInput(args[1:], in, out)
	}
	if len(args) > 0 && args[0] == "report" {
		if len(args) < 2 || args[1] != "forecast" {
			return errors.New("use report forecast [OPTIONS]")
		}
		return planner.Run(args[2:], in, out, os.Stderr)
	}
	words, o, err := parse(args)
	if err != nil {
		return err
	}
	if len(words) == 0 {
		return commandHelp(nil, in, out)
	}
	if words[0] == "help" {
		return commandHelp(words[1:], in, out)
	}
	if err := validateCommandOptions(words, o); err != nil {
		return err
	}
	switch words[0] {
	case "spec":
		return specCommand(words[1:], o, in, out)
	case "task":
		return taskCommand(words[1:], o, in, out)
	case "store":
		return storeCommand(words[1:], o, in, out)
	case "rpc":
		if len(words) != 1 {
			return errors.New("rpc takes no positional arguments")
		}
		return rpcCommand(o, in, out)
	case "resource":
		return resourceCommand(words[1:], o, in, out)
	case "daemon":
		return daemonCommand(words[1:], o, in, out)
	case "work":
		return workCommand(words[1:], o, in, out)
	case "status":
		if len(words) != 1 {
			return errors.New("status takes no positional arguments")
		}
		return statusCommand(o, out)
	case "log":
		if len(words) != 1 {
			return errors.New("log takes no positional arguments")
		}
		return logCommand(o, out)
	case "doctor":
		if len(words) != 1 {
			return errors.New("doctor takes no positional arguments")
		}
		o["store"], err = storepaths.Resolve(o["store"])
		if err != nil {
			return err
		}
		return doctorCommand(o, out)
	case "worktree":
		return worktreeCommand(words[1:], o, out)
	case "version":
		if len(words) != 1 {
			return errors.New("version takes no positional arguments")
		}
		return encode(out, map[string]any{"version": version})
	default:
		return fmt.Errorf("unknown command %q; see aplec help", words[0])
	}
}
