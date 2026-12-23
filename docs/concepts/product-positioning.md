# Product positioning: target users, first screen, and reader journeys

Status: Stable — product and documentation positioning brief. It describes
the intended first impression and reader path for the current implementation.
It does not add features or change runtime behavior; implementation contracts
remain in [README](../../README.md), [quickstart.md](../getting-started/quickstart.md),
[local-workflows.md](../getting-started/local-workflows.md), [workflows.md](../guides/workflows.md),
[promotion.md](../guides/promotion.md), and
[the threat model](sandman-threat-model.md). Status, maturity, qualification,
compatibility, and scope facts are owned by the sources listed in the
[documentation conventions](../documentation-conventions.md#authoritative-sources-and-ownership),
not by this positioning brief.

## One-sentence description

Sandman runs versioned data pipelines across machines you own: start locally
with Docker, add CPU or GPU workers on your network, and trace every output
back to its inputs and execution.

Shortform for metadata or a CLI tagline:

> Versioned data pipelines on machines you own.

The full story in one line: **execution plus versioned data produces
trustworthy outputs** — Sandman runs the container, commits the result as an
immutable revision, and records the inputs, pipeline version, worker, and
image digest behind it, so a file can be inspected, compared, promoted, or
traced rather than taken on faith. The limits remain part of the story: one
trusted team on a private LAN, explicit placement, declared inputs, and no
Kubernetes, database, or cloud account required for the core workflow.

## Product names

Use these names consistently in product and operator surfaces:

| Name | What it is |
| --- | --- |
| **Sandman** | The product: a single-team control plane and worker fleet for a trusted private network. |
| **`sandman`** | The CLI binary and command name. |
| **Sandman daemon** | The control plane role, started by `sandman daemon`. |
| **Sandman worker** | The execution host role, started by `sandman worker`. |
| **Sandman Console** | The read-only browser app served by the daemon at `/` (assets under `/ui/`). |
| **Sandman Python SDK** | The Python package for the HTTP JSON API (`sandman-pipelines` distribution, `sandman` import package). |

Do not describe Sandman as a Kubernetes replacement, a cloud service, or a
multi-tenant platform. It is a single-team control plane and worker fleet for
a trusted private network, with an isolated local development mode.

## Target users and supported workloads

### Primary users

The product story is one loop: **run containerized transforms on machines the
team owns, store every input and output as a versioned revision, and make each
output traceable to the execution that produced it.** Each audience adopts
that loop at a different point.

- **Small data engineering teams** who already own Linux or macOS machines,
  Docker, and possibly a GPU box, and want reproducible pipelines without
  standing up Kubernetes, a scheduler, or a database. They get container
  execution, revisioned datasets, and provenance at one-team scale, with
  explicit placement and no autoscaling or preemption.
- **ML and document-processing teams** that turn files into derived artifacts
  (chunked text, embeddings, extracted fields, indexes) through mixed CPU and
  GPU stages, with quality checks and quarantine. They get versioned input
  and output commits, per-output lineage, and local or LAN workers for the
  container steps; Sandman runs their models, it is not a training or serving
  framework.
- **Technical operators and laboratories** running a private-LAN control
  plane and worker fleet on equipment they control. They need to see what ran
  where, why a job is waiting, which input revision produced an output file,
  and how to back up or promote a reviewed dataset; they accept a single-team
  trust boundary with no TLS by default, no tenant isolation, and partial,
  opt-in auth.

### Workloads that fit

- Containerized batch transforms over files: ETL, CSV/JSON processing,
  normalization, chunking, indexing, and report generation.
- Document ingestion and OCR-style pipelines, including mixed CPU and GPU
  stages, quality checks, quarantine, and serving a built index.
- Embeddings, model evaluation, image processing, repository snapshot
  analysis, and other deterministic or GPU-accelerated batch jobs.
- Chained pipelines where one stage's committed output is the next stage's
  input, with revision-level provenance and downstream propagation.
- Scheduled work (`@every` cron inputs), size-triggered ingestion, local
  directory watching (`sandman watch`), and explicit historical backfills.
- Dataset exploration, comparison, promotion, and rollback inside one
  repository.
- Long-lived service pipelines that consume a promoted dataset.
- Ad-hoc debugging on the exact image and host a pipeline uses with
  `sandman run` or `sandman run --worker`.

### Workloads and deployments that do not fit

- Hostile or multi-tenant networks, untrusted users, or strict tenant
  isolation. Sandman's baseline is one trusted team on a private LAN with no
  TLS by default; optional auth is a boundary improvement, not a complete
  zero-trust system.
- A full cluster scheduler with preemption, autoscaling, or automatic node
  provisioning. Placement is explicit: shell choice, pipeline placement
  labels, and resource requests.
- Managed cloud infrastructure where the user does not own or control the
  execution hosts.
- Deep-learning training frameworks or serving frameworks themselves.
  Sandman runs their containers; it is not the model runtime.

## How Sandman works, in user terms

Sandman has four ideas, and they should appear in this order in first-run
material:

1. **Repositories hold immutable revisions.** A commit is a snapshot of
   files, stored by content hash. A branch points at a commit; a tag names
   one.
2. **A pipeline is a container transform triggered by a revision.** Inputs
   are declared as a repository/branch/glob (or union/cross/join/group/cron/size/git/spout
   input). A job runs the image and command, writes its `OUT` directory as a
   new commit in the pipeline's output repository, and records what produced
   it.
3. **The Sandman daemon coordinates and Sandman workers execute.** Each node
   runs the same binary. A Sandman daemon provides the control plane, API,
   discovery, and the embedded Sandman Console; a Sandman worker registers
   with it and runs containers. One Sandman daemon per LAN is the normal shape.
4. **Everything is files and provenance.** State is plain files under a
   state directory, not an external database. Output commits carry lineage to
   input commits, pipeline versions, execution participants, and image
   digests.

## Execution model: make these roles explicit

Do not use "runs on the fleet" as a catch-all. Use the precise role below.

| Term | What it means | What it is not |
| --- | --- | --- |
| **Direct peer execution** | `sandman run <node> -- <image> <cmd...>` opens the job protocol to a daemon node and streams an ephemeral container with live stdin/stdout/stderr, signals, and the container's exit code. The shell chooses placement (for example `sandman nodes \| grep gpu \| ...`). `sandman run --worker <name>` targets a registered execution worker ad hoc through its `/exec` endpoint, resolving the worker by name via the control plane. | It is not a queued or scheduled pipeline job. It produces no repository commit, provenance record, or automatic retry. `run <node>` cannot target a worker's placement endpoint directly. |
| **Embedded control plane** | The single `sandman` binary contains the Sandman daemon (control plane), API, embedded read-only Sandman Console, discovery, and state handling. `sandman daemon` runs it as a node service. `sandman dev` starts an isolated loopback control plane (plus a local Sandman worker when placement requires one) under the project's `.sandman/dev/` directory, with its own state, logs, and ephemeral loopback ports. `sandman init` and `sandman validate` are offline and need no control plane at all. | It is not a SaaS control plane, and it is not a database or external coordinator. It is not required for scaffolding or validation. |
| **Managed pipeline execution** | Declarative or API-created pipelines subscribe to input revisions. On a matching commit (or cron/size trigger), the daemon creates a job, freezes input bindings, places it on the local daemon runner or a matching registered worker, runs datums in the transform container, commits `OUT`, records provenance and a reproducibility manifest, and propagates successful output to downstream pipelines. Failures and retries are recorded. | It is not an automatic cluster scheduler: there is no preemption, autoscaling, or cross-pipeline resource broker. Parallelism and resource requests are per pipeline; historical backfill is explicit. |
| **Worker participation** | A Sandman worker process (`sandman worker`) registers with a control plane, advertises an address, placement labels (such as `cpu` or `gpu`), capabilities, and GPUs, and executes containers for placed jobs and `/exec` requests. It has no control-plane duties. The control plane places work onto it; it does not schedule the fleet by itself. | A Sandman worker is not a second daemon and does not advertise the job protocol for `sandman run <node>`. A local worker is started automatically by `sandman dev` for placed pipelines; a distributed worker is started explicitly. |
| **External infrastructure requirements** | Core local use requires Linux or macOS, the `sandman` binary, Docker for container execution (the quickstart's placed templates check `docker version`), and the declared image available locally or pullable from its registry. Multi-machine use additionally requires network reachability and a private LAN; mDNS discovery works on one L2 segment, with `sandman attach` or a static `-control` URL for routed hosts. | No Kubernetes, external database, message broker, scheduler daemon, cloud account, object store, or identity provider is required for the core local and LAN workflows. S3/object-storage connectors, external OIDC, and published service ports are optional integrations, not prerequisites. |

## Why Sandman is useful

| Alternative | What it does well | What Sandman adds |
| --- | --- | --- |
| Shell + `ssh` + `docker run` | Immediate, transparent, composable process control on machines you own. | Immutable input/output revisions, pipeline triggers, datums, provenance, and a queryable execution record while keeping the shell-like `run` verb. |
| Git/DVC-style data versioning | Versioned files and content deduplication. | Executable transforms tied to those revisions, container execution on local or network workers, downstream propagation, and per-output traceability. |
| Airflow/Kubeflow/Kubernetes stacks | Rich orchestration, scheduling, autoscaling, and ecosystem integrations. | A single static binary with no Kubernetes, database, or external coordinator for one team's private machines; jobs are containers, outputs are commits, and provenance is the graph. |
| Cloud-managed pipelines | Managed infrastructure, scaling, and hosted services. | Data and execution stay on machines the team owns; no cloud account or managed control plane is required for the core workflow. |
| Notebook or ad-hoc scripts | Fast iteration while developing. | Repeatable execution identity (pipeline version, input commits, image digest, worker), revisioned outputs, comparison, promotion, and backfill. |

The tradeoff is intentional: Sandman is smaller and more inspectable than a
cluster orchestrator, but it assumes a trusted private network, explicit
placement, and a team willing to describe pipelines as container transforms.

## Infrastructure and trust boundary

Use this language consistently on first screens and in security-adjacent
copy:

> Sandman is built for a single team on a private network. The daemon owns
> the Docker socket, so reaching the daemon or a worker is effectively
> equivalent to running containers as a privileged user on that host. HTTP
> Basic Auth and the bounded opt-in RBAC slice can gate parts of the HTTP
> surface, and `SANDMAN_WORKER_TOKEN` can gate worker registration,
> cache/object routes, and `/exec`, but there is no daemon TLS, no per-worker
> identity/mTLS, no complete route authorization, and no physical tenant
> isolation. Keep ports 4242 and 9595 private to the fabric; do not expose
> them to the internet or an untrusted LAN.

Requirements, stated plainly:

- **Local quickstart:** Linux or macOS with Docker running, a built or
  installed `sandman` binary, loopback ports free, and `python:3.12-slim`
  available on the Docker host (the templates do not pull images themselves;
  first-time pulls need network).
- **Distributed fleet:** a control-plane host running a Sandman daemon
  (`sandman daemon`, default `:4242`), execution hosts running Sandman workers
  (`sandman worker`) with Docker and
  a reachable advertised address (`-advertise` for remote hosts), placement
  labels matching the pipeline (for example `-label cpu` or GPU
  advertisement), and network/mDNS visibility or an explicit static peer or
  `-control` URL.
- **Trust:** private LAN or an L2 segment you control. Optional HTTP Basic
  Auth covers the HTTP API, MCP, Sandman Console, and worker registration when
  configured; the text job protocol is outside HTTP auth; worker `/exec` and
  cache/object worker routes are unauthenticated unless a shared
  `SANDMAN_WORKER_TOKEN` is set on both ends and the worker is reachable, and
  worker `/service` has no token check. Labels, workspaces, and environments
  scope ownership and configuration; they are not a tenant boundary.
- **Data and secrets:** state lives in plain files under the state directory
  (`/var/lib/sandman` on Linux by default, or a per-project directory in dev).
  Secrets are referenced by name in project files and their values live in
  the control plane's secret store, never in `sandman.yaml`. Backups omit
  secret material. Private data, endpoints, and credentials stay out of this
  public repository.

## First-run promise and expected result

The first run should prove one complete loop on one machine, with no LAN
required:

```sh
sandman init python-etl python-etl-demo
cd python-etl-demo
sandman validate sandman.yaml
sandman dev --once
```

Promise:

> Run one real containerized pipeline on your machine and get a versioned
> output commit you can inspect, without configuring a cluster, database, or
> network service.

Expected observable result:

- `validate` reports the project is valid and requires no daemon.
- `dev --once` starts an isolated loopback control plane and a local
  `cpu`-labelled worker under `.sandman/dev/`, applies the project, publishes
  the sample data as one `raw@master` commit, runs the `transform` pipeline to
  success, and stops both children cleanly.
- The output repository `transform` has a finished commit containing
  `clean.csv` and `summary.json`; for the `python-etl` sample, `summary.json`
  reports `rowsRead: 5`, `rowsWritten: 4`, and `totalAmount: 272.5`.
- The command exits `0` only when the job succeeds and cleanup succeeds. State
  and logs remain under `.sandman/dev/` for inspection unless `--clean` is
  passed. A success log may be empty because the template transform prints
  nothing; the job record, output commit, and manifest are the evidence.
- No LAN advertisement, system service, or state outside the project is
  created by `dev`.
- Beyond the first run, the [examples landing page](../examples/README.md)
  indexes three deterministic process-backend reference examples and three
  opt-in real workflow examples, each with prerequisites, outputs, and
  limits: document processing and search (offline real Markdown/text parsing,
  lexical index, and live loopback HTTP search API; no Docker or GPU),
  PostgreSQL Docker (real `postgres:17-alpine` source container; skips unless
  Docker is available or `POSTGRES_DOCKER_EXAMPLE_REQUIRE=1`), and
  hardware-backed GPU inference (real NVIDIA CUDA Driver API kernel; skips with
  `no_gpu_runtime` when no driver/device is present unless
  `GPU_INFERENCE_HARDWARE_REQUIRE=1`, and never falls back to CPU). None of
  these examples runs a containerized Sandman transform or a Sandman-placed GPU
  job, and none is a production OCR, embedding, or model-quality claim.

Do not promise a strict wall-clock time in public copy. Execution depends on
the host and image cache; the quickstart's phase numbers are targets, not
guarantees. If Docker is missing or the image is unavailable, say so up front
rather than after `dev` fails preflight.

## First-screen copy

Use this as the canonical top-of-document block for the README or docs home.
It leads with the outcome, shows a compact demo and the smallest successful
command path, and keeps requirements and trust visible without a wall of
caveats.

````markdown
# Sandman

Sandman runs versioned data pipelines across machines you own: start locally
with Docker, add CPU or GPU workers on your network, and trace every output
back to its inputs and execution. The same single static binary runs the
daemon control plane and the workers.

Next: [Install](#installation) · [Quickstart](docs/getting-started/quickstart.md) · [Investigate a revision](#inspect-and-investigate) · [Documentation](#documentation) · [Examples](docs/examples/README.md) · [Security](#security)

![Terminal demo: sandman init, validate, and dev --once run the python-etl sample and produce a transform output commit with clean.csv and summary.json](docs/assets/readme-demo.svg)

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
- **Distributed:** run one Sandman daemon (`sandman daemon`) control plane on a
  host and Sandman workers (`sandman worker`) on machines with CPU or GPU
  capacity; no Kubernetes, database, broker, or cloud account is required for
  the core workflow.
- **Trust:** built for one team on a private LAN with one control plane per
  LAN. The Sandman daemon owns the Docker socket; keep fabric ports private. See
  [Security](#security).

Next: [Quickstart](docs/getting-started/quickstart.md) ·
[Local workflows](docs/getting-started/local-workflows.md) ·
[Workflows](docs/guides/workflows.md)
````

For a shorter CLI/`sandman init` next-step line, use:

> Next: `sandman dev --once` to run the sample pipeline locally, or
> `sandman dev` to keep the dashboard running while you edit.

For the docs home navigation, order links by reader intent rather than
feature inventory:

1. **Start locally** — quickstart and local workflows.
2. **Run and inspect pipelines** — workflows, jobs, logs, trace, compare.
3. **Add machines** — workers, placement, discovery/attach, security posture.
4. **Operate and promote** — promotion, backfill, backup/operations,
   state ownership.
5. **Reference** — project definition, CLI/API contracts, ADRs, limits.

## Reader journeys

Each journey should be reachable from the first screen, should name its
starting command, and should end with an observable artifact or decision.

### 1. Local quickstart: scaffold and run

**Goal:** go from an empty directory to one successful pipeline execution
without a LAN or a preexisting daemon.

**Path:**

```sh
sandman init python-etl python-etl-demo
cd python-etl-demo
sandman validate sandman.yaml
sandman dev --once
```

**Expected result:** exit `0`, a successful `transform` job, one output commit
with `clean.csv` and `summary.json`, and isolated state/logs under
`.sandman/dev/`. Mention that `sandman dev --clean` starts fresh and that
`init` is offline and idempotent.

### 2. Inspect the output

**Goal:** see what the job produced and where it came from.

**Path:** run `sandman dev` (long-running) in one terminal so the loopback
control plane stays up. Using the address printed in the banner (default
`127.0.0.1:14242`):

```sh
sandman ls transform@master --addr 127.0.0.1:14242
sandman get transform@master:summary.json --addr 127.0.0.1:14242
sandman logs --job <job-id> --addr 127.0.0.1:14242
```

Open the Sandman Console URL from the banner to see Flow, DAG, Attention, Jobs,
Fleet, and the Dataset page. Note that template transforms are silent on
success, so an empty log is expected; the job record and commit are the
evidence.

**Next:** change the pipeline or input and rerun.

### 3. Modify and rerun

**Goal:** make a change and observe a new revision and job.

**Path:** while `sandman dev` is running, edit `sandman.yaml` (for example
change the transform command or resources) or edit `data/orders.csv`. The dev
watch loop validates and applies the new project version, then publishes the
changed data as a new commit to `raw@master`, which triggers the pipeline. An
invalid `sandman.yaml` keeps the previous deployment running and prints
diagnostics. For a one-shot rerun with preserved state, run `sandman dev
--once` again; unchanged pipeline version plus input head reuses the existing
successful job.

**Expected result:** a new job for the new pipeline version or input commit,
and a new output commit. Removing a pipeline from `sandman.yaml` is an
explicit `sandman apply`, not a watch action; deletions in `data/` are not
propagated by the dev watcher.

### 4. Lineage and comparison

**Goal:** answer "what produced this file?" and "how do two executions
differ?"

**Path:**

```sh
sandman trace transform@master:summary.json --addr 127.0.0.1:14242
sandman job compare <job-a> <job-b> --addr 127.0.0.1:14242
```

`trace` resolves the output file to its producing job, pipeline version,
input bindings and commits, worker, image digest, and bounded logs, and
reports missing evidence as explicit gaps rather than guessing. `job compare`
compares two immutable reproducibility manifests and lineage, showing whether
inputs, pipeline version, image digest, worker, attempts, timing, and outputs
match. The Dataset page's Browse/Preview/Compare/Lineage/History tabs expose
the same revision view in the browser.

**Expected result:** a concrete producer chain with no hand-waving, and a
read-only diff between runs that can explain a replay, retry, or changed
worker.

### 5. Add workers

**Goal:** move execution onto another machine without changing the project
definition.

**Path:**

1. Start a control plane on the coordinating host:
   `sandman daemon -name control -state /var/lib/sandman`.
2. Start a worker on an execution host with Docker and a reachable address:
   `sandman worker -control http://<control-plane-host>:4242 -name worker-1
   -port 4343 -advertise <worker-host>:4343 -label cpu` (add `-gpu`/labels for
   GPU or specialized placement). For cross-host workers, set the same
   `SANDMAN_WORKER_TOKEN` on both ends and keep ports private.
3. Verify registration with `sandman nodes --addr <control-plane-host>:4242`.
4. Add a `prod` context in `.sandman/contexts.yaml`, then run `sandman plan
   sandman.yaml --context prod` and `sandman apply sandman.yaml --context
   prod`.
5. Publish input explicitly with `sandman put <file> raw@master:<path> --addr
   <control-plane-host>:4242` (or use `sandman watch` for directory ingestion).
   `apply` never uploads sample data to another control plane.

**Expected result:** the worker appears with its labels, the applied project is
deployed, and the explicit input commit triggers the pipeline on the worker.
The Sandman Console Fleet view shows where work runs. For a quick second-instance
experiment on one machine, the quickstart's loopback `sandman daemon -bind
127.0.0.1 -no-mdns` plus `-control http://127.0.0.1:<port>` avoids any LAN
setup.

### 6. Promote

**Goal:** move a reviewed dataset revision to a production branch and, when
appropriate, deploy the same project definition to another control plane.

**Path (data promotion, same repository):**

```sh
sandman promote plan transform@candidate --to transform@production
sandman promote apply transform@candidate --to transform@production \
  --expect-head <current-production-head>
```

Use the plan's head and optional plan hash to pin the reviewed promotion.
Promotion moves a branch pointer to an existing finished revision in the same
repository; it creates no new commit, rewrites no history, and refuses
cross-repository moves. Use `--validation-policy require` when quality gates
must block; the apply is atomic and idempotent, and a replay of the same key
does not spawn duplicate downstream work.

**Path (deploying to another control plane):** `sandman apply sandman.yaml
--context prod` deploys the project definition and creates repositories and
pipelines; it does not copy data. Move inputs explicitly with `sandman put`
or a connector/watch path, then verify with `sandman status`.

**Expected result:** a reviewed plan, an explicit branch move with an audit
record and downstream delivery, or a clearly distinguished project deployment
with explicit data publication. Do not describe `promote` and `apply` as the
same operation.

## Wording guidance for README, CLI, and docs home

### Use

- **Lead with the owned-machine outcome**, then the mechanism: "Run versioned
  data pipelines across machines you own." Mention Docker, local start,
  workers, and lineage in that order. Keep the opening free of obscure song,
  album, or brand in-jokes that delay the value proposition.
- **Keep the hero/demo asset compact and local**: a broad, short terminal or
  screenshot asset in the repo, with alt text that names the commands and the
  observable result rather than a generated filename. Keep the terminal demo
  as the primary first-screen visual and place the decorative hero
  illustration below the first commands; keep the hero PNG compressed (width
  at most 1000px and palette-optimized) so the download stays small.
- **State the daemon-and-worker shape near the top**: one static binary for a
  control plane and workers, one control plane per LAN by default, with the
  isolated loopback `dev` path called out separately.
- **Put navigation before illustration**: title, one-sentence description, and
  a compact next-links line come before any image; the first executable
  command block follows a single compact terminal demo, never stacked large
  screenshots.
- **Name the command that produces the first result** (`sandman dev --once`)
  and the artifact it leaves (`transform` commit with files). "Ten minutes"
  may be used only as a target alongside the quickstart caveat; never as a
  promise.
- **State what is required versus optional:** Docker and the image for the
  quickstart; Docker and network reachability for workers; no Kubernetes,
  database, broker, or cloud account for the core. S3, OIDC, object storage,
  and public service exposure are optional.
- **Keep trust visible but scoped:** "single team on a private LAN", "daemon
  owns the Docker socket", "no TLS by default", "keep fabric ports private".
  Link to the threat model and security posture rather than reproducing every
  caveat on the first screen.
- **Distinguish the verbs:** `run` is direct ephemeral execution; `dev` is an
  isolated local control plane and worker; pipelines are managed execution
  tied to revisions; `worker` participates in a fleet; `apply` deploys a
  project; `promote` moves a branch pointer; `put` transfers data.
- **Use "commit", "pipeline", "job", "worker", and "revision"** with their
  documented meanings. Avoid "cluster", "scheduler", "orchestrator", and
  "fleet" on the first screen unless the surrounding sentence explains that
  there is no cluster scheduler and one daemon per LAN is the normal shape.
- **Prefer concrete nouns over adjectives:** "output commit containing
  clean.csv and summary.json", not "powerful, seamless data orchestration".
- **Pair every capability claim with its boundary when it matters:** GPU
  placement is label/request-based, not automatic; backfill is explicit;
  promotion is same-repository; workspaces scope ownership and are not tenant
  isolation.
- **Use plain process language:** stdout/stderr stream live, Ctrl-C forwards
  a signal, exit codes return verbatim. This is a differentiator for users
  coming from `ssh` and Docker.

### Avoid

- "Serverless", "zero-ops", "infinite scale", "production-grade multi-tenant",
  "secure by default", "replaces Kubernetes", or "automatic cluster
  scheduling".
- Calling `sandman dev` a "cluster" or implying it registers on the LAN. It is
  loopback-only and isolated under `.sandman/dev/`.
- Calling a Sandman worker a daemon or saying `sandman run <node>` targets a
  worker. Sandman workers are execution participants placed by a control plane,
  and ad-hoc worker runs use `sandman run --worker`.
- Saying `apply` uploads data or that `promote` deploys a project.
- Claiming the six starter templates are production OCR, embedding, or ML
  systems. They are deterministic, dependency-free starting points; the
  document-intelligence reference is the larger example.
- Claiming complete RBAC or tenant isolation. RBAC is an opt-in bounded slice
  with partial route coverage; there is no daemon TLS or per-worker mTLS.
- Promising reference images can be pulled without network on a cold host.
  Pre-pull or network access is required.

### First-screen copy checklist

A README or docs-home opening screen is complete when a new reader can answer
all five in one viewport:

1. **What is it?** One sentence naming versioned pipelines, owned machines,
   Docker, workers, and traceability.
2. **Can I try it now?** A four-command local path and the expected artifact
   (or a link directly to the quickstart with the same command block).
3. **What do I need?** OS, Docker, image availability; no Kubernetes/database
   for local use.
4. **Who runs where?** A short sentence or three-bullet explanation of daemon,
   worker, and local dev, plus a link to workflows.
5. **What is the trust assumption?** One sentence on trusted private LAN,
   Docker-socket power, and where the security posture lives.
