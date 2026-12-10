# Agent instructions for aplec

Aplec coordinates specification-driven work: this checkout implements its Go CLI (`cmd/aplec`), domain operations and execution coordinator. Authoritative specifications live only in `../aplec-db/specs/`; the CLI binding is `../aplec-db/specs/cli/cli.adoc`.

## Product specification

- Use underscores between words in documentation filenames, for example `task_state_model.adoc`. Reserve dashes for separating distinct concepts.
- Keep each system use case in `../aplec-db/specs/use_cases/AUC-NNN-title_words.adoc`, with its variants in the same file. Maintain its index and combined view; preserve stable IDs and update direct references when filenames change.
- Start with `../aplec-db/specs/README.adoc`, `../aplec-db/specs/architecture.adoc` and `../aplec-db/specs/specifications.adoc`. Operator conversations amend database-owned specifications; tasks derive from Git changes and outstanding conformance gaps rather than duplicating product intent.
- Keep affected contracts, CLI bindings and acceptance variants consistent. Tasks reference or change product specifications; task completion does not retire them.
- Update `../notes/cli/spec_coverage.adoc` when adding checks or qualification evidence. Existing test source, component passes and executable/platform qualification remain distinct.
- Keep development history, experiments and qualification records in `../notes/`; operating guides relevant to the CLI remain under `docs/`. Specify one first-release contract rather than treating development iterations as released behaviour.

## Coordination

Aplec's own development may be coordinated through Aplec in the dedicated datastore repository `../aplec-db`. When the owner requests product implementation through Aplec, use the actual managed workflow: inspect the selected database and relevant tasks, reconcile specifications, review and explicitly schedule the authorised work, then retain execution and evidence through supported operations. Do not treat this direct redesign as requiring managed implementation tasks.

```shell
aplec task list --store ../aplec-db
aplec task TASK inspect --store ../aplec-db
```

- Change the store only through `aplec` operations. Each one commits to `../aplec-db`. Never hand-edit managed records.
- Product commits and PR descriptions describe the product change in terms that stand on their own. Task records point to product work; product history does not mention task IDs.


## Lab resource

Before admitting helper work to `aplec-worker0` (formerly `aplec-lab1`) or requesting an exclusive load-test
or qualification lease, use [aplec-worker-resource](.agents/skills/aplec-worker-resource/SKILL.md).
Shared work is limited by measured capacity; exclusive use closes admission and
drains existing work before access is granted. The rename is coordinated in
thread `01a24b32-11b4-77e3-98de-ab8252d64222`; fleet scheduling is separate work.

## Code quality

Write Aplec code that an experienced developer can show in a review and a newcomer can learn from. A reader should be able to trace a real operation from its entry point to its effects, understand the decisions along the way, and apply the relevant techniques in another application.

- Follow established guidance for the language and its version. Use familiar patterns when they fit the problem. For Go, use Effective Go and Go Code Review Comments as references, format with `gofmt`, give packages a clear purpose, and keep ordinary control flow easy to follow.
- Organize code around responsibilities. Choose names that communicate intent, keep related behavior together, and introduce abstractions when they clarify a concrete use in Aplec.
- Document the behavior callers rely on. Use Go doc comments for exported APIs. Use implementation comments to explain decisions, invariants, or platform constraints that a reader could not infer from the code.
- Make failure behavior as readable as the successful path. Give errors enough context to act on, make resource ownership clear, and use focused tests to demonstrate important behavior and failure cases.
- Keep hot paths focused on work each invocation actually needs. Hoist repeated setup out of loops and defer optional work until needed. Use profiling or benchmarks when the cost or benefit is unclear.
- Keep the main thread or event loop responsive wherever it handles input, scheduling, or cancellation. Move blocking I/O and long-running computation off that path, bound concurrent work, and make completion, errors, and shutdown explicit. A one-shot CLI command can run synchronously when its caller needs the result and nothing else needs servicing.

## Build and test

Use Go 1.27.1 or later, with Git on PATH.

Keep compiled executables under the ignored `.local/bin/` directory, using stable names.

```shell
go test -count=1 -timeout 30m ./...
go vet ./...
go build -o .local/bin/aplec ./cmd/aplec
```

On Windows, `scripts/dev.ps1 [test|vet|build|fmt|all]` uses the ignored local toolchain under `.local/go` when it is present.

Machine-local evidence, toolchains, logs and scratch output belong under the ignored `.local/`. Never commit raw copies of other projects' datastores; the committed test corpus under `testdata/` is anonymized or synthetic.
