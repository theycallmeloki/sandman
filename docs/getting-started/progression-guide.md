# Progression guide: local run to promoted revision

This guide walks one concrete path through the current CLI:

1. run a template project locally;
2. inspect its output, job record, and dashboard;
3. modify the input and re-run;
4. inspect provenance, lineage, and execution differences;
5. add a worker to a control plane; and
6. promote a successful dataset revision and preview its rollback.

It is a workflow map, not a new reference. The contracts live in
[quickstart.md](quickstart.md), [local-workflows.md](local-workflows.md),
[promotion.md](../guides/promotion.md), [rollback-runbook.md](../operations/rollback-runbook.md), and
[worker-placement.md](../operations/worker-placement.md).

The commands were exercised against the CLI built from commit `08169a1` on
one loopback host with Docker available. Runtime IDs, commit ids, paths, and
ports vary. Steps marked **[deployment-only]** need a second host or a
long-lived control plane and were not executed here; the local equivalents
that were executed are shown alongside them.

## Prerequisites and scope

- Linux or macOS with a built or installed `sandman` binary on `PATH`
  (`make build` produces `./sandman`).
- Docker CLI and daemon running for the templates, because every template
  declares `placement: cpu`. The template image `python:3.12-slim` must be
  present locally or pullable (first pull needs network).
- Loopback port `14242` free for `sandman dev` (or pass `--port 0`). `dev`
  binds loopback only, disables mDNS, and keeps all runtime state under the
  project's `.sandman/dev/`.
- A trusted private network for any multi-host step. Sandman assumes one team
  on a private LAN, not a multi-tenant cluster; see
  [product-positioning.md](../concepts/product-positioning.md).
- `jq` is used in a few examples to extract JSON fields; it is optional and
  you can read the same fields from the indented JSON output.

Two distinct operations are easy to confuse:

- **Deploying a project definition** to another control plane is
  `sandman apply sandman.yaml --context <name>`.
- **Promoting a dataset revision** is `sandman promote`, which moves a branch
  pointer to an existing finished revision in the same repository. It never
  creates a commit or crosses repositories.

There is no top-level `sandman provenance` or `sandman dataset` verb in the
current CLI. Provenance and dataset inspection use `sandman lineage`,
`sandman trace`, `sandman diff`, `sandman job inspect|reproduce|compare`, the
dashboard dataset page ([dataset-exploration.md](../guides/dataset-exploration.md)),
and the read-only API.

## 1. Local run

From an empty directory:

```sh
sandman init python-etl python-etl-demo
cd python-etl-demo
sandman validate sandman.yaml
sandman dev --once
```

Expected observations for `python-etl`:

- `init` creates seven files (`sandman.yaml`, `README.md`, `.gitignore`,
  `data/orders.csv`, and `.sandman/{contexts.yaml,template.json,workspace.yaml}`)
  and maps `raw@master:orders.csv`.
- `validate` exits `0` and prints `ok: sandman.yaml` with one repo, one
  input, one image, zero resources/secrets, and one pipeline.
- `dev --once` prints six phases, starts a loopback control plane and the
  `sandman-dev-python-etl-demo` worker with label `cpu`, bootstraps
  `raw@master`, applies the project, runs `transform` to `success`, and stops
  both children cleanly.
- The output line names `transform@master` and files `clean.csv, summary.json`,
  for example:

  ```text
  job: sandman-dev-python-etl-demo-daemon-<id> transform success output=<commit>
  cleanup: daemonStopped=true workerStopped=true stateRemoved=false
  output: transform@master commit <commit> files=clean.csv, summary.json
  ```

- `summary.json` for the sample input is:

  ```json
  {
    "inputFiles": 1,
    "rowsRead": 5,
    "rowsWritten": 4,
    "totalAmount": 272.5
  }
  ```

`dev --once` exits `0` only when the job succeeds and cleanup succeeds. It
stops the daemon, so inspect during a long-running `sandman dev` session.
`--clean` removes dev-owned state and logs on clean exit; without it, state
and logs remain under `.sandman/dev/`.

## 2. Inspect output

Start the interactive loop in one terminal from the project directory:

```sh
sandman dev
```

Keep it running (`Ctrl-C` stops cleanly and exits `130`). In a second
terminal from the same directory, inspect the output repository and project
status:

```sh
sandman ls transform@master --addr 127.0.0.1:14242
sandman get transform@master:summary.json --addr 127.0.0.1:14242
sandman get transform@master:clean.csv --addr 127.0.0.1:14242
sandman status sandman.yaml --context dev
sandman ps transform --addr 127.0.0.1:14242 --json
```

