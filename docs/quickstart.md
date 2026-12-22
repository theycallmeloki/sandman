# Quickstart: init, validate, and run your first project locally

The primary first-run path is three commands from an empty directory:

```sh
sandman init python-etl python-etl-demo
cd python-etl-demo
sandman validate sandman.yaml
sandman dev --once
```

`sandman init` scaffolds one of six offline templates, `sandman validate`
checks the generated `sandman.yaml` strictly offline, and `sandman dev --once`
starts an isolated local control plane and worker under `.sandman/dev/`,
bootstraps the sample input, applies the project, runs the primary pipeline
once, and stops both children cleanly. No daemon install is required: `init`
and `validate` need no Docker, and `dev` manages its own loopback-only
environment.

For the full lifecycle reference (templates, dev isolation, contexts, watch
reload, cleanup, and JSON shapes), see
[local-workflows.md](local-workflows.md). For a step-by-step progression from
this local run through inspection, modification, lineage comparison, adding a
worker, and promoting a revision, see
[progression-guide.md](progression-guide.md). For the workspace/environment
declaration, ownership model, and the identity/RBAC/multi-tenancy deferral
boundary see [workspace-model.md](workspace-model.md). For the project file
schema and command semantics see
[project-definition.md](project-definition.md), and for shared JSON
conventions see [json-contracts.md](json-contracts.md).
Dataset promotion (`sandman promote`, a same-repository branch pointer move)
is a separate workflow documented in [promotion.md](promotion.md); deploying
`sandman.yaml` to another control plane is `sandman apply --context <name>`.

## Local-first quickstart

### Prerequisites

- Linux or macOS with the `sandman` binary built or installed (`make build`,
  then put the resulting binary on `PATH`). A system daemon is not required.
- Docker CLI and daemon running for `sandman dev`. Every template declares
  `placement: cpu`, so `dev` runs its primary pipeline on a local worker
  container and checks `docker version` during preflight. If `docker` is not
  on `PATH` or the daemon is unavailable, `dev` exits `1` before starting any
  child with a `prerequisite failed` message naming the required placement
  labels and images. `init` and `validate` work without Docker. Pipelines with
  no `placement` and no GPU request run on the daemon's local runner without
  requiring Docker.
- For a timed or offline run, the template image `python:3.12-slim` must
  already be present on the Docker host. On a normal first run Docker pulls it
  automatically, which requires network access. `dev` lists the project's
  declared images in its `prerequisites:` line (`dev --once`) and labels its worker
  (`labels=cpu` for every template).
- Loopback port `14242` free, or pass `--port 0` (ephemeral) or `--port N`.
  `dev` binds `127.0.0.1` only. The generated `dev` context uses
  `127.0.0.1:14242`.
- A fresh project directory with no prior `.sandman/dev/`. `dev` starts no
  children if preflight fails.
- The generated project's `placement: cpu` pipeline needs a worker with the
  `cpu` label; `dev` starts that worker automatically. Your project must not
  declare required secrets for the dev run (templates declare none).

### Exact commands and expected result

Run these from an empty directory:

```sh
sandman init python-etl python-etl-demo
cd python-etl-demo
sandman validate sandman.yaml
sandman dev --once
```

Each command must exit `0`. `init` creates seven files, maps the sample data,
and prints the next commands:

```text
Initialized python-etl project python-etl-demo in /home/you/python-etl-demo
  created   .gitignore
  created   .sandman/contexts.yaml
  created   .sandman/template.json
  created   .sandman/workspace.yaml
  created   README.md
  created   data/orders.csv
  created   sandman.yaml
Sample data:
  raw@master:orders.csv
Next steps:
  cd /home/you/python-etl-demo
  sandman dev --once
```

`validate` checks the generated project strictly and offline:

```text
ok: sandman.yaml
  project:   python-etl-demo (sandman/v1)
  repos:     1
  inputs:    1
  images:    1
  resources: 0
  secrets:   0
  pipelines: 1
```

`dev --once` starts the isolated local environment, publishes the sample
input, applies the project, runs the `transform` pipeline to success, and
stops both children cleanly. Human output prints six progress phases,
prerequisites, the final summary, the output location, and next steps:

