// Package queuecli implements the command for inspecting and ordering the task queue.
package queuecli

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/storepaths"
)

const help = `Usage:
  aplec queue list --store PATH [--format text|json]
  aplec queue add SELECTOR --store PATH
  aplec queue add --stdin --store PATH
  aplec queue remove SELECTOR --store PATH
  aplec queue move TASK --store PATH (--first|--last|--before TASK|--after TASK)

Admission requires planned unfinished work. Stdin accepts one exact ID per line;
empty input fails. Selections are validated completely before atomic publication.
Use --operation-id for an exact retry with original revision/commit guards.
`

type options struct {
	operation                                       string
	first, last                                     bool
	stdin                                           bool
	stores                                          []string
	task, store, before, after, format, operationID string
	expectedRevision, expectedCommit                string
	dependents, help                                bool
}

func parse(args []string) (options, error) {
	var opts options
	if len(args) > 0 {
		switch args[0] {
		case "list":
			opts.operation = "list"
			args = args[1:]
		case "add", "move", "remove":
			opts.operation = args[0]
			args = args[1:]
		}
	}
	values := map[string]*string{
		"before": &opts.before, "after": &opts.after,
		"format": &opts.format, "operation-id": &opts.operationID,
		"expected-revision": &opts.expectedRevision, "expected-commit": &opts.expectedCommit,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" || arg == "-h" {
			return options{help: true}, nil
		}
		if !strings.HasPrefix(arg, "--") {
			if opts.task == "" && opts.operation == "" {
				switch arg {
				case "add", "move", "remove":
					opts.operation = arg
					continue
				case "list":
					opts.operation = "list"
					continue
				}
			}
			if opts.task != "" || strings.HasPrefix(arg, "-") || strings.TrimSpace(arg) == "" {
				return opts, fmt.Errorf("expected one task, found %q", arg)
			}
			opts.task = arg
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		if name == "stdin" {
			if hasValue || opts.stdin {
				return opts, fmt.Errorf("--stdin takes no value and may occur once")
			}
			opts.stdin = true
			continue
		}
		if name == "first" || name == "last" {
			if hasValue {
				return opts, fmt.Errorf("--%s takes no value", name)
			}
			if name == "first" {
				opts.first = true
			} else {
				opts.last = true
			}
			continue
		}
		if name == "dependents" {
			return opts, fmt.Errorf("unknown option --dependents")
		}
		dest, ok := values[name]
		if !ok && name != "store" {
			return opts, fmt.Errorf("unknown option --%s", name)
		}
		if ok && *dest != "" {
			return opts, fmt.Errorf("--%s must be supplied once", name)
		}
		if !hasValue {
			i++
			if i >= len(args) || strings.HasPrefix(args[i], "-") {
				return opts, fmt.Errorf("--%s requires a value", name)
			}
			value = args[i]
		}
		if strings.TrimSpace(value) == "" {
			return opts, fmt.Errorf("--%s requires a value", name)
		}
		if name == "store" {
			opts.stores = append(opts.stores, value)
		} else {
			*dest = value
		}
	}
	if opts.operation == "" || opts.operation == "list" && opts.task != "" {
		return opts, fmt.Errorf("use queue list, add, remove or move")
	}
	if opts.format != "" && opts.format != "json" && opts.format != "text" {
		return opts, fmt.Errorf("queue format must be text or json")
	}
	if opts.before != "" && opts.after != "" {
		return opts, fmt.Errorf("choose either --before or --after")
	}
	if (opts.expectedRevision == "") != (opts.expectedCommit == "") {
		return opts, fmt.Errorf("expected-revision and expected-commit must be supplied together")
	}
	if opts.task == "" {
		if opts.operation != "list" && !opts.stdin {
			return opts, fmt.Errorf("queue %s requires TASK-ID", opts.operation)
		}
		if !opts.stdin && (opts.before != "" || opts.after != "" || opts.first || opts.last || opts.dependents || opts.operationID != "" || opts.expectedRevision != "") {
			return opts, fmt.Errorf("queue placement options require a task")
		}
	}
	if opts.operation == "remove" && (opts.first || opts.last || opts.before != "" || opts.after != "" || opts.dependents) {
		return opts, fmt.Errorf("queue remove does not accept placement options")
	}
	return opts, nil
}

