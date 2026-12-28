# Recommended deployment scenarios and trusted-network assumptions

Status: Stable — current deployment and trust guidance for supported Sandman
shapes; it adds no capability, qualification level, or trust boundary.

Sandman ships as one static binary that runs either a Sandman daemon (control
plane) or a Sandman worker (execution host). The supported product shape is deliberately small: **one
producing team on a private network, one authoritative control plane per LAN,
and explicit workers attached to it**. This page states where that shape is
recommended today, which controls are required for each deployment scenario,
and which deployment targets are not yet qualified. The authoritative
capability and security contracts remain the
[threat model](../concepts/sandman-threat-model.md),
[authentication and trust boundary](authentication.md),
[feature boundaries](../architecture/feature-boundaries.md), the
[capability support matrix](../reference/capability-support-matrix.md), and
the [qualification matrix](../contributing/qualification-matrix.md#summary).

## Deployment recommendation at a glance

| Scenario | Recommendation today | Network and trust assumption | Qualification status |
| --- | --- | --- | --- |
| Single-machine / local-first | **Recommended default.** Use `sandman dev` or a loopback daemon on one host. | One host, loopback where possible, operator-owned state directory and Docker socket. | Core and local-project workflows are implemented; per-capability levels are in the [qualification matrix](../contributing/qualification-matrix.md#summary), with manual/stopwatch limits on L5 workflows. |
| Trusted-LAN control plane | **Recommended for one team sharing a control plane.** One daemon on a private LAN with operator clients. | Private LAN or an L2 segment you control; peer-only firewall on 4242; no internet or untrusted-LAN exposure. | Implemented and documented as a trusted-LAN boundary; auth/security/secrets has no independent security audit/qualification. |
| Bounded worker fleet | **Supported within documented limits, not a multi-host qualification claim.** One control plane plus a small number of trusted workers you operate. | Same trusted private LAN; 4242 restricted to operator/worker CIDRs and 9595 restricted to the control-plane host on every worker node. | Per-capability levels are in the [qualification matrix](../contributing/qualification-matrix.md#summary); multi-host evidence is loopback/multi-process/stub-cluster, not a live second host or live Kubernetes cluster. |
| Untrusted networks, broad multi-tenancy, federation/cloud/WAN | **Not yet qualified. Do not deploy for production data or isolation claims.** | Fails the threat model's deferral conditions or activation triggers. | Identity/RBAC is a partial `Preview` feature; federation is design plus an in-memory `Experimental` prototype; replication and shared object storage are `Preview` paths. |

“Supported” here means implemented with a current contract under the
documented scope. It does not mean release-qualified: current per-feature
levels and gaps are authoritative in the
[qualification matrix](../contributing/qualification-matrix.md#summary) and
[qualification evidence](../contributing/qualification-evidence.md#explicit-limitations).
All daemon, worker, and “distributed” evidence currently uses loopback
listeners on one host, multi-process/mixed-version behavior, or deterministic
stub-cluster drills.

## Scenario 1: Single-machine / local-first

This is the lowest-risk and best-covered way to run Sandman today. A single
host runs the Sandman daemon (or the isolated `sandman dev` control plane and
local worker) with state under the project's `.sandman/dev/` directory or an
operator-controlled state directory. It needs Linux or macOS, Docker for
container execution, and the declared image available locally or pullable
from its registry. No Kubernetes, external database, message broker, cloud
account, or identity provider is required.

 **Recommended uses.** First-run scaffolding and validation, one-team pipeline
 development and batch processing, dataset exploration and promotion,
 reproducibility and replay, backup/restore drills, and single-host CPU/GPU
 work with explicit placement. See the
 [quickstart](../getting-started/quickstart.md),
 [local workflows](../getting-started/local-workflows.md), and
 [installation guide](../getting-started/installation.md#requirements). The
 [examples landing page](../examples/README.md) indexes deterministic reference
 examples plus opt-in real workflow examples (offline document processing and
 search, PostgreSQL in Docker, and hardware GPU inference), with their
 prerequisites, outputs, skip behavior, and limits.

**Required controls and assumptions.**

- Keep the isolated development control plane on loopback. `sandman dev`
  intentionally binds loopback and does not advertise on the LAN; it is not a
  cluster or a distributed node. Use `-bind 127.0.0.1 -no-mdns` for an
  isolated local daemon where appropriate.
- The daemon owns the Docker socket; reaching it is effectively privileged
  container execution on that host. Run the service as the non-root service
  user where installed, but treat host root and Docker-socket access as the
  real boundary ([host operations](../../deploy/ops/README.md)).
- Protect the state directory and secret files: `<state>/secrets/` and
  per-job secret mounts are `0700`/`0600`, and backups exclude secret material.
  Backups still contain sensitive non-secret state, including credential
  hashes, and must be protected by operator filesystem permissions. Recreate
  secrets after restore ([backup](backup.md),
  [state ownership](state-ownership.md)).
- Keep credentials out of project files and contexts. Deployment contexts are
  secret-free endpoint descriptions and use `authPasswordEnv` or
  `authPasswordFile`; literal credential fields are rejected
  ([installation: distributed control plane](../getting-started/installation.md#deploy-a-project-to-a-distributed-control-plane)).
- Treat the process execution backend as a development path with a narrower
  contract than container execution, and remember that Docker Desktop on macOS
  crosses a VM and cannot advertise GPUs.

**Limits and residuals.** There is no high availability or automatic failover;
the control plane state directory is a single authority. Many workflows are
implemented and tested but not clean-environment operator-qualified at L5, and
no feature has L6 release sign-off. On macOS, mDNS shares UDP 5353 with the
system responder and application-firewall permission is required if the
daemon binds all interfaces.

## Scenario 2: Trusted-LAN control plane

Use one Sandman daemon (`sandman daemon`) on a private network for a single
producing team whose operators reach its HTTP API, MCP transport, Sandman
Console, CLI, or text protocol. Sandman workers are optional; this scenario
includes operator clients and a control plane without a remote worker fleet.
This is the shape assumed
by the threat model's seven deferral conditions.

**Recommended uses.** One team's shared pipelines, connectors, scheduled
triggers, dataset promotion with approval policy, health/diagnostics, and
backup scheduling on a private network the team controls. See the
[installation guide](../getting-started/installation.md#service-managed-installation),
[operations](operations.md), and [observability/metrics](metrics.md).

**Required security controls.**

- Treat the trusted private LAN as the security boundary. Keep the control
  plane private; do not expose port 4242, MCP, or REST to the internet or an
  untrusted LAN. Restrict ingress to the actual operator/worker client CIDRs
  rather than all RFC1918 ([threat model](../concepts/sandman-threat-model.md)).
- Enforce a host firewall on the control plane that permits 4242 only from the
  operator host(s) and worker nodes. `deploy/ops/sandman-fabric-firewall.sh`
  and its [host runbook](../../deploy/ops/README.md) are the reference rule;
  install and verify it off-host. The rule is not installed automatically by
  the repository.
- Apply the seven deferral conditions in the threat model, or stop treating
  the LAN as the security boundary. In particular: one producing team; no
  long-lived control-plane/cluster/registry/cloud credential stored in
  Sandman; secret hygiene and backup redaction; outbound agent egress cannot
  reach 4242/9595; and the mutation audit trail is present and checked.
- Choose the operator authentication mode deliberately:
  - `disabled` is the historical trusted-LAN default with no authorization and
    is only appropriate where the firewall and host controls are the entire
    boundary.
  - `legacy-basic` is one global HTTP Basic credential mapped to the
    compatibility operator principal; it is defence against accidental access,
    not transport security.
  - `rbac` is an opt-in, partial implementation with local principals, service
    accounts, hashed tokens, scoped roles, in-memory sessions, optional OIDC,
    invitations, and audit. It is **not complete route authorization** and
    must not be presented as full RBAC or tenant isolation. See
    [authentication modes](authentication.md#authentication-modes-and-project-scoped-roles-optional).
- Run the daemon as the non-root service user with the provided systemd
  hardening, and protect `/etc/sandman/auth.env` and password files as
  described in [host operations](../../deploy/ops/README.md). A non-root
  service user is not a boundary against a Docker-socket holder or malicious
  job.
- Use HTTPS and secret references for outbound connectors and webhooks where
  deployments support them; plain `http://` webhooks send credentials in
  cleartext, and outbound destinations are privileged network configuration
  ([capability support matrix](../reference/capability-support-matrix.md)).

**Trusted-network assumptions and limits.**

- There is **no daemon TLS**, no HSTS, no trusted-proxy header authentication,
  and no per-worker identity/mTLS. Credentials, cookies, session tokens, and
  payloads are readable on the path by a network observer.
- The non-HTTP text protocol on 4242 is outside every HTTP authentication mode
  and outside the worker token; only the peer firewall and trusted LAN protect
  it.
- HTTP Basic Auth does not cover the text protocol, worker `/exec`, or worker
  `/service`. OIDC browser cookie sessions on non-loopback HTTP are refused;
  put a TLS-terminating proxy in front of non-loopback cookie sessions, and
  remember that no trusted-proxy header authentication or dashboard login UI
  exists yet.
- Rate or audit records are value-free and best-effort; host root can read or
  tamper with state and audit files. Audit shows operations and decisions, not
  request bodies, headers, query strings, or secret values, and does not
  replace authorization.
- Workspaces and environments scope ownership, configuration, quotas,
  retention, and policy. They are **not physical tenancy** and do not isolate
  data, secrets, jobs, workers, networks, or storage.
- The authorization/security evidence is L3 with no independent security
  audit/fuzz/adversarial qualification. A partial `rbac` activation can create
  false isolation; do not use it as a substitute for a trusted network or a
  second-team boundary.

## Scenario 3: Bounded worker fleet

Sandman can attach execution workers to one control plane over a trusted
private network. Workers advertise their name, address, labels, capabilities,
and GPU devices; the control plane performs deterministic placement, leases,
draining, quotas, and disk-pressure admission. This shape is supported for a
bounded fleet of hosts you operate, not as an autoscaling, multi-cluster, or
untrusted-worker platform.

**Recommended uses.** Moving containerized CPU/GPU batch work from a
coordination host onto a small number of trusted execution hosts on one LAN
or one operator-owned Kubernetes cluster; dataset pipelines with explicit
placement labels; rolling worker upgrades with drain; optional rebuildable
worker input cache; source-only connector ingestion. See
[adding an execution worker](../getting-started/installation.md#adding-an-execution-worker),
[worker placement](worker-placement.md), [worker draining](worker-draining.md),
[quotas](quotas.md), and [disk pressure](disk-pressure.md).

**Required security controls and assumptions.**

- Deploy **one authoritative control plane** per deployment. The content
  store, job records, host registry, heartbeat TTL (30 seconds), leases,
  drain marks, quotas, capacity history, and recovery journals are
  single-daemon state. There is no cross-daemon scheduling or multi-writer
  control plane ([feature boundaries](../architecture/feature-boundaries.md)).
- Restrict 4242 to operator and worker CIDRs. Restrict every worker's exec
  port (default `9595` outside the installer's `4343`) to the control-plane
  host. When a worker uses `-advertise`, it binds its exec endpoint on all
  interfaces and becomes reachable off-host; set a shared
  `SANDMAN_WORKER_TOKEN` on the control plane and every worker whenever that
  is true ([worker token](authentication.md#worker-token-optional-default-off)).
- Enforce the worker-port firewall on the worker host itself. On Kubernetes,
  worker pods use `hostNetwork: true` and a privileged dockerd-in-Docker
  sidecar; **pod NetworkPolicy does not cover hostNetwork pods**. Use the host
  firewall or a CNI that actually covers hostNetwork pods, plus the worker
  init-container rule described in the
  [Kubernetes README](../../deploy/k8s/README.md). A CNI that does not enforce
  NetworkPolicy makes the manifest a no-op.
- Treat every worker host as privileged execution infrastructure. A worker's
  Docker socket, privileged dind sidecar, GPU device visibility, or
  `hostNetwork` pod means compromise is node compromise. Only attach workers
  you operate and control on a private network.
- When HTTP Basic Auth is enabled on the daemon, configure worker registration
  with the same credentials (and use a compatible pinned worker image). The
  worker token is an additional shared bearer secret, not per-worker identity
  or mTLS; worker `/exec` is unauthenticated when the token is unset, and
  worker `/service` and `/service/refresh` have no token check at all.
- Remember that remote dispatch sends job payloads, inputs, and secret **env**
  bindings in plaintext HTTP `execRequest.Env`; secret **file** mounts stay
  control-plane-local and are not shipped to workers. Do not place
  untrusted/shared workers or cross-team data on this path.
- Use explicit placement labels and resource requests, drain a worker before
  maintenance, and follow the rolling upgrade order (workers first, daemon
  last) and shutdown procedure ([rolling upgrades](rolling-upgrades.md),
  [shutdown](shutdown.md)). A worker loss fails the affected attempt and
  releases its lease; there is no automatic job resume across a daemon crash.
- Use the control plane's scheduled backup and verification path, protect the
  archive, and run restore drills. Backups are single-installation; they are
  not disaster replication. See [backup](backup.md) and
  [runbook operations](runbook-operations.md#backup-verification-and-restore).
- If you enable the opt-in filesystem object mirror, keep its dedicated root
  outside the daemon state tree with operator-managed permissions. It is a
  daemon-written derived mirror, never authority or backup, and workers cannot
  read it directly ([shared object storage](shared-object-storage.md)).

**Limits and residuals.**

- Worker fleet placement/draining, streaming transfer, and
  compatibility/mixed-version behavior have bounded recorded evidence; their
  per-capability levels are in the
  [qualification matrix](../contributing/qualification-matrix.md#summary).
  The live `worker-1` node qualification remains deferred; there is no
  live-cluster or clean-environment fleet baseline, and all recorded
  “distributed” evidence is single-host loopback/multi-process or
  deterministic stub-cluster drills.
- Full 100 GiB object, 1M small-file, and 50 GiB / 8 GiB cgroup transfer
  qualification runs are unrun. The default 1 GiB worker cache cannot hold a
  50 GiB input, and fleet cache hit rate/relay bottleneck is unmeasured.
- Placement policy v2/v3, capacity history/forecast, disk pressure, and shared
  object storage are `Preview` features. Predictive/locality signals are
  advisory/modeled and fail closed in strict mode; the runtime reports
  `worker_direct_read_unsupported`, so shared-store hints do not change
  transfer authority.
- Kubernetes support is a reference deployment for the trusted-LAN model. It
  is not a hardened multi-tenant cluster deployment; the worker namespace is
  intentionally privileged and privileged pods bypass ordinary pod isolation.
- The control plane is not HA; its state directory is the sole authority, and
  there is no automatic failover, cross-daemon coordination, autoscaling,
  preemption, or automatic node provisioning.

## Small-team reference deployment (lab shape)

The smallest fleet worth calling distributed is one control plane plus two
execution workers on a private LAN. The checked-in reference declaration is
[`deploy/small-team/lab-fleet.env`](../../deploy/small-team/lab-fleet.env):
one daemon (`lab-daemon`), two worker hosts (`lab-worker-a` with `cpu,batch`
labels and `lab-worker-b` with `gpu,cpu,batch` labels), a 24h verified backup
schedule, and per-host firewall peers. It is a declaration, not a secret
store; credentials and `SANDMAN_WORKER_TOKEN` stay in the host-side
`/etc/sandman/auth.env` described in
[host operations](../../deploy/ops/README.md).

```sh
# Validate the shape and print the placement/capacity plan (offline).
scripts/small-team-lab.sh --manifest deploy/small-team/lab-fleet.env --check

# Print what would be rendered without writing anything.
scripts/small-team-lab.sh --manifest deploy/small-team/lab-fleet.env --dry-run

# Render host-local systemd units and fleet-summary.json into an empty tree.
scripts/small-team-lab.sh --manifest deploy/small-team/lab-fleet.env \
  --render /tmp/sandman-lab-manifests
```

`--render` writes a daemon firewall unit (`daemon/sandman-fabric-firewall.service`),
one worker unit per host (the existing `deploy/sandman-worker.service` with
only `ExecStart` flags filled in: name, control URL, exec port, advertise,
labels, and explicit GPU indices), and a deterministic `fleet-summary.json`.
It never applies units, opens ports, contacts hosts, or writes credentials.
The declaration validator also rejects secret-bearing keys (`SECRET`, `TOKEN`,
`PASSWORD`, `CREDENTIAL`) so credentials cannot drift into the manifest.
To add capacity, edit the declaration and raise `WORKER_COUNT` with a
`WORKER_<n>_*` block, then validate and render the expanded shape before
installing the new worker unit; the checked-in three-worker example is
[`deploy/small-team/lab-fleet-add-capacity.env`](../../deploy/small-team/lab-fleet-add-capacity.env).
Adding a worker never mutates the daemon state directory:

```sh
scripts/small-team-lab.sh \
  --manifest deploy/small-team/lab-fleet-add-capacity.env --check
scripts/small-team-lab.sh \
  --manifest deploy/small-team/lab-fleet-add-capacity.env \
  --render /tmp/sandman-lab-add-capacity
```

**Capacity and placement expectations.**

- The daemon's local runner handles unlabelled pipelines. Remote pipelines
  need a resource/label request matching a worker label; a job requesting
  `gpu` is unplaceable when no live worker advertises a free GPU device.
- Placement is deterministic and fail-closed. A `host=<name>` pin is a hard
  filter: a pin to a drained, stale, or unknown host stays unplaceable rather
  than falling back to another worker.
- Worker host state is in-memory with a 30s heartbeat TTL; leases and
  in-flight accounting are released on normal settlement. Adding a worker
  registers it and raises `workers.registered`/`workers.live` in
  `sandman capacity report --json` and the host status view; removing or
  losing one lowers them without touching authoritative state. A worker loss
  fails the affected attempt (it is not silently retried on another host),
  and the queued work can re-place once a compatible worker is live. A
  graceful worker shutdown deregisters immediately.
- There is one authoritative state directory and no control-plane HA,
  automatic failover, or automatic resume across a daemon crash. On daemon
  restart, stale running jobs are reconciled to failed and their leases are
  dropped; authoritative repository, tag, pipeline, job, backup, and
  recovery state remains in the state directory.
- Drain a worker (`sandman host drain <name> --timeout 5m`) before
  maintenance; existing leases finish and queued work re-places after
  `host undrain`. Do not delete drain state or write host registry files by
  hand.
- Capacity history/forecast and placement policies v2/v3 are opt-in
  `Preview` features and are not required for this shape. Start on the
  default `placement-policy-v1`; enable capacity history only when you want
  the advisory forecast/diagnosis surfaces described in
  [capacity-planning.md](capacity-planning.md).
- Schedule verified backups (24h, retain 7 / 720h in the reference
  declaration), copy archives off-host, and keep secrets out of backups;
  recreate secret material from the operator store after a restore.

**Reference deployment verification exercise.** Run the deterministic
offline exercise to prove the add-capacity, worker-loss, daemon-restart, and
restore operator paths on loopback daemons with the process runner:

```sh
scripts/small-team-recovery-exercise.sh
# optional: reuse a built binary / skip only the focused Go probes
scripts/small-team-recovery-exercise.sh --bin ./sandman
scripts/small-team-recovery-exercise.sh --skip-go-probe
```

Prerequisites are bash, coreutils, awk, and free loopback TCP ports; Go is
needed to build a temporary binary and run the focused probes unless `--bin`
or `SANDMAN_BIN` is provided and `--skip-go-probe` is passed. It needs
neither Docker jobs, a network, root, nor a cluster, and it never touches a
live state directory or secret material. The exercise validates the baseline
and add-capacity declarations offline (including rendering the third worker
unit), runs the focused capacity determinism and worker-loss/lease-release/
restart Go probes, starts a real loopback daemon, registers `lab-worker-a`,
adds `lab-worker-b` and requires `sandman capacity report --json` to report
`workers.registered`/`workers.live` rising from 1 to 2 and both hosts in
`host status --json`, then gracefully stops each worker and requires
capacity to drop to 1 and then 0. It snapshots a tagged state over the API,
restarts the daemon on the same state directory (authoritative state remains
and the in-memory host registry is empty), then runs `backup verify`,
`backup restore-drill --deep`, and starts a daemon on the restored directory
to read the tag back and pass `sandman check --json`. Its limits and the
live-lab procedures are recorded in
[runbook-operations.md](runbook-operations.md#small-team-worker-loss-and-daemon-restartrestore-exercise).
For real hosts, also verify an abrupt worker kill (SIGKILL) ages out after
the heartbeat TTL, and confirm 4242/9595 are unreachable from an allowed and
a disallowed peer as described in [host operations](../../deploy/ops/README.md).

## Not yet qualified: do not deploy for these targets

### Untrusted networks and internet exposure

Do not expose 4242, worker exec ports, MCP, or REST to the public internet,
an untrusted LAN, or untrusted client machines. There is no daemon TLS, no
per-worker mTLS, no complete route authorization, and no physical tenant
isolation. A reachable daemon or worker is effectively privileged container
execution on its host; the non-HTTP text protocol is outside HTTP auth; a
shared worker token is readable on-path and does not gate `/service`. Optional
Basic Auth and the `Preview` `rbac` slice are boundary improvements, not
internet exposure controls. The security evidence is L3 with no independent
security audit; untrusted-network use requires the deferred identity,
transport, per-worker identity, route-authorization, and adversarial
qualification work
([feature boundaries](../architecture/feature-boundaries.md#identity-and-access),
[when full RBAC/tenancy becomes required](../concepts/sandman-threat-model.md#when-full-rbactenancy-becomes-required)).

### Broad multi-tenancy

Sandman is positioned for one producing team. Workspaces and environments are
ownership/configuration scopes; they do not provide tenant-isolated storage,
backup, retention, capacity, network, worker, or audit boundaries. `rbac` is a
partial `Preview` feature with partial route authorization; workspace scope is
not authorization on many route families, approvals currently resolve their
actor through the legacy Basic compatibility principal rather than fully wired
RBAC session/token principals, and everything runs in one daemon process with
the same Docker-socket/host-root authority. A second team, program, or
external writer fails the threat model's seventh deferral condition and
requires the deferred identity/RBAC/tenancy work before production data
([workspace boundary](../concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary),
[broad multi-tenancy deferral](../architecture/architecture.md#scope-and-review-triggers)).

### Federation, cloud, WAN, and cross-installation replication

- **Live federated execution is not implemented.** The
  [federated execution design](../architecture/federated-execution-and-remote-trust.md)
  is design-only, and the checked-in
  [in-process prototype](../architecture/federated-execution-prototype.md) is
  memory-only, default-off, fake-peer, and read-only. It has no listener,
  mTLS, durable enrollment/grant/lease state, live remote execution, or
  qualified trust boundary. Current worker dispatch still sends secret env
  values in plaintext to remote workers.
- **Cross-installation replication is a bounded `Preview` pull path and is not
  production-qualified.** The selected one-way, destination-initiated pull
  path has per-installation Ed25519 identity, pinned peers, scoped source
  grants, signed manifests, and verified transfer, but no request
  signing/mTLS, key-rotation overlap chains, automatic revocation
  propagation, automatic source-assessment trust, or WAN/outage/split-brain
  qualification. Copy materialization is explicit and locally validated; it
  is not a general multi-cluster control plane
  ([dataset replication](../guides/dataset-replication.md#what-is-implemented),
  [replication boundary](../architecture/feature-boundaries.md#cross-installation-replication)).
- **Shared object storage is a filesystem mirror only.** The
  opt-in backend is daemon-written, filesystem-backed, and derived; local CAS
  remains sole authority. There are no live cloud/S3/GCS/Azure mirror drivers,
  worker direct reads, worker-to-worker reads, or peer listeners; locality
  hints for shared storage are modeled estimates that report
  `worker_direct_read_unsupported`
  ([shared object storage](shared-object-storage.md),
  [shared storage boundary](../architecture/feature-boundaries.md#shared-object-storage-and-worker-transfer)).
- **Managed cloud and WAN deployments are not qualified.** There is no
  autoscaling, provisioning, external scheduler, cross-cluster capacity
  authority, or multi-cluster capacity/backup/event/promotion federation.
  Data and execution are intended for machines the team owns and controls;
  cloud source connectors and optional object endpoints are integrations, not
  qualification of a managed cloud deployment
  ([scope deferrals](../architecture/architecture.md#scope-and-review-triggers),
  [qualification limits](../architecture/feature-boundaries.md#qualification-and-single-host-limits)).

## Capability maturity versus deployment qualification

Use the [capability support matrix](../reference/capability-support-matrix.md)
to distinguish implemented capability from maturity:

| Capability area | Documented status today | Deployment implication |
| --- | --- | --- |
| Core content store, pipelines, promotion, backup/restore, recovery, quotas, worker placement, streaming transfer, and secret handling | `Stable` with documented limits (see the matrix for per-capability conditions) | Safe to rely on within the trusted-LAN and single-control-plane scope; per-capability levels are in the qualification matrix. |
| Identity/RBAC/sessions/OIDC, deployment approvals, capacity planning, disk pressure, shared object storage, dataset replication, placement v2/v3 | `Preview` opt-in implementations | Usable with documented caveats only; each page states its implemented scope and remaining gaps. Do not treat the implementation as complete isolation, live cloud storage, or WAN replication. |
| Federated execution prototype, broker adapter | `Experimental` | Evaluation/development only; no production or compatibility guarantee. |
| Federated execution design, replication design, shared storage design, approvals design, capacity design, other proposed designs | `Design` | No runtime support; review/planning only. |

“Stable” capability maturity, “Preview” implementations, and qualification
levels are different axes. The feature boundary record is the consolidated
implemented-versus-deferred map; the
[explicit non-claims](../architecture/feature-boundaries.md#explicit-non-claims)
and [qualification limitations](../contributing/qualification-evidence.md#explicit-limitations)
constrain every claim on this page.

## Stop and redesign if a trust condition fails

The threat model's seven deferral conditions are the operative security
boundary, not optional hardening. Stop relying on the LAN boundary and complete
the deferred identity, transport, worker-identity, route-authorization, and
qualification work if any of these becomes true
([threat model](../concepts/sandman-threat-model.md#when-full-rbactenancy-becomes-required)):

- a second team, program, or external party writes pipelines or secrets;
- a user or service needs differentiated access beyond the trusted operator
  role;
- the daemon or a worker is exposed outside the private LAN, or ingress is
  widened beyond the named client CIDRs;
- workers are supplied by an untrusted party, run on shared infrastructure, or
  their Docker socket is not effectively controlled by the operator;
- regulated, customer, or cross-team confidential data is processed;
- audit must attribute an action to an authenticated principal rather than only
  detect it;
- the deployment becomes multi-cluster or multi-tenant.

Until then, the security boundary is the set of peer CIDRs, the private
network, and the operational discipline in the
[host operations runbook](../../deploy/ops/README.md) and the threat model —
not an optional Basic Auth password, not the opt-in `rbac` implementation, and not the
non-root service unit alone.

## Related documents

- [Threat model and deferral conditions](../concepts/sandman-threat-model.md)
- [Authentication and trust boundary](authentication.md)
- [Feature boundaries](../architecture/feature-boundaries.md)
- [Capability support matrix](../reference/capability-support-matrix.md)
- [Workspace model and multi-tenancy boundary](../concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary)
- [Installation and fleet setup](../getting-started/installation.md)
- [Quickstart](../getting-started/quickstart.md) and [local workflows](../getting-started/local-workflows.md)
- [Operations](operations.md), [backup](backup.md), [backup runbook](runbook-operations.md#backup-verification-and-restore)
- [Worker placement](worker-placement.md), [worker draining](worker-draining.md), [quotas](quotas.md), [disk pressure](disk-pressure.md)
- [Rolling upgrades](rolling-upgrades.md), [shutdown](shutdown.md), [upgrade compatibility](upgrade-compatibility.md)
- [Shared object storage](shared-object-storage.md) and [dataset replication](../guides/dataset-replication.md)
- [Host operations and fabric firewall](../../deploy/ops/README.md) and [Kubernetes notes](../../deploy/k8s/README.md)
- [Qualification levels](../contributing/qualification-levels.md), [qualification matrix](../contributing/qualification-matrix.md#summary), and [qualification limitations](../contributing/qualification-evidence.md#explicit-limitations)
- [Scope deferrals](../architecture/architecture.md#scope-and-review-triggers)