Expected observations:

- `ls` lists `clean.csv` and `summary.json` with sizes.
- `get` prints the JSON summary above and the four non-cancelled rows.
- `status` reports `status: in-sync`, `context: dev (127.0.0.1:14242)`,
  `raw: deployed`, `transform` at `v1`, `failed=0`, and no drift.
- `ps --json` returns a job array; the successful job carries its `id`, input
  `inputCommits`, `outputCommit`, `state`, `worker`, and `imageDigest`.
- The dashboard is served at `http://127.0.0.1:14242/`. The dataset page for
  this revision is at
  `http://127.0.0.1:14242/#/datasets/transform/master/lineage`.
- A successful template job's log may be empty because the transform prints
  nothing. The job record, manifest, and output commit are the evidence:

  ```sh
  sandman logs --job <job-id> --addr 127.0.0.1:14242
  ```

If `dev` was started with a non-default `--port`, replace `14242` or edit the
`dev` context; `dev` warns when the override differs from
`.sandman/contexts.yaml`.

## 3. Modify and re-run

With `sandman dev` still running, edit `data/orders.csv` in the project.
For example, mark order `1002` as `paid` and append one row:

```sh
sed -i 's/1002,globex,89.00,pending/1002,globex,89.00,paid/' data/orders.csv
echo "1006,initech,10.00,paid" >> data/orders.csv
```

The dev watcher notices the change, publishes a new immutable commit to
`raw@master`, and triggers a new `transform` job for the unchanged pipeline
version. Deletions are not propagated by watch, and edits are debounced and
serialized.

Observe the new job and output:

```sh
sandman ps transform --addr 127.0.0.1:14242
sandman get transform@master:summary.json --addr 127.0.0.1:14242
```

With the example edit, the new summary is:

```json
{
  "inputFiles": 1,
  "rowsRead": 6,
  "rowsWritten": 5,
  "totalAmount": 282.5
}
```

Editing `sandman.yaml` instead validates the file and applies a new deployment
through the normal project transaction path; a changed pipeline definition
creates a new pipeline version. An invalid edit keeps the last good
deployment and prints `reload: invalid`. Removing a pipeline from
`sandman.yaml` is not applied by watch; run an explicit `sandman apply`.

## 4. Inspect lineage, provenance, and comparison

Use the two successful jobs and output commits from steps 1 and 3 as `<job-1>`,
`<job-2>`, `<commit-1>`, and `<commit-2>`. A compact way to collect them is:

```sh
sandman ps transform --addr 127.0.0.1:14242 --json \
  | jq -r 'sort_by(.started)[] | [.id, .outputCommit, .state] | @tsv'
```

### Job record and reproducibility manifest

```sh
sandman job inspect <job-1> --addr 127.0.0.1:14242
sandman job reproduce <job-1> --addr 127.0.0.1:14242
sandman job reproduce <job-1> --addr 127.0.0.1:14242 --export manifest.json
```

Expected observations:

- `job inspect` shows pipeline version, input/output commits, image digest,
  worker, output commit, and the persisted revision assessment. Templates
  declare no quality policy, so it includes the warning
  `quality_policy_absent: no quality policy was declared; quality evidence is
  not required`.
- `job reproduce` writes one versioned JSON manifest to stdout (or to
  `--export`): pipeline version and ref, input bindings and commits, output
  commit, image digest, worker identity/kind/labels, runtime, transform, and
  datum results.

### Lineage and per-file trace

```sh
sandman lineage transform@master --addr 127.0.0.1:14242 --json
sandman lineage transform@<commit-2> --addr 127.0.0.1:14242 --json
sandman trace transform@master:summary.json --addr 127.0.0.1:14242 --json
```

Expected observations:

- `lineage` returns `complete: true`, `gaps: []`, a node for the output commit
  and its input commit, the input commit in `provenance`, and a
  `producerJob` naming the pipeline version, worker
  (`sandman-dev-python-etl-demo`, kind `worker`, label `cpu`), image digest,
  and input bindings. Missing evidence is reported in `gaps` rather than
  fabricated.
- `trace` resolves `summary.json` to its producing datum, input file hashes,
  output blob hash, pipeline version, execution identity, worker, and bounded
  logs. The sample report may set `complete: false` with explicit gaps when
  optional evidence such as logs or earlier versions is absent; check `gaps`
  rather than assuming an incomplete report is a failure.

### Dataset diff and job comparison

```sh
sandman diff transform@<commit-1> transform@<commit-2> --addr 127.0.0.1:14242
sandman job compare <job-1> <job-2> --addr 127.0.0.1:14242
sandman job compare <job-1> <job-2> --addr 127.0.0.1:14242 --json
```

