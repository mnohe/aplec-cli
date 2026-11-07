package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"aplec/internal/console"
	"aplec/internal/core"
)

const version = "0.0.0-bootstrap"

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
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
	allowed := " store actor file supervisor expected-revision expected-commit operation-id project state stage id title reason role session retry-at outcome evidence agent-cli output source kind format config interval context task tail settings "
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--help" || a == "-h" {
			return []string{"help"}, o, nil
		}
		if a == "--json" {
			o["format"] = []string{"json"}
			continue
		}
		if a == "--once" || a == "--watch" || a == "--tui" || a == "--follow" || a == "--verbose" {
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
	if path == "" {
		return errors.New("--file is required (use - for standard input)")
	}
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	raw, err := io.ReadAll(io.LimitReader(in, 8*1024*1024+1))
	if err != nil {
		return err
	}
	if len(raw) > 8*1024*1024 {
		return errors.New("structured input exceeds 8 MiB")
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed != "" && trimmed[0] != '{' && trimmed[0] != '[' {
		return core.DecodeYAML(raw, dest)
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err := d.Decode(dest); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return errors.New("expected exactly one JSON value")
	}
	return nil
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

func run(args []string, in io.Reader, out io.Writer) error {
	words, opts, err := parse(args)
	if err != nil {
		return err
	}
	if len(words) == 0 || words[0] == "help" {
		_, err = io.WriteString(out, help)
		return err
	}
	command := words[0]
	if command == "version" {
		return encode(out, map[string]any{"version": version, "schema_version": core.SchemaVersion, "store_format": core.CanonicalFormat, "store_format_version": core.CanonicalFormatVersion})
	}
	storePath := opts.get("store")
	if storePath == "" && strings.Contains(" init show export backup restore apply project stage task actor grant policy ids import ", " "+command+" ") {
		return fmt.Errorf("%s requires an explicit --store naming a dedicated datastore repository", command)
	}
	if command == "restore" {
		file := opts.get("file")
		if file == "" {
			return errors.New("restore requires --file (use - for stdin)")
		}
		if file != "-" {
			f, e := os.Open(file)
			if e != nil {
				return e
			}
			defer f.Close()
			in = f
		}
		if err = core.Restore(storePath, in); err != nil {
			return err
		}
		return encode(out, map[string]any{"restored": storePath})
	}
	if command == "board" {
		return board(opts, out)
	}
	if command == "log" {
		if len(words) != 1 {
			return errors.New("log uses --task selectors, not positional arguments")
		}
		return logCommand(opts, out)
	}
	if command == "doctor" || command == "report" {
		if len(words) != 1 {
			return errors.New("diagnostic commands do not accept positional arguments")
		}
		if command == "doctor" {
			return doctorCommand(opts, out)
		}
		return reportCommand(opts, out)
	}
	if command == "convert" || command == "import" {
		return convertCommand(command, opts, in, out, storePath)
	}
	if command == "monitor" {
		return monitorCommand(words[1:], opts, in, out, storePath)
	}
	if command == "worker" {
		return workerCommand(words[1:], opts, in, out)
	}
	known := map[string]bool{"init": true, "show": true, "export": true, "backup": true, "apply": true, "project": true, "stage": true, "task": true, "actor": true, "grant": true, "policy": true, "ids": true}
	if !known[command] {
		return fmt.Errorf("unknown command %q; see aplec help", command)
	}
	if command == "init" && opts.get("supervisor") == "" {
		return errors.New("init requires --supervisor identifying the human owner")
	}
	if command == "show" {
		if len(opts["store"]) > 1 {
			return errors.New("show accepts only one --store; select the task's source store")
		}
		format := opts.get("format")
		if format != "" && format != "text" && format != "json" {
			return errors.New("show format must be text or json")
		}
		if format == "text" && len(words) != 2 {
			return errors.New("show --format text requires exactly one TASK")
		}
	}
	if command == "backup" {
		target := opts.get("output")
		if target == "" {
			return errors.New("--output is required")
		}
		if err = core.Backup(storePath, target); err != nil {
			return err
		}
		return encode(out, map[string]string{"backup": target})
	}
	if command != "init" {
		snapshot, readErr := core.ReadSnapshot(storePath)
		if readErr != nil {
			return fmt.Errorf("open store: %w (use aplec init first)", readErr)
		}
		if command == "show" || command == "export" {
			if command == "show" && len(words) > 1 {
				t, ok := snapshot.Tasks[words[1]]
				if !ok {
					return fmt.Errorf("unknown task %s", words[1])
				}
				if opts.get("format") == "text" {
					return console.RenderTask(out, storePath, snapshot, t)
				}
				return encode(out, t)
			}
			if command == "show" {
				data, e := json.Marshal(snapshot)
				if e != nil {
					return e
				}
				var fields map[string]any
				if e = json.Unmarshal(data, &fields); e != nil {
					return e
				}
				fields["authority_commit"] = snapshot.AuthorityCommit
				return encode(out, fields)
			}
			return encode(out, snapshot)
		}
	}
	store, err := core.Open(storePath)
	if err != nil {
		return err
	}
	defer store.Close()
	r := core.Request{OperationID: opts.get("operation-id"), ActorID: opts.get("actor"), Reason: opts.get("reason"), ProjectID: opts.get("project"), StageID: opts.get("stage"), Role: opts.get("role"), SessionID: opts.get("session"), RetryAt: opts.get("retry-at"), Outcome: opts.get("outcome")}
	r.ExpectedCommit = opts.get("expected-commit")
	if v := opts.get("expected-revision"); v != "" {
		n, e := strconv.ParseInt(v, 10, 64)
		if e != nil {
			return e
		}
		r.ExpectedRevision = &n
	}
	if text := opts.get("evidence"); text != "" {
		r.Evidence = []core.Evidence{{Summary: text}}
	}
	switch command {
	case "init":
		id := opts.get("supervisor")
		if id == "" {
			return errors.New("init requires --supervisor identifying the human owner")
		}
		s, e := store.Snapshot()
		if e != nil {
			return e
		}
		if len(s.Actors) != 0 {
			return errors.New("store already initialized")
		}
		r.Action = "actor.register"
		r.ActorID = id
		r.Actor = &core.Actor{ID: id, Kind: "human", Name: id}
	case "apply":
		if err = readJSON(opts.get("file"), in, &r); err != nil {
			return err
		}
	case "project", "stage", "task", "actor":
		if len(words) < 2 {
			return fmt.Errorf("%s requires an operation", command)
		}
		op := words[1]
		if command == "actor" && op == "add" {
			op = "register"
		}
		r.Action = command + "." + op
		if command == "stage" && len(words) > 2 {
			r.StageID = words[2]
		}
		if command == "project" && len(words) > 2 {
			r.ProjectID = words[2]
		}
		if command == "task" && len(words) > 2 {
			r.TaskID = words[2]
		}
		if r.TaskID == "" {
			r.TaskID = opts.get("id")
		}
		if op == "create" || op == "update" || op == "register" {
			switch command {
			case "project":
				r.Project = &core.Project{}
				err = readJSON(opts.get("file"), in, r.Project)
			case "stage":
				r.Stage = &core.Stage{}
				err = readJSON(opts.get("file"), in, r.Stage)
			case "task":
				r.Task = &core.Task{}
				err = readJSON(opts.get("file"), in, r.Task)
			case "actor":
				r.Actor = &core.Actor{}
				err = readJSON(opts.get("file"), in, r.Actor)
			}
			if err != nil {
				return err
			}
		}
	case "ids":
		if len(words) != 2 || words[1] != "migrate" {
			return errors.New("ids requires migrate")
		}
		r.Action = "ids.migrate"
		r.IDMigration = &core.IDMigrationPlan{}
		if err = readJSON(opts.get("file"), in, r.IDMigration); err != nil {
			return err
		}
	case "grant":
		r.Action = "grant.create"
		r.Grant = &core.Grant{}
		if err = readJSON(opts.get("file"), in, r.Grant); err != nil {
			return err
		}
	case "policy":
		if len(words) != 2 || words[1] != "set" {
			return errors.New("policy requires the set operation")
		}
		r.Action = "policy.set"
		r.Policy = &core.Policy{}
		if err = readJSON(opts.get("file"), in, r.Policy); err != nil {
			return err
		}
		r.AgentCLIs = opts["agent-cli"]
	}
	if r.OperationID == "" {
		r.OperationID = newID()
	}
	result, err := store.Apply(r)
	if err != nil {
		return err
	}
	return encode(out, result)
}

const help = `Aplec bootstrap — task authoring and execution

  aplec init --store aplec-db --supervisor HUMAN
  aplec actor add --store aplec-db --actor HUMAN --file actor.json
  aplec project create --store aplec-db --actor ACTOR --file project.json
  aplec stage create --store aplec-db --actor ACTOR --file stage.json
  aplec task create --store aplec-db --actor ACTOR --file task.json
  aplec task ready|claim|pause|resume|submit|verify|complete|cancel|reopen|note ID ...
  aplec show [TASK] --store aplec-db
  aplec show TASK --format text --store aplec-db
  aplec board --store first-aplec-db --store second-aplec-db [--format json|text] [--project ID] [--state STATE] [--watch | --tui] [--interval 1s] [--settings board.json]
  aplec log --store aplec-db [--project ID] [--task ID] [--role ROLE] [--session ID] [--tail 10] [--follow] [--verbose] [--format text|json]
  aplec doctor|report --store aplec-db [--config monitor.json] [--format text|json]
  aplec apply --store aplec-db --file request.json
  aplec grant --store aplec-db --actor HUMAN --file grant.json
  aplec policy set --store aplec-db --actor HUMAN --file policy.yaml --expected-revision N --expected-commit COMMIT
  aplec ids migrate --store aplec-db --actor SUPERVISOR --expected-revision N --expected-commit COMMIT --reason TEXT --file plan.yaml
  aplec export --store aplec-db
  aplec backup --store aplec-db --output backup.json
  aplec restore --store absent-aplec-db --file backup.json
  aplec convert --kind taskctl|itur|cvai|braid --source SNAPSHOT_ROOT
  aplec import --kind KIND --source SNAPSHOT_ROOT --store aplec-db --actor HUMAN --expected-revision N --expected-commit COMMIT
  aplec monitor --config monitor.json [--once]
  aplec monitor recover --config monitor.json --session ID --actor SUPERVISOR --reason TEXT
  aplec worker --config worker.json --context claimed-task.context.json

Native projects use four uppercase letters. Native task IDs are PROJECT-XXXX (uppercase hex);
omit task.id to allocate atomically. Six-digit hexadecimal suffixes support namespace growth.
ID migration retires explicitly selected continuations and preserves immutable historical evidence.
Mutations return JSON receipts. --file - reads YAML or compatible JSON from stdin.
Board --project and --state are repeatable (OR within each, AND across filters).
States match persisted states and displayed statuses; show defaults to JSON.
Use --operation-id to retry a mutation safely; replacements require --expected-revision and --expected-commit from the same observation.
--store always names an explicit dedicated Git repository; there is no implicit store in a product directory.
Human input files may use YAML or compatible JSON; task/project authority uses YAML+AsciiDoc front matter.
Claim: --actor ID --role implementer|verifier --session SESSION.
Pause/cancel/reopen: --reason TEXT. Submit/verify: --evidence TEXT; verify: --outcome passed|failed.
Actor identity is local attribution, not remote authentication. Keep the datastore access-controlled.
`
