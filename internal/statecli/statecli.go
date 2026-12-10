// Package statecli translates internal task transition requests. It translates explicit
// user requests into core operations; it does not implement a second state machine.
package statecli

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/storepaths"
)

const help = `Internal task transition adapter: TASK [OPERATION] [--store PATH] [options]

Public binding: aplec task TASK state planning|planned|done|cancelled
Ready, blocked, ongoing and stalled are calculated, never assigned.
Queue admission is explicit.

Without an operation, inspect the task and its observation tokens.
States: ready, ongoing, waiting, done, cancelled, planning.
Operations: claim, resume, wait, answer, resolve, park, unpark, submit, verify,
            complete, cancel, reopen, note, step, review, environment, pr, merge,
            verification.skip, reverify, rework, release, normalize, resources, steps, output, withdraw,
            decide, decide.close, perform, action.check, action.waive.

Decision: --outcome NAME; decide evaluates, decide.close finalizes and cancels ruled-out branches.
Manual check: action.check --check-name NAME --outcome passed|failed; action.waive records a waiver.

Wait: --file gate.json or --kind question|resource|parked --value TEXT
      Instructions and checks belong in the task steps.
Resolve: --gate-id ID --reason ANSWER [--resume-state planning|ready]
Rework: --gate-id ID --reason TEXT --evidence TEXT (Supervisor; observed tokens required)
Execution: --role implementer|verifier --session ID --step NUMBER
Evidence: --evidence TEXT --outcome passed|failed
Resources: --file role-resources.json --reason TEXT (Supervisor; observed tokens required)
Steps: --file plan.json (claimant or Supervisor; observed tokens required)
Output: --file output.json --reason TEXT --evidence TEXT (Supervisor; observed tokens required)
Worker outcomes: --expected-claim ID from the exact dispatched attempt
Guarded writes: --expected-revision N --expected-commit COMMIT --operation-id ID
Note metadata: --file metadata.json with status, notes, branch, worktree,
               location, or criterion {index, checked}; original tokens required.

Without --store, use saved daemon configurations,
then the current folder, then ./aplec-db. Exactly one store must resolve. Optional revision and
commit preconditions must be supplied together from the same observation.
Answers and releases must identify the gate they resolve. Exact operation retries
reuse the same operation ID, arguments, and observation tokens.
`

type options map[string]string

func parse(args []string) ([]string, options, error) {
	opts := options{}
	var words []string
	allowed := " store file kind value gate-id resume-state role session step reason evidence outcome operation-id expected-revision expected-commit expected-claim format check-name "
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" || arg == "-h" {
			return []string{"help"}, opts, nil
		}
		if !strings.HasPrefix(arg, "--") {
			words = append(words, arg)
			continue
		}
		key, value, has := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		if !strings.Contains(allowed, " "+key+" ") {
			return nil, nil, fmt.Errorf("unknown option --%s", key)
		}
		if _, exists := opts[key]; exists {
			return nil, nil, fmt.Errorf("--%s must be supplied once", key)
		}
		if !has {
			i++
			if i >= len(args) || strings.HasPrefix(args[i], "--") {
				return nil, nil, fmt.Errorf("--%s requires a value", key)
			}
			value = args[i]
		}
		opts[key] = value
	}
	if opts["format"] != "" && opts["format"] != "json" {
		return nil, nil, fmt.Errorf("state output supports --format json")
	}
	if opts["file"] != "" && (opts["kind"] != "" || opts["value"] != "") {
		return nil, nil, fmt.Errorf("choose --file or inline gate fields")
	}
	return words, opts, nil
}

func encode(out io.Writer, value any) error {
	e := json.NewEncoder(out)
	e.SetIndent("", "  ")
	return e.Encode(value)
}

