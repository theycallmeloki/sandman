# Local project workflows

Status: Stable — current project scaffolding, init/dev loop, deployment contexts, and plan/apply/status quickstart.

This page is the reference for local project scaffolding and development
(`sandman init`, `sandman dev`) and for deployment contexts (`--context`) that
point the same project definition at another control plane. Multi-host
installation, remote workers, mDNS/`attach` discovery, service units, and
ports are covered in
[installation.md](installation.md#deploy-a-project-to-a-distributed-control-plane).
The design contract is
[adr/0003-project-workflow-ux.md](../adr/0003-project-workflow-ux.md); the
local-first quickstart and full walkthrough is
[quickstart.md](quickstart.md).

Related references:

- [progression-guide.md](progression-guide.md): step-by-step progression from
  a local run through inspection, edit/re-run, lineage and job comparison,
  adding a worker, and promoting and rolling back a revision.
- [project-definition.md](../guides/project-definition.md): `sandman.yaml` schema,
  `validate`, `plan`, `apply`, `status`, transactions, and idempotency.
- [json-contracts.md](../reference/json-contracts.md): shared JSON output rules, schema
  versions, error envelopes, exit codes, and redaction.
- [workflows.md](../guides/workflows.md): end-to-end examples for manifests, replay,
  artifacts, declarative projects, watch, and backfill.
- [promotion.md](../guides/promotion.md): dataset promotion (`sandman promote`), which
  moves a branch pointer inside one repository. It is distinct from
  deploying a project to another control plane with
  `sandman apply --context <name>` and from publishing input data with
  `sandman put`.

## Same definition, local and distributed

A template project is a single `sandman.yaml`. Every template declares
`placement: cpu` on its pipeline. That makes the local and distributed paths
use the same execution mechanism:

- `sandman dev` discovers the required placement labels in the project and
  starts a local worker that advertises them (`-label cpu`). The placed
  pipeline runs on that worker's container backend.
- A distributed control plane executes the same unmodified definition as
  soon as a worker registers with `-label cpu`.

Deployment contexts only choose which control plane the project commands
talk to. `plan`, `apply`, and `status` read the same file, use the same
transaction code, and keep every existing safety guarantee when `--context`
is added. Local and remote switching never edits `sandman.yaml`.

Sample data is bootstrap input for local `dev` only. `plan` and `apply`
never upload sample data to any control plane, including `dev` and `prod`.
Publishing inputs to another control plane is an explicit data transfer such
as `sandman put`.

## Templates

`sandman init [template] [directory]` accepts exactly six template names and
no aliases:

`python-etl`, `document-ocr`, `embeddings`, `model-evaluation`,
`image-processing`, `repository-analysis`.

| Template | Input name / glob | Sample file under `data/` | Pipeline (output repo = pipeline name) | Output files in `$OUT` |
| --- | --- | --- | --- | --- |
| `python-etl` | `raw_files` / `/*.csv` | `orders.csv` | `transform` | `clean.csv`, `summary.json` |
| `document-ocr` | `documents` / `/*.pgm` | `receipt.pgm` (P2 ASCII PGM) | `ocr` | `ocr.json`, `ocr.txt` |
| `embeddings` | `corpus` / `/*.jsonl` | `corpus.jsonl` | `embed` | `embeddings.jsonl`, `index.json` |
| `model-evaluation` | `dataset` / `/*.csv` | `evaluation.csv` | `evaluate` | `metrics.json`, `report.md` |
| `image-processing` | `images` / `/*.ppm` | `sample.ppm` (P3 ASCII PPM) | `process` | `processed.ppm`, `stats.json` |
| `repository-analysis` | `snapshot` / `/*.json` | `repository.json` | `analyze` | `analysis.json`, `summary.md` |

What each deterministic starter does:

- **`python-etl` (`transform`)**: reads CSV rows from `raw_files`, normalizes
  fields, drops `cancelled` orders, sorts by order ID and customer, and
  writes `clean.csv` plus `summary.json` (`inputFiles`, `rowsRead`,
  `rowsWritten`, `totalAmount`). The sample `orders.csv` has five rows; the
  output has four rows and `totalAmount: 272.5`.
- **`document-ocr` (`ocr`)**: parses P2 ASCII PGM images from `documents`,
  counts dark pixels, and writes `ocr.json` (document metadata, dark-pixel
  counts, ASCII rendering rows) plus `ocr.txt` (header plus deterministic
  ASCII art). It is a dependency-free starter shape, not a production OCR
  engine.
- **`embeddings` (`embed`)**: reads JSONL records with `id` and `text` from
  `corpus`, hashes lowercased tokens with SHA-256 into a deterministic
  8-dimensional vector, and writes sorted `embeddings.jsonl` plus
  `index.json` (`model: "sha256-token-hash-v1"`, `dimensions: 8`, `count`,
  sorted `ids`). No model download or network is used.
- **`model-evaluation` (`evaluate`)**: reads `expected` and `predicted` CSV
  columns from `dataset` and writes `metrics.json` (samples, correct,
  accuracy, per-label precision/recall/f1/support) plus `report.md` (Markdown
  table).
- **`image-processing` (`process`)**: parses P3 ASCII PPM images from
  `images`, converts pixels to grayscale, combines images left to right on a
  white canvas, and writes `processed.ppm` plus `stats.json` (image count,
  canvas dimensions, pixel count, min/max/mean luminance).
- **`repository-analysis` (`analyze`)**: reads repository snapshot JSON from
  `snapshot` and writes `analysis.json` (repository count, file/line/byte
  totals, languages, commit and author counts, largest files) plus
  `summary.md` (per-repository Markdown tables). It never clones or contacts
  a remote repository.

Shared contract for all six templates:

- A single pipeline named as the manifest's `primaryPipeline`.
- One input repository `raw` on branch `master`, with the glob in the table.
- No declared secrets and no GPU requests.
- The pinned runtime image `python:3.12-slim` (`runtime` image entry).
- `placement: cpu` and a `5m` job timeout.
- Transform commands run only Python standard-library code embedded in
  `sandman.yaml` via `sh -c` with a heredoc. They never install packages,
  download models, or use the network.
- Sample data is fixed ASCII/LF content generated by `init`; the manifest
  records its role and SHA-256. The transforms are deterministic starting
  points, not production ML models or OCR engines.

Templates that later need GPUs add a resource profile with `requests.gpu`
and run a GPU worker; that is an extension, not part of the default
quickstart.

## `sandman init`

```sh
sandman init [template] [directory] [--name <project>] [--force] [--json]
            [--non-interactive]
```

`directory` defaults to `.`; a missing target directory is created. The
command is completely offline: it never contacts a daemon or the network,
never pulls images, and never creates repositories. It writes files through
staged temporary files in the destination directory followed by rename, with
the manifest written last, so an interrupted `init` can be rerun safely.
File and directory modes are `0644`/`0755`; `.sandman/` is `0755` because the
contexts file contains no secrets. `init` never creates or deletes
`.sandman/dev/`.

### Generated layout

```text
<project>/
  sandman.yaml
  README.md
  data/
    <template-specific deterministic sample input(s)>
  .gitignore                 # ".sandman/dev/"
  .sandman/
    template.json            # machine manifest (role, sha256, sample mapping)
    contexts.yaml            # seeded context declarations (dev only)
    workspace.yaml           # seeded workspace/environment bindings (dev only)
```

File roles:

- **managed**: `sandman.yaml`, `README.md`, `.gitignore`. A missing managed
  file is restored. A managed file whose bytes differ from the manifest
  checksum is a conflict. `--force` replaces modified managed files.
- **seeded**: `data/**`, `.sandman/contexts.yaml`, `.sandman/workspace.yaml`. Created if absent and
  otherwise never written, moved, or deleted by `init`, including under
  `--force`. A modified seeded file is reported as `kept`, not a conflict.

`.sandman/template.json` is schema version 1 and contains no timestamps.
Paths are project-relative POSIX and sorted deterministically in the report;
the manifest itself records:

```json
{
  "schemaVersion": 1,
  "template": "python-etl",
  "templateVersion": 1,
  "project": "python-etl-demo",
  "files": {
    "sandman.yaml": { "role": "managed", "sha256": "<hex>" },
    "README.md": { "role": "managed", "sha256": "<hex>" },
    ".gitignore": { "role": "managed", "sha256": "<hex>" },
    "data/orders.csv": { "role": "seeded", "sha256": "<hex>" },
    ".sandman/contexts.yaml": { "role": "seeded", "sha256": "<hex>" },
    ".sandman/workspace.yaml": { "role": "seeded", "sha256": "<hex>" }
  },
  "sampleData": [
    { "repo": "raw", "branch": "master", "dir": "data" }
  ],
  "primaryPipeline": "transform"
}
```

The seeded `.sandman/contexts.yaml` declares only the local `dev` context;
the `prod` example is a YAML comment so a user cannot accidentally apply to a
placeholder endpoint:

```yaml
apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  dev:
    address: 127.0.0.1:14242
    project: python-etl-demo
  # prod:
  #   address: <control-plane-host>:4242
  #   project: python-etl-demo
  #   authUser: sandman
  #   authPasswordEnv: SANDMAN_PROD_PASSWORD
```

The seeded `.sandman/workspace.yaml` maps the local `dev` environment to the
`dev` context and names the project as its workspace:

```yaml
apiVersion: sandman.workspace-bindings/v1
kind: WorkspaceBindings
workspace: python-etl-demo
environments:
  dev:
    context: dev
```

Bindings are a strict, secret-free map from logical environments to context
names. They never contain addresses, credentials, or endpoint configuration;
contexts remain authoritative for endpoints and auth. The workspace model,
ownership rules, and identity/RBAC/multi-tenancy boundary are documented in
[workspace-model.md](../concepts/workspace-model.md). Unknown fields, duplicate
keys/environments, unsafe names, and credential-looking fields are rejected.
`init` seeds `.sandman/workspace.yaml` as a seeded file: rerunning `init` keeps
manual edits, and `--force` never overwrites or deletes it. Existing v1 projects
without a bindings file remain valid and can be migrated explicitly.

### Project naming

With `--name`, the project name is written to `sandman.yaml` and the template
manifest. Without it, the name is the target directory's base name,
lowercased, with path separators, whitespace, and characters invalid under
the project safe-name rules replaced by `-`, and leading dots and dashes
trimmed. If nothing usable remains, the name is `<template>-demo`. An
explicit `--name` that fails the project safe-name rules is a `usage_error`
(exit `2`) and creates nothing.

### Idempotency and conflicts

- Re-running the same template on the same directory leaves files
  byte-identical, writes nothing, reports every path as `unchanged` or
  `kept`, and exits `0`.
- A managed file modified from its manifest checksum is a conflict unless
  `--force` replaces it.
- Seeded files are never overwritten by `init`, including with `--force`.
- A path `init` wants to create that already exists, is not in the manifest,
  and differs from generated bytes is an unmanaged collision. `--force` does
  not overwrite unmanaged paths.
- A manifest from another template is a `template_mismatch` conflict even
  with `--force`. Use a fresh directory.
- A project-name mismatch between the manifest and the requested name is a
  conflict unless `--force` replaces generated files.
- All conflicts are detected before any file is written. On conflict, `init`
  writes nothing, reports every conflict path and reason, and exits `1`.

### Init report and conflicts

`--json` emits one `InitReport` on stdout (schema version 1, sorted paths, no
timestamps), including when conflicts occur:

```json
{
  "schemaVersion": 1,
  "template": "python-etl",
  "templateVersion": 1,
  "project": "python-etl-demo",
  "directory": "/tmp/python-etl-demo",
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
  "nextSteps": ["cd /tmp/python-etl-demo", "sandman dev --once"]
}
```

Example paths and runtime values vary; the report shape, field order, and
sorted file list are stable. `files[].action` is `created`, `unchanged`,
`kept`, or `replaced`. The list includes every generated path; the manifest
itself is reported but is not checksummed inside itself. `sampleData` in the
init report uses `path` relative to the mapped directory, while the manifest
and `DevSummary` use `dir` for the mapped directory.

On conflict, the report is still written to stdout with non-empty
`conflicts` entries `{path, reason}`, the shared `operation_failed` error
envelope is written to stderr in JSON mode, and the exit code is `1`. An
unknown/missing template without a TTY and invalid flags produce only a
`usage_error` envelope on stderr and exit `2`. In human mode, `init` prints
the conflict paths and reasons on stderr and the same `operation_failed`
exit code.

### Interactive selection

`init` prompts for a template only when the template argument is omitted,
stdin and stdout are both TTYs, `--json` and `--non-interactive` are absent,
and `SANDMAN_NON_INTERACTIVE=1` is not set. The prompt lists the six template
names numbered on stderr, accepts a number `1` to `6` or a template name,
reprompts on invalid input up to three times, and exits `2` on EOF or when
retries are exhausted. Ctrl-C during the prompt exits `130`. In every
non-interactive context, omitting the template is a `usage_error` (exit `2`)
whose message lists all six template names. `--json` always implies
non-interactive.

## `sandman dev`: isolated local environment

```sh
sandman dev [sandman.yaml] [--port N] [--worker-port N] [--once] [--clean]
            [--timeout D] [--runner container|process] [--json]
```

The default project file is `./sandman.yaml`. `dev` never prompts.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--port N` | port from a valid `contexts.dev.address` (`14242` generated), else `14242` | dev control plane and dashboard port on `127.0.0.1`. `--port 0` selects a free ephemeral loopback port. |
| `--worker-port N` | `0` (ephemeral) | dev worker exec endpoint port on `127.0.0.1`. |
| `--once` | off | run bootstrap, apply, and the primary pipeline to a terminal result, then stop cleanly and exit. |
| `--clean` | off | remove dev-owned state/logs on start and clean exit, only when no active session holds the lock. |
| `--timeout D` | `5m` | maximum wait for the job in `--once` mode; must be positive. |
| `--runner container|process` | `container` | daemon local runner for pipelines without placement. Placed pipelines always run on the dev worker's container backend. |
| `--json` | off | emit one `DevSummary` for `--once`, or streaming JSON Lines events in long-running mode. |

`dev` always targets its isolated local environment and takes no `--context`
flag. `--port` overrides only the running environment; the seeded
`.sandman/contexts.yaml` is never rewritten. In long-running mode, if the
override differs from the context's port, the ready banner (and the `ready`
JSON event) includes a warning that `--context dev` clients must use the same
address or the context file must be edited.

### Preflight (before any child starts)

1. Parse and validate the project file offline. Any diagnostic fails with
   `validation_failed` (exit `1`); no process is started.
2. Resolve the project root and dev directory. Both `.sandman` and
   `.sandman/dev` must resolve inside the project root; a symlink escaping
   the root fails with `validation_failed`.
3. If `.sandman/template.json` exists, validate its schema, that
   `template`/`project` agree with the files, that every `sampleData.dir`
   exists, and that `primaryPipeline` names a declared pipeline. A missing
   mapped directory or file fails with `validation_failed` naming the path.
   Without a template manifest, `dev` still runs a valid project: no sample
   bootstrap, and the primary pipeline is the first declared pipeline.
4. Determine whether a worker is required: any pipeline with non-empty
   `placement` or a GPU request. For a required worker, verify the Docker CLI
   is on `PATH`, the daemon answers `docker version`, a local worker can
   satisfy the placement (GPU requests require detected local GPUs), and each
   declared image is present locally or pullable from its registry; otherwise
   fail with `operation_failed` (exit `1`) before starting any child. The
   error begins with `prerequisite failed: docker is required for placed
   pipelines`, names the required placement labels and declared images, and
   reports a deterministic class (`docker_cli_missing`,
   `docker_daemon_unreachable`, `docker_socket_permission_denied`,
   `docker_image_missing`, `docker_registry_unavailable`, or
   `placement_unavailable`), a concise sanitized root cause, and a class-specific
   remediation. Secret values in Docker output are redacted. Pipelines without
   placement and without a GPU request use the daemon's local runner and do not
   require Docker.
5. Select or verify the daemon port is free on `127.0.0.1`. An explicitly
   requested busy port fails with `operation_failed` (exit `1`) with class
   `port_in_use`, the root cause, and the `--port` remediation. `--port 0` picks
   an ephemeral port. A busy `--worker-port` fails the same way with the
   `--worker-port` remediation.
6. Acquire the exclusive dev lock at `.sandman/dev/run/lock`.

Flag validation errors (invalid `--port`, `--worker-port`, `--timeout`,
`--runner`, or extra positional arguments) are `usage_error` with exit `2`
before preflight.

### State and isolation

Everything runtime lives under `.sandman/dev/` (directory mode `0700`):

```text
.sandman/dev/
  state/              # daemon -state (repos, pipelines, jobs, secrets)
  logs/               # daemon.log, worker.log, dev.log
  run/                # lock, session.json (pids, ports, started metadata)
  watch/              # data watch journals (never inside data/)
  bootstrap.json      # sample-data publication markers
  cache/              # worker input cache (max 512 MiB); never host-wide cache
```

Isolation guarantees:

- Child processes are started from the running `sandman` executable with a
  sanitized environment: inherit path/HOME/locale/Docker settings, remove all
  `SANDMAN_*` variables, then set only explicit dev values:
  `SANDMAN_STATE=<dev>/state`, `SANDMAN_ADDR=127.0.0.1:<port>`,
  `SANDMAN_WORKER_CACHE_DIR=<dev>/cache`,
  `SANDMAN_WORKER_CACHE_MAX_BYTES=536870912`,
  `SANDMAN_DEV_DIR=<abs dev dir>`, `SANDMAN_DEV_SESSION=<random id>`, and a
  per-run random `SANDMAN_WORKER_TOKEN`. The token is never written to disk
  or printed.
- The daemon starts with `-state <dev>/state`, the chosen port, `-bind
  127.0.0.1`, and `-no-mdns` (loopback only; no mDNS advertisement or
  browsing; no static peers or context pack). The only peer registry is the
  isolated state.
- When required, the worker starts with `-control http://127.0.0.1:<port>`,
  `-port <worker-port>`, deterministic name `sandman-dev-<project>`, one
  `-label` per distinct placement label found in the project, no
  `-advertise`, no mDNS, and the shared per-run worker token.
- The daemon's default HTTP Basic Auth is disabled in dev (`SANDMAN_AUTH_*`
  variables are removed). Loopback binding, the loopback worker endpoint,
  and the per-run worker token isolate access.
