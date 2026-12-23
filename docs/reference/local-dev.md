# Local dev environment

Status: Stable — current `sandman dev` isolation, preflight, watch, lifecycle, and JSON event contract.

For the first-run walkthrough see
[quickstart.md](../getting-started/quickstart.md); for template layout and
`init` see [templates.md](templates.md); for symptom fixes see
[troubleshooting.md](../operations/troubleshooting.md); for shared JSON rules
see [json-contracts.md](json-contracts.md). Distributed deployment and remote
workers are in
[installation.md](../getting-started/installation.md#deploy-a-project-to-a-distributed-control-plane).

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