Expected observations:

- `diff` reports `modified 2` for this edit (`clean.csv` and `summary.json`)
  with old/new sizes and content hashes. Rename detection is `none`, so a
  rename appears as an add plus a delete.
- `job compare` reports `result: executions differ in N field(s)` with changed
  input commit, datum input/output hashes, output commit, and timestamps. It
  compares immutable manifests and lineage, identifies differences by field,
  and never includes environment or secret values. Comparing a replay with
  its original is the intended way to check whether execution fields match;
  see [job-compare.md](../guides/job-compare.md) and
  [reproduce-replay.md](../guides/reproduce-replay.md).

Useful adjacent read-only diagnostics:

```sh
sandman explain job <job-2> --addr 127.0.0.1:14242
sandman explain pipeline transform --addr 127.0.0.1:14242
sandman explain placement <job-2> --addr 127.0.0.1:14242
sandman check --deep --repo transform --addr 127.0.0.1:14242
```

## 5. Add another worker

The `sandman dev` worker is private to the dev session: it is named
`sandman-dev-<project>`, uses a per-run token, and stops with `dev`. To
practice adding workers, run a separate control plane and register workers
with it. The bounded local equivalent below uses loopback and a temporary
state directory; the commands were validated on one host:

```sh
W=$(mktemp -d /tmp/sandman-prod-XXXXXX)
sandman daemon -name workflow-prod-daemon -port 14243 \
  -state "$W/state" -bind 127.0.0.1 -no-mdns &
sandman worker -control http://127.0.0.1:14243 \
  -name workflow-prod-worker -port 0 -label cpu &
sandman nodes --addr 127.0.0.1:14243
```

Expected observations:

- `nodes` lists `workflow-prod-worker` with its loopback address, labels
  `cpu`, GPU count, and heartbeat time.
- The worker log reports its exec endpoint, labels, schedulable GPUs, and on
  graceful shutdown `deregistered from control plane`.

Add a second worker to the same control plane by starting another `sandman
worker` process with a distinct `-name` and the same `-control` URL:

```sh
sandman worker -control http://127.0.0.1:14243 \
  -name workflow-prod-worker-2 -port 0 -label cpu &
sandman nodes --addr 127.0.0.1:14243
```

`nodes` then lists both workers. A placed job runs on one eligible worker
chosen by `placement-policy-v1`; the persisted decision is visible with
`sandman explain placement <job-id>`. Labels are explicit: a pipeline that
requires `cpu` is only placed on workers advertising `cpu`, and unconstrained
pipelines run on the control-plane daemon's local runner. See
[worker-placement.md](../operations/worker-placement.md) and
[worker-draining.md](../operations/worker-draining.md) for placement scoring, draining, and
shutdown behavior.

