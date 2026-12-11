# Agent instructions for aplec

Aplec coordinates specification-driven work: this checkout implements its Go CLI (`cmd/aplec`), domain operations and execution coordinator. Authoritative specifications live only in `../aplec-db/specs/`; the CLI binding is `../aplec-db/specs/cli/cli.adoc`.

## Product specification

- Use underscores between words in documentation filenames, for example `task_state_model.adoc`. Reserve dashes for separating distinct concepts.
- Keep each system use case in `../aplec-db/specs/use_cases/AUC-NNN-title_words.adoc`, with its variants in the same file. Maintain its index and combined view; preserve stable IDs and update direct references when filenames change.
- Start with `../aplec-db/specs/README.adoc`, `../aplec-db/specs/architecture.adoc` and `../aplec-db/specs/specifications.adoc`. Operator conversations amend database-owned specifications; tasks derive from Git changes and outstanding conformance gaps rather than duplicating product intent.
- Keep affected contracts, CLI bindings and acceptance variants consistent. Tasks reference or change product specifications; task completion does not retire them.
- Update `../notes/cli/spec_coverage.adoc` when adding checks or qualification evidence. Existing test source, component passes and executable/platform qualification remain distinct.
- Keep development history, experiments and qualification records in `../notes/`; operating guides relevant to the CLI remain under `docs/`. Specify one first-release contract rather than treating development iterations as released behaviour.

## Implementation workspaces

Use a dedicated Git worktree and branch for each task or independent change before editing source, including direct fixes and Aplec's own development. Create new worktrees in the store's worktree directory: `.worktrees` in the directory that contains the Aplec store by default, or the absolute or store-relative directory the store specifies. Leave existing worktrees where they are. Reserve the main checkout for integration when needed: bring completed worktree changes onto main and check the integrated result. An explicit owner instruction or trusted execution configuration may override this default for an exact checkout and scope; the current directory alone is not an override. Preserve concurrent staged and unstaged work. Follow the [execution workspace policy](../aplec-db/specs/provider_execution.adoc#implementation-workspaces) and the [maintained tracking skill](integrations/skills/aplec-tracking/SKILL.md#isolate-implementation-work) for dispatch, retained context and database boundaries.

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

Before writing or reviewing code, read the coding guide in the Aplec store (`docs/guides/coding.adoc`), its Go guide (`docs/guides/coding/go.adoc`) and this repository's [CLI coding notes](docs/guides/coding.adoc), which record the CLI's hot paths, costs and locks. In short:

- Write code a reviewer can trace from entry point to effects. Avoid layers that only forward or fill in defaults.
- On hot paths, do each piece of work once and load only what the operation needs. Count Git process launches, and measure wall-clock time per phase before and after changing cost.
- Hold locks only across the work they protect. Bound every wait and report it.
- Give errors the context needed to act on them, and document locks, side effects and deliberate costs next to the code.
- Format with `gofmt` and keep `go vet` and `staticcheck` clean.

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
