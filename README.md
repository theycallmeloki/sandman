# Sandman

Run versioned data pipelines across machines you own. Start locally with
Docker, add CPU or GPU workers on your network, and trace every output back
to its inputs and execution.

![Terminal demo: sandman init, validate, and dev --once produce a versioned output commit](docs/assets/readme-demo.svg)

```sh
sandman init python-etl python-etl-demo
cd python-etl-demo
sandman validate sandman.yaml
sandman dev --once
```

`dev` starts an isolated local control plane and worker on loopback, runs the
sample pipeline in a container, and leaves a versioned output commit you can
inspect.

- **Local requirements:** Linux or macOS, Docker, and `python:3.12-slim`
  available locally (or network access to pull it).
- **Distributed:** run one `sandman daemon` control plane on a host and
  `sandman worker` on machines with CPU or GPU capacity; no Kubernetes,
  database, broker, or cloud account is required for the core workflow.
- **Trust:** built for one team on a private LAN with one control plane per
  LAN. The daemon owns the Docker socket; keep fabric ports private. See
  [Security](#security).

Next: [Quickstart](docs/quickstart.md) ·
[Local workflows](docs/local-workflows.md) ·
[Workflows](docs/workflows.md)

## Installation

Sandman is a single static Go binary. You need Linux or macOS, Docker, and the
project's declared image available locally or pullable from a registry.

```sh
make build     # build ./sandman
make install   # binary + systemd units (Linux) or launchd agents (macOS)
```

On Linux, `make install` installs both systemd units; on macOS it writes
per-user launchd agents with no sudo. `make install-release VERSION=<version>`
installs a published release without a Go toolchain, and `sandman update`
updates an install in place. State defaults to `/var/lib/sandman` on Linux and
`~/Library/Application Support/sandman` on macOS (`-state`/`$SANDMAN_STATE`
overrides); the control plane listens on `:4242`.

Add a worker on a machine with Docker by running `sandman worker -control
http://<control-plane-host>:4242 -name <node> -port 4343 -advertise
<worker-host>:4343 -label cpu` (repeatable `-label`/`-gpu`). Set the same
`SANDMAN_WORKER_TOKEN` on both ends whenever `-advertise` exposes `/exec`
off-host.

See [Installation](docs/installation.md) for systemd/launchd, macOS notes,
GPU prerequisites, ports/firewall guidance, and updates.

## Run your first pipeline

```sh
sandman init python-etl python-etl-demo
cd python-etl-demo
sandman validate sandman.yaml
sandman dev --once
```

`init` scaffolds one of six offline templates; `validate` checks
`sandman.yaml` strictly offline and needs no daemon; `dev --once` starts an
isolated loopback control plane and local `cpu` worker under `.sandman/dev/`,
publishes the sample input, applies the project, runs `transform` to success,
and stops both children.

Expected result: exit `0`, a finished `transform` output commit containing
`clean.csv` and `summary.json` (the `python-etl` sample reports 5 rows read,
4 written, total amount 272.5), and state/logs under `.sandman/dev/`. A cold
host needs network access to pull `python:3.12-slim`; `dev` checks `docker
version` first.

Run `sandman dev` to keep the daemon and worker running and watch
`sandman.yaml` and `data/`. Inspect while it runs with the banner address:

```sh
sandman ls transform@master --addr 127.0.0.1:14242
sandman get transform@master:summary.json --addr 127.0.0.1:14242
```

Use `sandman dev --clean` to start fresh and `sandman trace
transform@master:summary.json --addr 127.0.0.1:14242` for lineage. See
[Quickstart](docs/quickstart.md), [Local workflows](docs/local-workflows.md),
and [Project definition](docs/project-definition.md).

## Why Sandman

Sandman keeps the immediacy of `ssh` and `docker run` while adding immutable
revisions, managed pipeline triggers, and per-output traceability.

| Alternative | What it does well | What Sandman adds |
| --- | --- | --- |
| Shell + `ssh` + `docker run` | Transparent process control on owned machines. | Immutable revisions, pipeline triggers, datums, provenance, and a queryable execution record while keeping the shell-like `run` verb. |
| Git/DVC-style data versioning | Versioned files and content deduplication. | Executable transforms tied to revisions, container execution on workers, downstream propagation, and traceability. |
| Airflow/Kubeflow/Kubernetes stacks | Rich orchestration, scheduling, autoscaling, and ecosystem integrations. | A single static binary with an embedded control plane—no Kubernetes, external database, or separate cluster scheduler—for one team's private machines; jobs are containers and outputs are commits. |
| Cloud-managed pipelines | Managed infrastructure, scaling, and hosted services. | Data and execution stay on machines the team owns; no cloud account or managed control plane is required for the core workflow. |
| Notebook or ad-hoc scripts | Fast iteration while developing. | Repeatable execution identity (pipeline version, input commits, image digest, worker), revisioned outputs, comparison, promotion, and backfill. |

The core workflow needs no Kubernetes, external database, message broker,
separate scheduler service, cloud account, object store, or identity
provider; the embedded daemon control plane owns placement, and one daemon
per LAN is the normal shape. S3/object-storage connectors, external OIDC, and
published service ports are optional integrations. The tradeoff is
intentional: Sandman is smaller and more inspectable than a cluster
orchestrator, and assumes a trusted private network, explicit placement, and
pipelines described as container transforms. See
[Product positioning](docs/product-positioning.md) for target users and
supported workloads.

## How it works

1. **Repositories hold immutable revisions.** A commit is a content-hashed
   snapshot; a branch points at a commit and a tag names one.
2. **A pipeline is a container transform triggered by a revision.** Inputs are
   repo/branch/glob (or union/cross/join/group/cron/size/git/spout). A job
   runs the image and command per datum, writes `OUT` as a new commit in the
   pipeline's output repository, and records what produced it.
3. **The daemon coordinates and executes; workers extend it.** Each node runs
   the same binary. A daemon provides the embedded control plane, API,
   discovery, and read-only dashboard and can run placed jobs on its local
   runner; a worker registers with it and runs containers placed by it. One
   daemon per LAN is the normal shape.
4. **Everything is files and provenance.** State is plain files, not an
   external database; output commits carry lineage to inputs, pipeline
   versions, execution participants, and image digests.

Execution roles are distinct:

- **Direct peer execution:** `sandman run <node> -- <image> <cmd...>` opens
  the daemon job protocol and streams an ephemeral container with live stdio,
  signals, and exit code (the shell chooses placement); `run --worker <name>`
  resolves a registered worker via the control plane and calls `/exec` ad hoc.
  Neither queues a pipeline job or records a commit/provenance; `run <node>`
  cannot target a worker's placement endpoint.
- **Embedded control plane:** one binary holds the daemon, API, read-only
  dashboard, discovery, and state. `sandman daemon` runs it as a service;
  `sandman dev` starts an isolated loopback control plane and local worker
  under `.sandman/dev/`; `init` and `validate` are offline. It is not a SaaS
  control plane, database, or separate coordinator service.
- **Managed pipeline execution:** on a matching revision or trigger, the daemon
  freezes input bindings, places a job on its local runner or a matching
  worker, runs datums in the transform container, commits `OUT`, records
  provenance and a manifest, and propagates success downstream; failures and
  retries are recorded. It is not an automatic cluster scheduler: no
  preemption, autoscaling, or cross-pipeline resource broker; parallelism and
  resources are per pipeline, and historical backfill is explicit.
- **Worker participation:** `sandman worker` registers with a control plane,
  advertises address, labels, capabilities, and GPUs, and runs placed jobs and
  `/exec` requests. It has no control-plane duties, does not serve the job
  protocol for `sandman run <node>`, and does not schedule the fleet itself.
- **External infrastructure:** local use needs Linux or macOS, the binary,
  Docker, and the declared image available locally or pullable; multi-machine
  use adds a reachable private LAN (mDNS on one L2 segment, or
  `attach`/static `-control` for routed hosts). Kubernetes, external databases,
  message brokers, separate scheduler services, cloud accounts, object stores,
  and identity providers are not required for the core workflow; S3/object
  storage, OIDC, and published service ports are optional.

`apply` deploys a project, `promote` moves a same-repository branch pointer,
and `put` transfers data. The daemon serves the JSON API, dashboard, and
line-oriented job protocol on `:4242`; worker placement and `/exec` use the
worker's advertised exec port. Core deployment assumes one control plane per
LAN on a trusted private network: reaching the daemon or a worker is
effectively equivalent to running containers as a privileged user on that
host. See [Architecture](docs/architecture.md), [Pipelines](docs/pipelines.md),
and [Data plane](docs/data-plane.md).

## Common use cases

- Containerized batch transforms over files: ETL, CSV/JSON processing,
  normalization, chunking, indexing, and report generation.
- Document ingestion and OCR-style pipelines with mixed CPU/GPU stages,
  quality checks, quarantine, and serving a built index.
- Embeddings, evaluation, image processing, and repository snapshot analysis
  with deterministic or GPU-accelerated batch jobs.
- Chained pipelines with revision-level provenance; scheduled (`@every`),
  size-triggered, watched, or backfilled ingestion.
- Dataset exploration, promotion, and rollback; long-lived service pipelines
  consuming a promoted dataset; ad-hoc debugging with `sandman run`.
- Not a fit for hostile/multi-tenant networks, strict tenant isolation, a
  full cluster scheduler with preemption/autoscaling/node provisioning,
  managed cloud hosts, or training/serving frameworks themselves.

See [Workflows](docs/workflows.md),
[Document ingestion](docs/document-ingestion-reference.md), and the
[document-intelligence reference application](examples/document-intelligence/README.md).

## Current capabilities and limitations

**Capabilities**

- **Data plane:** content-addressed repos, branches, commits, tags, uploads, file history, symlinked output, commit deletion ([Data plane](docs/data-plane.md)).
- **Pipelines and DAGs:** declarative/API pipelines, datums, parallelism, retries, timeouts, resources, standby, queueing, propagation, service pipelines, egress, customization, all input types ([Pipelines](docs/pipelines.md), [Workflows](docs/workflows.md)).
- **Projects:** `init`, `validate`, `plan`, `apply`, contexts, workspace bindings, transactions ([Project definition](docs/project-definition.md), [Local workflows](docs/local-workflows.md)).
- **Workers:** labels, scoring/`explain`, CPU/GPU allocation, macOS notes, draining, caching, rolling upgrades, recovery ([Installation](docs/installation.md), [Worker placement](docs/worker-placement.md)).
- **Observing:** logs, job/datum APIs, manifests, artifacts, flush, Prometheus metrics, TUI/web dashboards, dataset page ([Observing](docs/observing.md), [Reproduce and replay](docs/reproduce-replay.md), [Job compare](docs/job-compare.md)).
- **Data workflows:** backfill, promotion/rollback, watch, context packs, dataset contracts/exploration/analysis, replication ([Backfill](docs/backfill.md), [Promotion](docs/promotion.md), [Context packs](docs/context-packs.md)).
- **Operations:** state ownership, backup/restore, health, retention, GC, disk pressure, recovery indexes ([Operations](docs/operations.md), [State ownership](docs/state-ownership.md), [Backup](docs/backup.md)).
- **Integrations and clients:** connectors, object storage, events, notifications, usage/cost, bounded authentication, Go/Python clients, CLI ([Connectors](docs/cloud-object-storage-connectors.md), [Usage reports](docs/usage-reports.md), [Authentication](docs/security/authentication.md), [SDK](docs/sdk.md), [CLI reference](docs/cli-reference.md)).

**Limitations**

- mDNS is link-local; `attach` covers routed hosts. One daemon per LAN is
  normal; core workflows assume a single control plane, not multi-control-plane
  federation.
- Trusted-LAN defaults: no daemon TLS, no per-worker identity/mTLS, partial
  route authorization in the opt-in `rbac` slice, and the text job protocol is
  outside HTTP Basic Auth. Keep `4242` and worker exec ports private.
- The daemon is not an automatic cluster scheduler: no preemption,
  autoscaling, or node provisioning. Placement uses labels, resources, and
  worker scoring; each pipeline queues one job at a time, and backfill is
  explicit.
- Fabric `run` artifacts stay in node scratch; only explicitly declared job
  artifacts in durable storage are listed/fetched by `sandman artifacts` and
  `fetch`. Pipeline outputs are repo commits retrieved with `get`.
- Inputs are file-scoped (repo + glob); the daemon does not watch host
  directories. `sandman watch`, cron, and size triggers bridge ingestion.
- Workspaces/environments scope ownership, not tenancy. Bounded slices are not
  all fully qualified; see [Compatibility](docs/compatibility.md),
  [Qualification matrix](docs/qualification-matrix.md), [M13 boundaries](docs/m13-boundaries.md),
  [Workloads that do not fit](docs/product-positioning.md#workloads-and-deployments-that-do-not-fit).

## Documentation

Start by reader intent:

1. **Start locally:** [Quickstart](docs/quickstart.md), [Local workflows](docs/local-workflows.md).
2. **Run and inspect:** [Workflows](docs/workflows.md), [Project definition](docs/project-definition.md), [Pipelines](docs/pipelines.md), [Observing](docs/observing.md), [Reproduce and replay](docs/reproduce-replay.md), [Artifacts CLI](docs/artifacts-cli.md).
3. **Add machines:** [Installation](docs/installation.md), [Worker placement](docs/worker-placement.md), [Rolling upgrades](docs/rolling-upgrades.md).
4. **Operate and promote:** [Operations](docs/operations.md), [State ownership](docs/state-ownership.md), [Backup](docs/backup.md), [Operations runbook](docs/runbook-operations.md), [Promotion](docs/promotion.md), [Backfill](docs/backfill.md), [Watch](docs/watch.md).
5. **Reference:** [Data plane](docs/data-plane.md), [CLI reference](docs/cli-reference.md), [Architecture](docs/architecture.md), [Context packs](docs/context-packs.md), [SDK](docs/sdk.md), [Connectors](docs/cloud-object-storage-connectors.md), [ADRs](docs/adr/).
6. **Security:** [Threat model](docs/security/sandman-threat-model.md), [Authentication](docs/security/authentication.md), [Public/private boundary](docs/security/public-private-boundary.md), [M13 boundaries](docs/m13-boundaries.md).

The full documentation tree is in [docs/](docs/); runnable examples are in [examples/](examples/).

## Contributing

Development build/vet/test, conformance contract, local test fabric, test
environment knobs, docs policy checks, release cutting, and the public/private
review requirement are in [CONTRIBUTING.md](CONTRIBUTING.md). The conformance
suite (`go test ./conformance/`) and Go `client` package define the behavior
contract; read
[Public/private boundary](docs/security/public-private-boundary.md) before
adding content.

## Security

Sandman is built for one team on a private network with one control plane per
LAN. The daemon owns the Docker socket, so reaching the daemon or a worker is
effectively equivalent to running containers as a privileged user on that
host. HTTP Basic Auth and the bounded opt-in `rbac` slice gate parts of the
HTTP surface, and optional `SANDMAN_WORKER_TOKEN` (a shared plaintext secret)
gates worker registration and `/exec`, but the text job protocol is outside
HTTP auth, there is no daemon TLS, no per-worker identity/mTLS, no complete
route authorization, and no physical tenant isolation. Workspaces and
environments scope ownership and configuration, not tenancy. Keep ports 4242
and worker exec ports private.

Secrets live in the control plane's secret store, never in `sandman.yaml`;
backups omit secret material. See the [threat model](docs/security/sandman-threat-model.md),
[authentication](docs/security/authentication.md),
[public/private boundary](docs/security/public-private-boundary.md), and
[workspace model](docs/workspace-model.md).

## License

MIT License. See [LICENSE](LICENSE). The software is provided without
warranty; see the license text for details.
