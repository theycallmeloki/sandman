# Quickstart: run, inspect, and investigate a local project

Status: Stable — local-first walkthrough from an empty directory through a completed run, revision comparison, failed quality, blocked promotion, recovery, and successful rerun.

This walkthrough is one continuous story over the `python-etl` customer-orders
sample: generate a project, run it locally, inspect the output, modify an
order, rerun, explain the repeated work, compare revisions, add a failing
quality gate, inspect the blocked promotion, then correct the quality
expectation, rerun successfully, and confirm the recovered output before
continuing to deployment. For the run-once form (`sandman init` ->
`sandman validate` -> `sandman dev --once`) and the two-journey overview, see
[README: Run your first pipeline](../../README.md#run-your-first-pipeline).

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
- `jq` to capture job and commit ids below; you can instead read the same values
  from the indented JSON and set the shell variables manually.

## 1. Generate and run

From an empty directory, start the explore-interactively session in terminal 1
and leave it running (Ctrl-C stops cleanly); for the run-once form, use
`sandman dev --once` as shown in the
[README](../../README.md#run-your-first-pipeline):

<!-- walkthrough: generate-run -->
```sh
sandman init python-etl python-etl-demo
cd python-etl-demo
sandman validate sandman.yaml
sandman dev
```

`init` creates the seven project files (including `sandman.yaml` and
`data/orders.csv`) plus the four optional monthly fixtures under
`data/orders/`, `validate` checks them offline, and `dev` starts an isolated
loopback control plane and local `cpu` worker, publishes the sample files
(including `raw@master:orders.csv`), applies the project, and runs `transform`.
Expect the banner and job lines:

```text
project: python-etl-demo (/home/you/python-etl-demo)
context: dev (127.0.0.1:14242)
dashboard: http://127.0.0.1:14242/
worker: sandman-dev-python-etl-demo labels=cpu
primary pipeline: transform
bootstrap: published=1 skipped=0 createdRepos=0
applied: transaction ... createdRepos=1 createdPipelines=1 updatedPipelines=0
job <job-id> transform running
job <job-id> transform success output=<commit-1>
```

Exit `0` from `dev --once` means the job and cleanup succeeded; `dev` keeps
the session up and watches `sandman.yaml` and `data/`. Dev-owned state and logs
stay under `.sandman/dev/` (gitignored).

## 2. Inspect the first revision

In terminal 2, from the same project directory:

<!-- walkthrough: inspect-first -->
```sh
ADDR=127.0.0.1:14242
sandman ls transform@master --addr "$ADDR"
sandman get transform@master:summary.json --addr "$ADDR"
sandman investigate transform@master --addr "$ADDR"
JOB1=$(sandman ps transform --addr "$ADDR" --json | jq -r '[.[] | select(.state=="success")] | sort_by(.finished) | .[0].id')
COMMIT1=$(sandman ps transform --addr "$ADDR" --json | jq -r '[.[] | select(.state=="success")] | sort_by(.finished) | .[0].outputCommit')
```

Expected outcomes:

- `ls` lists `clean.csv` and `summary.json` with sizes.
- `get` prints `{"inputFiles": 1, "rowsRead": 5, "rowsWritten": 4, "totalAmount": 272.5}`.
- `investigate` prints the nine-stage journey with `complete: false`,
  `gaps: 2`, and `stages: 9 (ok=4 attention=0 unknown=2 not_applicable=3 blocked=0)`:
  quality is `unknown` (no quality policy or report exists), comparison is
  `unknown` (no base revision on the first run), and promotion is `ok` for
  the current `transform@master` head. The two gaps name the missing cost
  estimate and quality evidence; nothing is reported as `ok` without evidence.

## 3. Modify an order and rerun

With `sandman dev` still running, mark an order paid and append one more:

<!-- walkthrough: modify-order -->
```sh
perl -pi -e 's/1002,globex,89\.00,pending/1002,globex,89.00,paid/' data/orders.csv
echo "1006,initech,10.00,paid" >> data/orders.csv
```

The dev watcher publishes a new immutable commit to `raw@master` and starts a
new `transform` job for the unchanged pipeline version. Wait for the next
`job ... transform success output=<commit-2>` line in terminal 1, then:

<!-- walkthrough: capture-rerun -->
```sh
sandman get transform@master:summary.json --addr "$ADDR"
JOB2=$(sandman ps transform --addr "$ADDR" --json | jq -r '[.[] | select(.state=="success")] | sort_by(.finished) | .[-1].id')
COMMIT2=$(sandman ps transform --addr "$ADDR" --json | jq -r '[.[] | select(.state=="success")] | sort_by(.finished) | .[-1].outputCommit')
```

Expected summary: `inputFiles: 1`, `rowsRead: 6`, `rowsWritten: 5`,
`totalAmount: 282.5`.

## 4. Explain repeated work and compare revisions

<!-- walkthrough: explain-compare -->
```sh
sandman explain job "$JOB2" --addr "$ADDR"
sandman compare "transform@$COMMIT1" "transform@$COMMIT2" --addr "$ADDR"
```

Expected outcomes:

- `explain job` shows the observed execution facts (pipeline `transform`
  version 1, input commit, output commit, worker, image digest) and an
  `incremental` block with `counts: total=1 processed=1 ... skipped=0` and
  `by reason: cache_miss_input_changed=1`; the datum is `processed` with
  `previousJob=<job-1>` and `provenance=observed`. Transfer-cache counts are
  explicitly unavailable because no worker transfer-cache evidence is
  recorded for this job.
- `compare` reports `changes: status=changed` with `modified=2` (`clean.csv`
  and `summary.json`), `inputs: status=changed` for `raw_files` from the old
  input commit to the new one, `quality: status=not_applicable` with
  `reason no_quality_evidence`, and `cost: status=unknown` with explicit
  `cost_estimate_unavailable` gaps rather than a fabricated zero. Promotion
  stays `eligible` for the successful head.

## 5. Simulate failed quality and blocked promotion

Add a quality gate that the two-file output cannot satisfy. In `sandman.yaml`,
under the `transform` pipeline (for example next to `placement: cpu`), add:

<!-- walkthrough: quality-gate -->
```yaml
    quality:
      minFiles: 3
```

The dev watcher validates and applies the new pipeline version, then runs a
job that fails the quality gate. If the watcher has not applied it, run
`sandman apply sandman.yaml --context dev` explicitly. Wait for the failure
line in terminal 1:

```text
job <job-id> transform failure output=<commit-3> reason=quality gate failed: output quarantined at quarantine@master:.quarantine (commit <quarantine-commit>): failed checks: minFiles (output has 2 file(s); at least 3 required)
```

Capture the failed job and its abandoned output commit, then inspect them:

<!-- walkthrough: quality-promotion -->
```sh
JOB3=$(sandman ps transform --addr "$ADDR" --json | jq -r '[.[] | select(.state=="failure")] | sort_by(.finished) | .[-1].id')
FAILED=$(sandman ps transform --addr "$ADDR" --json | jq -r '[.[] | select(.state=="failure")] | sort_by(.finished) | .[-1].outputCommit')
sandman explain job "$JOB3" --addr "$ADDR"
sandman investigate "transform@$FAILED" --addr "$ADDR"
sandman promote plan "transform@$FAILED" --to transform@master --addr "$ADDR"
```

Expected outcomes:

- `explain job` reports `state: failure`, `outcome=failed`,
  `publication=quarantined/abandoned`, `promotion: blocked`, and a `recovery`
  block naming the failure, the abandoned output commit, the preserved
  quarantine commit, and no automatic retry action.
- `investigate` reports `stage job`, `stage quality`, and `stage promotion`
  as `blocked`; `stage comparison` as `unknown` with explicit gaps;
  `stage recovery_rollback` as `ok` with replay and rollback links; and
  `complete: false` with the remaining cost-estimate gaps. Missing evidence
  is never converted to `ok`.
- `promote plan` exits `1` and prints `applyable=false` with
  `blocking: validation_failed: required validation checks failed
  (minFiles, producer:<job-id>)` and `classification=quality_rejected`;
  the failed revision cannot become promotable by accident. This walkthrough
  does not rewrite history or apply the blocked plan; the next section
  corrects the quality expectation, reruns, and confirms the successful output
  before continuing to deployment.

## 6. Recover and confirm a promotable revision

The failed revision from step 5 stays quarantined and the blocked plan is not
applied. Correct the quality expectation to match the two-file output and let
the dev watcher compare the rerun against a passing gate. In `sandman.yaml`,
change `minFiles: 3` to `minFiles: 2` wherever you added the gate:

<!-- walkthrough: quality-recovery -->
```sh
perl -pi -e 's/minFiles: 3/minFiles: 2/' sandman.yaml
```

The watcher validates and applies the updated pipeline version, then runs a
new `transform` job for the unchanged input head. If it has not applied the
change, run `sandman apply sandman.yaml --context dev` explicitly. Wait for the
new success line in terminal 1:

```text
job <job-id> transform success output=<recovered-commit>
```

Capture the recovered successful output and confirm it before continuing:

<!-- walkthrough: quality-recovery-verify -->
```sh
RECOVERED=$(sandman ps transform --addr "$ADDR" --json | jq -r '[.[] | select(.state=="success")] | sort_by(.finished) | .[-1].outputCommit')
sandman get "transform@$RECOVERED:summary.json" --addr "$ADDR"
sandman investigate "transform@$RECOVERED" --addr "$ADDR"
```

Expected outcomes:

- `get` prints the successful rerun summary: `inputFiles: 1`, `rowsRead: 6`,
  `rowsWritten: 5`, `totalAmount: 282.5`.
- `investigate` reports `stage job` and `stage quality` as `ok` (the
  `minFiles: 2` gate passes) and `stage promotion` as `attention` with
  `applyable=true` and `blocking=0`, plus one non-blocking warning for the
  retained abandoned output; missing cost evidence still appears as explicit
  gaps rather than `ok`.
- `transform@master` now points at this recovered successful commit, with a
  quality-passing `sandman.yaml`; the failed revision and its quarantined
  output remain preserved for audit.

Only after this recovered output is confirmed, continue to deployment:
[progression-guide.md](progression-guide.md#2-distributed-progression-deploy-to-a-fresh-control-plane-and-publish-inputs)
separates the local progression in the existing dev repository from deploying
the project to a fresh distributed control plane, publishing inputs explicitly,
and promoting or rolling back remote revisions.

## Optional: partial reuse across monthly orders

The template also ships optional monthly fixtures under `data/orders/`
(`january.csv`, `february.csv`, `march.csv`, `april.csv`). The default
`/*.csv` glob ignores them, so the walkthrough above is unchanged.

Each `sandman dev` session owns the loopback port it binds and the isolated
state directory of the project it started in (`.sandman/dev/`); it does not
serve the sibling project. Before starting the optional monthly project:

1. Stop the `python-etl-demo` session with Ctrl-C in terminal 1 and wait for
   its cleanup line (`cleanup: daemonStopped=true workerStopped=true`) so the
   default `14242` port is released.
2. Return to the parent directory (`cd ..`) so the new project is created
   beside `python-etl-demo`, not inside it.
3. Create the project and point its input glob at `/orders/*.csv`:

<!-- walkthrough: partial-reuse-setup -->
```sh
sandman init python-etl python-etl-partial
cd python-etl-partial
perl -pi -e 's#glob: "/\*\.csv"#glob: "/orders/*.csv"#' sandman.yaml
sandman validate sandman.yaml
```

4. Start the new session with `sandman dev --port 14244` in terminal 1 and
   use its new banner address `127.0.0.1:14244` in terminal 2 (or pass
   `--port 0` and copy the ephemeral address from the banner). Using a
   distinct port makes the new address explicit and avoids accidentally
   querying an old daemon if a previous session is still stopping.

The first job runs four datums and writes `clean/orders/<month>.csv` plus
`summary/orders/<month>.json` for each month; for example
`summary/orders/january.json` reports `inputFiles: 1`, `rowsRead: 2`,
`rowsWritten: 2`, and `totalAmount: 155.5`. In terminal 2, capture the first
revision, edit only March, and inspect the next run:

<!-- walkthrough: partial-reuse-before -->
```sh
ADDR=127.0.0.1:14244
COMMIT1=$(sandman ps transform --addr "$ADDR" --json | jq -r '[.[] | select(.state=="success")] | sort_by(.finished) | .[-1].outputCommit')
```

<!-- walkthrough: partial-reuse-edit -->
```sh
perl -pi -e 's/4002,globex,30\.00,pending/4002,globex,35.00,pending/' data/orders/march.csv
```

Wait for the next `job ... transform success` line, then:

<!-- walkthrough: partial-reuse-observe -->
```sh
JOB2=$(sandman ps transform --addr "$ADDR" --json | jq -r '[.[] | select(.state=="success")] | sort_by(.finished) | .[-1].id')
COMMIT2=$(sandman ps transform --addr "$ADDR" --json | jq -r '[.[] | select(.state=="success")] | sort_by(.finished) | .[-1].outputCommit')
sandman get transform@master:summary/orders/march.json --addr "$ADDR"
sandman explain job "$JOB2" --addr "$ADDR"
sandman compare "transform@$COMMIT1" "transform@$COMMIT2" --addr "$ADDR"
sandman diff "transform@$COMMIT1" "transform@$COMMIT2" --addr "$ADDR"
sandman trace transform@master:clean/orders/march.csv --addr "$ADDR"
```

Expected outcomes:

- `summary/orders/march.json` has `inputFiles: 1`, `rowsRead: 2`,
  `rowsWritten: 2`, and `totalAmount: 245`; January, February, and April
  summaries are unchanged.
- `explain job` reports `counts: total=4 processed=1 recovered=0 failed=0
  skipped=3 remaining=0` and `by reason:` includes
  `cache_miss_input_changed=1`; January, February, and April are `skipped`
  with `live_dedup_hit`, while March is `processed` with
  `cache_miss_input_changed` and `provenance=observed`.
- `compare` reports `changes: status=changed` with `modified=2` and
  `unchanged=6`, and `inputs: status=changed`. `diff` lists only
  `clean/orders/march.csv` and `summary/orders/march.json`.
- `trace transform@master:clean/orders/march.csv` names datum and input
  `orders/march.csv`, plus the job that produced the March outputs.

## Verify offline

`make test-local-first-smoke` runs the documented `init` -> `validate` ->
`dev --once` path with a docker CLI shim, isolated `HOME`/state, and no real
Docker or network (requires `python3`). The investigation walkthrough is
covered by the acceptance tests wired into `scripts/acceptance/manifest.json`.

## Next steps

- **Optional partial reuse:** [templates.md](../reference/templates.md#templates)
  describes the monthly fixture layout and the per-datum output paths.
- **All documentation:** [documentation-catalogue.md](../reference/documentation-catalogue.md)
  is the generated index of every active guide, reference, operation,
  architecture, connector, example, ADR, and contributor page.
- **Investigation contract:** [dataset-analysis.md](../guides/dataset-analysis.md),
  [revision-comparison-and-promotion.md](../guides/revision-comparison-and-promotion.md),
  [quality-gates.md](../reference/quality-gates.md), and
  [failure-recovery.md](../guides/failure-recovery.md).
- **Full local reference:** [templates.md](../reference/templates.md) (templates,
  `init`), [local-dev.md](../reference/local-dev.md) (`dev` flags, watch, logs,
  JSON events), [deployment-contexts.md](../reference/deployment-contexts.md)
  (contexts, bindings), and [troubleshooting.md](../operations/troubleshooting.md)
  (symptom fixes); [local-workflows.md](local-workflows.md) maps them.
- **Guided progression:** [progression-guide.md](progression-guide.md) continues
  from this recovered quickstart state to local versus distributed progression,
  explicit input transfer, remote promotion, and rollback.
- **Project and JSON contracts:** [project-definition.md](../guides/project-definition.md)
  defines `sandman.yaml`; [json-contracts.md](../reference/json-contracts.md)
  defines JSON output, error envelopes, and exit codes.
- **Deploy elsewhere:** [installation.md](installation.md#deploy-a-project-to-a-distributed-control-plane)
  covers `plan`/`apply`, remote workers, discovery, and explicit `sandman put`;
  [workspace-model.md](../concepts/workspace-model.md) and
  [promotion.md](../guides/promotion.md) cover bindings and `sandman promote`.
