# Deliberate deferrals: scope, rationale, and review triggers

Status: Stable — current product-scope deferral record. It states what
Sandman deliberately does not build, why, what is used instead, and when to
revisit; it changes no runtime, schema, support, qualification, or ADR
decision.

Date: 2026-12-22. Evidence baseline: repository tree at commit `250a489`.

This record complements the current product and boundary documents instead of
replacing them: [product positioning](../concepts/product-positioning.md),
[feature boundaries](feature-boundaries.md),
[expansion priorities](expansion-priorities.md), the
[capability support-matrix schema](../reference/capability-support-matrix-schema.md),
the [compatibility support policy](../contributing/compatibility-support-policy.md),
the [threat model](../concepts/sandman-threat-model.md), and the
[qualification matrix](../contributing/qualification-matrix.md). The docs home
[status legend](../README.md) and each capability page remain authoritative for
what is supported today. Proposal intake and review follow the
[product proposal guardrails](../contributing/product-guardrails.md).

A deferral here is a scope decision, not a missing implementation or a
qualification pass. Several areas have bounded or opt-in slices recorded in
[feature boundaries](feature-boundaries.md); those slices do not activate the
full scope below. Deferred areas are reviewed on the cadence and triggers in
[Review cadence and decision rule](#review-cadence-and-decision-rule); a
trigger starts a recorded review rather than approving the work by itself.

## Decision summary

| Deferred area | Current posture (alternatives) | Primary activation / review trigger | Owner roles |
| --- | --- | --- | --- |
| Additional connector families | Use the existing source-connector matrix and source-only contracts; publish unsupported sources through a supported connector, pipeline, `put`, or `watch` path. | A recurring source with a named owner, compatible credential/TLS and checkpoint model, bounded limits, deterministic tests, and evidence budget. | Connector/integration owner + architecture owner; security reviewer for new auth. |
| New scheduling abstractions | Existing triggers, connector schedules, deterministic placement, quotas, disk-pressure admission, and advisory capacity history/forecast. | A workload the existing triggers/placement/quotas cannot express, or measured queue/placement evidence plus an accepted design. | Platform-on-call + fleet-on-call + pipeline owner; storage-on-call for capacity. |
| More orchestration layers | Single job-orchestration boundary, pipeline chains/downstream propagation, explicit replay/backfill, and API/SDK integration. | A composition requirement not expressible by chains/triggers/backfill, with an accepted authority, lifecycle, and idempotency design. | Architecture owner + platform-on-call + pipeline owner; security reviewer if trust changes. |
| Roadmap and milestone-planning documents | ADRs for durable decisions, boundary/priority records for scope, release tickets for schedules and approvals, archive for dated evidence. | A durable decision needing an ADR or an external handoff artifact that cannot live in the release ticket. | Documentation maintainer + release owner + architecture owner. |
| Broad multi-tenancy expansion | Trusted private LAN, bounded opt-in `rbac`/sessions/OIDC slice, and workspace/environment ownership scoping; no tenant-isolation claim. | Any failure of the threat model's seven conditions or an explicit multi-team, untrusted-network, or audit-attribution requirement. | Security reviewer/owner + release owner + architecture owner. |
| Independent execution modes | Existing direct peer, managed pipeline, embedded control-plane/dev, worker participation, and historical modes. | A workflow that cannot use an existing execution role and has an accepted provenance, side-effect, state, and security contract. | Architecture owner + platform-on-call + pipeline owner; security reviewer for trust/secret changes. |
| Comprehensive dashboard redesign | Embedded read-only console with the dataset page, plus CLI/API/SDK/MCP and TUI as authoritative operator surfaces. | Measured usability/accessibility gap or required browser administration tied to auth-route parity, with a frontend build, test, and asset-trust decision. | Platform-on-call + release owner + documentation maintainer; security reviewer for auth/asset trust. |
| Large-scale rewrites | Incremental, compatibility-preserving changes, additive schema versions and migrations, targeted extraction, and measured optimization. | Recorded structural bottleneck or security/regulatory requirement that incremental work cannot resolve, plus an accepted migration and qualification plan. | Architecture owner + maintainers + release owner; storage-on-call for state. |

## Review cadence and decision rule

- **Cadence.** Review this record during every release planning and release
  qualification cycle, and at least every six months when no release window is
  active (next scheduled review: 2027-06-22). The owning role confirms in the
  release change ticket whether any trigger below fired. No trigger means the
  deferral remains in force without a new decision.
- **Event-driven reviews.** Revisit immediately when a trigger below fires,
  when the threat model's seven conditions are rechecked, when
  [feature boundaries](feature-boundaries.md),
  [expansion priorities](expansion-priorities.md), the
  [qualification registry](../qualification-registry.json), or a connector,
  scheduling, execution, or dashboard contract changes, or when an incident,
  benchmark capture, operator report, or security review identifies a concrete
  gap.
- **Decision rule.** A trigger starts a recorded review by the listed owner
  roles. Activating a deferred area requires the owning contract or ADR update,
  state/lifecycle/backup/deep-check coverage where state is added, tests, and
  qualification evidence updated together. Absence of a new decision does not
  approve a deferred bet, and no bounded slice closes a deferral implicitly.
- **Owner roles.** Role names follow the
  [owners and approvals table](../operations/operations.md#owners-and-approvals)
  and the [alert runbook](../operations/runbook-alerts.md). Personal names,
  dates, and approval records belong in the release change ticket, not this
  repository.

## 1. Additional connector families

**Decision.** Do not commit new source-connector families, write/destination
connectors, or ambient-identity connector authentication beyond the current
source-only matrix. The current families, shared constraints, and qualification
gaps are owned by the [connector landing index](../connectors/README.md), the
[source-connector ADR](../adr/0008-source-connectors.md), and the
[cloud object-storage abstraction ADR](../adr/0025-cloud-object-storage-connector-abstraction.md).

**Rationale.** The connector framework already covers object storage,
datasets, a relational extraction path, event streaming, a model/dataset hub,
and polling HTTP APIs behind one source-only contract: immutable commits,
durable checkpoints, bounded limits, redaction, target compare-and-swap, and
static secret-reference credentials. Adding a family adds provider-specific
auth, pagination, change detection, limits, failure mapping, and qualification
surface; no connector currently has recorded clean-environment (L5) or release
(L6) evidence, and the shared limits already exclude provider features such as
server-side KMS, object lock, or ambient workload identity. Write or delete
connectors would introduce new source-authority, conflict, and external-side-
effect semantics that are not part of the source-only framework.

**Current posture and alternatives.** Use a supported connector family, a
normal container pipeline, `sandman put`, `sandman watch`, or a source-side
mirror into a supported object store or HTTP endpoint. Connector runs remain
source-only; an operator may run an external sync process outside Sandman when
a source has no supported path, without claiming Sandman checkpoint or
provenance semantics for that process.

**Activation and review trigger.** A recurring, owner-backed source requirement
that no supported connector covers, with a compatible secret-reference/TLS
model, defined listing and checkpoint semantics, bounded limits, deterministic
tests, and an evidence/qualification budget; or a security/qualification
review that requires a new authentication scheme. A new framework-level auth
or trust change requires an ADR update and security review.

**Ownership.** Connector/integration owner and architecture owner; data owner
for source identity; security reviewer for credential or transport changes.

## 2. New scheduling abstractions

**Decision.** Do not add a separate scheduler service, external scheduling
engine, priority/preemption policy framework, autoscaler/provisioner, or
cross-cluster capacity scheduler. Scheduling stays inside the single control
plane over existing triggers, placement, admission, and capacity surfaces.

**Rationale.** Sandman's scheduling model is deliberately explicit and small:
cron, size, git, spout, watch, and API triggers create jobs; connector
schedules are manual, interval, or cron with bounded jitter and per-connector
serialization; placement policy is deterministic and explainable, with v1 as
the default and opt-in v2/v3 predictive/locality modes that fail closed on
missing/stale inputs; quotas provide durable admission and reservations;
disk-pressure provides hysteresis and safe reclaim; and capacity
history/forecast/diagnosis is advisory observability only. The product
positioning explicitly excludes preemption, autoscaling, and a cross-pipeline
resource broker, and the capacity design defers forecast-driven admission,
preemption, and multi-cluster scheduling. A new abstraction would create a
second authority, weaken deterministic explainability, and require new state,
migration, backup, and qualification coverage without measured demand.

**Current posture and alternatives.** Compose the existing triggers, per-
pipeline concurrency and resource requests, placement labels and GPU requests,
quota `refuse`/`queue` modes, disk-pressure admission pause, and read-only
capacity report/history. External cron, systemd timers, or API/SDK callers may
initiate work, but Sandman retains admission, placement, and provenance
authority. See [capacity management and scheduling](capacity-management-and-scheduling.md#non-goals-and-explicit-deferrals),
[capacity planning](../operations/capacity-planning.md),
[worker placement](../operations/worker-placement.md),
[quotas](../operations/quotas.md), and
[disk pressure](../operations/disk-pressure.md).

**Activation and review trigger.** A concrete workload that cannot be
expressed with current triggers, placement, and quotas (for example a genuine
priority/preemption or deadline requirement), supported by measured queue,
placement, or capacity evidence, and an accepted design that preserves single-
authority admission, deterministic fail-closed behavior, and state lifecycle
coverage. Autoscaling, provisioning, external metrics, and multi-cluster
capacity each need their own safety case and trigger; a multi-host or live-
cluster qualification gap alone is not that trigger.

**Ownership.** Platform-on-call, fleet-on-call, and pipeline owner; storage-
on-call for capacity; data owner for workload requirements.

## 3. More orchestration layers

**Decision.** Do not add an external workflow engine, a separate DAG
scheduler/coordinator, distributed multi-control-plane orchestration, or
implicit automatic retry/merge/transaction layers. Keep the single
job-orchestration boundary and pipeline-chain composition.

**Rationale.** Sandman is intentionally not a cluster orchestrator. One job
executes through a single ordered `runJob` flow with named collaborators and
one owner per piece of state ([runJob boundary](architecture-runjob.md#flow)).
Composition across stages is a pipeline chain and downstream propagation;
historical replay and backfill are explicit isolated modes
([execution lifecycle](execution-lifecycle.md#historical-modes-and-backfill),
[historical execution isolation](../adr/0020-historical-execution-isolation-and-side-effect-boundaries.md));
there is no automatic job resume, DAG retry, automatic branch merge, or
cross-repository/cross-daemon atomicity. A new layer would duplicate
settlement, publication, quota, placement, or side-effect authority and make
the existing idempotence and crash-recovery invariants harder to preserve.

**Current posture and alternatives.** Use pipeline chains, union/cross/join/
group inputs, explicit backfill and replay, per-job deadlines and
cancellation, `job compare`, and the Flow/DAG views for observation. External
orchestrators may call the CLI, HTTP API, events, or SDK, but Sandman does not
adopt their state as authority or bypass its own settlement and side-effect
contracts. See [pipelines](../guides/pipelines.md),
[backfill](../guides/backfill.md), and
[correctness invariants](correctness-invariants.md).

**Activation and review trigger.** A concrete multi-pipeline composition
requirement that chains, triggers, and backfill cannot express, with an
accepted ADR defining authority, state ownership, lifecycle, idempotency,
cancellation, side-effect policy, and failure/partition behavior while
preserving single-control-plane guarantees. Cross-daemon orchestration also
requires the identity, transport, and federation prerequisites in
[expansion priorities](expansion-priorities.md#explicit-deferrals-and-non-claims).

**Ownership.** Architecture owner, platform-on-call, and pipeline owner;
security reviewer when a trust or external-execution boundary changes; release
owner for qualification.

## 4. Roadmap and milestone-planning documents

**Decision.** Do not create permanent roadmap, milestone-planning, sprint, or
numbered audit documents as active product documentation or as a new roadmap
tree, and do not add inventories of completed work, closure/sign-off records,
or new process layers. Keep durable decisions in ADRs, current scope in the
docs home and boundary records, active work state in the issue tracker, release
scheduling and approvals in release tickets, and point-in-time planning
evidence, if it still has traceability value, in the dated engineering archive.

**Rationale.** Active documentation describes shipped behavior, contracts,
procedures, and durable decisions in the present tense
([documentation history policy](../contributing/documentation-history-policy.md)).
Planning documents, completed-work inventories, and closure records age
rapidly, duplicate the authority of
[feature boundaries](feature-boundaries.md),
[expansion priorities](expansion-priorities.md), the
[capability support matrix](../reference/capability-support-matrix.md), and the
[qualification matrix](../contributing/qualification-matrix.md), and
reintroduce development-process naming that the
[naming and archive policy](../naming-and-archive-policy.md) excludes from
current surfaces. The docs home, canonical `Status:` labels, generated views,
and dated evidence pages already provide navigation and traceability without a
separate roadmap commitment that the repository does not evidence. The
[documentation conventions](../documentation-conventions.md#authoritative-sources-and-ownership)
define which source owns each status fact and where summaries link or generate
instead of being copied.

**Current posture and alternatives.** Record a durable design choice as an
ADR under `docs/adr/`; record current implemented-versus-deferred scope in
feature boundaries and this record; record readiness in the qualification
matrix and evidence; record dates, owners, and approvals in the release change
ticket; archive dated planning evidence only when it has lasting provenance
value. New pages go in the existing reader-journey directory and are linked
from the [docs home](../README.md) under
[the navigation guide](../contributing/documentation-style-and-navigation.md#choose-the-directory-and-navigation-home).
Proposals to add a roadmap or process document are evaluated under the
[product proposal guardrails](../contributing/product-guardrails.md).

**Activation and review trigger.** A durable decision that needs an ADR; a
release or operator handoff that requires a dated artifact not expressible in
the release ticket; or a docs-home/navigation review showing readers cannot
find current scope. Progress tracking alone is not a trigger.

**Ownership.** Documentation maintainer, release owner, and architecture
owner.

## 5. Broad multi-tenancy expansion

**Decision.** Do not expand the bounded identity/RBAC/OIDC slice into a
general multi-tenant platform. Complete route authorization, daemon TLS,
per-worker identity, tenant-isolated storage/backup/retention/capacity, and
complete principal-bound approval and capacity authorization remain deferred.
The operative boundary is still the threat model's
[seven deferral conditions](../concepts/sandman-threat-model.md#the-seven-deferral-conditions-2026-11-24-memo)
and
[when full RBAC/tenancy becomes required](../concepts/sandman-threat-model.md#when-full-rbactenancy-becomes-required).

**Rationale.** Sandman is positioned for one team on a private LAN; reaching
the daemon or a worker is effectively privileged host access. The bounded
opt-in `rbac`/session/OIDC slice is additive and partial: per-resource route
authorization is incomplete, sessions are in-memory, the dashboard login UI is
not implemented, approval actor resolution is not fully wired to RBAC
principals, and `auth-security-secrets` is L3 without an independent security
audit. Workspaces and environments are ownership/configuration scopes, not
tenants. Broad expansion would require route-inventory parity across REST,
MCP, UI, and SSE; TLS and trusted-proxy decisions; per-worker identity;
tenant-aware state, backup, retention, quotas, audit, and capacity; and
adversarial qualification. No recorded second-team, untrusted-worker, or
differentiated-access requirement justifies that cost, and partial isolation
would be worse than the explicit trusted-LAN boundary.

**Current posture and alternatives.** Use the trusted private LAN, keep ports
private, choose `disabled`, `legacy-basic`, or the bounded `rbac` mode
deliberately, scope ownership by workspace/environment, and use the shared
worker token plus network isolation where configured. See
[authentication and trust boundary](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional),
[workspace model](../concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary),
and [feature boundaries](feature-boundaries.md#identity-and-access).

**Activation and review trigger.** Any failure of the seven threat-model
conditions or an explicit trigger: a second team or external party writes
pipelines or secrets; differentiated roles are required; the daemon or worker
is exposed beyond the private LAN; untrusted/shared workers attach; regulated
or cross-team data is processed; principal-level audit attribution is
required; or the deployment becomes multi-cluster/multi-tenant. A security
review or adversarial qualification finding also triggers review. Complete
route authorization, transport, and qualification prerequisites must be
recorded before any production multi-tenant claim.

**Ownership.** Security reviewer/owner, release owner, and architecture owner.

## 6. Independent execution modes

**Decision.** Do not add independent or alternative execution modes outside
the documented execution roles: direct peer execution, managed pipeline
execution, embedded control-plane/dev mode, worker participation, and
historical replay/backfill isolation. Do not introduce a standalone runner,
a daemonless recorded-execution mode, or a second execution authority that
bypasses the control plane's provenance, placement, secret, and side-effect
contracts.

**Rationale.** Product positioning defines these roles precisely: direct peer
execution is ad hoc and records no commit or provenance; managed pipeline
execution is the recorded, placement-aware path; `sandman dev` is an isolated
loopback control plane plus local worker for local iteration; workers attach
to one control plane and do not schedule the fleet; and historical modes
isolate Sandman-managed side effects. A new mode would create a second state
authority, unclear provenance and retry semantics, secret-distribution risk,
and compatibility/rollout/qualification burden. Sandman also does not sandbox
or observe user-transform writes to external systems, and global ordering,
exactly-once external effects, and cross-daemon atomicity remain out of
scope.

**Current posture and alternatives.** Use `sandman dev` for the isolated local
loop, `sandman run` or `sandman run --worker` for ad hoc debugging, managed
pipelines for versioned runs, registered workers for extra hosts, and explicit
replay/backfill for historical execution. External automation should call the
API/SDK and keep execution on the managed path when it needs commits,
provenance, or retries. See [product positioning](../concepts/product-positioning.md),
[execution lifecycle](execution-lifecycle.md), and
[reproduce and replay](../guides/reproduce-replay.md).

**Activation and review trigger.** A concrete workflow that cannot use any
existing role, with an accepted ADR or contract covering execution authority,
state ownership, provenance, side-effect policy, placement, secrets,
cancellation, deadlines, quotas, compatibility, and qualification evidence.
Any new trust boundary also requires the identity and federation prerequisites
in [expansion priorities](expansion-priorities.md#explicit-deferrals-and-non-claims).

**Ownership.** Architecture owner, platform-on-call, and pipeline owner;
security reviewer for trust/secret-boundary changes; fleet-on-call for
distributed execution.

## 7. Comprehensive dashboard redesign

**Decision.** Do not pursue a comprehensive dashboard redesign or frontend
replatforming, a new SPA build/toolchain, or a full browser administration
surface. Keep the embedded read-only console, the dataset page, and the
CLI/API/SDK/MCP/TUI surfaces as they are, with bounded fixes only where a
current contract is wrong or a concrete usability gap is recorded.

**Rationale.** The CLI, HTTP API, JSON contracts, events, and SDK are the
authoritative operator and automation surfaces; the embedded console is a
no-build read-only view over the same API and is already organized around
Flow, DAG, Attention, Jobs, Fleet, and Dataset questions. The dataset page is
read-only except for the guarded promotion/rollback apply, and it explicitly
lacks a dashboard login UI and complete per-resource RBAC checks. A redesign
would introduce a frontend build and expanded supply-chain dependency (the
current console vendors Vue 3 into its embedded assets; webfonts still
load from Google Fonts at runtime), browser/accessibility test and
qualification work, asset lifecycle handling, and duplicated API/UI churn
without evidence that the current operator contract is inadequate.

**Current posture and alternatives.** Use `sandman ... --json`, the HTTP
API/SSE, the Python/Go SDKs, MCP, the TUI dashboard, and the embedded console
with its dataset page; use `sandman job compare`, `trace`, and
`check --deep` for inspection. See [observing](../guides/observing.md#web-ui),
[dataset exploration](../guides/dataset-exploration.md), and
[dataset page APIs](../reference/dataset-page-api.md).

**Activation and review trigger.** A measured operator usability or
accessibility gap, a documented requirement that CLI/API cannot satisfy, or a
required browser administration/login flow tied to identity/RBAC route parity,
accompanied by an accepted design covering supported frontend build and
supply-chain policy, browser/accessibility/security tests, asset and CDN
trust, compatibility, and qualification evidence. External CDN or asset-trust
failure is also a trigger for a bounded review, not automatic approval of a
full redesign.

**Ownership.** Platform-on-call, release owner, and documentation maintainer;
security reviewer for authentication, CDN, and asset trust; accessibility and
browser verification as required by the accepted design.

## 8. Large-scale rewrites

**Decision.** Do not pursue a large-scale rewrite or big-bang replacement of
the daemon, state/store, orchestration, CLI, or dashboard architecture. Keep
the incremental, compatibility-preserving model: additive schema versions,
migrations, backup/restore, targeted extraction, and measured optimization.

**Rationale.** The current architecture carries the product's core guarantees:
plain-file state under declared ownership, immutable revisions and
provenance, crash-consistent metadata and recovery, a moving compatibility
support window, and executable correctness/lifecycle contracts. A rewrite
would invalidate state ownership, migration, backup, mixed-version, and
qualification evidence and require re-qualification across those surfaces.
The recorded evidence does not identify a measured structural bottleneck that
incremental work cannot address; the known large-scale/clean-runner benchmark
and qualification gaps are evidence gaps, not proof that the architecture must
be replaced. Incremental extraction and bounded refactors already keep package
boundaries and root responsibilities explicit.

**Current posture and alternatives.** Make narrow, behavior-preserving
extractions and root-package moves under
[package boundaries](../contributing/package-boundaries.md); add schema fields
and versions compatibly under [compatibility](compatibility.md); use
migrations, backup/restore, deep check, and state ownership for state changes
([durability](durability.md), [state ownership](../operations/state-ownership.md));
and measure suspected scale limits with the existing benchmark harnesses before
proposing structural change. Opt-in or default-off slices remain the delivery
pattern for new capability.

**Activation and review trigger.** A recorded structural bottleneck, incident,
or security/regulatory requirement that incremental changes cannot satisfy
within compatibility and maintenance constraints, supported by benchmark or
scale evidence and an impact analysis; or an accepted ADR defining the target
architecture, migration and rollback plan, state inventory/backup/deep-check
changes, compatibility strategy, release sequencing, and qualification
evidence. A single unrun or single-sample benchmark is not, by itself, a
rewrite trigger.

**Ownership.** Architecture owner, maintainers, and release owner; storage-
on-call for state or storage changes; security reviewer when the trust
boundary changes.

## Relationship to other records and non-claims

- This record is not a support matrix, compatibility matrix, or qualification
  record. Current capability status stays in the [docs home](../README.md),
  [feature boundaries](feature-boundaries.md), and the linked contract pages;
  evidence levels stay in the generated
  [qualification matrix](../contributing/qualification-matrix.md).
- Bounded/opt-in slices recorded in [feature boundaries](feature-boundaries.md)
  and [expansion priorities](expansion-priorities.md) do not close these
  deferrals or raise a qualification level. The threat model's seven
  conditions and its activation triggers remain in force.
- No deferral here is a bug report or a promise of future delivery. The
  archived [scope and deferrals record](../audits/archive/fourth/scope-and-deferrals.md)
  and [historical-execution scope and deferrals record](../audits/archive/third/scope-and-deferrals.md)
  are historical evidence only; current scope is stated in this record and the
  active boundary documents.

## Related documents

- [Product positioning](../concepts/product-positioning.md)
- [Feature boundaries](feature-boundaries.md)
- [Expansion priorities](expansion-priorities.md)
- [Sandman threat model](../concepts/sandman-threat-model.md)
- [Connector landing index](../connectors/README.md)
- [Capability support-matrix schema](../reference/capability-support-matrix-schema.md)
- [Compatibility support policy](../contributing/compatibility-support-policy.md)
- [Qualification matrix](../contributing/qualification-matrix.md)
- [Product proposal guardrails](../contributing/product-guardrails.md)
- [Documentation history and archive policy](../contributing/documentation-history-policy.md)
- [Naming and engineering-archive policy](../naming-and-archive-policy.md)
- [Documentation style and navigation guide](../contributing/documentation-style-and-navigation.md)
- [Operations owners and approvals](../operations/operations.md#owners-and-approvals)
- [Operational alert runbook](../operations/runbook-alerts.md)