- Dev never writes `/var/lib/sandman`, the macOS Application Support state,
  `~/.cache/sandman`, systemd/launchd units, mDNS state, or the user's shell
  configuration. It never reads the user's `SANDMAN_ADDR`, `SANDMAN_STATE`,
  or `SANDMAN_AUTH_*` values.
- The dev context in `.sandman/contexts.yaml` is never rewritten.

### Startup, apply, and sample bootstrap

1. Acquire the lock and write `run/session.json` atomically after children
   start (pids, process start/boot identity, ports, session id). The file is
   removed on clean shutdown.
2. Start the daemon and wait until `GET /api/v1/version` answers (bounded
   30s).
3. If a worker is required, start it and wait until it appears in the
   daemon's host registry with the required labels (bounded 30s) before
   applying work.
4. Apply the validated project to the dev daemon using the same planning and
   deployment transaction code as `sandman apply`. Repositories declared by
   the project are created inside that transaction.
5. Bootstrap sample data only when `.sandman/template.json` supplies
   `sampleData`:
   - For each mapping, if the repository or branch head is absent, publish
     all files under `dir/` to `repo@branch` at the repository root as one
     commit in deterministic sorted order. This initializes the branch. If
     the mapping's repository is absent, bootstrap creates it.
   - Record `{repo, branch, commit, filesSha256}` in `bootstrap.json` and in
     the output (`DevSummary` adds `dir`).
   - On restart, if the target branch head exists, never overwrite it. If it
     matches a recorded marker, report `skipped (already bootstrapped)`; if
     it does not, report `skipped (branch already has commits)` and leave it
     untouched. Only `--clean` removes dev state and allows a fresh
     bootstrap.
   - Sample data is bootstrap input only. `plan`/`apply` never upload sample
     data to any control plane, including `dev` or `prod`; promotion to
     another control plane requires an explicit transfer such as
     `sandman put`.
