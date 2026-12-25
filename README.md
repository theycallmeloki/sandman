# Sandman

Sandman runs versioned data pipelines across machines you own: start locally
with Docker, add CPU or GPU workers, and trace every output back to its inputs
and execution. One static binary runs the daemon control plane and workers.

Next: [Install](#installation) · [Quickstart](docs/getting-started/quickstart.md) · [Investigate a revision](#inspect-and-investigate) · [Documentation](#documentation) · [Examples](docs/examples/README.md) · [Security](#security)

![Terminal demo: sandman init, validate, and dev --once run the python-etl sample and produce a transform output commit with clean.csv and summary.json](docs/assets/readme-demo.svg)

```sh
sandman init python-etl python-etl-demo
cd python-etl-demo
sandman validate sandman.yaml
sandman dev --once
```

`dev` starts an isolated local control plane and worker on loopback, runs the
sample pipeline in a container, and leaves a versioned `transform` commit with
`clean.csv`, `summary.json`, and recorded provenance.

- **Install:** download the prebuilt release binary and its matching `.sha256`
  checksum, verify it, and put it on `PATH`; see [Installation](#installation). `make build` builds the same static binary from source.
- **Local requirements:** Linux or macOS, Docker, and `python:3.12-slim`
  available locally (or network access to pull it).
- **Distributed:** run one `sandman daemon` control plane on a host and
  `sandman worker` on machines with CPU or GPU capacity; no Kubernetes,
  database, broker, or cloud account is required for the core workflow.
- **Trust:** built for one team on a private LAN with one control plane per
  LAN. The daemon owns the Docker socket; keep fabric ports private. See
  [Security](#security).

## Installation

Sandman is a single static Go binary; `init`, `validate`, and `dev` need no
Sandman service, and installing under `$HOME/.local/bin` needs no sudo
(container steps still need a running Docker daemon). Download the prebuilt
release binary for your platform (`sandman-linux-amd64`, `sandman-linux-arm64`,
`sandman-darwin-amd64`, or `sandman-darwin-arm64`) and its matching `.sha256`
file into a fresh temporary directory, verify it, and install it. Platform
details, `VERSION` selection, source builds, and failure behavior are in
[Installation](docs/getting-started/installation.md#install-the-binary); the
commands below abort on a failed download or checksum and replace an existing
binary only after verification:

```sh
VERSION=x.y.z  # published release, no leading v
asset=sandman-linux-amd64  # or sandman-linux-arm64, -darwin-amd64, -darwin-arm64
base="https://github.com/theycallmeloki/sandman/releases/download/v$VERSION"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-install.XXXXXX")" || exit 1
curl -fsSL "$base/$asset" -o "$tmp/$asset" || \
  { echo "download failed: $asset; not installing" >&2; rm -rf "$tmp"; exit 1; }
curl -fsSL "$base/$asset.sha256" -o "$tmp/$asset.sha256" || \
  { echo "download failed: $asset.sha256; not installing" >&2; rm -rf "$tmp"; exit 1; }
(cd "$tmp" && { sha256sum -c "$asset.sha256" || shasum -a 256 -c "$asset.sha256"; }) || \
  { echo "checksum verification failed; not installing $asset" >&2; rm -rf "$tmp"; exit 1; }
mkdir -p "$HOME/.local/bin" && install -m 0755 "$tmp/$asset" "$HOME/.local/bin/sandman" || \
  { rm -rf "$tmp"; exit 1; }
rm -rf "$tmp"
export PATH="$HOME/.local/bin:$PATH"  # add to your shell profile
sandman init python-etl python-etl-demo && cd python-etl-demo
sandman validate sandman.yaml && sandman dev --once
```

Source build (Go 1.26.5 and make): `make build` creates `./sandman`, or `CGO_ENABLED=0 go build -o sandman .`. For service-managed installs, workers on other machines, `SANDMAN_WORKER_TOKEN`, discovery, ports, macOS, GPU, and updates, see [Installation](docs/getting-started/installation.md).

## Run your first pipeline

`init` scaffolds one of six offline templates and `validate` checks `sandman.yaml`
strictly offline; neither needs a control plane. Container runs need a reachable
Docker daemon and `python:3.12-slim`; `dev` checks `docker version` first.

**Run once (`sandman dev --once`)** starts an isolated loopback control plane and
local `cpu` worker under `.sandman/dev/`, publishes the sample input, applies the
project, runs `transform`, and stops both. Successful outcome: exit `0` and a
`transform` commit with `clean.csv` and `summary.json` (5 rows read, 4 written, total 272.5).

**Explore interactively (two terminals)** runs the same control plane and worker
with `sandman dev` in terminal one and keeps them running while watching
`sandman.yaml` and `data/`; use the banner address in terminal two for inspection
and investigation:

```sh
# terminal one
sandman dev

# terminal two (same project directory)
sandman investigate transform@master --addr 127.0.0.1:14242
```

Successful transform outcome: the job completes with `clean.csv` and
`summary.json` (`inputFiles: 1`, `rowsRead: 5`, `rowsWritten: 4`, `totalAmount: 272.5`),
and `sandman investigate transform@master --addr 127.0.0.1:14242` reports
`stage dataset` and `stage job` `ok`, `stage promotion` `ok` (`applyable=true`),
and explicit `complete: false` gaps for missing quality and cost evidence.
The [Quickstart](docs/getting-started/quickstart.md) walks the full project
through inspection, edit/rerun, comparison, failed quality, blocked promotion,
recovery, and the recovered successful output; see [Local workflows](docs/getting-started/local-workflows.md) and [Project definition](docs/guides/project-definition.md).

## Inspect and investigate

`sandman investigate <repo@rev>` renders a read-only nine-stage journey over one resolved revision: dataset, revision, job, inputs, pipeline, quality, comparison, promotion, and recovery/rollback. Each stage reports a closed status (`ok`, `attention`, `blocked`, `unknown`, or `not_applicable`), counts, reasons, gaps, and evidence targets. Missing or bounded evidence is reported in `gaps`/`truncated` and never converted to `ok`; branch heads are snapshotted once, and dataset facts stay pinned to the immutable commit.

```sh
sandman investigate transform@master --addr 127.0.0.1:14242
```

Successful first-run outcome (abbreviated): the transform has completed with
two files (`clean.csv`, `summary.json`; 5 rows read, 4 written, total 272.5) from
one input commit, and the investigation keeps explicit gaps for absent quality
evidence and cost estimate:

```text
complete: false truncated: false gaps: 2 stages: 9 (ok=4 attention=0 unknown=2 not_applicable=3 blocked=0)
stage dataset order=1 label="Dataset" status=ok truncated=false summary="transform@master has 2 files at commit <commit>"
stage job order=3 label="Producing job" status=ok truncated=false summary="1 producer job(s): success=1 failed/killed=0"
stage promotion order=8 label="Promotion eligibility" status=ok truncated=false summary="destination transform@master: applyable=true blocking=0 warnings=0"
```

Short failed-quality demonstration after adding a failing gate: `stage job`,
`stage quality`, and `stage promotion` report `blocked`, while missing evidence
stays `unknown`, never `ok`:

```text
stage quality order=6 label="Quality assessment" status=blocked summary="quality outcome failed: 1 producer job(s), 1 report(s), 0 contract evaluation(s)"
stage promotion order=8 label="Promotion eligibility" status=blocked summary="destination transform@master: applyable=false blocking=1 warnings=1"
```

Worked failure output, recovery, and the recovered successful rerun are in the
[Quickstart failed-quality step](docs/getting-started/quickstart.md#5-simulate-failed-quality-and-blocked-promotion)
and [recovery step](docs/getting-started/quickstart.md#6-recover-and-confirm-a-promotable-revision). The same document is available with `--json` (`client.DatasetJourney`) and in the console at `#/investigate`; see [Dataset analysis](docs/guides/dataset-analysis.md), [Revision comparison and promotion](docs/guides/revision-comparison-and-promotion.md), and [Failure recovery](docs/guides/failure-recovery.md). Field contracts use three evidence honesty levels: **observed** (recorded job/manifest/quality facts), **inferred** (derived from recorded facts under a stated rule), and **unknown** (missing, truncated, or conflicting evidence, never a pass).

## Why Sandman

Sandman keeps the immediacy of `ssh` and `docker run` while adding immutable
revisions, managed pipeline triggers, and per-output traceability.

<img width="760" height="608" alt="Sandman illustration: one static binary runs the local control plane and workers that execute containerized pipeline transforms over immutable repositories." src="docs/assets/sandman-hero.png" />

| Alternative | What it does well | What Sandman adds |
| --- | --- | --- |
| Shell + `ssh` + `docker run` | Transparent process control on owned machines. | Immutable revisions, pipeline triggers, datums, provenance, and a queryable execution record while keeping the shell-like `run` verb. |
| Git/DVC-style data versioning | Versioned files and content deduplication. | Executable transforms tied to revisions, container execution on workers, downstream propagation, and traceability. |
| Airflow/Kubeflow/Kubernetes stacks | Rich orchestration, scheduling, autoscaling, and ecosystem integrations. | A single static binary with an embedded control plane (no Kubernetes, external database, or separate cluster scheduler) for one team's private machines; jobs are containers and outputs are commits. |
| Cloud-managed pipelines | Managed infrastructure, scaling, and hosted services. | Data and execution stay on machines the team owns; no cloud account or managed control plane is required for the core workflow. |
| Notebook or ad-hoc scripts | Fast iteration while developing. | Repeatable execution identity (pipeline version, input commits, image digest, worker), revisioned outputs, comparison, promotion, and backfill. |

The core workflow needs no Kubernetes, database, broker, cloud account, object store, or identity provider; the embedded daemon owns placement, one daemon per LAN. S3 connectors, external OIDC, and published service ports are optional. Sandman is smaller than a cluster orchestrator and assumes a trusted private network, explicit placement, and container transforms. See [Product positioning](docs/concepts/product-positioning.md).

Runnable reference and opt-in workflow examples with prerequisites, outputs, and limits are indexed on the [examples landing page](docs/examples/README.md); [Workflows](docs/guides/workflows.md) and [Document ingestion](docs/guides/document-ingestion-reference.md) cover batch transforms, mixed CPU/GPU document pipelines, scheduling, and backfill. Sandman is not a fit for hostile or multi-tenant networks, strict tenant isolation, a full cluster scheduler, managed cloud hosts, or training/serving frameworks.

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
- **Embedded control plane:** `sandman daemon` runs the control plane as a
  service; `sandman dev` starts an isolated loopback control plane and local
  worker under `.sandman/dev/`; `init` and `validate` are offline. It is not a
  SaaS control plane, database, or separate coordinator service.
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
- **External infrastructure:** Linux or macOS, the binary, Docker, and the
  declared image; multi-machine use adds a private LAN. See
  [Installation](docs/getting-started/installation.md) for discovery, `attach`,
  and ports; no Kubernetes, database, broker, cloud, or identity provider.

`apply` deploys a project, `promote` moves a same-repository branch pointer,
and `put` transfers data. The daemon serves the JSON API, dashboard, and
line-oriented job protocol on `:4242`; worker placement and `/exec` use the
worker's advertised exec port. Core deployment assumes one control plane on a
trusted private LAN: reaching the daemon or a worker is effectively
equivalent to running containers as a privileged user on that host. See
[Architecture](docs/architecture/architecture.md), [Pipelines](docs/guides/pipelines.md), and
[Data plane](docs/reference/data-plane.md).

![Sandman Console Fabric DAG view showing repositories and pipelines connected by solid input edges and dashed output edges](docs/assets/screenshots/console-dag-topology.png)

## Capability maturity and limitations

Canonical labels follow [documentation conventions](docs/documentation-conventions.md). The generated
[capability support matrix](docs/reference/capability-support-matrix.md) lists per-capability maturity,
environments, restrictions, recovery, compatibility, evidence, and trust assumptions; the generated
[qualification matrix](docs/contributing/qualification-matrix.md) records per-feature maturity and evidence
levels; supported releases and mixed-version behavior are defined by [upgrade compatibility](docs/operations/upgrade-compatibility.md)
and the [compatibility support policy](docs/contributing/compatibility-support-policy.md). Capability pages and
status labels are indexed in the [documentation home](docs/README.md) and listed under [Documentation](#documentation).

| Label | Current scope |
| --- | --- |
| **Stable** | Content-addressed [data plane](docs/reference/data-plane.md), [pipelines and DAGs](docs/guides/pipelines.md), [projects](docs/guides/project-definition.md), daemon/worker fleet, [observing](docs/guides/observing.md), [backfill](docs/guides/backfill.md)/[promotion](docs/guides/promotion.md), [operations and backup](docs/operations/operations.md), [CLI](docs/reference/cli-reference.md)/API, and the seven source [connector](docs/connectors/README.md) guides. |
| **Preview** | Opt-in bounded `rbac`/session/OIDC slice, [deployment approvals](docs/guides/promotion.md) and risk gates, [dataset replication](docs/guides/dataset-replication.md), [shared object-store](docs/operations/shared-object-storage.md) filesystem mirror, [capacity planning](docs/operations/capacity-planning.md), [disk pressure](docs/operations/disk-pressure.md), [placement policy v2/v3 hints](docs/operations/worker-placement.md), [document-intelligence reference project](docs/guides/reference-document-intelligence.md), Python [SDK](docs/guides/sdk.md), and [revision assessment](docs/guides/revision-assessment.md). |
| **Experimental** | [Broker adapter](docs/architecture/broker-adapter.md) and [federation prototype](docs/architecture/federated-execution-prototype.md) are Experimental. |
| **Design** | [Approvals](docs/architecture/deployment-approvals-and-risk-gates.md), [replication trust](docs/architecture/dataset-replication-and-trust.md), [shared-object transfer](docs/architecture/shared-object-storage-and-transfer.md), [producer dispositions](docs/architecture/producer-disposition-design.md), and [identity/RBAC](docs/adr/0015-project-scoped-identity-and-access.md) are Design records; see [Feature boundaries](docs/architecture/feature-boundaries.md) for the bounded implemented slices. |

**Key limitations**

- **Identity/RBAC:** no daemon TLS, per-worker identity/mTLS, or complete route authorization; the opt-in `rbac` slice is bounded, sessions are in-memory, and the text job protocol is outside HTTP auth. Workspaces and environments scope ownership, not tenancy. Keep `4242` and worker exec ports private; see [Authentication](docs/operations/authentication.md).
- **Approvals:** risk gates and durable approval stages are a bounded slice; actor resolution is not wired to RBAC principals, so principal-bound approvals with distinct humans fail closed or are unusable in `rbac`/Bearer deployments (`approvals_require_identity`); cross-repository promotion is unsupported.
- **Replication:** Preview one-way, destination-initiated pull only; no multi-writer sync, cross-installation promotion, automatic trust of source assessments, request signing/mTLS, key-rotation chain, or WAN qualification.
- **Connectors:** source-only mirroring with static secret references, no ambient cloud identity or interactive OAuth/SSO, and provider v1 gaps; S3/PostgreSQL are L4 and no connector has L5/L6 qualification. See [Connectors](docs/connectors/README.md).
- **GPU execution:** GPUs are counted per worker via `nvidia-smi` (`-gpu` filters schedulable devices) and require a registered execution host; no GPU placement on Apple Silicon, and an unplaced local run requesting GPUs fails. The document-intelligence GPU pipeline is declared and placeable, but deterministic tests do not execute a real GPU; the opt-in hardware GPU inference example runs a real CUDA Driver API kernel directly, outside Sandman job placement.
- **Moving compatibility:** contract-tested from tagged-release wire/record fixtures, not retained old binaries; restoring with an old binary and in-place downgrades are unsupported or refused; restore a verified pre-upgrade backup to roll back.
- **Deployment and scheduling:** link-local mDNS (`attach` for routed hosts), one daemon per LAN, and no multi-control-plane federation, preemption, autoscaling, or node provisioning; placement uses labels, resources, and scoring, and backfill is explicit.
- **Artifacts and inputs:** direct `run` artifacts stay in node scratch; only declared durable job artifacts are listed/fetched; inputs are file-scoped (repo + glob) with `sandman watch`, cron, and size triggers.

No feature has recorded L6 release qualification; five have L5 clean-environment operator baselines. See [Compatibility](docs/reference/compatibility.md), [Feature boundaries](docs/architecture/feature-boundaries.md), and [Workloads that do not fit](docs/concepts/product-positioning.md#workloads-and-deployments-that-do-not-fit).

## Documentation

Start with the curated [documentation home](docs/README.md); runnable examples
are in [examples/](examples/) and the [examples landing page](docs/examples/README.md). By reader intent:

1. **Start locally:** [Quickstart](docs/getting-started/quickstart.md), [Local workflows](docs/getting-started/local-workflows.md), [Progression guide](docs/getting-started/progression-guide.md).
2. **Run and inspect:** [Workflows](docs/guides/workflows.md), [Project definition](docs/guides/project-definition.md), [Pipelines](docs/guides/pipelines.md), [Observing](docs/guides/observing.md), [Trace](docs/guides/trace.md), [Dataset analysis](docs/guides/dataset-analysis.md), [Reproduce and replay](docs/guides/reproduce-replay.md), [Artifacts CLI](docs/guides/artifacts-cli.md).
3. **Add machines:** [Installation](docs/getting-started/installation.md), [Worker placement](docs/operations/worker-placement.md), [Rolling upgrades](docs/operations/rolling-upgrades.md).
4. **Operate and promote:** [Operations](docs/operations/operations.md), [State ownership](docs/operations/state-ownership.md), [Backup](docs/operations/backup.md), [Operations runbook](docs/operations/runbook-operations.md), [Promotion](docs/guides/promotion.md), [Backfill](docs/guides/backfill.md), [Watch](docs/guides/watch.md).
5. **Reference:** [Data plane](docs/reference/data-plane.md), [CLI reference](docs/reference/cli-reference.md), [Correctness invariants](docs/architecture/correctness-invariants.md), [Context packs](docs/guides/context-packs.md), [SDK](docs/guides/sdk.md), [Connectors](docs/connectors/README.md), [ADRs](docs/adr/).
6. **Design records:** [Approvals and risk gates](docs/architecture/deployment-approvals-and-risk-gates.md), [dataset replication and trust](docs/architecture/dataset-replication-and-trust.md), [shared object storage and transfer](docs/architecture/shared-object-storage-and-transfer.md), [producer dispositions](docs/architecture/producer-disposition-design.md), [federation and remote trust](docs/architecture/federated-execution-and-remote-trust.md), [capacity management and scheduling](docs/architecture/capacity-management-and-scheduling.md).
7. **Security:** [Threat model](docs/concepts/sandman-threat-model.md), [Authentication](docs/operations/authentication.md), [Public/private boundary](docs/contributing/public-private-boundary.md), [Feature boundaries](docs/architecture/feature-boundaries.md).

## Contributing

Development build/vet/test, conformance contract, local test fabric, test
environment knobs, docs policy checks, release cutting, and the public/private
review requirement are in [CONTRIBUTING.md](CONTRIBUTING.md). Report bugs or
request features with the [bug report](.github/ISSUE_TEMPLATE/bug_report.yml) and
[feature request](.github/ISSUE_TEMPLATE/feature_request.yml) templates; open
pull requests with the [pull request template](.github/PULL_REQUEST_TEMPLATE.md);
see the [issue and pull request workflow](CONTRIBUTING.md#reporting-issues-and-pull-requests).
The conformance suite (`go test ./conformance/`) and Go `client` package define
the behavior contract; read [Public/private boundary](docs/contributing/public-private-boundary.md)
before adding content.

## Security

See the [security policy](SECURITY.md) for vulnerability reporting, supported versions, and scope; report suspected vulnerabilities privately through the repository's Security tab ([reporting a vulnerability](SECURITY.md#reporting-a-vulnerability)), never in a public issue. Sandman is built for one team on a private network with one control plane per LAN. The daemon owns the Docker socket, so reaching the daemon or a worker is effectively equivalent to running containers as a privileged user on that host. HTTP Basic Auth and the bounded opt-in `rbac` slice gate parts of the HTTP surface, and optional `SANDMAN_WORKER_TOKEN` (a shared plaintext secret) gates worker registration, cache/object routes, and `/exec` (worker `/service` has no token check), but the text job protocol is outside HTTP auth, there is no daemon TLS, no per-worker identity/mTLS, no complete route authorization, and no physical tenant isolation. Keep ports 4242 and worker exec ports private.

Secrets live in the control plane's secret store, never in `sandman.yaml`; backups omit secret material. See the [threat model](docs/concepts/sandman-threat-model.md), [authentication](docs/operations/authentication.md), [public/private boundary](docs/contributing/public-private-boundary.md), and [workspace model](docs/concepts/workspace-model.md).

## License

MIT License. See [LICENSE](LICENSE). The software is provided without warranty; see the license text for details.