type row struct {
	Position      int    `json:"position"`
	TaskID        string `json:"task_id"`
	TaskReference string `json:"task_reference"`
	State         string `json:"state"`
	Title         string `json:"title"`
}

type queueView struct {
	StorePath       string `json:"store_path"`
	ProductID       string `json:"product_id,omitempty"`
	StoreID         string `json:"store_id"`
	Revision        int64  `json:"revision"`
	AuthorityCommit string `json:"authority_commit"`
	Focus           bool   `json:"focus"`
	Tasks           []row  `json:"tasks"`
}

// Run displays the queue or applies one placement in a dedicated datastore.
func Run(args []string, out io.Writer) error { return RunInput(args, strings.NewReader(""), out) }

// RunInput handles explicit selection and newline-delimited exact task IDs.
func RunInput(args []string, in io.Reader, out io.Writer) error {
	opts, err := parse(args)
	if err != nil {
		return err
	}
	if opts.help {
		_, err = io.WriteString(out, help)
		return err
	}
	if opts.stdin || opts.operation == "add" || opts.operation == "remove" {
		return selectPlacement(opts, in, out)
	}
	if opts.task == "" {
		return show(opts, out)
	}
	opts.store, err = storepaths.One(opts.stores)
	if err != nil {
		return err
	}
	return place(opts, out)
}

func show(opts options, out io.Writer) error {
	paths, err := storepaths.Resolve(opts.stores)
	if err != nil {
		return err
	}
	views := make([]queueView, 0, len(paths))
	for _, path := range paths {
		view, err := readQueue(path)
		if err != nil {
			return err
		}
		views = append(views, view)
	}
	if opts.format == "json" {
		if len(views) == 1 {
			return encode(out, views[0])
		}
		return encode(out, struct {
			Queues []queueView `json:"queues"`
		}{views})
	}
	for i, view := range views {
		if len(views) > 1 {
			if i > 0 {
				fmt.Fprintln(out)
			}
			fmt.Fprintf(out, "%s — %s\n", terminalText(view.ProductID), terminalText(view.StorePath))
		}
		if err := writeQueue(out, view); err != nil {
			return err
		}
	}
	return nil
}

func readQueue(path string) (queueView, error) {
	snapshot, err := core.ReadSnapshot(path)
	if err != nil {
		return queueView{}, err
	}
	ids := core.QueueTaskIDs(snapshot)
	view := queueView{
		StorePath: path, ProductID: snapshot.ProductID,
		StoreID: snapshot.StoreID, Revision: snapshot.Revision, AuthorityCommit: snapshot.AuthorityCommit,
		Focus: snapshot.QueueFocus != nil || snapshot.Queue != nil && snapshot.Queue.Focus,
		Tasks: make([]row, 0, len(ids)),
	}
	for i, id := range ids {
		task := snapshot.Tasks[id]
		state := task.State
		{
			state = core.CalculateExecutionStatus(snapshot, task, task.ExecutionState != "stalled")
		}
		view.Tasks = append(view.Tasks, row{
			Position: i + 1, TaskID: id, TaskReference: snapshot.TaskReference(task),
			State: state, Title: task.Title,
		})
	}
	return view, nil
}

func writeQueue(out io.Writer, view queueView) error {
	if view.Focus {
		if _, err := fmt.Fprintln(out, "Automatic refill is off."); err != nil {
			return err
		}
	}
	if len(view.Tasks) == 0 {
		_, err := fmt.Fprintln(out, "Queue is empty.")
		return err
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "POSITION\tTASK\tSTATE\tTITLE")
	for _, task := range view.Tasks {
		fmt.Fprintf(table, "%d\t%s\t%s\t%s\n", task.Position, terminalText(task.TaskReference), task.State, terminalText(task.Title))
	}
	return table.Flush()
}