6. Start the primary pipeline once if no job exists for the current pipeline
   version and input head (initial run), or let the sample commit trigger it.
   In `--once` mode, wait for a terminal result bounded by `--timeout`; in
   long-running mode, report job events as they transition. Re-running
   `dev --once` against preserved state reuses an existing successful job for
   the current pipeline version and input head.

Long-running mode prints the ready banner after startup, bootstrap, and job
creation: project and directory, context `dev` and address, dashboard URL
`http://127.0.0.1:<port>/`, state directory, daemon and worker log paths,
worker name and labels, primary pipeline, optional port-mismatch warning, and
`press Ctrl-C to stop`.

### Watch loop and safe reload

Long-running `dev` (without `--once`) watches two sources, debounced by 300ms
and serialized:

- **Project definition (`sandman.yaml`)**: on change, validate offline.
  - Invalid YAML/schema: print bounded deterministic diagnostics, emit a
    non-fatal `reload` event with `result: "invalid"`, and keep the last good
    deployed pipelines running unchanged. Partial state is never applied.
  - Valid: recompute the plan and apply to the dev daemon through the normal
    project transaction path. Apply operations are never concurrent; edits
    that arrive during an apply coalesce into one follow-up reload. A failed
    apply (for example a missing secret or drift) leaves the prior
    deployment intact and is reported, not retried in a loop.
  - A changed pipeline definition creates a new pipeline version and
    triggers normal pipeline behavior; the daemon is not restarted.
  - Deletions are not applied from watch. Removing a pipeline from
    `sandman.yaml` is an explicit `sandman apply` action.
  - If a template manifest exists, a reload that changes the project name or
    removes the manifest's primary pipeline is reported as invalid.