func readGate(path string, in io.Reader) (*core.WaitGate, error) {
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		in = f
	}
	raw, err := io.ReadAll(io.LimitReader(in, 1024*1024+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > 1024*1024 {
		return nil, fmt.Errorf("wait gate exceeds 1 MiB")
	}
	var gate core.WaitGate
	if err := configfile.Decode(raw, &gate, true); err != nil {
		return nil, err
	}
	return &gate, nil
}

// Run inspects or changes one task in an explicitly selected datastore.
func Run(args []string, in io.Reader, out io.Writer) error {
	words, opts, err := parse(args)
	if err != nil {
		return err
	}
	if len(words) == 0 || words[0] == "help" {
		_, err = io.WriteString(out, help)
		return err
	}
	if len(words) > 2 {
		return fmt.Errorf("use TASK followed by one operation")
	}
	var explicit []string
	if path, exists := opts["store"]; exists {
		explicit = []string{path}
	}
	opts["store"], err = storepaths.One(explicit)
	if err != nil {
		return err
	}
	snapshot, err := core.ReadSnapshot(opts["store"])
	if err != nil {
		return err
	}
	id := snapshot.ResolveTaskID(words[0])
	task, ok := snapshot.Tasks[id]
	if !ok {
		return fmt.Errorf("unknown task %q", words[0])
	}
	if len(words) == 1 || words[1] == "show" {
		return encode(out, map[string]any{"task": task, "store_id": snapshot.StoreID, "revision": snapshot.Revision, "authority_commit": snapshot.AuthorityCommit})
	}
	op := words[1]
	{
		switch op {
		case "ready", "blocked", "ongoing", "stalled", "waiting":
			return fmt.Errorf("%s is calculated from queue membership, blockers and attempts; use planning, planned, done or cancelled", op)
		}
	}
	switch op {
	case "waiting":
		op = "wait"
	case "done":
		op = "complete"
	case "cancelled":
		op = "cancel"
	case "planning":
		if task.WaitGate != nil && task.WaitGate.Kind == "parked" {
			op, opts["resume-state"] = "unpark", "planning"
		} else {
			op = "defer"
		}
	case "ongoing":
		op = "claim"
	}
	valid := " planned ready claim resume wait answer resolve park unpark submit verify reverify rework complete cancel reopen note step release normalize review environment pr merge verification.skip resources steps output withdraw defer decide decide.close perform action.check action.waive "
	if !strings.Contains(valid, " "+op+" ") {
		return fmt.Errorf("unknown state operation %q", words[1])
	}
	var expectedRevision *int64
	commit := opts["expected-commit"]
	if (opts["expected-revision"] == "") != (commit == "") {
		return fmt.Errorf("expected-revision and expected-commit must be supplied together")
	}
	if opts["expected-revision"] != "" {
		revision, e := strconv.ParseInt(opts["expected-revision"], 10, 64)
		if e != nil {
			return fmt.Errorf("invalid expected revision: %w", e)
		}
		expectedRevision = &revision
	}
	operation := opts["operation-id"]
	if operation == "" {
		var id [16]byte
		if _, err = rand.Read(id[:]); err != nil {
			return err
		}
		operation = hex.EncodeToString(id[:])
	}
	req := core.Request{OperationID: operation, Action: "task." + op, TaskID: id, ExpectedRevision: expectedRevision, ExpectedCommit: commit, GateID: opts["gate-id"], ResumeState: opts["resume-state"], Reason: opts["reason"], Role: opts["role"], SessionID: opts["session"], Outcome: opts["outcome"]}
	req.ExpectedClaim = opts["expected-claim"]
	req.CheckName = opts["check-name"]
	if opts["evidence"] != "" {
		req.Evidence = []core.Evidence{{Summary: opts["evidence"]}}
	}
	if opts["step"] != "" {
		step, e := strconv.Atoi(opts["step"])
		if e != nil {
			return fmt.Errorf("invalid step: %w", e)
		}
		req.Step = &step
	}
	if op == "note" && opts["file"] != "" {
		var source io.Reader = in
		if opts["file"] != "-" {
			f, e := os.Open(opts["file"])
			if e != nil {
				return e
			}
			defer f.Close()
			source = f
		}
		req.Metadata = &core.TaskMetadata{}
		data, err := io.ReadAll(io.LimitReader(source, (1<<20)+1))
		if err != nil {
			return err
		}
		if len(data) > 1<<20 {
			return fmt.Errorf("metadata file exceeds 1 MiB")
		}
		if err := configfile.Decode(data, req.Metadata, true); err != nil {
			return err
		}
	} else if op == "output" {
		if opts["file"] == "" {
			return fmt.Errorf("output requires --file containing an immutable output reference")
		}
		req.Output, err = readOutput(opts["file"], in)
		if err != nil {
			return err
		}
	} else if op == "steps" {
		if opts["file"] == "" {
			return fmt.Errorf("steps requires --file containing the implementation plan")
		}
		req.StepPlan, err = readStepPlan(opts["file"], in)
		if err != nil {
			return err
		}
	} else if op == "resources" {
		if opts["file"] == "" || opts["kind"] != "" || opts["value"] != "" {
			return fmt.Errorf("resources requires --file containing the complete role resource map")
		}
		var plan core.ResourcePlan
		plan, err = readResourcePlan(opts["file"], in)
		req.RoleResources, req.AdmissionResources = plan.RoleResources, plan.AdmissionResources
		if err != nil {
			return err
		}
	} else if opts["file"] != "" {
		req.WaitGate, err = readGate(opts["file"], in)
		if err != nil {
			return err
		}
	} else if opts["kind"] != "" || opts["value"] != "" {
		req.WaitGate = &core.WaitGate{Kind: opts["kind"], Value: opts["value"]}
	}
	if op == "answer" || op == "resolve" || op == "unpark" || op == "withdraw" || op == "rework" {
		if req.GateID == "" {
			return fmt.Errorf("%s requires --gate-id from the observed wait gate", op)
		}
	}
	store, err := core.Open(opts["store"])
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