**[deployment-only] Remote execution host.** On another machine with Docker,
register the worker with an address the control plane can dial on a trusted
private network, share `SANDMAN_WORKER_TOKEN` on both ends when `-advertise`
makes `/exec` reachable off-host, and use mDNS on one L2 segment or
`sandman attach`/explicit `-control` for routed hosts. See
[installation.md](installation.md#deploy-a-project-to-a-distributed-control-plane)
for the commands, discovery, and service setup. `sandman worker` is an
execution host only; it is not a second daemon and is not a target for
`sandman run <node>`.

**[deployment-only] Deploy the project to that control plane.** Add a `prod`
context to `.sandman/contexts.yaml` (the seeded file contains a commented
example; never put literal credentials in it), then plan, apply, and publish
sample data explicitly with `sandman put`. Plan is read-only; apply creates
the repositories and pipelines atomically; missing declared secrets block
apply until created with `sandman secret create`. Sample data is local `dev`
bootstrap only and is never uploaded by `plan`/`apply`. See
[installation.md](installation.md#deploy-a-project-to-a-distributed-control-plane)
for the full command sequence and expected output.

Stop the local bounded control plane cleanly by sending `SIGTERM` to each
worker first, then the daemon, and waiting for both to exit. Both log graceful
shutdown and deregistration.

## 6. Promote a successful revision

Promotion requires a destination branch that already exists in the **same
repository** and has a finished head. On the control plane holding the output
repository, create a destination branch at an earlier finished commit, then
promote the newer finished revision onto it. Using the loopback control plane
from step 5 (or `sandman dev` on `127.0.0.1:14242`), first obtain the commits:

```sh
sandman branch inspect transform master --addr <address>
sandman branch create transform prod <commit-1> --addr <address>
```

For the local dev session, `<address>` is `127.0.0.1:14242`; for the separate
control plane it is `127.0.0.1:14243`. `promote` takes `--addr` and auth flags,
not `--context`.

Preview the read-only plan and capture the pins:

```sh
sandman promote plan transform@master --to transform@prod \
  --addr <address> --json > plan.json
jq -r '.planHash, .expectedDestinationHead' plan.json
```

Expected plan observations:

- source is `transform@master` at the finished commit (`<commit-2>`);
- destination is `transform@prod` with the prior head (`<commit-1>`);
- `diff` lists the modified `clean.csv` and `summary.json` with sizes/hashes;
- `validation` has policy `require`, outcome `skipped`, and no checks because
  the template declares no quality policy; a producer with a policy can be
  blocked by failed/unavailable evidence under `require` (see
  [quality-gates.md](../reference/quality-gates.md));
- `provenance` shows the producer job, pipeline version, manifest id, input
  bindings, `eligible: true`, and `complete: true`;
- `downstream` lists affected downstream pipelines, empty for this template.

Planning never moves a branch or writes an audit record. Apply using the
exact reviewed plan hash and expected destination head:

```sh
sandman promote apply transform@master --to transform@prod \
  --expect-head <expected-destination-head> \
  --expect-plan <plan-hash> \
  --idempotency-key <unique-key> \
  --addr <address> --json
```

A successful apply prints a promotion record:

- `id`: `promo-<hash>`;
- `status: "completed"`;
- `result`: `applied: true`, `branchMoved: true`, `fromHead` (prior head),
  `toHead` (promoted commit), and durable downstream delivery fields
  (`downstreamTriggered: true`, `deliveryAction: "create"`,
  `deliveryStateAtCompletion: "delivered"` when a delivery is journaled);
- `destination.resultingHead` equals the promoted commit.

Verify the branch moved and inspect the audit trail:

```sh
sandman branch inspect transform prod --addr <address>
sandman promote list --addr <address>
sandman promote inspect <promotion-id> --addr <address>
```

`branch inspect` shows `prod` at the promoted commit; `promote list` shows
one completed record for `transform@prod`; `promote inspect` prints the
immutable audit manifest with diff, provenance, validation, delivery, and
timestamps. Retrying an ambiguous apply with the same
`--idempotency-key` returns the stored record (`replayed: true`) instead of
moving the branch twice. A concurrent destination move is refused with
`destination_head_changed`; re-plan and review instead of forcing a ref.

### Preview rollback

Rollback restores the destination to the `rollbackRevision` recorded by the
active completed promotion, using the same CAS, idempotency, and audit
mechanism:

```sh
sandman promote rollback transform@prod --dry-run --addr <address> --json
```

Expected observations: `action: "rollback"`, `applyable: true`, `planHash`,
top-level `expectedDestinationHead`, a diff back to the prior head, and
`delivery.action: "none"` because rollback does not notify downstream. Choose
a downstream policy explicitly before applying
(`--downstream none|recompute|restore`; default `none`), then apply with the
reviewed plan hash and expected head (both are top-level fields of the
`--dry-run --json` plan):

```sh
sandman promote rollback transform@prod \
  --expect-head <current-destination-head> \
  --expect-plan <reviewed-plan-hash> \
  --downstream none \
  --idempotency-key <unique-key> \
  --addr <address>
```

A second rollback is refused until a new promotion is applied. The
downstream policies, evidence checks, and failure handling are documented in
[rollback-runbook.md](../operations/rollback-runbook.md); schemas and error codes are in
[promotion.md](../guides/promotion.md).

## Related references

- [quickstart.md](quickstart.md): local-first first commands and local
  walkthrough.
- [installation.md](installation.md): service installation, remote workers,
  and deploying the project to a second or remote control plane.
- [local-workflows.md](local-workflows.md): templates, `dev` isolation,
  watch reloads, contexts, and local-to-deployed reference.
- [project-definition.md](../guides/project-definition.md): `sandman.yaml` schema,
  `validate`, `plan`, `apply`, and `status`.
- [promotion.md](../guides/promotion.md) and
  [rollback-runbook.md](../operations/rollback-runbook.md): promotion and rollback
  contracts and operations.
- [worker-placement.md](../operations/worker-placement.md),
  [worker-draining.md](../operations/worker-draining.md): worker placement, explain, and
  draining.
- [job-compare.md](../guides/job-compare.md), [reproduce-replay.md](../guides/reproduce-replay.md),
  [dataset-exploration.md](../guides/dataset-exploration.md): inspection, replay, and
  dataset page surfaces.
- [cli-discoverability.md](../reference/cli-discoverability.md): workflow-to-command map.
