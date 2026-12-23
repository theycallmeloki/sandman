# Expansion priorities: evidence-based ranking and deferrals

Status: Stable — current decision record ranking expansion bets and deferrals
(documentation only; no runtime, schema, qualification-level, or milestone
changes). Date: 2026-12-21. Evidence
baseline: repository tree at decision commit `7c9534f` plus the checked-in
qualification, reference-application, ranking, and benchmark evidence cited
below.

This record ranks the expansion bets using the checked-in
workload/operator/benchmark/qualification evidence and the
reference-application evidence, and states which bet is selected for a
bounded next step and which are explicitly deferred. It does not reopen any
deferral already recorded in the archived
[scope and deferrals record](../audits/archive/fourth/scope-and-deferrals.md#explicit-deferrals-and-blockers),
the [transfer/locality ADR](../adr/0014-transfer-and-locality-decision.md), or the
[threat model](../concepts/sandman-threat-model.md#the-seven-deferral-conditions-2026-11-24-memo).
The consolidated implemented-versus-deferred boundary summary for these bets
is [feature-boundaries.md](feature-boundaries.md). Proposal intake and review
follow the [product proposal guardrails](../contributing/product-guardrails.md).

> **Implementation status update (2026-12-22):** since this decision record,
> bounded slices corresponding to all six bets have landed:
> (1) opt-in capacity history/forecast/diagnosis under `capacity/` plus
> `placement-policy-v2`/`v3` ([capacity-planning.md](../operations/capacity-planning.md));
> (2) opt-in `rbac` identity/RBAC with sessions/OIDC/lifecycle/audit and
> partial route authorization ([feature-boundaries.md](feature-boundaries.md#identity-and-access),
> [adr/0016-multiuser-sessions-oidc.md](../adr/0016-multiuser-sessions-oidc.md));
> (3) deterministic risk gates and durable multi-stage approvals with partial
> actor identity wiring ([feature-boundaries.md](feature-boundaries.md#approvals-and-risk-gates));
> (4) opt-in filesystem object-store mirror backend/migration only, no
> worker direct-read or peer transfer ([shared-object-storage.md](../operations/shared-object-storage.md));
> (5) selected one-way pull dataset replication, non-production-qualified
> ([dataset-replication.md](../guides/dataset-replication.md)); and
> (6) an in-memory in-process federation prototype, no live federation
> ([federated-execution-prototype.md](federated-execution-prototype.md)).
> Each remains bounded/opt-in/partial with the deferred full scope unchanged;
> no bet is fully activated or qualified, and the original dispositions below
> describe the remaining deferral, not absence of all implementation.

## Decision summary

| Rank | Bet | Disposition | Primary evidence | Owner roles |
| ---: | --- | --- | --- | --- |
| 1 | Advanced capacity management | **Selected (bounded, single-control-plane scope only); bounded slice implemented** — history/forecast/diagnosis plus opt-in `placement-policy-v2`/`v3`; autoscaling/federation/external metrics remain deferred | [capacity-planning.md](../operations/capacity-planning.md), [benchmarks.md](../contributing/benchmarks.md#operations-benchmarks), [qualification-matrix.md](../contributing/qualification-matrix.md), [reference-document-intelligence.md](../guides/reference-document-intelligence.md#5-resource-placement-and-deployment) | `platform-on-call` + `storage-on-call`; `data owner` + `pipeline owner` for workload requirements |
| 2 | Identity / project-scoped access | **Deferred — governed by the seven threat-model conditions; first deferred prerequisite.** Bounded opt-in `rbac`/session/OIDC slice implemented with partial route authorization; full activation/tenancy/TLS/parity deferred | [workspace-model.md](../concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary), [feature-boundaries.md](feature-boundaries.md#identity-and-access), [sandman-threat-model.md](../concepts/sandman-threat-model.md#when-full-rbactenancy-becomes-required), [qualification-matrix.md](../contributing/qualification-matrix.md) | Security reviewer/owner + `release owner` + architecture owner |
| 3 | Multi-stage approvals | **Deferred full production scope — bounded risk gates/durable approvals implemented**; approval actor identity wiring, route parity, and qualification remain deferred | [feature-boundaries.md](feature-boundaries.md#approvals-and-risk-gates), [reference-document-intelligence.md](../guides/reference-document-intelligence.md#4-quality-quarantine-promotion-and-rollback), [promotion.md](../guides/promotion.md), [operations.md](../operations/operations.md#owners-and-approvals) | `release owner` + data owner + pipeline owner |
| 4 | Shared distributed object storage | **Deferred for shared read/peer transports — explicit ADR 0014 decision gate; choose locality scheduling first.** Opt-in filesystem mirror backend/migration implemented; no worker direct read/peer transfer | [adr/0014-transfer-and-locality-decision.md](../adr/0014-transfer-and-locality-decision.md), [shared-object-storage.md](../operations/shared-object-storage.md), [benchmarks.md](../contributing/benchmarks.md#transfer-qualification-fixtures-100-gib-object--1m-small-files), [qualification-evidence.md](../contributing/qualification-evidence.md) | `platform-on-call` + `fleet-on-call` + `storage-on-call`; security reviewer |
| 5 | Cross-installation dataset replication | **Deferred full activation — selected one-way pull path implemented and non-production-qualified**; key rotation/mTLS/object-bundle/WAN qualification remain deferred | [dataset-replication.md](../guides/dataset-replication.md), [promotion.md](../guides/promotion.md), [workspace-model.md](../concepts/workspace-model.md), [adr/0012-event-bus.md](../adr/0012-event-bus.md), [broker-adapter.md](broker-adapter.md) | `release owner` + architecture owner + data owner |
| 6 | Federated execution | **Deferred — no live cross-daemon coordination or per-worker identity; fleet evidence is loopback/multi-process only.** Bounded in-memory in-process prototype only; no live federation | [federated-execution-prototype.md](federated-execution-prototype.md), [qualification-evidence.md](../contributing/qualification-evidence.md), [correctness-invariants.md](correctness-invariants.md), [sandman-threat-model.md](../concepts/sandman-threat-model.md), [adr/0014-transfer-and-locality-decision.md](../adr/0014-transfer-and-locality-decision.md) | `platform-on-call` + `fleet-on-call` + security reviewer |

## Evidence used for the ranking

### Reference-application evidence

The document-intelligence reference application is the concrete production
shape used to judge expansion value, not a micro-benchmark:

- It exercises a multi-stage, same-control-plane pipeline across CPU
  (`extract`, `normalize`, `chunk`, `search-index`), GPU (`embed` declared
  with `requests.gpu: 1`), and serving (`search-api`) roles, with explicit
  placement labels and resource requests; a missing matching worker leaves the
  pipeline queued/unplaced rather than silently falling back
  ([reference-document-intelligence.md](../guides/reference-document-intelligence.md#5-resource-placement-and-deployment)).
- Stage promotions are same-repository branch CAS only, gated one stage at a
  time by `require` validation, quality/quarantine evidence, expected-head
  checks, idempotency, and rollback; there is no cross-repository or
  cross-daemon promotion
  ([reference-document-intelligence.md](../guides/reference-document-intelligence.md#4-quality-quarantine-promotion-and-rollback),
  [promotion.md](../guides/promotion.md)).
- The bounded reference workflow runs the process backend and explicitly does
  not enforce container resource requests or placement labels, does not claim
  GPU execution, keeps MinIO/external connectors out of the default bounded
  run, serves an in-memory exact-cosine index, and excludes multi-tenant authz
  and streaming ingestion
  ([reference-document-intelligence-runbook.md](../operations/reference-document-intelligence-runbook.md#7-limits-and-non-goals),
  [reference-document-intelligence.md](../guides/reference-document-intelligence.md#11-non-goals-and-limits)).
- Storage is ordinary repositories with blob dedup; there is no shared worker
  object store or cross-installation replica path in the reference deployment
  ([reference-document-intelligence.md](../guides/reference-document-intelligence.md#2-inputs-fixtures-and-ingestion)).

### Workload, operator, benchmark, and qualification evidence

- **Capacity/quota/disk/placement surfaces are implemented and bounded; the
  original evidence baseline had no capacity history, and the bounded
  history/forecast/diagnosis slice has since been implemented opt-in**
  ([capacity-planning.md](../operations/capacity-planning.md), [feature-boundaries.md](feature-boundaries.md#capacity-management)).
  Quotas enforce fleet/workspace/environment/project/pipeline admission, and
  disk pressure is an opt-in threshold state machine
  ([quotas.md](../operations/quotas.md), [disk-pressure.md](../operations/disk-pressure.md)).
- **Operator baseline covers six workflows/15 commands, not capacity or
  fleet diagnosis.** The clean-environment L5 evidence is limited to
  first-run, queue diagnosis, failed-datum identification, stale-head
  recovery, promotion, and restore, with explicit manual/stopwatch limits
  ([operator-experience-metrics.md](../contributing/operator-experience-metrics.md),
  [clean-environment-qualification.md](../contributing/clean-environment-qualification.md),
  [qualification-evidence.md](../contributing/qualification-evidence.md) E18).
- **Qualification status is deliberately bounded.** The matrix records 23
  implemented features with 5 at L5 and 0 at L6; `auth-security-secrets` is
  L3 with no independent security audit; `worker-fleet-placement-draining` is
  L4 with the live `worker-1` node still deferred and no live-cluster
  baseline; `streaming-transfer-service-spout` is L4 with full 50 GiB/8 GiB
  cgroup qualification unrun
  ([qualification-matrix.md](../contributing/qualification-matrix.md),
  [qualification-levels.md](../contributing/qualification-levels.md)).
- **Transfer/locality evidence is bounded and single-host.** The recorded
  transfer evidence is a 64 MiB large-object smoke (125.7 ms), 1,000 x 256 B
  small-files smoke (473.8 ms, 2,110.8 files/s), loopback fault shims, and
  scaled 1 GiB materialization; full 100 GiB object, 1M-file, and 50 GiB/8 GiB
  runs are unrun. The worker cache is disabled by default with a 1 GiB default
  cap, so a 50 GiB input cannot be cached under defaults
  ([benchmarks.md](../contributing/benchmarks.md#transfer-qualification-fixtures-100-gib-object--1m-small-files),
  [qualification-evidence.md](../contributing/qualification-evidence.md) E14,
  [adr/0014-transfer-and-locality-decision.md](../adr/0014-transfer-and-locality-decision.md)).
- **Benchmark history is not a clean-runner release trend.** Captures are
  single-sample; full large-scale baselines ran on a near-full ext4; operations benchmark
  full captures ran on `/tmp` tmpfs; checked-in history stops at `v0.3.25`
  with no current-release capture
  ([benchmark-history.md](../contributing/benchmark-history.md),
  [benchmark-baselines.md](../contributing/benchmark-baselines.md),
  archived [verification evidence](../audits/archive/fourth/verification-evidence.md#benchmark-evidence-and-limitations)).
- **Sustained/upgrade evidence is bounded.** Bounded one-, two-, and
  three-cycle process-backend campaigns and stub-cluster rollout/rollback
  drills pass; the multi-day campaign, second physical host, live Kubernetes
  cluster, and off-host restore copy remain unrun/manual
  ([sustained-workload.md](../contributing/sustained-workload.md),
  [qualification-evidence.md](../contributing/qualification-evidence.md) E15-E19).

## 1. Selected: Advanced capacity management (bounded scope)

**Decision:** select a bounded next step for capacity-management work, limited
to the existing single control plane and its registered worker fleet. The
selected scope is **capacity history plus operator-visible forecast/diagnosis**
over existing disk, queue, quota, placement, GPU, and worker-observability
inputs. It explicitly excludes autoscaling, cluster/external resource
provisioning, cross-installation capacity federation, and any new trust
boundary.

**Why this is selected:**

1. It closes an explicit, checked-in contract gap rather than inventing a new
   subsystem: `capacity report` forecasts are deterministic but have no
   historical samples (`trend: unknown: no historical samples`, `trend.history`
   always missing) ([capacity-planning.md](../operations/capacity-planning.md)).
2. The reference workload supplies the concrete demand shape: heterogeneous
   CPU/GPU/serve placement with explicit CPU/memory/disk/GPU requests,
   queueing when a matching worker is absent, and explainable placement
   ([reference-document-intelligence.md](../guides/reference-document-intelligence.md#5-resource-placement-and-deployment)).
3. The adjacent quota, disk-pressure, placement-explain, and health contracts
   already exist and have deterministic tests, so this can be additive and
   capability-compatible without opening identity, storage, or federation
   questions ([quotas.md](../operations/quotas.md), [disk-pressure.md](../operations/disk-pressure.md),
   [worker-placement.md](../operations/worker-placement.md)).
4. It does not depend on any unrun full-scale transfer/multi-host evidence;
   the existing capacity inputs are single-control-plane observations whose
   missing/unknown values are already required to stay explicit.

**Dependencies and prerequisites:**

- Keep `BuildCapacityReport` deterministic and preserve explicit `unknown`/
  `missing` semantics; any history store is additive, state-inventoried,
  migrated, backed up, and retained per existing state-ownership rules.
- Define bounded sampling/retention and trend inputs before adding forecasts
  that use history; never fabricate a trend from one sample.
- Reuse existing placement `waitingReason`/`metricsFreshness`, quota refusal
  diagnostics, disk-pressure state, and health alerts as the evidence sources.
- No new auth model or cross-daemon state; capacity responses remain
  redacted and workspace/environment scope filtering remains ownership-based,
  not authorization ([workspace-model.md](../concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary)).
- Add bounded operator-baseline coverage for capacity diagnosis and a
  clean-runner/multi-host caveat where evidence is single-host.

**Risks:**

- Overclaiming forecasts from tiny/single-host samples or tmpfs captures;
  keep single-sample provenance and missing-history behavior visible.
- State-growth or write-amplification from history retention; bound it and
  keep it compatible with backup/restore, retention, and GC.
- Treating capacity guidance as autoscaling policy; keep recommendations
  advisory and explicit about placement/quota admission limits.
- Scope creep into live-cluster or multi-installation capacity, which would
  require identity, multi-host qualification, and new ownership boundaries.

**Owner and next actions:**

- **Owner:** `platform-on-call` + `storage-on-call`; workload requirements
  reviewed by data owner + pipeline owner. Approval per the capacity/quota/
  disk owner row in [operations.md](../operations/operations.md#owners-and-approvals).
- **Next actions:** (a) specify bounded capacity-history contract, return to
  `GET /api/v1/capacity*` additively, and state-ownership/retention rules;
  (b) implement deterministic history/forecast tests with explicit missing/
  unknown cases and reference-workload placement/quota scenarios; (c) add a
  capacity-diagnosis operator workflow to the baseline procedure and record a
  bounded capture before claiming any higher qualification level; (d) keep
  multi-host/autoscaling proposals deferred.

## 2. Deferred: Identity / project-scoped access

**Decision:** defer full identity, RBAC, and multi-tenancy, including
project-scoped authorization. Workspace/environment ownership remains what it
is today: an operational scope and ownership index, not an access-control
principal or tenant-isolation boundary.

**Evidence at decision time (since superseded by a bounded slice):** the
workspace model had all-or-nothing optional Basic Auth, a shared worker bearer
token, and no roles/principals/scoped tokens; a bounded opt-in `rbac`
slice with principals/roles/scoped tokens/`workspaces/access.json`/partial
route authorization/sessions/OIDC/audit now exists, while complete route
inventory, TLS, and tenant isolation remain deferred
([feature-boundaries.md](feature-boundaries.md#identity-and-access)). The full design
remains ADR 0013 §6
([workspace-model.md](../concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary),
[adr/0013-workspace-environments.md](../adr/0013-workspace-environments.md#6-rbac-boundary)).
The threat model's seven deferral conditions (peer-only ports, narrowed
ingress, no long-lived control credentials, secret hygiene, no agent egress to
fabric ports, mutation audit, and exactly one producing team) still govern the
deferral
([sandman-threat-model.md](../concepts/sandman-threat-model.md#the-seven-deferral-conditions-2026-11-24-memo)).
`auth-security-secrets` is only L3 with no independent adversarial audit, and
the reference application excludes multi-tenant authz
([qualification-matrix.md](../contributing/qualification-matrix.md),
[reference-document-intelligence.md](../guides/reference-document-intelligence.md#11-non-goals-and-limits)).
There is no checked-in evidence of a second team, untrusted worker, or
differentiated access request.

**Activation trigger:** any threat-model trigger — a second team/program or
external party writes pipelines/secrets, differentiated roles are needed, the
daemon/worker is exposed beyond the private LAN, untrusted/shared workers are
attached, regulated/cross-team data is processed, principal-level audit
attribution is required, or the deployment becomes multi-cluster/multi-tenant.
This is the first deferred prerequisite: multi-stage approvals, replication,
and federation rely on it.

**Prerequisites:** principal/role/permission contract per ADR 0013 §6; scoped
service tokens and hashed storage; 401/403/404 semantics and cross-workspace
denial; audit actor/workspace/environment fields; TLS/worker identity and
security review; state inventory/migration/backup/reset handling for access
state; adversarial security qualification.

**Risks:** enabling partial auth without full semantics can create false
isolation; plaintext transport and privileged worker execution remain trust
boundaries; credential leakage through backup/events/audit; migration lockout
if the existing single credential does not map to a compatibility owner role.

**Owner and next actions:** security reviewer/owner + `release owner` +
architecture owner. Monitor the seven conditions in operational reviews; do
not implement identity or project-scoped enforcement until a trigger is
recorded. When triggered, update the threat model, ADR 0013 implementation
matrix, audit tests, and qualification evidence together.

## 3. Deferred: Multi-stage approvals

**Decision:** defer a runtime multi-stage approval workflow. The existing
stage-gated promotion contract (quality evidence, `require`/`advisory`
validation policy, destination policies, expected-head conflict, idempotent
audit, bounded audited override, and rollback) already prevents ineligible
stage promotion; approvals are recorded in the release/operator ticket rather
than as runtime principal-bound approval objects.

**Evidence at decision time (since superseded by a bounded slice):** the
reference workload promotes each stage manually with same-repository CAS and
quality/quarantine refusal, and rollback preserves audit; no approval
bottleneck is measured. Deterministic risk gates and durable approval stages
are now implemented as bounded slices, but approval actor identity wiring,
route parity, and production qualification remain deferred
([feature-boundaries.md](feature-boundaries.md#approvals-and-risk-gates),
[reference-document-intelligence.md](../guides/reference-document-intelligence.md#4-quality-quarantine-promotion-and-rollback)).
The operator acceptance model assigns approval decisions to role owners in
the release ticket, not an authenticated approver store
([operations.md](../operations/operations.md#owners-and-approvals)).
Promotion v1 is same-repository only and cross-repository promotion is
refused ([promotion.md](../guides/promotion.md)). Approval actor identity is only
partially wired to authenticated RBAC principals; full route authorization
and qualification remain deferred, so unattended multi-user approval still
cannot claim distinct authenticated accountability.

**Activation trigger:** a product requirement for recorded per-stage approver
decisions (for example multi-team or regulated promotion governance), or
repeated operator errors that existing quality/promotion gates cannot prevent,
after identity/RBAC is available.

**Prerequisites:** principal attribution and roles from identity/RBAC; a
durable approval-state contract with idempotency, expiry/cancel, audit
attribution, backup/migration/deep-check coverage; additive promotion
schema/API semantics that do not weaken existing `require`/override
invariants; operator workflow metrics and tests for blocked/approved stages.

**Risks:** duplicating existing quality/validation/override gates and creating
bypass paths; approval fatigue/queue stalls; leaking approver or credential
data; breaking existing promotion idempotency and same-repo CAS behavior;
false sense of control while the global credential remains shared.

**Owner and next actions:** `release owner` + data owner + pipeline owner,
with architecture owner review. Keep current manual stage procedure and
quality gates; gather operator evidence only if a concrete approval workflow
need appears.

## 4. Deferred: Shared distributed object storage

**Decision:** defer shared read-only/distributed object storage for worker
inputs. ADR 0014 already chose locality scheduling first and explicitly
requires measured evidence and security/operational review before a read-only
shared-object read path.

**Evidence:** ADR 0014 records the decision gate for any shared read path:
no implementation until a recorded multi-host transfer bottleneck
(control-plane CPU/egress/connection saturation or repeated cold-read fanout)
exists alongside qualified full-scale transfer results and review of read
credentials, GC read leases, and outage fallback; worker-to-worker transfer
is also gated on measured warm-cache overlap and per-worker identity
([adr/0014-transfer-and-locality-decision.md](../adr/0014-transfer-and-locality-decision.md)).
An opt-in daemon-written filesystem mirror backend/migration is now
implemented as a bounded slice, but it is not a shared read path and exposes
no worker direct-read or peer transport
([shared-object-storage.md](../operations/shared-object-storage.md),
[feature-boundaries.md](feature-boundaries.md#shared-object-storage-and-worker-transfer)).
Current measurements are single-host loopback smoke/fault/scaled runs, with
the 100 GiB object, 1M-file, and 50 GiB/8 GiB cgroup qualifications unrun and
the default worker cache capped at 1 GiB
([benchmarks.md](../contributing/benchmarks.md#transfer-qualification-fixtures-100-gib-object--1m-small-files),
[worker-cache.md](../reference/worker-cache.md), [qualification-evidence.md](../contributing/qualification-evidence.md) E14).
The reference application uses ordinary repositories and excludes MinIO from
the default bounded run
([reference-document-intelligence.md](../guides/reference-document-intelligence.md#5-resource-placement-and-deployment)).

**Activation trigger:** satisfies all ADR 0014 gates — measured multi-host
bottleneck, qualified full-scale transfer evidence, and accepted
operational/security review of read credentials, GC leases, fallback, and any
new transport/security boundary.

**Prerequisites:** dedicated qualification runner/real multi-host or WAN
measurement; capability negotiation and default-off opt-in; read-only
credential/mount policy and redaction; immutable-object GC read-lease and
outage fallback semantics; transfer failure/monitoring; benchmark history
capture and updated threat model/state inventory as applicable.

**Risks:** new security/credential boundary around shared bytes; GC/lease
races or orphaned reads; split authority between control plane and storage;
availability/fallback failures; operational burden that outweighs savings for
the current single-team LAN; premature optimization without measured
bottleneck evidence.

**Owner and next actions:** `platform-on-call` + `fleet-on-call` +
`storage-on-call`, security reviewer review. Continue operating verified
worker-cache/locality scheduling and instrument transfer/cache behavior; do
not prototype shared storage until the ADR gate is met.

## 5. Deferred: Cross-installation dataset replication

**Decision:** defer replication of datasets/commits/promotions between
separate Sandman installations. The current model has one authoritative
control plane per workspace/state; cross-installation replication would add
a new distributed consistency and trust problem.

**Evidence (at decision time for full activation):** promotion v1 is
same-repository branch CAS only and refuses cross-repository promotion
(`promotion_cross_repo_unsupported`). A bounded selected one-way pull
replication path is now implemented and non-production-qualified, with full
activation, key rotation/mTLS/object-bundle transport, and WAN qualification
still deferred ([dataset-replication.md](../guides/dataset-replication.md),
[feature-boundaries.md](feature-boundaries.md#cross-installation-replication),
[promotion.md](../guides/promotion.md)); workspaces are local to one control plane and
the ADR explicitly does not add cross-daemon resource references or
cross-daemon promotion
([adr/0013-workspace-environments.md](../adr/0013-workspace-environments.md),
[workspace-model.md](../concepts/workspace-model.md)). The event bus explicitly lists
cross-daemon global ordering/federation as a non-goal, and the broker file
spike is not a distributed broker (no multi-writer lock, replication, or
network transport)
([adr/0012-event-bus.md](../adr/0012-event-bus.md#9-explicit-non-goals-and-test-matrix),
[broker-adapter.md](broker-adapter.md)). Backup/restore is single-installation
with off-host archive copy and live restore still manual/stopwatch
([qualification-matrix.md](../contributing/qualification-matrix.md),
[qualification-evidence.md](../contributing/qualification-evidence.md) E19). The reference
application uses same-repository stage promotions on one control plane
([reference-document-intelligence.md](../guides/reference-document-intelligence.md#4-quality-quarantine-promotion-and-rollback)).

**Activation trigger:** a real multi-installation/multi-cluster deployment
(the threat-model multi-cluster/multi-tenant trigger), after identity/RBAC
and an authenticated transport/trust model exist, plus explicit business
requirements for conflict, ordering, retention, and failure semantics.

**Prerequisites:** per-installation identity and authorization; explicit
replication protocol/ownership model and conflict/idempotency/precedence
contract; immutable commit/ref taxonomy across installations; durable
checkpoint/cursor and tombstone/GC semantics; transport encryption/peer auth;
disaster/outage and split-brain tests; state inventory/migrations/backups and
operator runbooks; provenance/lineage across installations.

**Risks:** split-brain/divergent heads and lost or duplicated promotions;
cross-installation secrets/credential exposure; inconsistent retention/GC
deletions; unbounded state growth; broken provenance/audit; overstating
single-installation backup as disaster replication.

**Owner and next actions:** `release owner` + architecture owner + data owner,
security reviewer review. Reuse same-repository promotion/rollback and
backup/restore as the supported path; record any cross-installation transfer
requirement as a future design gate rather than an implicit feature.

## 6. Deferred: Federated execution

**Decision:** defer federated execution across independent control planes.
Today workers attach to one control plane; making execution federate across
installations requires cross-daemon authority, identity/transport, scheduling,
and failure semantics that are explicitly outside current contracts.

**Evidence:** correctness invariants state there is no live cross-daemon
coordination and no cross-repo/cross-daemon atomicity; locks and recovery are
single-daemon. A bounded in-memory in-process federation prototype now
exists, but it has no live listener, transport, durable state, or
qualification ([federated-execution-prototype.md](federated-execution-prototype.md),
[feature-boundaries.md](feature-boundaries.md#federated-execution),
[correctness-invariants.md](correctness-invariants.md)). Qualification
evidence records only multi-process/loopback fleets, stub-cluster
rollout/rollback, and no second physical host/live cluster; the live
`worker-1` node remains deferred
([qualification-evidence.md](../contributing/qualification-evidence.md),
[qualification-matrix.md)). The threat model has no per-worker identity/mTLS
(optional shared worker bearer token only), no per-worker authenticated
`/exec`, and treats worker/docker socket as a trust boundary
([sandman-threat-model.md](../concepts/sandman-threat-model.md)); event bus and
broker explicitly exclude cross-daemon federation/replication
([adr/0012-event-bus.md](../adr/0012-event-bus.md#9-explicit-non-goals-and-test-matrix),
[broker-adapter.md](broker-adapter.md)). The reference workload's workers are
registered to one control plane with placement labels and no cross-daemon
coordination
([reference-document-intelligence.md](../guides/reference-document-intelligence.md#5-resource-placement-and-deployment)).

**Activation trigger:** a multi-cluster deployment or untrusted/shared worker
requirement (threat-model trigger), successful multi-host qualification on a
second physical host/live cluster, and an accepted identity/worker-auth and
cross-daemon scheduling contract.

**Prerequisites:** per-worker identity/authn/TLS and authorization for
`/exec`; cross-daemon scheduling/lease/ownership contract and conflict
semantics; failure/partition/cancel/idempotency design; authenticated event
delivery/ordering and broker transport if used; multi-host qualification and
rollout/rollback evidence; threat model, state inventory, and audit updates.

**Risks:** arbitrary execution on workers without caller identity; split
scheduling authority/duplicate execution; cross-installation data and secret
exposure; partition/lease races and orphaned jobs; operational complexity
and latency; overclaiming loopback/stub-cluster results as real federation.

**Owner and next actions:** `platform-on-call` + `fleet-on-call` + security
reviewer. Keep single-control-plane worker placement/drain/rollout as the
supported path; require the prerequisites above before any federation spike.

## Explicit deferrals and non-claims

- Only **advanced capacity management** is selected, and only in the bounded
  single-control-plane history/diagnosis scope above. Subsequent bounded
  slices exist as recorded in
  [feature-boundaries.md](feature-boundaries.md) (including capacity history/forecast
  and placement v2/v3); no full next-step bet beyond those bounded scopes is
  approved by this record.
- **Full identity/RBAC/multi-tenancy/project-scoped authorization, shared
  read or distributed object storage, full cross-installation dataset
  replication activation, live federated execution, production multi-stage
  approval qualification, autoscaling, or cross-installation capacity
  federation** is not selected or implied. Bounded implemented slices
  (partial `rbac`/sessions/OIDC, risk gates/approvals, filesystem mirror,
  selected pull replication, in-memory federation prototype, capacity
  history/forecast) do not close those deferrals.
- This record does not promote any feature's qualification level (L6 remains
  unearned for all features) and does not convert deferred/design-only
  contracts into implemented features.
- Existing limits remain in force: single-host/loopback evidence, unrun full
  transfer scales, missing current-release benchmark history, unrun multi-day
  standalone workload, no live-cluster/`worker-1` qualification, and
  manual/stopwatch operator limits (archived [verification
  evidence](../audits/archive/fourth/verification-evidence.md#explicit-limitations-and-deferred-items),
  [qualification-matrix.md](../contributing/qualification-matrix.md)).
- Owners use role names from [runbook-alerts.md](../operations/runbook-alerts.md) and the
  release/security docs; personal names and approval dates belong in the
  release change ticket, not this repository.
- No roadmap, milestone-planning, sprint, numbered audit, completed-work
  inventory, closure/sign-off, or additional process or policy document is
  created; see [scope deferral 4](scope-deferrals.md#4-roadmap-and-milestone-planning-documents)
  and the [documentation history policy](../contributing/documentation-history-policy.md).

## Re-evaluation rule

Revisit this ranking only when new checked-in evidence addresses an
activation trigger above (for example a recorded multi-host transfer
bottleneck, a real multi-team/multi-installation deployment, a second physical
host/live-cluster qualification, or a concrete operation that the existing
promotion/quality gates cannot handle). Update the relevant contract/ADR,
qualification evidence, and this decision record together; do not treat a
deferred bet as approved by absence of a new decision. Review scope changes
and process-document proposals under the
[product proposal guardrails](../contributing/product-guardrails.md).
