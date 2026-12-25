# Progression guide: from recovered local run to promoted distributed revision

This guide continues from the completed local investigation walkthrough in
[quickstart.md](quickstart.md). It does not repeat local setup, source edits,
inspection, or revision comparison; it starts from the recovered successful
state at the end of the quickstart and covers:

1. local progression in the existing dev repository;
2. deploying the project and publishing inputs to a fresh distributed control
   plane;
3. promoting a successful remote revision; and
4. previewing and applying rollback on that remote plane.

It is a workflow map, not a new reference. The contracts live in
[quickstart.md](quickstart.md), [local-workflows.md](local-workflows.md),
[promotion.md](../guides/promotion.md), [rollback-runbook.md](../operations/rollback-runbook.md), and
[worker-placement.md](../operations/worker-placement.md).

## Starting conditions

- The [quickstart](quickstart.md) is complete in `python-etl-demo` through its
  recovery section: `init`, `validate`, and `dev` ran, two revisions were
  inspected and compared, a failing `minFiles: 3` quality gate blocked
  promotion, the gate was corrected to `minFiles: 2`, a rerun succeeded, and
  that recovered output was confirmed with `get` and `investigate`.
- `transform@master` points at the recovered successful commit (the `get`
  summary reports `rowsRead: 6`, `rowsWritten: 5`, `totalAmount: 282.5`), and
  `sandman.yaml` now carries the passing `minFiles: 2` gate. The failed
  revision and its quarantined output remain preserved for audit, which shows
  up as a non-blocking promotion-plan warning (`applyable=true`, `blocking=0`).
- Commit and job values captured in the quickstart remain usable **only in the
  local dev repository**: `COMMIT1` is the earlier finished revision,
  `COMMIT2` is the newer pre-gate finished revision, `RECOVERED` is the
  recovered successful head, and `ADDR=127.0.0.1:14242` is the local `dev`
  address. Below, `<local-commit-1>`, `<local-commit-2>`, and
  `<recovered-commit>` mean those local values; `<local-address>` is `$ADDR`.
