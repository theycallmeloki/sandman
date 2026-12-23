# Quickstart: run your first project locally

Status: Stable — local-first first-run journey from an empty directory to a completed pipeline run.

`sandman init` scaffolds one of six offline templates, `sandman validate` checks
`sandman.yaml` strictly offline, and `sandman dev --once` runs the primary
pipeline once in an isolated local environment, then stops cleanly. No daemon is required.

## Prerequisites

- Linux or macOS with `sandman` on `PATH` (`make build`, or see
  [installation.md](installation.md#install-the-binary)); `init` and `validate` need no Docker.
- Docker CLI with a reachable daemon for `sandman dev`. Templates declare
  `placement: cpu`, so `dev` checks `docker version`, runs the pipeline on a local
  worker container, and otherwise exits `1` before starting any child with a
  `prerequisite failed` message naming labels, images, cause, and remediation.
- The template image `python:3.12-slim` pullable from a registry, or pre-pulled
  for offline runs.
- Loopback port `14242` free, or pass `--port 0` (ephemeral) or `--port N`
  (`dev` binds `127.0.0.1` only). Use a fresh directory with no prior `.sandman/dev/`.

## Run it

From an empty directory:

```sh
sandman init python-etl python-etl-demo
cd python-etl-demo
sandman validate sandman.yaml
sandman dev --once
```

Each command exits `0`. `init` creates seven project files (including
`sandman.yaml` and `data/orders.csv`); `validate` checks it locally; `dev --once`
publishes the sample input to `raw@master`, applies the project, runs
`transform` to success, and stops everything (default wait `5m`, `--timeout`).

## Expected output

Absolute paths and runtime IDs vary. `sandman init` lists the created files
(abbreviated here) and prints:

```text
Initialized python-etl project python-etl-demo in /home/you/python-etl-demo
Sample data:
  raw@master:orders.csv
Next steps:
  cd /home/you/python-etl-demo
  sandman dev --once
```

`sandman validate sandman.yaml` prints (abbreviated here):

```text
ok: sandman.yaml
  project:   python-etl-demo (sandman/v1)
  repos:     1
  inputs:    1
  pipelines: 1
```

`sandman dev --once` prints six progress phases followed by the summary and
output location (abbreviated here):

```text
phase 1/6 preflight: checking project and prerequisites
phase 2/6 start: launching local control plane at 127.0.0.1:14242 and worker sandman-dev-python-etl-demo labels=cpu
job: <job-id> transform success output=<output-commit>
cleanup: daemonStopped=true workerStopped=true stateRemoved=false
output: transform@master commit <output-commit> files=clean.csv, summary.json
```

Exit `0` means the job and cleanup succeeded. Dev-owned state and logs stay
under `.sandman/dev/` (gitignored); the lock and session files are removed, and
`--clean` removes dev-owned paths on clean exit. `--json` emits one `DevSummary`
document instead of progress lines.

## Verify the quickstart offline

`make test-local-first-smoke` runs `init` -> `validate` -> `dev --once` with a
docker CLI shim, isolated `HOME`/state, and no real Docker or network (requires
`python3`).

## Next steps

- **All documentation:** [documentation-catalogue.md](../reference/documentation-catalogue.md)
  is the generated index of every active guide, reference, operation,
  architecture, connector, example, ADR, and contributor page.
- **Full local reference:** [templates.md](../reference/templates.md) (templates,
  `init`), [local-dev.md](../reference/local-dev.md) (`dev` flags, watch, logs,
  JSON events), [deployment-contexts.md](../reference/deployment-contexts.md)
  (contexts, bindings), and [troubleshooting.md](../operations/troubleshooting.md)
  (symptom fixes); [local-workflows.md](local-workflows.md) maps them.
- **Guided progression:** [progression-guide.md](progression-guide.md) walks
  from this run through inspection, edits, lineage, workers, and promotion.
- **Project and JSON contracts:** [project-definition.md](../guides/project-definition.md)
  defines `sandman.yaml`; [json-contracts.md](../reference/json-contracts.md)
  defines JSON output, error envelopes, and exit codes.
- **Deploy elsewhere:** [installation.md](installation.md#deploy-a-project-to-a-distributed-control-plane)
  covers `plan`/`apply`, remote workers, discovery, and explicit `sandman put`;
  [workspace-model.md](../concepts/workspace-model.md) and
  [promotion.md](../guides/promotion.md) cover bindings and `sandman promote`.