func place(opts options, out io.Writer) error {
	req := core.Request{
		Action: "queue.place", TaskID: opts.task, Before: opts.before, After: opts.after,
		Dependents: opts.dependents, OperationID: opts.operationID, ExpectedCommit: opts.expectedCommit,
	}
	if opts.operation != "" {
		req.Action = "queue." + opts.operation
	}
	req.First, req.Last = opts.first, opts.last
	if opts.expectedRevision != "" {
		revision, err := strconv.ParseInt(opts.expectedRevision, 10, 64)
		if err != nil || revision < 0 {
			return fmt.Errorf("expected revision must be a nonnegative integer")
		}
		req.ExpectedRevision = &revision
	}
	if req.OperationID == "" {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return err
		}
		req.OperationID = hex.EncodeToString(id[:])
	}
	// Refuse a missing datastore before calling Open, which can initialize it.
	// Apply observes and publishes placement against one authority revision.
	// Preserving the relative request lets an exact retry recover its receipt.
	snapshot, err := core.ReadSnapshot(opts.store)
	if err != nil {
		return err
	}
	for _, id := range []string{opts.task, opts.before, opts.after} {
		if id == "" {
			continue
		}
		if _, ok := snapshot.Tasks[id]; !ok || strings.ContainsAny(id, "*?[]{}") {
			return fmt.Errorf("queue move requires exact task IDs, got %q", id)
		}
	}
	store, err := core.Open(opts.store)
	if err != nil {
		return err
	}
	defer store.Close()
	result, err := store.Apply(req)
	if err != nil {
		return err
	}
	if opts.format != "text" {
		return encode(out, result)
	}
	return writePlacement(out, result)
}

func writePlacement(out io.Writer, result core.Result) error {
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(table, "Queue revision %d (operation %s)\n", result.Revision, terminalText(result.OperationID))
	if result.PushPending {
		fmt.Fprintln(table, "Publication pending.")
	}
	for _, warning := range result.Warnings {
		fmt.Fprintln(table, terminalText(warning))
	}
	if result.Queue != nil {
		for i, id := range result.Queue.Tasks {
			fmt.Fprintf(table, "%d\t%s\n", i+1, terminalText(id))
		}
	}
	return table.Flush()
}

func encode(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func terminalText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

func selectPlacement(opts options, in io.Reader, out io.Writer) error {
	if opts.stdin && (opts.operation != "add" || opts.task != "") {
		return fmt.Errorf("--stdin requires queue add without a selector")
	}
	if opts.before != "" || opts.after != "" || opts.first || opts.last || opts.dependents {
		return fmt.Errorf("use queue move for placement")
	}
	path, err := storepaths.One(opts.stores)
	if err != nil {
		return err
	}
	s, err := core.ReadSnapshot(path)
	if err != nil {
		return err
	}
	r := core.Request{Action: "queue." + opts.operation, OperationID: opts.operationID, ExpectedCommit: opts.expectedCommit}
	if opts.stdin {
		r.TaskIDs = []string{}
		raw, readErr := io.ReadAll(io.LimitReader(in, 8*1024*1024+1))
		if readErr != nil {
			return readErr
		}
		if len(raw) > 8*1024*1024 {
			return fmt.Errorf("stdin exceeds 8 MiB")
		}
		scanner := bufio.NewScanner(strings.NewReader(string(raw)))
		for scanner.Scan() {
			id := scanner.Text()
			if id == "" {
				continue
			}
			if strings.TrimSpace(id) != id || strings.ContainsAny(id, "*?[]{} \t\r") {
				return fmt.Errorf("stdin requires one exact task ID per line, got %q", id)
			}
			if _, ok := s.Tasks[id]; !ok {
				return fmt.Errorf("unknown task %q", id)
			}
			r.TaskIDs = append(r.TaskIDs, id)
		}
		if err = scanner.Err(); err != nil {
			return err
		}
		if len(r.TaskIDs) == 0 {
			return fmt.Errorf("stdin contained no task IDs")
		}
	} else {
		if _, err = core.SelectTasks(s, opts.task); err != nil {
			return err
		}
		r.TaskSelector = opts.task
	}
	if opts.expectedRevision != "" {
		revision, e := strconv.ParseInt(opts.expectedRevision, 10, 64)
		if e != nil {
			return e
		}
		r.ExpectedRevision = &revision
	}
	if r.OperationID == "" {
		var id [16]byte
		if _, err = rand.Read(id[:]); err != nil {
			return err
		}
		r.OperationID = hex.EncodeToString(id[:])
	}
	store, err := core.Open(path)
	if err != nil {
		return err
	}
	defer store.Close()
	result, err := store.Apply(r)
	if err != nil {
		return err
	}
	if opts.format == "text" {
		return writePlacement(out, result)
	}
	return encode(out, result)
}