- Prerequisites from [quickstart.md](quickstart.md#prerequisites) still apply:
  a built or installed `sandman` binary on `PATH`, Docker CLI and daemon with
  the `python:3.12-slim` image available, and loopback port `14242` free (or
  pass `--port 0`). `dev` binds loopback only, disables mDNS, and keeps all
  runtime state under the project's `.sandman/dev/`.
- A trusted private network for any multi-host step. Sandman assumes one team
  on a private LAN, not a multi-tenant cluster; see
  [product-positioning.md](../concepts/product-positioning.md).
- `jq` is used in examples to extract JSON fields; it is optional and you can
  read the same fields from the indented JSON output.

Two distinct operations are easy to confuse:

- **Deploying a project definition** to another control plane is
  `sandman apply sandman.yaml --context <name>`. It creates the declared
  repositories and pipelines on that control plane; it never copies local
  repositories, local commits, or sample data.
- **Promoting a dataset revision** is `sandman promote`, which moves a branch
  pointer to an existing finished revision in the same repository. It never
  creates a commit, crosses repositories, or transfers history between control
  planes.

There is no top-level `sandman provenance` or `sandman dataset` verb in the
current CLI. Provenance and dataset inspection use `sandman lineage`,
`sandman trace`, `sandman diff`, `sandman job inspect|reproduce|compare`, the
dashboard dataset page ([dataset-exploration.md](../guides/dataset-exploration.md)),
and the read-only API; the quickstart and
[dataset-analysis.md](../guides/dataset-analysis.md) cover those
investigations.

## Local vs distributed ownership

| | Local progression | Distributed progression |
| --- | --- | --- |
| Control plane | Existing `sandman dev` session (`ADDR`, state in `.sandman/dev/state`) | Fresh second daemon (`sandman daemon`) with its own `-state` directory |
| Address / context | `--addr "$ADDR"` (`127.0.0.1:14242`) | `--context prod` or `--addr "$PROD_ADDR"` (`127.0.0.1:14243` in the tutorial) |
| Repositories | Repositories created by the dev session in local dev state | Repositories created by `apply --context prod` on the second plane |
| Input data | `dev` bootstraps the template sample locally; edits publish to local `raw@master` | Publish explicitly with `sandman put` after deploying; `apply` uploads nothing |
| Output commit IDs | Local `COMMIT1`, `COMMIT2`, `RECOVERED`; invalid on any other control plane | Remote commits captured from the remote `ps` output (`REMOTE1`, `REMOTE2`) |
| History transfer | None needed; the existing dev repo owns its history | No implicit copy; `sandman put` transfers file contents as new commits on the remote branch |
| Promote / rollback | `sandman promote ... --addr "$ADDR"` with local commits | `sandman promote ... --addr "$PROD_ADDR"` with captured remote commits |

A fresh control plane starts empty. Local commit IDs from the quickstart are
not valid there, and deploying the project definition does not upload data:
repositories are created without branches or jobs until you publish inputs.
If you want the remote to process the same sample, publish it explicitly with
`sandman put`; each publish appends a new immutable remote commit instead of
rewriting or importing local history.

## 1. Local progression: promote in the existing dev repository

Use this path when you want to continue on the local `dev` control plane and
keep using the local repositories and commit IDs. The local dev session may
still be running from the quickstart; if you stopped it, restart `sandman dev`
in `python-etl-demo` and reuse `ADDR=127.0.0.1:14242` (or use its new banner
address). The dev state under `.sandman/dev/state` keeps the local history.

Create a local destination branch at an earlier finished commit, then plan and
apply the promotion of the recovered master head onto it:

```sh
ADDR=127.0.0.1:14242
sandman branch inspect transform master --addr "$ADDR"
sandman branch create transform prod "$COMMIT2" --addr "$ADDR"
sandman promote plan transform@master --to transform@prod \
  --addr "$ADDR" --json > local-plan.json
LOCAL_PLAN=$(jq -r .planHash local-plan.json)
LOCAL_HEAD=$(jq -r .expectedDestinationHead local-plan.json)
sandman promote apply transform@master --to transform@prod \
  --expect-head "$LOCAL_HEAD" \
  --expect-plan "$LOCAL_PLAN" \
  --idempotency-key local-promote-1 \
  --addr "$ADDR" --json
sandman branch inspect transform prod --addr "$ADDR"
```

Here source `transform@master` is the recovered local commit
(`<recovered-commit>`) and destination `transform@prod` starts at
`<local-commit-2>`. The reviewed plan hash and expected destination head pin
the exact local review; `branch inspect` then shows `prod` at the promoted
recovered commit. Local rollback uses the same commands as section 4 against
`--addr "$ADDR"` with the local promotion record.

The `sandman dev` worker is private to the dev session: it is named
`sandman-dev-<project>`, uses a per-run token, and stops with `dev`. To
practice adding workers, use the separate control plane below and register
workers with it. The loopback daemon-plus-worker sequence, `sandman nodes`
registration check, additional-worker setup, and clean shutdown are owned by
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

## 2. Distributed progression: deploy to a fresh control plane and publish inputs

**[loopback tutorial]** This section runs a **fresh second control plane** on
the same machine with isolated state, a worker advertising `cpu`, and the
project's own `prod` context. For a remote host, `-advertise`, a shared
`SANDMAN_WORKER_TOKEN`, mDNS or `sandman attach`, and service-managed installs,
use the [deployment walkthrough](installation.md#deploy-a-project-to-a-distributed-control-plane);
`installation.md` owns those fleet details, while this tutorial covers the
project-side path from empty remote repositories to remote promotion and
rollback.

Start the second control plane and a worker in separate terminals or
background jobs, capturing their PIDs and the tutorial state directory so the
same shell can stop them cleanly and choose whether to preserve state:

<!-- walkthrough: distributed-start -->
```sh
PROD_ADDR=127.0.0.1:14243
PROD_STATE=/tmp/sandman-prod-state
sandman daemon -name prod-daemon -port 14243 \
  -state "$PROD_STATE" -bind 127.0.0.1 -no-mdns &
DAEMON_PID=$!
sandman worker -control "http://$PROD_ADDR" -name prod-worker \
  -port 0 -label cpu &
WORKER_PID=$!
```

Add a `prod` context to `python-etl-demo/.sandman/contexts.yaml` (uncomment the
seeded example and set its address to `127.0.0.1:14243`; keep the project
name `python-etl-demo`; contexts hold no secrets). Connection selection,
auth sources, project-relative resolution, and flag/context precedence are
owned by [deployment-contexts.md](../reference/deployment-contexts.md#connection-and-auth-model):
contexts and explicit address/auth flags are mutually exclusive, and a
selected context ignores ambient `SANDMAN_ADDR`/`SANDMAN_AUTH_*` except its
own named `authPasswordEnv`. `sandman put` accepts the same `--context`
selection (with no explicit `--addr`/`--auth-*`), while commands without a
context keep the default `127.0.0.1:4242` plus explicit-flag-over-environment
precedence:

```yaml
  prod:
    address: 127.0.0.1:14243
    project: python-etl-demo
```

Verify the worker registered, then deploy the same `sandman.yaml`:

<!-- walkthrough: distributed-deploy -->
```sh
PROD_ADDR=127.0.0.1:14243
sandman nodes --addr "$PROD_ADDR"
sandman validate sandman.yaml
sandman plan sandman.yaml --context prod
sandman apply sandman.yaml --context prod
sandman status sandman.yaml --context prod
```

Expected outcomes:

- `nodes` lists `prod-worker` with labels including `cpu`.
- `plan` reports the new `raw` and `transform` repositories and the
  `transform` pipeline create; it is read-only.
- `apply` creates the declared repositories and pipeline `transform` version 1
  on the second control plane. It does **not** upload sample data: `raw` has
  no branches or commits and no job has run yet. The quickstart's local
  `COMMIT1`/`COMMIT2`/`RECOVERED` do not exist on this plane, and
  `status --context prod` reports in-sync for the deployed definition.

Publish the input explicitly. The first `put` creates a new remote commit on
`raw@master` (not a copy of local history) and triggers `transform` remotely:

<!-- walkthrough: distributed-publish-first -->
```sh
sandman put data/orders.csv raw@master:orders.csv --context prod
```

Wait for the remote `transform` job to succeed (`sandman ps transform --addr
"$PROD_ADDR"`), then capture the **remote** output commit and confirm the
remote output matches the recovered local summary:

<!-- walkthrough: distributed-capture-first -->
```sh
REMOTE1=$(sandman ps transform --addr "$PROD_ADDR" --json | jq -r '[.[] | select(.state=="success")] | sort_by(.finished) | .[-1].outputCommit')
sandman get "transform@$REMOTE1:summary.json" --addr "$PROD_ADDR"
echo "REMOTE1=$REMOTE1"
```

Expected: `summary.json` reports `inputFiles: 1`, `rowsRead: 6`,
`rowsWritten: 5`, `totalAmount: 282.5`, and `REMOTE1` is a remote output
commit distinct from the local quickstart commits.

Create a second remote revision by changing the local input and publishing it
again, which appends another remote input commit and triggers a second remote
job:

<!-- walkthrough: distributed-publish-second-edit -->
```sh
echo "1007,umbrella,25.00,paid" >> data/orders.csv
```

<!-- walkthrough: distributed-publish-second -->
```sh
sandman put data/orders.csv raw@master:orders.csv --context prod
```

Wait for the second remote job to succeed, capture the second remote output
commit, and record both remote commit identities:

<!-- walkthrough: distributed-capture-second -->
```sh
REMOTE2=$(sandman ps transform --addr "$PROD_ADDR" --json | jq -r '[.[] | select(.state=="success")] | sort_by(.finished) | .[-1].outputCommit')
sandman get "transform@$REMOTE2:summary.json" --addr "$PROD_ADDR"
echo "REMOTE1=$REMOTE1 REMOTE2=$REMOTE2"
```

Expected: the second summary reports `inputFiles: 1`, `rowsRead: 7`,
`rowsWritten: 6`, `totalAmount: 307.5`; `REMOTE2` differs from `REMOTE1`, and
both differ from the local quickstart commits. Remote commit identities are
the only valid references for branch creation, promotion, and rollback on this
plane.

## 3. Promote a successful remote revision

Promotion requires a destination branch that already exists in the **same
repository** and has a finished head. On the remote plane, create
`transform@prod` at the first remote successful commit (`REMOTE1`), then plan
the promotion of the second remote successful head (`REMOTE2`) onto it:

<!-- walkthrough: distributed-promote-plan -->
```sh
sandman branch inspect transform master --addr "$PROD_ADDR"
sandman branch create transform prod "$REMOTE1" --addr "$PROD_ADDR"
sandman promote plan transform@master --to transform@prod \
  --addr "$PROD_ADDR" --json > prod-plan.json
jq -r '.planHash, .expectedDestinationHead' prod-plan.json
```

Expected plan observations:

- source is the remote `transform@master` at `REMOTE2`;
- destination is the remote `transform@prod` with the prior head `REMOTE1`;
- `diff` lists the modified `clean.csv` and `summary.json` with sizes/hashes;
- `validation` reports the producer's passing quality evidence for the
  `minFiles: 2` gate carried in `sandman.yaml` without blocking; any
  unavailable or failed evidence is reported explicitly (see
  [quality-gates.md](../reference/quality-gates.md));
- `provenance` shows the producer job, pipeline version, manifest id, input
  bindings, `eligible: true`, and `complete: true`;
- `downstream` lists affected downstream pipelines, empty for this template.

Planning never moves a branch or writes an audit record. Apply using the
exact reviewed plan hash and expected destination head, then verify the remote
branch and audit trail:

<!-- walkthrough: distributed-promote-apply -->
```sh
PROD_PLAN=$(jq -r .planHash prod-plan.json)
PROD_HEAD=$(jq -r .expectedDestinationHead prod-plan.json)
sandman promote apply transform@master --to transform@prod \
  --expect-head "$PROD_HEAD" \
  --expect-plan "$PROD_PLAN" \
  --idempotency-key remote-promote-1 \
  --addr "$PROD_ADDR" --json > promote-result.json
jq -r '.id, .status, .result.applied, .result.branchMoved, .result.toHead' promote-result.json
sandman branch inspect transform prod --addr "$PROD_ADDR"
sandman promote list --addr "$PROD_ADDR"
```

A successful apply prints a promotion record whose `id` is `promo-<hash>`,
`status` is `"completed"`, `result.applied` and `result.branchMoved` are
`true`, and `result.toHead` is `REMOTE2`; `branch inspect` shows `prod` at
`REMOTE2`, and `promote list` shows one completed record for `transform@prod`.
Retrying an ambiguous apply with the same `--idempotency-key` returns the
stored record (`replayed: true`) instead of moving the branch twice. A
concurrent destination move is refused with `destination_head_changed`;
re-plan and review instead of forcing a ref.

## 4. Preview and apply rollback on the remote plane

Rollback restores the destination to the `rollbackRevision` recorded by the
active completed promotion, using the same CAS, idempotency, and audit
mechanism:

<!-- walkthrough: distributed-rollback-plan -->
```sh
sandman promote rollback transform@prod --dry-run --addr "$PROD_ADDR" --json > rollback-plan.json
jq -r '.action, .applyable, .planHash, .expectedDestinationHead' rollback-plan.json
```

Expected observations: `action: "rollback"`, `applyable: true`, `planHash`,
top-level `expectedDestinationHead`, a diff back to the prior head (`REMOTE1`),
and `delivery.action: "none"` because rollback does not notify downstream.
Choose a downstream policy explicitly before applying
(`--downstream none|recompute|restore`; default `none`), then apply with the
reviewed plan hash and expected head (both are top-level fields of the
`--dry-run --json` plan):

<!-- walkthrough: distributed-rollback-apply -->
```sh
ROLLBACK_PLAN=$(jq -r .planHash rollback-plan.json)
ROLLBACK_HEAD=$(jq -r .expectedDestinationHead rollback-plan.json)
sandman promote rollback transform@prod \
  --expect-head "$ROLLBACK_HEAD" \
  --expect-plan "$ROLLBACK_PLAN" \
  --downstream none \
  --idempotency-key remote-rollback-1 \
  --addr "$PROD_ADDR" --json > rollback-result.json
sandman branch inspect transform prod --addr "$PROD_ADDR"
```

`branch inspect` shows `prod` restored to `REMOTE1`. A second rollback is
refused until a new promotion is applied. The downstream policies, evidence
checks, and failure handling are documented in
[rollback-runbook.md](../operations/rollback-runbook.md); schemas and error codes are in
[promotion.md](../guides/promotion.md).

## 5. Stop, clean up, and rerun the distributed tutorial

The tutorial daemon state lives in `$PROD_STATE` (`/tmp/sandman-prod-state`
above); it owns the remote repositories, branches, jobs, promotions, and audit
records for this control plane. The worker owns only its ephemeral exec port
and local cache. The project's `.sandman/contexts.yaml` is separate
project-local configuration, and the quickstart's local `.sandman/dev/` state
belongs to the local `dev` session, not to this daemon. The persistent state
roots and their ownership are catalogued in
[state-ownership.md](../operations/state-ownership.md).

Stop the worker before the daemon so it drains, deregisters, and releases
placement leases; both exit cleanly on `SIGTERM` and wait for the recorded
PIDs (see [shutdown.md](../operations/shutdown.md)):

<!-- walkthrough: distributed-stop -->
```sh
kill -TERM "$WORKER_PID"
wait "$WORKER_PID"
kill -TERM "$DAEMON_PID"
wait "$DAEMON_PID"
```

Both processes must exit and the loopback port `14243` must be released before
reusing that port; do not start a second daemon over a half-stopped one. If
you started them in a different shell from the one holding the PID variables,
signal the PIDs you recorded at start, or stop the service-managed units
described in [installation.md](installation.md#service-managed-installation).

For a **fresh rerun**, remove the tutorial state directory after both
processes have exited and start the daemon and worker again from the
`distributed-start` block (reusing the now-empty state path or choosing a new
one):

<!-- walkthrough: distributed-fresh-rerun -->
```sh
rm -rf "$PROD_STATE"
```

Removing `$PROD_STATE` discards the remote repositories, branches, jobs,
promotions, and audit history, so the rerun starts with no stale branches,
jobs, or worker registration; the project files and `prod` context remain.
To **intentionally preserve** the remote history instead, do not remove
`$PROD_STATE`: exit both processes with the stop block, restart the daemon
with the same `-state "$PROD_STATE"` and the worker with the same `-control`,
then confirm registration and project state with
`sandman nodes --addr "$PROD_ADDR"` and
`sandman status sandman.yaml --context prod`. Restarting on preserved state
keeps repositories, branches, jobs, promotions, and audit records, and stale
running jobs are reconciled at startup rather than left orphaned.

### Bounded verification and live limits

The repository's automated acceptance executes the documented quickstart
through recovery, then this loopback tutorial against a fresh second daemon
(empty state, explicit publication, two remote revisions, remote promotion and
rollback) using an offline Docker CLI shim and loopback addresses. It also
exercises the documented start/PID capture, clean stop, and fresh-state rerun
sequence in `TestDocumentedDistributedTutorialCleanup`. Real Docker image
pulls, multi-host networking, worker loss, authentication/TLS, and production
fleet sizing are covered by [installation.md](installation.md) and the
operations references, not by this bounded tutorial.

## Optional: partial reuse across monthly orders

The `python-etl` template's optional monthly fixtures and the full
partial-reuse exercise are owned by
[templates.md](../reference/templates.md#optional-monthly-partial-reuse-exercise);
the default single-file run above is unaffected. The
[quickstart](quickstart.md#optional-partial-reuse-across-monthly-orders)
introduces the exercise.

## Related references

- [quickstart.md](quickstart.md): local-first first commands, inspection,
  edit/re-run, lineage, comparison, failed-quality recovery, and recovered
  successful output.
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