- **Sample data (`sampleData.dir`)**: reuses the existing watch engine with
  its journal under `.sandman/dev/watch/` (never `.sandman-watch.json` in
  `data/`). Changed, new, or replaced files are published as immutable
  commits to the mapped repo/branch, triggering the pipeline. Temporary
  files, editor lock files, `.sandman/`, and `.git/` are ignored. Deletions
  are not propagated by default.
- When `sandman.yaml` and `data/` change together, project apply runs first
  and data publication second, so a pipeline version change is in force when
  the new data triggers it.

### Ports and URLs

| Listener | Default | Binding | Override |
| --- | --- | --- | --- |
| Dev control plane and Sandman Console | port from `contexts.dev.address` (generated: `14242`), else `14242` | `127.0.0.1` only | `--port N`; `--port 0` ephemeral |
| Dev worker exec endpoint | ephemeral | `127.0.0.1` only | `--worker-port N` |

The Sandman Console URL is `http://127.0.0.1:<daemon-port>/`; the API base is the
same address. The Sandman Console is served on the API port. `dev`
never binds a non-loopback interface and never advertises a port on the LAN.

### Logs

- `.sandman/dev/logs/daemon.log`: the isolated daemon's output.
- `.sandman/dev/logs/worker.log`: the dev worker's output (when a worker is
  required).
- `.sandman/dev/logs/dev.log`: dev supervisor events (startup, apply,
  bootstrap/watch/reload activity, cleanup) with UTC timestamps.
- Job output is available through `sandman logs --job <id> --addr
  <dev-address>` or `sandman logs <id> --addr <dev-address>`. Template
  transforms print nothing on success, so a successful job's log may be
  empty; the job record, output commit, and manifest carry the execution
  result.

### `--once` behavior and exit codes

`--once` runs startup, apply, bootstrap, and the primary pipeline to success
or failure, then follows the same clean stop. It exits `0` only when the job
reached `success` (or the pipeline is already settled successfully for the
current version and input head), cleanup succeeded, and no fatal error
occurred. A failed or crashed job, a timeout, a signal during the wait, or a
cleanup failure exits `1` (an interrupted wait exits `130` for SIGINT or `143`
for SIGTERM after clean cleanup). The summary is printed once at the end,
including for a failed job; startup failures before a summary emit only the
error envelope in JSON mode and exit `1`.

In human mode, `--once` also prints deterministic progress before each phase:

```text
phase 1/6 preflight: checking project and prerequisites
prerequisites: docker=ok (required for placed pipeline labels=cpu); worker=sandman-dev-<project> labels=cpu; images=python:3.12-slim
phase 2/6 start: launching local control plane at 127.0.0.1:<port> and worker sandman-dev-<project> labels=cpu
phase 3/6 apply: deploying project <project>
phase 4/6 bootstrap: publishing sample data
phase 5/6 run: executing primary pipeline <pipeline> (timeout 5m0s)
phase 6/6 cleanup: stopping local environment
```

`--json` suppresses these lines and emits only the single `DevSummary`
document on stdout. A project that needs no worker prints
`docker=not required (no placed pipelines); worker=none` in the
`prerequisites:` line and omits the worker from the `phase 2/6` line.

After the existing summary lines, successful human `--once` output adds:

```text
output: <pipeline>@<branch> commit <output-commit> files=<file1>, <file2>
next steps:
  edit <sample-dir>/ and run `sandman dev` to watch for changes (Ctrl-C stops)
  inspect output while `sandman dev` is running:
    sandman ls <pipeline>@<branch> --addr <address>
    sandman get <pipeline>@<branch>:<file> --addr <address>
  run `sandman dev --once --json` for a machine-readable DevSummary
```

`output` is derived from the successful job's output commit and its file
list; `files=` is omitted when no files are reported, and `sandman get` is
omitted when there are no output files. The preferred inspect file is
`summary.json` when present, otherwise the first sorted output file. For a
failed job, the `next steps` block instead names the daemon, worker, and dev
log paths and says to fix the failure and re-run `sandman dev --once`.
Startup failures after preflight (daemon/worker never became ready) return
`startup failed: ...` and apply/bootstrap/pipeline-start failures return
`dev: apply: ...`, `dev: bootstrap: ...`, or `dev: start primary pipeline:
...`, always with the full log paths and an inspect/fix/re-run hint; `--json`
mode still emits only the error envelope on stderr.

Example `DevSummary` fields (schema version 1):

```json
{
  "schemaVersion": 1,
  "project": "python-etl-demo",
  "directory": "/tmp/python-etl-demo",
  "context": "dev",
  "address": "127.0.0.1:14242",
  "dashboardUrl": "http://127.0.0.1:14242/",
  "stateDir": "/tmp/python-etl-demo/.sandman/dev/state",
  "logs": {
    "daemon": "/tmp/python-etl-demo/.sandman/dev/logs/daemon.log",
    "worker": "/tmp/python-etl-demo/.sandman/dev/logs/worker.log"
  },
  "worker": { "name": "sandman-dev-python-etl-demo", "labels": ["cpu"] },
  "bootstrap": {
    "published": [
      {
        "repo": "raw",
        "branch": "master",
        "dir": "data",
        "commit": "<commit-id>",
        "filesSha256": "<sha256>"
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
    "transactionId": "<transaction-id>"
  },
  "job": {
    "id": "<job-id>",
    "pipeline": "transform",
    "state": "success",
    "outputCommit": "<commit-id>"
  },
  "cleanup": {
    "daemonStopped": true,
    "workerStopped": true,
    "stateRemoved": false
  }
}
```