```text
phase 1/6 preflight: checking project and prerequisites
prerequisites: docker=ok (required for placed pipeline labels=cpu); worker=sandman-dev-python-etl-demo labels=cpu; images=python:3.12-slim
phase 2/6 start: launching local control plane at 127.0.0.1:14242 and worker sandman-dev-python-etl-demo labels=cpu
phase 3/6 apply: deploying project python-etl-demo
phase 4/6 bootstrap: publishing sample data
phase 5/6 run: executing primary pipeline transform (timeout 5m0s)
phase 6/6 cleanup: stopping local environment
project: python-etl-demo (/home/you/python-etl-demo)
context: dev (127.0.0.1:14242)
dashboard: http://127.0.0.1:14242/
state: /home/you/python-etl-demo/.sandman/dev/state
logs: daemon=/home/you/python-etl-demo/.sandman/dev/logs/daemon.log worker=/home/you/python-etl-demo/.sandman/dev/logs/worker.log
worker: sandman-dev-python-etl-demo labels=cpu
prerequisites: docker=ok (required for placed pipeline labels=cpu); worker=sandman-dev-python-etl-demo labels=cpu; images=python:3.12-slim
bootstrap: published=1 skipped=0 createdRepos=0
  published raw@master commit <commit>
applied: transaction <transaction> createdRepos=1 createdPipelines=1 updatedPipelines=0
job: <job-id> transform success output=<output-commit>
cleanup: daemonStopped=true workerStopped=true stateRemoved=false
output: transform@master commit <output-commit> files=clean.csv, summary.json
next steps:
  edit data/ and run `sandman dev` to watch for changes (Ctrl-C stops)
  inspect output while `sandman dev` is running:
    sandman ls transform@master --addr 127.0.0.1:14242
    sandman get transform@master:summary.json --addr 127.0.0.1:14242
  run `sandman dev --once --json` for a machine-readable DevSummary
```

Placeholder values and absolute paths vary. Exit `0` means the primary job
succeeded and cleanup succeeded. The default `--once` wait is `5m`
(`--timeout` overrides it). Dev-owned state and logs stay under
`.sandman/dev/` (ignored by the generated `.gitignore`), while the lock and
session files are removed; `--clean` removes the dev-owned paths on clean
exit. The generated transform writes `clean.csv` and `summary.json` into the
pipeline output repo `transform@master`; the `output:` line names that repo,
branch, commit, and the files in the commit. Progress lines go only to
human output: `--json` still emits a single `DevSummary` document on stdout
and no phase lines.

### Verify the quickstart offline

Contributors can verify the generated project, its offline validation, the
bounded `dev --once` path, and the Docker-unavailable boundary without a real
Docker daemon, network access, or host-state changes:

```sh
make test-local-first-smoke
```

The target runs the `internal/cli` quickstart tests with an isolated temporary
`HOME`/project directory and the test suite's local `docker` CLI shim (which
executes the embedded template script with `python3`). It covers `init` ->
`validate` -> `dev --once` for the `python-etl` template, including bootstrap,
apply, job success, cleanup, and no writes to host state, and it also verifies
that with `docker` absent from `PATH`, `init`/`validate` still succeed while a
placed pipeline's `dev --once` exits `1` in preflight with an actionable
`prerequisite failed` error, starts no children, and leaves `.sandman/dev/`
absent. The offline smoke deliberately fails rather than touching a real
Docker daemon (`DOCKER_HOST` points at a nonexistent socket); real container
execution remains covered by the Docker-gated conformance/cli suites, which
skip with an explicit message when no Docker runtime is available. If
`python3` is missing, the Go test skips with a clear diagnostic naming
`python3`, so install it (the same requirement as
`make test-reference-document-intelligence`) to run the smoke.

### Next steps

