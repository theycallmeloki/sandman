# Progression guide: local run to promoted revision

This guide continues from the completed local investigation walkthrough in
[quickstart.md](quickstart.md). It does not repeat local setup, source edits,
inspection, or revision comparison; it assumes those steps are done and covers
the next path:

1. adding another worker;
2. deploying a project to a distributed control plane;
3. promoting a successful revision; and
4. previewing and applying rollback.

It is a workflow map, not a new reference. The contracts live in
[quickstart.md](quickstart.md), [local-workflows.md](local-workflows.md),
[promotion.md](../guides/promotion.md), [rollback-runbook.md](../operations/rollback-runbook.md), and
[worker-placement.md](../operations/worker-placement.md).

The commands were exercised against the CLI built from commit `08169a1` on
one loopback host with Docker available. Runtime IDs, commit ids, paths, and
ports vary. Steps marked **[deployment-only]** need a second host or a
long-lived control plane and were not executed here; the local equivalents
that were executed are shown alongside them.

## Starting conditions

- The [quickstart](quickstart.md) is complete in `python-etl-demo`: `init`,
  `validate`, and `dev` ran, the first revision was inspected, `data/orders.csv`
  was edited and re-run, revisions were compared, and the failed-quality and
  blocked-promotion steps were observed. Template details are in
  [templates.md](../reference/templates.md) and `dev` behavior in
  [local-dev.md](../reference/local-dev.md).
- Prerequisites from [quickstart.md](quickstart.md#prerequisites) still apply:
  a built or installed `sandman` binary on `PATH`, Docker CLI and daemon with
  the `python:3.12-slim` image available, and loopback port `14242` free (or
  pass `--port 0`). `dev` binds loopback only, disables mDNS, and keeps all
  runtime state under the project's `.sandman/dev/`.
- Commit and job values captured in the quickstart remain usable: `COMMIT1`
  is the earlier finished revision, `COMMIT2` is the newer finished revision,
  and `ADDR=127.0.0.1:14242` is the local `dev` address. Below, `<commit-1>`
  and `<commit-2>` mean `COMMIT1` and `COMMIT2`; `<address>` is `$ADDR` for
  the local session or the control-plane address from
  [installation.md](installation.md#start-a-control-plane-and-worker) for a
  separate plane.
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
and the read-only API; the quickstart and
[dataset-analysis.md](../guides/dataset-analysis.md) cover those
investigations.

## 1. Add another worker

The `sandman dev` worker is private to the dev session: it is named
`sandman-dev-<project>`, uses a per-run token, and stops with `dev`. To
practice adding workers, run a separate control plane and register workers
with it. The loopback daemon-plus-worker sequence, `sandman nodes` registration
check, additional-worker setup, and clean shutdown are owned by
[installation.md](installation.md#deploy-a-project-to-a-distributed-control-plane)
(see [start a control plane and worker](installation.md#start-a-control-plane-and-worker)
and [adding an execution worker](installation.md#adding-an-execution-worker)).

A placed job runs on one eligible worker chosen by `placement-policy-v1`; the
persisted decision is visible with `sandman explain placement <job-id>`. Labels
are explicit: a pipeline that requires `cpu` is only placed on workers
advertising `cpu`, and unconstrained pipelines run on the control-plane
daemon's local runner. See
[worker-placement.md](../operations/worker-placement.md) and
[worker-draining.md](../operations/worker-draining.md) for placement scoring,
draining, and shutdown behavior.

## 2. Deploy to a distributed control plane

**[deployment-only] Remote execution host and project deployment.** Use the
[deployment walkthrough](installation.md#deploy-a-project-to-a-distributed-control-plane)
for the remote worker (`-advertise`, shared `SANDMAN_WORKER_TOKEN`, mDNS or
`sandman attach`/explicit `-control`), the `prod` context, `plan`/`apply`, and
explicit sample publication with `sandman put`. `sandman worker` is an
execution host only; it is not a second daemon and is not a target for
`sandman run <node>`.

## 3. Promote a successful revision

Promotion requires a destination branch that already exists in the **same
repository** and has a finished head. On the control plane holding the output
repository, create a destination branch at an earlier finished commit, then
promote the newer finished revision onto it. Using the loopback control plane
from the deployment walkthrough (or `sandman dev` on `127.0.0.1:14242`), first
obtain the commits captured in the quickstart (`COMMIT1` and `COMMIT2`):

```sh
sandman branch inspect transform master --addr <address>
sandman branch create transform prod <commit-1> --addr <address>
```

For the local dev session, `<address>` is `127.0.0.1:14242`; for the separate
control plane use its address from
[installation.md](installation.md#start-a-control-plane-and-worker).
`promote` takes `--addr` and auth flags,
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

## 4. Preview and apply rollback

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

## Optional: partial reuse across monthly orders

The `python-etl` template also includes optional monthly fixtures under
`data/orders/`. After the quickstart is complete, the
[optional partial-reuse walkthrough](quickstart.md#optional-partial-reuse-across-monthly-orders)
shows the multi-datum variant in a fresh project: change the `raw_files` glob
from `/*.csv` to `/orders/*.csv`, edit only `data/orders/march.csv`, and rerun.
The next job reports `counts: total=4 processed=1 failed=0 skipped=3` with
three reused datums (`live_dedup_hit`) and one processed March datum
(`cache_miss_input_changed`); `sandman diff` isolates March's
`clean/orders/march.csv` and `summary/orders/march.json` while January,
February, and April stay unchanged. The default single-file `orders.csv` first
run and its `clean.csv` / `summary.json` outputs are unaffected. See
[templates.md](../reference/templates.md) for the optional fixture layout.

## Related references

- [quickstart.md](quickstart.md): local-first first commands, inspection,
  edit/re-run, lineage, comparison, and failed-quality walkthrough.
- [installation.md](installation.md): service installation, remote workers,
  and deploying the project to a second or remote control plane.
- [local-workflows.md](local-workflows.md): local workflow overview and links.
- [templates.md](../reference/templates.md), [local-dev.md](../reference/local-dev.md),
  [deployment-contexts.md](../reference/deployment-contexts.md), and
  [troubleshooting.md](../operations/troubleshooting.md): template, local dev,
  context, and symptom-fix references.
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
- [command-guide.md](../reference/command-guide.md): workflow-to-command map.