The snippet is illustrative: runtime IDs, commits, timestamps, and absolute
paths vary between runs. Field presence and ordering do not. `job.reason` is
present only when set (for example on failure or timeout).

In long-running `--json` mode, each line is one compact JSON object with
`schemaVersion: 1` and `event`:

| Event | Meaning |
| --- | --- |
| `ready` | startup complete; carries project, directory, context, address, `dashboardUrl`, `stateDir`, `logs`, `worker`, `primaryPipeline`, `sessionId`, and optional `warning`. |
| `bootstrap` | sample-data outcome (`published`, `skipped`, `createdRepos`). |
| `applied` | initial deployment outcome (`noChanges`, created/updated lists, `transactionId`). |
| `job` | a primary pipeline job was created or changed state (`id`, `pipeline`, `state`, `outputCommit`, optional `reason`). |
| `reload` | watch-driven project reload result (`result`: `applied`, `invalid`, or `failed`; optional `message`, `diagnostics`, `applied`). |
| `stopped` | clean signal stop (`reason: "signal"`, `signal`, `exitCode`, `cleanup`). |
| `error` | fatal error or watch failure message; fatal failures also emit the stderr error envelope. |

Human output renders from the same values: the ready banner, `bootstrap:
published=... skipped=... createdRepos=...`, `applied: transaction ...`,
`job <id> <pipeline> <state> output=<commit>`, `reload: ...`, and
`stopped: SIGINT; cleanup daemonStopped=true workerStopped=true
stateRemoved=false`.

### Lifecycle, cleanup, and crash recovery

- **Lock and concurrency:** one active dev session per project. The lock is
  held for the life of the supervisor. A second `sandman dev` in the same
  project fails with `operation_failed` (exit `1`) naming the existing
  session and `run/session.json`. `dev` with flags does not attach to an
  existing session.
- **Clean stop (Ctrl-C/SIGINT, SIGTERM):** stop watchers, stop accepting
  reloads, signal the worker first then the daemon, and wait with bounded
  grace periods (worker up to 5s, daemon up to 20s so its existing shutdown
  can cancel running jobs, kill containers, settle records, and drain the
  API). A child that ignores the grace period gets SIGKILL, which is
  reported. Remove the lock and session file only after both children exit;
  verify recorded pids are gone and the daemon port is released.
- **Long-running exit codes:** after successful cleanup, SIGINT exits `130`
  and SIGTERM exits `143`. If cleanup fails, `dev` reports the surviving
  pids/ports and exits `1`.
- **Child failure:** if the daemon or worker dies unexpectedly, stop the
  other child, clean up the lock, report the child's log tail, and exit `1`.
  State and logs are preserved by default.
- **`--clean`:** allowed only when no active session holds the lock. On start
  it removes only `.sandman/dev/{state,logs,run,watch,cache,bootstrap.json}`;
  on clean exit it removes the same dev-owned paths. It leaves `.sandman/`
  project metadata, seeded files, contexts, `.sandman/template.json`, and
  everything outside the resolved `.sandman/dev/` untouched.
- **Stale lock after a crash:** if the recorded process identity is dead,
  dev removes the stale lock/session and continues with preserved state. If a
  recorded pid is alive, dev verifies it belongs to this dev directory via
  the recorded boot/start identity and `SANDMAN_DEV_DIR`; it never kills by
  pid alone. If verification fails, it stops with `operation_failed` and
  prints the exact pid and manual cleanup step. Recovered daemon startup
  performs its existing stale-job and orphan handling inside the isolated
  state.
- **Leaves host state clean:** after either stop path, no dev child processes
  remain, no dev listeners remain, no containers created by the session are
  still running (daemon shutdown cancellation and startup orphan pruning
  cover interrupted sessions), and no files outside the project directory
  were created or modified.

## Deployment contexts (`--context`)

Deployment contexts are named endpoint/auth descriptions stored in a
project-local, secret-free file. They are independent of `sandman context`
context packs. The commands are:

```sh
sandman plan   <file> [--context <name>] [--environment <name>] [--contexts-file <path>] [--json]
sandman apply  <file> [--context <name>] [--environment <name>] [--contexts-file <path>] [--json]
               [--idempotency-key <key>]
sandman status <project> [--context <name>] [--environment <name>] [--contexts-file <path>] [--json]
```

`--contexts-file` defaults to `.sandman/contexts.yaml` beside the project
file and requires `--context` or `--environment`. There is no user-global context file; nothing
is written to `$HOME` or system directories. Context files are read-only to
all commands, including `dev`. The positional argument to `plan`, `apply`, and
`status` here is the project definition file (`sandman.yaml`); `sandman
status` without a project argument remains the fleet summary view.

### File schema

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
  staging:
    address: 10.0.0.6:4242
    project: python-etl-demo
    authUser: sandman
    authPasswordFile: /run/secrets/sandman-staging-password
```

Validation is strict: unknown fields anywhere, duplicate keys, wrong YAML
types, and unknown `apiVersion`/`kind` are errors with file and line/path
context. Per context:

- `address` (required): `host:port` only. Full URLs (`http://...`), paths,
  queries, fragments, and userinfo are rejected. The host is an IP or DNS
  name; the port is `1..65535`. This matches the CLI's existing `--addr`
  format.
- `project` (optional): expected project name. If present it must pass the
  project safe-name rules and must equal the `name` in the project file.
- `authUser` (optional): Basic Auth user. If present, exactly one of
  `authPasswordEnv` or `authPasswordFile` is required.
- `authPasswordEnv` (optional): name of an environment variable holding the
  password. Must be a valid shell identifier. The value is read at use time;
  missing or empty is an error before any network request.
- `authPasswordFile` (optional): path to a password file. Relative paths
  resolve against the contexts file's directory. It must be a readable
  regular file at use time; it is read at use time and never copied.
- Literal credential fields (`password`, `authPassword`, `token`, `secret`,
  `value`, `credentials`, and similar) are rejected as invalid config with a
  message pointing to `authPasswordEnv`/`authPasswordFile`. Context files
  never contain secret values.

Unknown context names, malformed files, and missing auth sources fail
locally before contacting a daemon. No partial client is created.

### Resolution and precedence

- Without `--context`, `plan`/`apply`/`status` behave as before: explicit
  flags beat environment (`SANDMAN_ADDR`, `SANDMAN_AUTH_*`), which beats the
  `127.0.0.1:4242` default.
- With `--context <name>`, the selected context is the single source of
  address, expected project, and auth. `SANDMAN_ADDR` and `SANDMAN_AUTH_*` are
  ignored, except that a password variable explicitly named by the context's
  `authPasswordEnv` is read by that name.