- **Inspect and edit the project.** The generated layout and managed/seeded
  file rules are in [Generated project](#generated-project). Edit
  `data/orders.csv`, then run `sandman dev` for the interactive watch loop
  and inspect results with `sandman ls transform@master --addr
  127.0.0.1:14242` and `sandman get transform@master:summary.json --addr
  127.0.0.1:14242` while it runs (see [Optional interactive development
  loop](#3-optional-interactive-development-loop)).
- **Get a machine-readable summary.** `sandman dev --once --json` emits one
  `DevSummary` document on stdout (schema version 1) with bootstrap, apply,
  job, and cleanup fields.
- **Try another template.** `sandman init --help` lists the six offline
  templates; each validates and runs with the same three commands.
- **Deploy the same definition.** Add a `prod` context and follow
  [Add a production context and deploy the same
  definition](#4-add-a-production-context-and-deploy-the-same-definition) and
  [Run a distributed control plane and
  worker](#5-run-a-distributed-control-plane-and-worker). Sample data is
  local `dev` input only and must be published explicitly with `sandman put`.
- **Follow the progression.** [progression-guide.md](progression-guide.md)
  walks a validated path from this first local run through output inspection,
  edit/re-run, lineage and job comparison, adding a worker, and promoting and
  rolling back a dataset revision.
- **Read the reference.** [local-workflows.md](local-workflows.md) covers
  flags, JSON shapes, watch reloads, isolation, and cleanup;
  [project-definition.md](project-definition.md) covers the `sandman.yaml`
  schema.

## Detailed local walkthrough

### 1. Scaffold and validate (offline)

```sh
sandman init python-etl python-etl-demo
cd python-etl-demo
sandman validate sandman.yaml
```

`init` is completely offline: it never contacts a daemon, pulls an image,
or touches the network. It writes seven files using staged temporary files and
rename, with the manifest written last.

Example output (paths vary; this is illustrative, not a golden fixture):

```text
Initialized python-etl project python-etl-demo in /home/you/python-etl-demo
  created   .gitignore
  created   .sandman/contexts.yaml
  created   .sandman/template.json
  created   .sandman/workspace.yaml
  created   README.md
  created   data/orders.csv
  created   sandman.yaml
Sample data:
  raw@master:orders.csv
Next steps:
  cd /home/you/python-etl-demo
  sandman dev --once
```

`validate` checks the generated project locally and requires no daemon:

```text
ok: sandman.yaml
  project:   python-etl-demo (sandman/v1)
  repos:     1
  inputs:    1
  images:    1
  resources: 0
  secrets:   0
  pipelines: 1
```

### Generated project

```text
python-etl-demo/
  sandman.yaml                 # project definition (managed)
  README.md                    # template README (managed)
  .gitignore                   # ignores ".sandman/dev/" (managed)
  data/orders.csv              # deterministic sample input (seeded)
  .sandman/
    template.json              # machine manifest: roles, sha256, sample mapping
    contexts.yaml              # seeded dev context; prod example is commented
    workspace.yaml             # seeded dev workspace/environment binding
```

- **Managed** files (`sandman.yaml`, `README.md`, `.gitignore`) are generated
  content. A missing managed file is restored; a modified managed file is a
  conflict unless `--force` is given.
- **Seeded** files (`data/**`, `.sandman/contexts.yaml`, `.sandman/workspace.yaml`) are created only if
  absent and are never overwritten, moved, or deleted by `init`, even with
  `--force`. Modified seeded files are reported as `kept`.
- Unmanaged paths that differ from generated content are conflicts and are
  not overwritten by `--force`. A directory initialized from another template
  is a `template_mismatch` conflict even with `--force`; use a fresh
  directory.
- All conflicts are detected before any write. `init` then writes nothing,
  prints each conflict path and reason, and exits `1`.
- Re-running the same template on an unchanged project is idempotent: files
  stay byte-identical, actions are `unchanged` or `kept`, and it exits `0`.

`--name <project>` sets the project name in `sandman.yaml` and
`.sandman/template.json`. Without it, the name is derived from the target
directory base name (lowercased, invalid characters replaced by `-`, leading
dots and dashes trimmed, falling back to `<template>-demo`). An invalid
explicit name is a `usage_error` (exit `2`).

With `--json`, `init` emits one versioned `InitReport` on stdout with sorted
paths and no timestamps. On conflict it still writes the report to stdout and
emits an `operation_failed` error envelope on stderr with exit `1`. An example
of the report shape (see [local-workflows.md](local-workflows.md#init-report-and-conflicts)
for the full field list):

```json
{
  "schemaVersion": 1,
  "template": "python-etl",
  "templateVersion": 1,
  "project": "python-etl-demo",
  "directory": "/home/you/python-etl-demo",
  "files": [
    { "path": ".gitignore", "action": "created" },
    { "path": ".sandman/contexts.yaml", "action": "created" },
    { "path": ".sandman/template.json", "action": "created" },
    { "path": ".sandman/workspace.yaml", "action": "created" },
    { "path": "README.md", "action": "created" },
    { "path": "data/orders.csv", "action": "created" },
    { "path": "sandman.yaml", "action": "created" }
  ],
  "sampleData": [
    { "repo": "raw", "branch": "master", "path": "orders.csv" }
  ],
  "conflicts": [],
  "nextSteps": ["cd /home/you/python-etl-demo", "sandman dev --once"]
}
```

`--non-interactive` never prompts. Without a template argument, `init` prompts
only when stdin and stdout are both TTYs, `--json` and `--non-interactive`
are absent, and `SANDMAN_NON_INTERACTIVE` is not set; in every other
non-interactive context a missing template is a `usage_error` (exit `2`) that
lists the six template names.

### The six templates

`init` accepts exactly these six names; there are no aliases.

| Template | Input name / glob | Sample file under `data/` | Pipeline and output repo | Output files in `$OUT` |
| --- | --- | --- | --- | --- |
| `python-etl` | `raw_files` / `/*.csv` | `orders.csv` | `transform` | `clean.csv`, `summary.json` |
| `document-ocr` | `documents` / `/*.pgm` | `receipt.pgm` (P2 ASCII PGM) | `ocr` | `ocr.json`, `ocr.txt` |
| `embeddings` | `corpus` / `/*.jsonl` | `corpus.jsonl` | `embed` | `embeddings.jsonl`, `index.json` |
| `model-evaluation` | `dataset` / `/*.csv` | `evaluation.csv` | `evaluate` | `metrics.json`, `report.md` |
| `image-processing` | `images` / `/*.ppm` | `sample.ppm` (P3 ASCII PPM) | `process` | `processed.ppm`, `stats.json` |
| `repository-analysis` | `snapshot` / `/*.json` | `repository.json` | `analyze` | `analysis.json`, `summary.md` |

All six templates share one contract: one pipeline named as the manifest's
`primaryPipeline`, one input repository `raw` on branch `master`, no declared
secrets, no GPU requests, the pinned runtime image `python:3.12-slim`, and
`placement: cpu`. Each transform runs only Python standard-library code
embedded in `sandman.yaml`; it never installs packages, downloads models, or
uses the network. The transforms are deterministic, dependency-free starting
points, not production ML, OCR, or image libraries. See
[local-workflows.md](local-workflows.md#templates) for per-template behavior.

### 2. Run the sample pipeline locally

```sh
sandman dev --once
```

`dev --once` performs preflight, starts an isolated control plane and (because
the template uses `placement: cpu`) a local worker under `.sandman/dev/`,
applies the project, bootstraps the sample data as one `raw@master` commit,
runs the primary pipeline to a terminal state, then stops both children
cleanly. It exits `0` only when the job succeeds and cleanup succeeds. The
default `--once` job wait timeout is `5m` (`--timeout` overrides it).

Example human output from a fresh `python-etl` project (paths and runtime IDs
vary; illustrative):

```text
phase 1/6 preflight: checking project and prerequisites
prerequisites: docker=ok (required for placed pipeline labels=cpu); worker=sandman-dev-python-etl-demo labels=cpu; images=python:3.12-slim
phase 2/6 start: launching local control plane at 127.0.0.1:14242 and worker sandman-dev-python-etl-demo labels=cpu
phase 3/6 apply: deploying project python-etl-demo
phase 4/6 bootstrap: publishing sample data
phase 5/6 run: executing primary pipeline transform (timeout 5m0s)
phase 6/6 cleanup: stopping local environment
project: python-etl-demo (/home/you/python-etl-demo)
context: dev (127.0.0.1:14242)
dashboard: http://127.0.0.1:14242/
state: /home/you/python-etl-demo/.sandman/dev/state
logs: daemon=/home/you/python-etl-demo/.sandman/dev/logs/daemon.log worker=/home/you/python-etl-demo/.sandman/dev/logs/worker.log
worker: sandman-dev-python-etl-demo labels=cpu
prerequisites: docker=ok (required for placed pipeline labels=cpu); worker=sandman-dev-python-etl-demo labels=cpu; images=python:3.12-slim
bootstrap: published=1 skipped=0 createdRepos=0
  published raw@master commit 33116256f8b301e3
applied: transaction sandman-dev-python-etl-demo-daemon-tx-40e7296063b8 createdRepos=1 createdPipelines=1 updatedPipelines=0
job: sandman-dev-python-etl-demo-daemon-c3430db1e183 transform success output=f20c36a9ee23fa5a
cleanup: daemonStopped=true workerStopped=true stateRemoved=false
output: transform@master commit f20c36a9ee23fa5a files=clean.csv, summary.json
next steps:
  edit data/ and run `sandman dev` to watch for changes (Ctrl-C stops)
  inspect output while `sandman dev` is running:
    sandman ls transform@master --addr 127.0.0.1:14242
    sandman get transform@master:summary.json --addr 127.0.0.1:14242
  run `sandman dev --once --json` for a machine-readable DevSummary
```

The lines mean:

- `phase 1/6` prints before preflight; after preflight succeeds the
  `prerequisites:` line prints, then `phase 2/6` before the local control
  plane and worker start. `phase 3/6` through `phase 6/6` mark apply, sample
  bootstrap, pipeline execution, and clean stop. Progress lines are
  human-mode only; `--json` suppresses them and emits only the final summary.
- The `prerequisites:` line reports whether Docker is required (`docker=ok`
  once preflight verified `docker version`, or `docker=not required (no
  placed pipelines)`), the worker name and placement labels, and the
  project's declared images. A missing `docker` CLI or daemon fails preflight
  with `prerequisite failed: docker is required ...` naming the labels and
  images, and starts no children.
- The dev context is the isolated control plane on `127.0.0.1:<port>` (the
  generated `dev` context port `14242` by default). The embedded dashboard is
  served on the same port at `http://127.0.0.1:<port>/`.
- The dev worker is named `sandman-dev-<project>` and advertises the
  placement labels found in the project (`cpu` for every template).
- `bootstrap` reports the sample data published to `raw@master` in one
  commit. Re-running without `--clean` skips it with reason
  `already bootstrapped` (or `branch already has commits` if a user commit
  exists) and reuses an existing successful job for the current pipeline
  version and input head.
- `applied` reports the deployment transaction from the same plan/apply code
  used by `sandman apply`.
- `cleanup` reports that both children stopped. The lock and session file are
  removed; `state/`, `logs/`, `watch/`, `cache/`, and `bootstrap.json` stay
  unless `--clean` was passed. With `--clean`, `stateRemoved=true` and the
  dev-owned paths are removed on clean exit.
- `output` names the pipeline's output repo and branch
  (`<pipeline>@master` unless the pipeline sets `outputBranch`), the output
  commit, and the files in that commit. The `next steps` block shows how to
  edit sample data, restart `sandman dev` to inspect the output, and get the
  JSON summary. Because `--once` stops the daemon, the `sandman ls`/`get`
  commands run against a restarted `sandman dev` loop on the same address.

`dev --once --json` emits one `DevSummary` document on stdout. Example shape
(runtime IDs, commits, and paths vary; illustrative):

```json
{
  "schemaVersion": 1,
  "project": "python-etl-demo",
  "directory": "/home/you/python-etl-demo",
  "context": "dev",
  "address": "127.0.0.1:14242",
  "dashboardUrl": "http://127.0.0.1:14242/",
  "stateDir": "/home/you/python-etl-demo/.sandman/dev/state",
  "logs": {
    "daemon": "/home/you/python-etl-demo/.sandman/dev/logs/daemon.log",
    "worker": "/home/you/python-etl-demo/.sandman/dev/logs/worker.log"
  },
  "worker": {
    "name": "sandman-dev-python-etl-demo",
    "labels": ["cpu"]
  },
  "bootstrap": {
    "published": [
      {
        "repo": "raw",
        "branch": "master",
        "dir": "data",
        "commit": "6ae56d881af4febd",
        "filesSha256": "4910f865feae4611e9c81b5f8468b5ae3c044abeaac9d365e256ab8b3505d7b6"
      }
    ],
    "skipped": [],
    "createdRepos": []
  },
  "applied": {
    "noChanges": false,
    "createdRepos": ["raw"],
    "createdPipelines": [
      { "name": "transform", "action": "create", "version": 1 }
    ],
    "updatedPipelines": [],
    "transactionId": "sandman-dev-python-etl-demo-daemon-tx-08ab347eb295"
  },
  "job": {
    "id": "sandman-dev-python-etl-demo-daemon-0ab71e6ed9bd",
    "pipeline": "transform",
    "state": "success",
    "outputCommit": "aa1fe78071d03ed7"
  },
  "cleanup": {
    "daemonStopped": true,
    "workerStopped": true,
    "stateRemoved": false
  }
}
```

If the job fails, crashes, or times out, the summary is still written on
stdout (with the job state and optional `reason`), an `operation_failed`
error envelope is written on stderr in JSON mode, and the exit code is `1`.
Startup/preflight failures before a summary emit only the error envelope.

### 3. Optional interactive development loop

```sh
sandman dev
```

Long-running mode is the default. It prints the same banner (project,
context, dashboard URL, state directory, daemon and worker log paths, worker
name and labels, primary pipeline, and `press Ctrl-C to stop`), then watches
`sandman.yaml` and the sample data directory. While it runs, in another
terminal:

```sh
sandman plan sandman.yaml --context dev
sandman status sandman.yaml --context dev
```

- Editing `sandman.yaml` validates the file and applies a new deployment
  through the normal project transaction path; the daemon is not restarted.
  An invalid edit prints diagnostics and a `reload: invalid` line, keeps the
  last good deployment, and does not apply partial state. A failed apply is
  reported and leaves the prior deployment intact. Removing a pipeline from
  the file is not applied by watch; run an explicit `sandman apply`.
- Editing, adding, or replacing files under `data/` publishes immutable
  commits to the mapped `raw@master` branch and triggers the pipeline. The
  watch journal lives under `.sandman/dev/watch/`, never in `data/`. Deletions
  are not propagated. Changes are debounced by 300ms and serialized; project
  reload runs before data publication when both change together.
- `Ctrl-C` (SIGINT) stops watchers, then the worker, then the daemon, removes
  the lock/session, and exits `130`; SIGTERM exits `143`. A cleanup failure
  exits `1`. State and logs are preserved unless `--clean` is set.
- `--json` in long-running mode emits streaming JSON Lines, one compact event
  per line with `schemaVersion: 1` and `event` set to `ready`, `bootstrap`,
  `applied`, `job`, `reload`, `stopped`, or `error`. A fatal failure also
  emits the standard stderr error envelope.
- `--clean` removes only dev-owned paths (`state`, `logs`, `run`, `watch`,
  `cache`, `bootstrap.json`) when no active session holds the lock, and
  removes them again on clean exit. Project files, seeded data, contexts, and
  `.sandman/template.json` are never removed. Only one dev session may run
  per project; a second one fails with `operation_failed` (exit `1`).

Useful dev flags: `--port N` (override the control-plane loopback port; `0`
for ephemeral), `--worker-port N` (0 = ephemeral), `--runner container|process`
(daemon local runner for pipelines without placement; placed pipelines still
use the worker container backend), `--timeout D` (`--once` wait, default
`5m`), `--once`, `--clean`, and `--json`. If `--port` differs from the port
in the `dev` context, `dev` prints a warning that `--context dev` clients must
use the same address or the context file must be edited.

## Distributed walkthrough (optional)

The remainder of this guide applies the same project definition to a second
control plane with a distributed worker. The end-to-end acceptance test runs
the commands in this guide from an empty temporary directory through local dev
execution, a second control plane plus worker, explicit sample data
publication, remote job completion, artifact and log checks, and clean
shutdown, and asserts a total of 600 seconds or less. The numbers below are
**phase targets, not measured guarantees**; real container execution depends
on the host and image cache.

| Phase | Target |
| --- | --- |
| `init` + `validate` | <= 15s |
| `dev --once` (start, bootstrap, apply, first successful job, clean stop) | <= 180s |
| second control plane + worker start and `prod` context setup | <= 45s |
| remote `plan` + `apply` | <= 30s |
| explicit sample publish, remote job success, logs/status/output checks | <= 120s |
| end-to-end acceptance ceiling | <= 600s |

### 4. Add a production context and deploy the same definition

The seeded `.sandman/contexts.yaml` contains only the local `dev` context and
a commented `prod` example. Deployment contexts are local, secret-free
endpoint descriptions; they are unrelated to `sandman context` context packs.
Add a real `prod` entry before using `--context prod`:

```yaml
apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  dev:
    address: 127.0.0.1:14242
    project: python-etl-demo
  prod:
    address: 10.0.0.5:4242
    project: python-etl-demo
    authUser: sandman
    authPasswordEnv: SANDMAN_PROD_PASSWORD
```

Use `authPasswordEnv` (a shell identifier whose value is read at use time) or
`authPasswordFile` (a readable regular file, relative paths resolved against
the contexts file directory) when the control plane enables HTTP Basic Auth.
Never put a literal password or token in this file; literal credential fields
are rejected as invalid configuration. The `project` field, when present,
must equal the `name` in `sandman.yaml`.

Then run the same read/apply/status commands against that control plane:

```sh
export SANDMAN_PROD_PASSWORD='...'   # only if prod declares authPasswordEnv
sandman plan sandman.yaml --context prod
sandman apply sandman.yaml --context prod
sandman status sandman.yaml --context prod
```

`--context <name>` may be combined with `--contexts-file <path>` (default:
`.sandman/contexts.yaml` beside the project file). It must not be combined
with `--addr`, `--auth-user`, `--auth-password`, or `--auth-password-file`;
that is a `usage_error` (exit `2`). With `--context`, the selected context is
the single source of address, expected project, and auth, and `SANDMAN_ADDR`
and `SANDMAN_AUTH_*` are ignored except for a password variable explicitly
named by the context.

The seeded `.sandman/workspace.yaml` binds the logical `dev` environment to
the `dev` context for the project's workspace. Use `--environment <name>` to
select an environment through those bindings (or `--context <name>` for the
legacy flow). To add environments to an existing project's bindings without
rewriting `.sandman/contexts.yaml`, run
`sandman workspace migrate-contexts sandman.yaml --dry-run --json` and then
rerun without `--dry-run`; see [local-workflows.md](local-workflows.md) for
the binding schema, `--environment-map`, and conflict rules, and
[workspace-model.md](workspace-model.md) for how the selected environment
owns applied resources. Workspace ownership is a scoping/ownership model,
not per-user RBAC or tenant isolation; that deferral is documented in
[workspace-model.md](workspace-model.md#identity-rbac-and-multi-tenancy-boundary).

Example `plan --context prod` human output for the fresh `python-etl` project
(address and transaction IDs vary; illustrative):

```text
plan: python-etl-demo (sandman.yaml)
context: prod (127.0.0.1:51209)
new repos: raw
pipelines:
  create transform (v1)
missing secrets: none
resource requirements:
  (none)
affected downstream pipelines: none
likely reprocessing:
  transform: new pipeline processes its current input head once created
```

Example `apply --context prod` human output (first apply, then a no-op rerun):

```text
applied project python-etl-demo in transaction workflow-prod-daemon-tx-987f6b6debeb
context: prod (127.0.0.1:51209)
  created repos: raw
  created pipelines:
    transform (v1)
  updated pipelines:
    (none)

no changes: project python-etl-demo matches current state
context: prod (127.0.0.1:51209)
```

Example JSON plan and context object: `plan --context prod --json` emits the
existing version 1 plan document plus an additive top-level `context`
object. No username, password, token, env variable value, or file content is
ever emitted:

```json
{
  "schemaVersion": 1,
  "project": "python-etl-demo",
  "file": "sandman.yaml",
  "noChanges": false,
  "newRepos": ["raw"],
  "repoChanges": [{ "name": "raw", "action": "create" }],
  "pipelines": [{ "name": "transform", "action": "create", "version": 1 }],
  "missingSecrets": [],
  "resources": [],
  "affectedDownstreamPipelines": [],
  "likelyReprocessing": [
    {
      "pipeline": "transform",
      "reason": "new pipeline processes its current input head once created"
    }
  ],
  "context": {
    "name": "prod",
    "address": "127.0.0.1:51209",
    "project": "python-etl-demo",
    "authConfigured": false,
    "authSource": "none"
  }
}
```

`authSource` is `env`, `file`, or `none`; `authConfigured` is `true` when
auth is configured. When a workspace binding selected the environment, the
context object also carries additive `workspace`, `environment`, and
`environmentSource` fields. Without `--context` or `--environment`,
plan/apply/status output is unchanged and the `context` object and human
`context:` line are omitted.

### 5. Run a distributed control plane and worker

A distributed control plane is an ordinary `sandman daemon` with a `sandman
worker` registered to it. The project definition does not change: templates
carry `placement: cpu`, and a worker started with `-label cpu` satisfies that
placement wherever it runs.

For a second control plane on the same machine (loopback only, isolated
state), start the daemon and a worker in separate terminals or background
jobs:

```sh
sandman daemon -name prod-daemon -port 14243 \
  -state /tmp/sandman-prod-state -bind 127.0.0.1 -no-mdns &
sandman worker -control http://127.0.0.1:14243 -name prod-worker \
  -port 0 -label cpu &
```

For a real remote worker on a trusted LAN, the daemon uses its normal
all-interface bind and mDNS (or a static `-control` URL), and the worker must
be reachable by the control plane:

```sh
# on the control-plane host (default port 4242, all interfaces, mDNS on)
sandman daemon -name control -state /var/lib/sandman

# on the execution host, which needs Docker and python:3.12-slim
sandman worker -control http://<control-plane-host>:4242 \
  -name worker-1 -port 4343 -advertise <worker-host>:4343 -label cpu
```

A worker without `-advertise` binds its exec endpoint on loopback only, so
placement on a remote host requires `-advertise <host:port>`. `-advertise`
also binds the endpoint on all interfaces; when the control plane and worker
are on different hosts, set the same `SANDMAN_WORKER_TOKEN` on both ends to
gate registration and `/exec`. Repeat `-label` for each placement label the
worker should bear. Verify registration with `sandman nodes --addr
<control-plane-host:port>` (name, address, labels) before publishing data.

Configure the `prod` context to point at that control plane, then run the
plan, apply, and status commands from step 4. Applying creates the declared
repositories and pipelines atomically and refuses missing declared secrets; it
never uploads sample data.

#### Publish the sample input explicitly

Sample data is bootstrap input for local `dev` only. Promotion to another
control plane requires an explicit data transfer, for example `sandman put`
against the prod address (or `SANDMAN_ADDR`):

```sh
sandman put data/orders.csv raw@master:orders.csv --addr 127.0.0.1:14243
```

`put` is not a project command, so it takes `--addr` and `--auth-*` (or the
corresponding environment variables) rather than `--context`. If the prod
control plane has HTTP Basic Auth enabled, supply credentials with
`--auth-user` plus `--auth-password` or `--auth-password-file`.

Example output (commit ID varies; illustrative):

```text
wrote raw@master:orders.csv (157 B, commit 484f485e182c2285)
```

The commit triggers the subscribed `transform` pipeline on the prod control
plane. Wait for it and verify artifacts, logs, and status:

```sh
sandman status sandman.yaml --context prod
sandman ps --addr 127.0.0.1:14243
sandman ls transform@master --addr 127.0.0.1:14243
sandman get transform@master:summary.json --addr 127.0.0.1:14243
sandman logs --job <job-id> --addr 127.0.0.1:14243
```

Example output from a successful distributed run (runtime IDs, timestamps,
and addresses vary; illustrative):

```text
$ sandman ls transform@master --addr 127.0.0.1:51209
PATH          SIZE
clean.csv     126 B
summary.json  83 B

$ sandman get transform@master:summary.json --addr 127.0.0.1:51209
{
  "inputFiles": 1,
  "rowsRead": 5,
  "rowsWritten": 4,
  "totalAmount": 272.5
}

$ sandman status sandman.yaml --context prod
status: in-sync
project: python-etl-demo (sandman.yaml)
context: prod (127.0.0.1:51209)
repos:
  raw: deployed
pipelines:
  transform:
    deployed: v1; local change: noop (v1)
    health: state=running ready=true stopped=false queued=0 running=0 failed=0
    last success: 2026-12-17T12:49:50.52439756Z
drift: none
jobs: queued=0 running=0 failed=0
queued jobs: (none)
recent failures: (none)
transactions:
  open: none
  interrupted: (none)
```

The template transforms print nothing, so `sandman logs --job <job-id>` can
be empty for a successful job; the job record, output commit, and manifest
prove execution. In dev, `daemon.log`, `worker.log`, and `dev.log` are under
`.sandman/dev/logs/`.

Running `sandman apply sandman.yaml --context prod --json` again against
unchanged state is a no-op: `"noChanges": true` with empty created/updated
lists, no new job, and no new commit.

## Troubleshooting

| Symptom | Cause and fix |
| --- | --- |
| `init` reports conflict and writes nothing | A managed file was modified, an unmanaged path differs, or the directory holds another template's manifest. Inspect the reported paths; use `--force` only for modified managed files, keep seeded data as-is, and use a fresh directory for `template_mismatch`. |
| `init` says template is required and exits `2` | No template was given in a non-interactive context (including `--json`). Pass one of the six names or run interactively on a TTY without `--json`/`--non-interactive`. |
| `dev` fails with `prerequisite failed: docker is required ...` | A placed pipeline or GPU request needs the worker container backend, and `docker` is missing, not on `PATH`, or `docker version` failed. The message names the placement labels and images and says to start the Docker daemon; install/start Docker and re-run. This preflight failure starts no child processes. |
| `dev` fails with `startup failed: ...; logs: daemon=... worker=... dev=...` | The daemon or worker exited before becoming ready, or apply/bootstrap could not complete. The error includes the child log tail and log paths; inspect the named `.sandman/dev/logs/` files, fix the cause, and re-run `sandman dev`. |
| `dev` job fails because the image is missing | The worker container backend needs `python:3.12-slim` for templates (or the configured image). Pre-pull it on the Docker host, or run where the image is available and reachable; the templates do not pull images themselves. The failure summary's `next steps` names the log paths. |
| `dev` fails: daemon port `127.0.0.1:14242` unavailable | Another process holds the default port. Use `--port 0` (ephemeral) or `--port N`, and update the `dev` context address if `--context dev` clients need to match. `dev` warns when the override differs from the context file. |
| A second `sandman dev` fails in the same project | The exclusive lock at `.sandman/dev/run/lock` is held by an active session. Stop the first session, or use a separate project directory. A stale lock whose recorded process is dead is recovered automatically; an unverifiable live lock is refused with the pid and manual cleanup step. |
| `--context prod` says `not_found` for the context or contexts file | Add the `prod` entry to `.sandman/contexts.yaml` (it is commented out by default) or pass `--contexts-file <path>`. Missing contexts file or unknown name exits `1` with `not_found`. |
| `--context` fails with `validation_failed` | The contexts file is malformed, uses unknown fields or literal credentials, has an invalid `host:port` address, has a bad/missing auth source, or its `project` does not match `sandman.yaml`. Fix the file before any request is sent. |
| `--context` combined with `--addr` or auth flags exits `2` | `usage_error`: context selection and explicit address/auth flags are mutually exclusive. Remove the flags or drop `--context`. |
| `apply --context prod` succeeds but no job runs | Input data is not published implicitly. Publish explicitly with `sandman put` against the prod address. Also confirm `sandman nodes` shows a worker with label `cpu` and a reachable address (`-advertise` for remote hosts). |
| `status` shows `waiting: missing finished revision` or `branch "master" has no head` | The input branch has no commit yet. Publish the sample input with `sandman put`. Once the job succeeds and the local file matches deployed state, status reports `status: in-sync`. |
| `plan` or `status` shows `drift` or missing secrets | The deployed state differs from `sandman.yaml`, or a declared secret is missing. Create declared secrets out of band, then `sandman apply`; status is read-only. |
| A job is failed or queued and health gives a hint | Run the suggested `sandman explain pipeline <name>` or `sandman explain job <id>`, and read `sandman status` waiting reasons, recent failures, and open transactions. |

### Exit codes and JSON errors

| Code | Meaning |
| --- | --- |
| `0` | Success: `init` created/unchanged; `validate` valid; `dev --once` job succeeded and cleanup succeeded; `plan`/`apply`/`status` succeeded. |
| `1` | Runtime, validation, API, conflict, failed job, timeout, preflight, or cleanup failure (`validation_failed`, `not_found`, `operation_failed`, `api_error`, `unauthorized`, `daemon_unreachable`). |
| `2` | Usage or flag/argument error (`usage_error`): unknown/missing template without interaction, invalid flags, conflicting `--context` with address/auth flags, invalid `--name`/`--port`/`--runner`/`--timeout`. |
| `130` | Long-running `dev` stopped by SIGINT after clean shutdown. |
| `143` | Long-running `dev` stopped by SIGTERM after clean shutdown. |

In JSON mode, failures write one error envelope on stderr (stdout may already
hold a domain report such as a conflict `InitReport`, a failed `dev --once`
`DevSummary`, or an invalid `validate` report). The shared envelope and
stable codes are defined in [json-contracts.md](json-contracts.md):

```json
{
  "schemaVersion": 1,
  "error": {
    "code": "not_found",
    "message": "context \"prod\" not found in .sandman/contexts.yaml (available: dev)",
    "exitCode": 1
  }
}
```

See [local-workflows.md](local-workflows.md) for the complete reference, and
[workflows.md](workflows.md) for the existing end-to-end examples for
manifests, replay, artifacts, declarative projects, watch, and backfill.
