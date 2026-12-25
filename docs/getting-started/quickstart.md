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

These are tutorial dependencies for the commands in this walkthrough, not
additional Sandman core install requirements; the install contract is in
[installation.md](installation.md#requirements).

| Dependency | Used for | Notes |
| --- | --- | --- |
| `sandman` on `PATH` | Every walkthrough command | Built or installed binary; `init` and `validate` need no Docker. See [installation.md](installation.md#install-the-binary). |
| Docker CLI and a reachable daemon | `sandman dev` container execution | Templates declare `placement: cpu`; `dev` checks `docker version` and otherwise exits `1` before starting any child with a `prerequisite failed` message naming labels, images, cause, and remediation. |
| `python:3.12-slim` image | Template transform container | Pullable from a registry, or pre-pulled for offline runs. |
| `jq` | Capturing job and commit ids below | Optional: read the same values from the indented JSON and set the shell variables manually. |
| `perl` or an editor | In-place edits of `data/orders.csv` and `sandman.yaml` | The `perl -pi -e ...` lines can be replaced with an editor; the resulting edited text is what matters. |
| Bash-compatible shell | Walkthrough shell blocks | Uses variable assignment, `$(...)` command substitution, pipes, redirection, and later background jobs plus `kill`/`wait`. |

Also required: Linux or macOS, a fresh project directory with no prior
`.sandman/dev/`, and loopback port `14242` free (or pass `--port 0` for an
ephemeral port or `--port N`; `dev` binds `127.0.0.1` only).

### Remaining environment assumptions

- The binary-download commands in [README.md](../../README.md#installation) and
  [installation.md](installation.md#install-the-binary) additionally need
  `curl`, `mktemp`, `install`, and `sha256sum` or `shasum`; `init`, `validate`,
  and `dev` do not need them.
- `make` and Go 1.26.5 are needed only for a source build or service-managed
  install, not for a workflow that already has the binary.
- `python3` is needed only for the offline automated checks
  (`make test-local-first-smoke` and acceptance tests), not for the user
  walkthrough itself.
- Basic POSIX shell utilities used by the snippets (`echo`, `mkdir`, `rm`)
  are assumed; `systemctl`/`launchctl` and `sudo` appear only in the
  service-managed installation sections of
  [installation.md](installation.md#service-managed-installation).
- No `git`, `kubectl`, cloud CLI, database client, broker, or network access
  for the transforms is required; network access is only needed to pull
  `python:3.12-slim` when it is not already present.
- The distributed progression in [progression-guide.md](progression-guide.md)
  adds background jobs, PID capture, `kill`/`wait`, `rm`, and loopback port
  `14243`; it uses the same Bash-compatible shell, `jq`, Docker, and image.
  The optional monthly exercise additionally uses loopback port `14244` and
  the same `jq`/`perl`-or-editor dependencies.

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

The `python-etl` template also seeds optional monthly fixtures under
`data/orders/`; the default `/*.csv` glob ignores them, so the walkthrough
above is unchanged. For the full monthly partial-reuse exercise—session
handoff, per-datum outputs, editing only March, and expected
`explain`/`compare`/`diff`/`trace` results—see the
[optional monthly partial-reuse exercise](../reference/templates.md#optional-monthly-partial-reuse-exercise).
It uses the same tutorial dependencies plus the new project session on
loopback port `14244`.

## Verify offline

`make test-local-first-smoke` runs the documented `init` -> `validate` ->
`dev --once` path with a docker CLI shim, isolated `HOME`/state, and no real
Docker or network (requires `python3`). The investigation walkthrough is
covered by the acceptance tests wired into `scripts/acceptance/manifest.json`.

## Next steps

- **Optional partial reuse:** [templates.md](../reference/templates.md#optional-monthly-partial-reuse-exercise)
  owns the monthly fixture layout, per-datum output paths, and full exercise.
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