- With `--environment <name>`, the environment is resolved through
  `.sandman/workspace.yaml` beside the project file. Its bound `context` name
  selects the context (address, expected project, and auth) and the additive
  context summary records `workspace`, `environment`, and
  `environmentSource: "explicit"`. Apply sends the workspace/environment with
  the deployment transaction; the control plane validates the environment,
  refuses a deployment project not bound to the environment
  (`workspace_project_binding_mismatch`), and assigns created repositories and
  applied pipelines to that owner. Without bindings, `--environment` fails with
  `not_found` before any daemon request.
- `--context <name>` still works without bindings. When bindings exist and map
  that context to an environment, the additive context summary records the
  binding with `environmentSource: "binding"`; the context still selects the
  endpoint/auth.
- Supplying both `--context` and `--environment` requires them to resolve to
  the same bound context. A conflict fails with
  `conflicting_environment_selection` (`usage_error`, exit `2`) before any
  daemon request.
- Combining `--context` with any explicit address/auth flag (`--addr`,
  `--auth-user`, `--auth-password`, `--auth-password-file`, leading or after
  the verb) is a `usage_error` (exit `2`). Context and flags must not be
  mixed. `--contexts-file` without `--context` or `--environment` is also a `usage_error`.
- Error ordering is deterministic: (1) flag/usage validation; (2) project
  file parse/validate; (3) contexts file parse and name lookup; (4) context
  project assertion and auth-source resolution; (5) network/API. An invalid
  project therefore fails before a missing context is reported, and both
  fail before any connection attempt.
- `apply --context` preserves every existing apply contract unchanged:
  server-side transaction, missing-secret refusal, concurrent-drift refusal,
  idempotent deployment outcomes, `--idempotency-key`, no-op rerun,
  ambiguous-response reconciliation, and never deleting undeclared
  resources. Contexts only choose which control plane and credentials the
  same client talks to.
- Local/remote switching uses the same `sandman.yaml`; nothing in the
  definition changes. Client commands use `--context dev` while
  `sandman dev` is running and `--context <remote>` for another control
  plane. `sandman dev` always targets its isolated local environment and
  takes no `--context` flag.
- Sample data is never implicitly promoted. Applying to `prod` creates
  declared repositories and pipelines and refuses missing declared secrets;
  publishing sample inputs is an explicit `sandman put` (or equivalent)
  against that endpoint.

### Context JSON and human output

When `--context` is used, `plan --json`, `apply --json`, and `status --json`
add an optional top-level `context` object at their existing schema version
1 (additive, omitted without `--context`):

```json
"context": {
  "name": "prod",
  "address": "10.0.0.5:4242",
  "project": "python-etl-demo",
  "authConfigured": true,
  "authSource": "env"
}
```

`authSource` is `env`, `file`, or `none`. No username, password, token, env
variable value, or file content is ever emitted. Human output adds one line
`context: <name> (<address>)` to the existing plan/apply/status headings;
without `--context` or `--environment`, human output and JSON are unchanged.
When a workspace/environment was selected, the context object additionally
carries additive `workspace`, `environment`, and `environmentSource`
(`explicit` or `binding`) fields, and the human context line appends
`workspace=<name> environment=<name>`. No credentials or endpoint values from
bindings are ever emitted.

### Migrating contexts to workspace bindings

`sandman workspace migrate-contexts [<sandman.yaml>] [--dry-run] [--json]`
reads the contexts file and generates `.sandman/workspace.yaml` without ever
rewriting `.sandman/contexts.yaml`. Standard/context names map to environments
of the same name; `--environment-map old=new` renames a mapping. The workspace
name defaults to the project name or `--workspace <name>`.

- Dry-run is explicit: pass `--dry-run` to print the plan without writing.
  Normal runs write the bindings atomically; rerunning identical content is
  idempotent and reports `action: "unchanged"`.
- Existing bindings for a different workspace or different content are refused
  unless `--force` is passed; conflicting mappings, duplicate target
  environments, or context project mismatches fail with diagnostics and write
  nothing.
- `--apply` additionally validates and applies a workspace definition with the
  mapped environments (empty ownership) to each bound context's control plane
  using the context's resolved address/auth. Without `--apply` no daemon is
  contacted. JSON output is schema version 1 with the bindings, environment
  map, action, and any conflict diagnostics.

Context error mapping:

- Malformed contexts file, invalid entry, literal secret, invalid address,
  missing auth env/file, or project-name mismatch: `validation_failed`,
  exit `1`.
- Missing contexts file when `--context` was requested, or a valid file
  without the requested name: `not_found`, exit `1`.
- Flag conflicts: `usage_error`, exit `2`.
- Daemon connection/auth/API failures keep the existing `daemon_unreachable`,
  `unauthorized`, `not_found`, and `api_error` mappings.

## `plan`, `apply`, and `status` with a project

These commands are documented fully in
[project-definition.md](../guides/project-definition.md) and
[workflows.md](../guides/workflows.md). The workflow-relevant contract:

```sh
sandman validate sandman.yaml [--json]
sandman plan     sandman.yaml [--context <name>] [--environment <name>] [--json]
sandman apply    sandman.yaml [--context <name>] [--environment <name>] [--idempotency-key <key>] [--json]
sandman status   sandman.yaml [--context <name>] [--environment <name>] [--json]
```

- `validate` is local and offline.
- `plan` only reads live state and reports new repositories, pipeline
  creates/updates with versions, missing secrets, resources, affected
  downstream pipelines, and likely reprocessing. It never mutates the control
  plane.
- `apply` validates, computes the plan, and applies repository creates and
  pipeline creates/updates in one server-side deployment transaction. Missing
  declared secrets block apply before mutation; concurrent drift is refused;
  a definite rejection leaves no partial deployment. Rerunning against
  unchanged state is a no-op. `--idempotency-key` lets a retry after a lost
  response discover the original deployment outcome; a definite 4xx
  rejection is `api_error` (or `not_found`/`unauthorized` by status), an
  ambiguous connection loss is `daemon_unreachable`, both exit `1`.
- `status` is read-only and reports top-level status in precedence order:
  `failed`, `not-deployed`, `drifted`, `in-sync`. It includes repository
  deployment, per-pipeline deployed version versus local change, health
  (state, ready, stopped, queued/running/failed, waiting reasons, hint),
  drift, bounded queued/failed jobs, and open/interrupted transactions.

Example first-apply output for `python-etl-demo` on a fresh prod control
plane (runtime IDs and addresses vary; illustrative):

```text
applied project python-etl-demo in transaction workflow-prod-daemon-tx-987f6b6debeb
context: prod (127.0.0.1:51209)
  created repos: raw
  created pipelines:
    transform (v1)
  updated pipelines:
    (none)
```

Example no-op rerun:

```text
no changes: project python-etl-demo matches current state
context: prod (127.0.0.1:51209)
```

Example status after apply but before any input commit has been published:

