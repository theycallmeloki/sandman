# Architecture

Sandman is a single-team control plane and worker fleet for a trusted
private network, with an isolated local development mode. Each node runs
the same static binary. One Sandman daemon per LAN is the normal shape; its
local runner and registered Sandman workers execute containers placed by its
control plane. There is no Kubernetes, external database, message broker, or separate
coordinator service required for the core workflow.

For the user-facing role definitions, see
[product-positioning.md](../concepts/product-positioning.md#execution-model-make-these-roles-explicit).
For concrete sequencing and data structures, see
[architecture-runjob.md](architecture-runjob.md).

## Execution roles

| Role | What it does | What it is not |
| --- | --- | --- |
| **Direct peer execution** (`sandman run <node>`) | Opens the job protocol to a daemon node and streams an ephemeral container with live stdin/stdout/stderr, signals, and exit code. The shell chooses placement. | Not a queued pipeline job; no repository commit, provenance record, or retry. Cannot target a worker's placement endpoint directly. |
| **Ad-hoc worker execution** (`sandman run --worker <name>`) | Resolves a registered execution worker through the control plane and calls its `/exec` endpoint with live output. | Not placed by a pipeline; no commit or provenance. |
| **Embedded control plane** (`sandman daemon`, `sandman dev`) | The single binary contains the Sandman daemon, API, embedded read-only Sandman Console, discovery, and state handling. `dev` starts an isolated loopback control plane and local Sandman worker under `.sandman/dev/`. `init` and `validate` are offline. | Not a SaaS control plane, database, or separate coordinator service; not required for scaffolding or validation. |
| **Managed pipeline execution** | Pipelines subscribe to input revisions. The daemon creates a job, freezes input bindings, places it on the local runner or a matching registered worker, runs datums in the transform container, commits `OUT`, records provenance and a manifest, and propagates success downstream. | Not an automatic cluster scheduler; no preemption, autoscaling, or cross-pipeline resource broker. Parallelism and resource requests are per pipeline; backfill is explicit. |
| **Worker participation** | A Sandman worker (`sandman worker`) registers with a control plane, advertises address, placement labels, capabilities, and GPUs, and executes containers for placed jobs and `/exec`. | Not a second daemon and does not serve the job protocol for `sandman run <node>`. Does not schedule the fleet by itself. |
| **External infrastructure** | Local use needs Linux/macOS, the binary, Docker, and the declared image locally or pullable. Multi-machine use adds network reachability and a private LAN (mDNS on one L2 segment, or `sandman attach`/static `-control`). | No Kubernetes, external database, message broker, separate scheduler service, cloud account, object store, or identity provider is required for core workflows. S3, OIDC, and published service ports are optional. |

## Project and client boundaries

A project file describes desired state. [Scaffolding](../reference/templates.md)
and validation work offline. [Local development](../reference/local-dev.md)
starts a loopback control plane and worker with project-local state under
`.sandman/dev/`. A successful local run leaves the deployment target unchanged.
[Plan and apply](../guides/project-definition.md) compare desired state with
the selected control plane. [Deployment contexts](../getting-started/installation.md#add-a-production-context)
select the target separately from the project definition.

The daemon owns planning, scheduling, promotion and quality decisions.
The Go client and [Python SDK](../guides/sdk.md) expose the
[HTTP contracts](../reference/json-contracts.md). The Python base package uses
the standard library. Its async client delegates blocking operations to worker
threads, so callers should bound concurrency. DataFrame integrations are optional.

## Design principles

- **Composition.** A job is argv + env + stdin. `echo data | sandman run b2
  -- alpine cat`
- **Representation.** Fleet knowledge is data: `<state>/registry` is the
  node registry, and pipeline/repo state is plain files under the state
  directory. Placement for managed pipelines is declared in the spec and
  resolved by the control plane, not hidden in code.
- **Transparency.** Output streams live, like ssh; job state is a directory
  you can inspect.
- **Silence.** Only the job's stdout goes to stdout; diagnostics go to
  stderr.
- **Repair.** Exit codes return verbatim, so `&&`/`||`/`$?` compose across
  the fabric; failures surface as broken pipes with no phantom jobs.
- **Separation.** Policy lives in the shell for direct `run`; mechanism
  lives in Docker. For managed pipelines, policy lives in the pipeline spec
  and the daemon owns the Docker socket and placement. Clients never see the
  Docker socket.
- **Parsimony.** One static binary, busybox-style verbs.

## Control plane

The Sandman daemon is the control plane: it serves the HTTP API, the Sandman
Console, and the line-oriented job protocol, owns the Docker socket, places pipeline
jobs, and records provenance. Pipelines subscribe to input revisions; every
commit carries its parentage, so the daemon knows what runs next, what
depends on what, and how failures propagate. Provenance is the graph edge:
an output commit records the input commits and pipeline version that
produced it.

## Discovery

Each daemon publishes a `_sandman._tcp.local.` service (TXT records carry
docker version and arch) and browses the same type. Peers are kept in the
registry file with a last-seen timestamp and are forgotten after 90s of
silence; a graceful shutdown announces an mDNS goodbye so peers drop the
node immediately. `cat <state>/registry` is the fleet.

mDNS on Linux delivers multicast to one socket per packet when several
processes share UDP 5353 (reuseport hashing), so a specific peer pair can
be starved while others work. The daemon therefore also gossips: each
maintenance tick it pulls one known peer's registry over the wire (`NODES`
verb) and merges it; mDNS bootstraps, TCP converges. Discovery is eventual
and never a hard dependency. Cross-subnet or non-multicast nodes use
`sandman attach <name> <addr>` to add a static peer; `sandman detach`
removes it.

## Jobs

A direct job is an ephemeral `docker run`: the daemon creates the container
with a scratch workdir, starts it attached, and relays the three fds over
the connection. Exit codes come from `docker start -a` (never `docker wait`,
which lies on `--rm` containers); signal deaths report 128+signal,
shell-style. If the client vanishes, the daemon kills the container,
leaving no orphans. Containers are named `sandman-<jobid>` and labeled with
their owning node, so a fresh daemon prunes only containers its own crashed
predecessor left behind.

Managed pipeline jobs use the same container execution substrate plus
placement, datum processing, output commits, provenance, and retries; see
[pipelines.md](../guides/pipelines.md).

## Wire protocol

Line-oriented text over TCP; control lines and length-prefixed frames for
data:

```
C: HELLO sandman/0.1
S: OK node=b2 docker=29.6.1
C: RUN
C: b2-4172-88123
C: alpine
C: CMD
C: sh
C: -c
C: echo hi
C: (blank line ends argv)
S: RUNNING b2-4172-88123
C: DATA <len>   (stdin, streaming)
C: SIGNAL INT
C: EOF
S: OUT <0|1> <len>   (stdout/stderr, streaming)
S: EXIT 0
```

One job per connection and no idle timeout, so long jobs hang like local
processes.

## One port, two protocols

The JSON API lives on the **same port** as the job protocol: each
connection is routed by its first bytes (an HTTP method line goes to the
API, `HELLO` to the text protocol). The Sandman Console rides that port too.
On the worker side, the placement API and `/exec` endpoint use the Sandman
worker's advertised exec port; they are not the daemon job-protocol port.

## State

State is plain files under the state directory (`/var/lib/sandman` on Linux
by default, `~/Library/Application Support/sandman` on macOS, or `-state` /
`$SANDMAN_STATE`):

```
repos/<repo>/refs/<branch>       one-line commit ids
repos/<repo>/commits/<id>.json   revision records
repos/<repo>/.objects/<sha>/…    file content, content-addressed (dedup)
repos/spec/…                     internal repo: one spec commit per pipeline definition
pipelines/<name>.json            pipeline records (current version)
pipelines/versions/<name>/<v>.json  immutable version history (ancestry)
jobs/<id>/job.json               job records (+ in/ and out/ scratch dirs)
logs/<jobid>.jsonl               captured container output, timestamped lines
transactions/<id>/000000.json    staged transaction operations, in order
```

Every top-level state entry's owner, authority, backup/restore, retention,
reset, GC protection, consistency checks, diagnostics, and schema/upgrade
contract is declared in [state-ownership.md](../operations/state-ownership.md). The
narrative operator view is in [operations.md](../operations/operations.md).

## Behavior contract

The `client` package is the typed Go client for the whole API, and the
conformance suite (`go test ./conformance/`) is the behavior contract: one
test per spec record, driving the API through the `client` package against a
booted daemon. If you change behavior, the suite is what says so. See
[CONTRIBUTING.md](../../CONTRIBUTING.md) for development and test details and
[sdk.md](../guides/sdk.md) for the Sandman Python SDK.

## Scope and review triggers

These limits guide architectural changes. See [feature boundaries](feature-boundaries.md)
for support details and the [qualification registry](../qualification-registry.json)
for evidence. A trigger starts a review by the listed owners. Expanding scope
requires an updated contract, tests and qualification evidence. New persistent
state also needs lifecycle, backup and consistency coverage.

| Deferred area | Current posture (alternatives) | Primary activation / review trigger | Owner roles |
| --- | --- | --- | --- |
| Additional connector families | Use the existing source-connector matrix and source-only contracts; publish unsupported sources through a supported connector, pipeline, `put`, or `watch` path. | A recurring source with a named owner, compatible credential/TLS and checkpoint model, bounded limits, deterministic tests, and evidence budget. | Connector/integration owner + architecture owner; security reviewer for new auth. |
| New scheduling abstractions | Existing triggers, connector schedules, deterministic placement, quotas, disk-pressure admission, and advisory capacity history/forecast. | A workload the existing triggers/placement/quotas cannot express, or measured queue/placement evidence plus an accepted design. | Platform-on-call + fleet-on-call + pipeline owner; storage-on-call for capacity. |
| More orchestration layers | Single job-orchestration boundary, pipeline chains/downstream propagation, explicit replay/backfill, and API/SDK integration. | A composition requirement not expressible by chains/triggers/backfill, with an accepted authority, lifecycle, and idempotency design. | Architecture owner + platform-on-call + pipeline owner; security reviewer if trust changes. |
| Broad multi-tenancy expansion | Trusted private LAN, partial opt-in `rbac`/sessions/OIDC implementation, and workspace/environment ownership scoping; no tenant-isolation claim. | Any failure of the threat model's seven conditions or an explicit multi-team, untrusted-network, or audit-attribution requirement. | Security reviewer/owner + release owner + architecture owner. |
| Independent execution modes | Existing direct peer, managed pipeline, embedded control-plane/dev, worker participation, and historical modes. | A workflow that cannot use an existing execution role and has an accepted provenance, side-effect, state, and security contract. | Architecture owner + platform-on-call + pipeline owner; security reviewer for trust/secret changes. |
| Comprehensive dashboard redesign | Embedded read-only console with the dataset page, plus CLI/API/SDK/MCP and TUI as authoritative operator surfaces. | Measured usability/accessibility gap or required browser administration tied to auth-route parity, with a frontend build, test, and asset-trust decision. | Platform-on-call + release owner + documentation maintainer; security reviewer for auth/asset trust. |
| Large-scale rewrites | Incremental, compatibility-preserving changes, additive schema versions and migrations, targeted extraction, and measured optimization. | Recorded structural bottleneck or security/regulatory requirement that incremental work cannot resolve, plus an accepted migration and qualification plan. | Architecture owner + maintainers + release owner; storage-on-call for state. |

Review these limits during release planning and qualification, at least every
six months, and when incidents, measurements or changes to trust assumptions
challenge them. Record approvals in the release ticket. See
[owners and approvals](../operations/operations.md#owners-and-approvals).