```text
status: in-sync
project: python-etl-demo (sandman.yaml)
context: prod (127.0.0.1:51209)
repos:
  raw: deployed
pipelines:
  transform:
    deployed: v1; local change: noop (v1)
    health: state=running ready=false stopped=false queued=0 running=0 failed=0
    waiting: missing finished revision for input raw_files (raw@master): branch "master" has no head
    hint: sandman explain pipeline transform
drift: none
jobs: queued=0 running=0 failed=0
queued jobs: (none)
recent failures: (none)
transactions:
  open: none
  interrupted: (none)
```

After an explicit `put` triggers a successful job, `ready=true`, the
waiting line disappears, `last success` is populated, and status remains
`in-sync`. The JSON form carries the same report plus the top-level `context`
object; an example `apply --context prod --json` no-op result is:

```json
{
  "schemaVersion": 1,
  "project": "python-etl-demo",
  "file": "sandman.yaml",
  "noChanges": true,
  "createdRepos": [],
  "createdPipelines": [],
  "updatedPipelines": [],
  "context": {
    "name": "prod",
    "address": "127.0.0.1:51209",
    "project": "python-etl-demo",
    "authConfigured": false,
    "authSource": "none"
  }
}
```

The absence or presence of `transactionId`, `idempotencyKey`, `replayed`,
and other optional fields follows the apply contract in
[project-definition.md](../guides/project-definition.md) and
[json-contracts.md](../reference/json-contracts.md).

## Local-to-distributed walkthrough

This is the sequence exercised by the end-to-end workflow test. All
commands use flags implemented by the current CLI. Commands are shown from
inside the generated project directory.

1. **Scaffold and validate (offline)**

   ```sh
   sandman init python-etl python-etl-demo
   cd python-etl-demo
   sandman validate sandman.yaml
   ```

2. **Run locally in isolation**

   For a one-shot check with automatic clean stop:

   ```sh
   sandman dev --once
   ```

   Or for an interactive loop (local artifacts, logs, and `--context dev`
   status can be inspected while it runs):

   ```sh
   sandman dev   # Ctrl-C stops cleanly and exits 130
   ```

   In another terminal while `dev` is running, with the dev context pointing
   at the running port (the generated file uses `14242`):

   ```sh
   sandman plan sandman.yaml --context dev --json
   sandman status sandman.yaml --context dev --json
   ```

   Local artifacts are in the pipeline output repo on the dev control plane:

   ```sh
   sandman ls transform@master --addr 127.0.0.1:14242
   sandman get transform@master:summary.json --addr 127.0.0.1:14242
   sandman get transform@master:clean.csv --addr 127.0.0.1:14242
   ```

   For `python-etl`, `summary.json` is:

   ```json
   {
     "inputFiles": 1,
     "rowsRead": 5,
     "rowsWritten": 4,
     "totalAmount": 272.5
   }
   ```

   The dev job runs on worker `sandman-dev-python-etl-demo` with label `cpu`,
   and the dev daemon listens on loopback only with mDNS disabled.

3. **Start a second control plane and worker**

   On the same machine for a loopback test, using a separate state directory
   outside the project and free loopback ports:

   ```sh
   sandman daemon -name workflow-prod-daemon -port 14243 \
     -state /tmp/sandman-prod-state -bind 127.0.0.1 -no-mdns &
   sandman worker -control http://127.0.0.1:14243 \
     -name workflow-prod-worker -port 0 -label cpu &
   ```

   For a remote execution host on a trusted private network, see
   [installation.md](installation.md#deploy-a-project-to-a-distributed-control-plane)
   for `-advertise`, `SANDMAN_WORKER_TOKEN` on both ends, and mDNS or
   `sandman attach`/static `-control` discovery on routed hosts. Keep the
   advertised exec endpoint on the private network.

   Verify registration before proceeding:

   ```sh
   sandman nodes --addr 127.0.0.1:14243
   ```

4. **Add the `prod` context**

   Edit `.sandman/contexts.yaml` (user-owned, seeded once by `init`) to
   point `prod.address` at the second control plane and set `project` to
   `python-etl-demo`. Add `authUser` plus `authPasswordEnv` or
   `authPasswordFile` if that daemon enables HTTP Basic Auth. Do not put
   literal credentials in the file.

5. **Plan and apply to prod**

   ```sh
   sandman plan sandman.yaml --context prod --json
   sandman apply sandman.yaml --context prod --json
   ```

   Plan is read-only and expects to create repo `raw` and pipeline
   `transform` (v1). Apply creates them atomically. The prod daemon has no
   commits, jobs, or pipelines before this and no input branch head after
   it.

6. **Publish sample data explicitly and verify remote execution**

   ```sh
   sandman put data/orders.csv raw@master:orders.csv --addr 127.0.0.1:14243
   ```

   Wait for the job to reach `success`, then verify:

   ```sh
   sandman status sandman.yaml --context prod
   sandman ps --addr 127.0.0.1:14243
   sandman ls transform@master --addr 127.0.0.1:14243
   sandman get transform@master:summary.json --addr 127.0.0.1:14243
   sandman get transform@master:clean.csv --addr 127.0.0.1:14243
   sandman logs --job <job-id> --addr 127.0.0.1:14243
   ```

   Expected results:

   - `status --context prod` reports `status: in-sync`, `context: prod
     (<addr>)`, repo `raw` deployed, pipeline `transform` deployed at v1
     with `failed=0`, and no drift.
   - `ls transform@master` lists `clean.csv` and `summary.json`;
     `summary.json` matches the local dev output (`rowsWritten: 4`,
     `totalAmount: 272.5`), and `clean.csv` contains the four non-cancelled
     orders.
   - The job manifest attributes execution to the prod worker
     (`workflow-prod-worker`, kind `worker`, label `cpu`), not the prod
     daemon and not the dev worker.
   - `sandman logs --job <job-id>` succeeds; the template produces no stdout
     so the log may be empty. The prod daemon and worker logs (in their own
     state/log locations) name the job and worker.
   - A second `sandman apply sandman.yaml --context prod --json` is a no-op:
     `noChanges: true`, empty created/updated lists, unchanged job count, and
     unchanged output commit.

7. **Stop the second control plane cleanly**

   Send SIGTERM to the worker first, then the daemon, and wait for both to
   exit. Verify the daemon port and worker endpoint are released, and
   remember `dev` stops on Ctrl-C/SIGINT (exit `130`) or SIGTERM (exit
   `143`).

## Troubleshooting and diagnostics

| Symptom | Cause and fix |
| --- | --- |
| `init` conflict, exit `1` | Modified managed file, unmanaged path collision, project name mismatch, or `template_mismatch`. Inspect reported paths; `--force` replaces modified managed files only; seeded files stay `kept`; use a fresh directory for a different template. No files are written on conflict. |
| `init` missing template, exit `2` | Non-interactive invocation without a template (including `--json`). Pass one of the six names; prompts happen only on a TTY without `--json` or `--non-interactive`. |
| `dev`: `validation_failed` | Invalid `sandman.yaml`, a `.sandman`/`.sandman/dev` symlink escaping the project, missing sample directory/file from the manifest, invalid manifest, or missing primary pipeline. Fix the file or restore generated files; no child process starts. |
| `dev`: `prerequisite failed: docker is required ...` | A placed pipeline or GPU request requires a worker. The message names the placement labels and images and includes `class=<class>`, `root cause:`, and `remediation:`. Classes: `docker_cli_missing` (install Docker on `PATH`), `docker_daemon_unreachable` (start the Docker daemon), `docker_socket_permission_denied` (grant access to the Docker socket), `docker_image_missing` (image not local and registry unreachable; pre-pull/load it), `docker_registry_unavailable` (check registry access, credentials, or image reference), and `placement_unavailable` (GPU request with no local GPUs). Preflight fails before starting children. |
| `dev`: `startup failed` or `dev: apply`/`bootstrap`/`start primary pipeline` with `logs:` | The daemon or worker exited before ready, or apply/bootstrap/pipeline start failed. The error includes log tails when available and the daemon/worker/dev log paths plus an inspect/fix/re-run hint. Read `.sandman/dev/logs/daemon.log`, `worker.log`, and `dev.log`. |
| `dev` image not present locally | For a timed or offline run, pre-pull `python:3.12-slim` (for templates) or the configured image on the Docker host (`docker pull <image>`). When the local image is missing and the registry is reachable, preflight accepts it because Docker can pull it at run time; when the registry is unreachable, preflight fails with `docker_image_missing` and remediation to pull or load the image. |
| `dev` busy port | Explicit port held on `127.0.0.1` (`class=port_in_use`): use `--port 0` or another `--port N`; update `.sandman/contexts.yaml` dev address if `--context dev` clients must match. Long-running `dev` warns in its ready banner when the override differs from the context file. |
| `dev` lock error | One session per project. A dead recorded process is recovered automatically; an alive unverified pid is refused with the pid and manual cleanup step. Stop the active session or use a separate project. |
| `dev` stops: `child exited unexpectedly` | Daemon or worker died; the other child is stopped, lock cleaned, and the child's log tail is reported. Inspect `.sandman/dev/logs/daemon.log`, `worker.log`, and `dev.log`. |
| `--context` is `not_found` | `prod` is commented out in the seeded contexts file, the name is misspelled, or the contexts file is missing. Add the entry or pass `--contexts-file`. Error message lists available contexts. |
| `--context` is `validation_failed` | Malformed YAML, unknown field, duplicate key, literal credential, invalid `host:port`, project mismatch, both auth sources, or missing auth env/file. Fix before retrying; no network request is sent. |
| `--context` with `--addr`/`--auth-*` exits `2` | Context selection and explicit address/auth flags are mutually exclusive. Remove one side. |
| `apply` refuses missing secrets | Declare names in `sandman.yaml`, create values out of band with `sandman secret create <name> <json|->`, then apply again. Never put secret values in project or context files. |
| `apply` reports drift | Live state changed since the plan, or another actor modified declared pipelines/repos. Re-run `plan` to inspect, then apply once the drift is understood; apply is transactional and never deletes undeclared resources. |
| `apply` ambiguous response | Connection loss or EOF: retry with the same `--idempotency-key` so the daemon discovers the original deployment outcome instead of duplicating it. The error message names the key. |
| `status` says `in-sync` but waiting for input | The pipeline is deployed and healthy, but its input branch has no finished head. Publish input data explicitly with `sandman put` (sample data is never auto-uploaded to prod). |
| Remote job stays queued | Verify a worker with the required label is registered (`sandman nodes --addr <addr>`) and reachable; see [installation.md](installation.md#deploy-a-project-to-a-distributed-control-plane) and [worker-placement.md](../operations/worker-placement.md). Check `status` waiting reasons and `sandman explain pipeline <name>`. |
| 401/403 or `unauthorized` | Control plane Basic Auth is enabled. Use a context with `authUser` plus `authPasswordEnv`/`authPasswordFile`, or pass `--auth-user` and `--auth-password-file` to non-project commands. For off-host worker registration and `/exec`, see [authentication.md](../operations/authentication.md#worker-token-optional-default-off). |
| Logs empty for a successful job | Template transforms emit no stdout. Use `sandman ps`/`sandman status`, the output commit from `get`, and `.sandman/dev/logs/*` for dev; job execution is still recorded in the manifest. |

## Command reference

| Command | Purpose | Key flags |
| --- | --- | --- |
| `sandman init [template] [directory]` | scaffold one of six templates offline | `--name`, `--force`, `--json`, `--non-interactive` |
| `sandman validate <file>` | validate `sandman.yaml` offline | `--json` |
| `sandman dev [sandman.yaml]` | isolated local control plane, worker, apply, sample bootstrap, pipeline, watch | `--port`, `--worker-port`, `--once`, `--clean`, `--timeout`, `--runner`, `--json` |
| `sandman plan <file>` | read-only plan against live state | `--context`, `--environment`, `--contexts-file`, `--json` |
| `sandman apply <file>` | transactional apply of repos/pipelines | `--context`, `--environment`, `--contexts-file`, `--idempotency-key`, `--json` |
| `sandman status <project>` | project status, drift, health, recent failures | `--context`, `--environment`, `--contexts-file`, `--json` |
| `sandman workspace migrate-contexts [<sandman.yaml>]` | generate `.sandman/workspace.yaml` bindings from contexts without rewriting contexts | `--dry-run`, `--force`, `--workspace`, `--environment-map`, `--contexts-file`, `--bindings-file`, `--apply`, `--json` |
| `sandman workspace health <workspace> <environment>` | derived read-only health for one environment (filtered pipelines, queue, deliveries, quota, storage, alerts) | `--json` |
| `sandman daemon` | control plane (default port 4242, all interfaces, mDNS) | `-state`, `-port`, `-name`, `-runner`, `-bind`, `-no-mdns`, `-auth-user`, `-auth-password`, `-auth-password-file` |
| `sandman worker` | execution host | `-control`, `-name`, `-port`, `-advertise`, `-label`, `-gpu`, `-auth-user`, `-auth-password`, `-auth-password-file` |
| `sandman put <src>... <repo@branch:path>` | upload data, one commit per transfer | `--addr`, `--auth-*`, `--append`, `--sha256`, `--resumable` |
| `sandman ls [repo@branch[:path]]` | list repos or files | `--addr`, `--json` |
| `sandman get <repo@branch:path>` | read a file to stdout or `-o` | `--addr`, `-o/--output` |
| `sandman logs [pipeline-or-job]` | job and pipeline logs | `--job`, `--pipeline`, `--follow`, `--since`, `--addr` |
| `sandman ps [pipeline]` | list jobs | `--state`, `--input-commit`, `--json`, `--addr` |
| `sandman nodes` | list registered hosts (placement labels, addresses) | `--addr`, `--json`, `--local` |
