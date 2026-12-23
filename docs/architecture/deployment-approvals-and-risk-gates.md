# Deployment approvals and risk gates

Status: Design — design contract for multi-stage deployment approvals and
deterministic risk gates; a bounded implementation slice exists (deterministic
risk gates, durable approval requests/decisions/consumption under `approvals/`,
API/CLI/events/audit, fail-closed `approvals_require_identity`). Approval actor
identity is only partially wired to RBAC principals; see
[feature-boundaries.md](feature-boundaries.md#approvals-and-risk-gates). No
qualification-level change. Date: 2026-12-21. Evidence baseline: repository
tree at commit `7e45a3d` plus the checked-in qualification,
reference-application, and operations benchmark evidence cited below.

Related: [ADR 0004](../adr/0004-dataset-promotion.md) (promotion plan/apply/
rollback/audit), [ADR 0009](../adr/0009-revision-assessment.md) (production
eligibility), [ADR 0012](../adr/0012-event-bus.md) (durable events), [ADR 0013](../adr/0013-workspace-environments.md)
(workspace/environment ownership and the deferred RBAC boundary),
[promotion.md](../guides/promotion.md), [quality-gates.md](../reference/quality-gates.md),
[dataset-contracts.md](../guides/dataset-contracts.md),
[workflow-invariants.md](../contributing/workflow-invariants.md), [events.md](../reference/events.md),
[workspace-model.md](../concepts/workspace-model.md), [usage-attribution.md](../reference/usage-attribution.md),
[state-ownership.md](../operations/state-ownership.md), and
[sandman-threat-model.md](../concepts/sandman-threat-model.md).

## Decision summary

Adopt a **two-layer, fail-closed admission model** for guarded promotions and
rollbacks, additive to every existing gate:

1. **Automated risk gates** evaluate deterministic, already-recorded plan
   evidence (diff, provenance, quality/contract evidence, validation checks,
   producer assessment, destination policy, downstream impact) against
   destination-environment criteria. They can block a transition or require a
   named approval stage. They cannot be satisfied by an approval when the
   existing contract marks the transition hard-blocked.
2. **Approval stages** are ordered, destination-environment-scoped, durable
   quorum decisions bound to authenticated principals, policy, evidence, and
   plan hashes. They are a human authorization layer on top of the existing
   promotion contract; they never replace CAS, validation policy,
   `allowOverride`, rollback evidence checks, or idempotency.

Key decisions:

- **Scope:** stages gate one same-repository promotion or rollback transition
  on a destination branch. Workspace environments supply the deployment stage
  scope (`development`, `staging`, `production`, `custom`), but repositories
  are exclusively owned by one environment and promotion is same-repository
  CAS only. Cross-repository, cross-environment, and cross-daemon deployment
  orchestration is not introduced; each environment's transition is gated
  independently.
- **Where policy lives:** an additive block under the destination
  environment's `policies.promotion` declaration, resolved by destination
  repository ownership. Absent policy preserves current behavior. The
  implicit `default/default` scope has no approval or risk policy.
- **Durable approval records:** approval requests, evidence snapshots,
  stage decisions, and consumption links live in the authoritative
  `approvals` state root (registered through `internal/stateinventory` and
  declared in [state-ownership.md](../operations/state-ownership.md)), with
  the resulting approval summary embedded in the immutable promotion audit
  manifest before any branch CAS. The bounded implementation uses schema
  version 1; the full design remains the contract for any expansion.
- **Identity dependency:** principal-bound approval enforcement depends on the
  project-scoped identity/RBAC boundary in
  [ADR 0013 §6](../adr/0013-workspace-environments.md#6-rbac-boundary),
  [ADR 0015](../adr/0015-project-scoped-identity-and-access.md), and
  [ADR 0016](../adr/0016-multiuser-sessions-oidc.md), listed as the first
  deferred prerequisite in
  [expansion-priorities.md](expansion-priorities.md#decision-summary). The
  bounded opt-in `rbac` slice now implements local principals, scoped role
  bindings, service tokens, sessions/OIDC, and partial route authorization,
  but approval actor resolution is still wired only to the legacy HTTP Basic
  compatibility principal (one operator) and not to RBAC session/token
  principals. A self-declared `override.actor` is not an authenticated
  principal. Therefore principal-bound approval stages fail closed with
  `approvals_require_identity` when no actor is available and cannot prove
  distinct requester/approver identities; a single compatibility principal
  cannot satisfy distinct stages. Automated blocking risk gates do not require
  identity and are implemented independently
  ([feature-boundaries.md](feature-boundaries.md#approvals-and-risk-gates)).
- **No bypass:** approvals never weaken the destination policy floor, enable
  an `allowOverride: false` override, waive missing/tampered evidence, bypass
  `expectedDestinationHead`/`expectedPlanHash` checks, unlock direct pushes
  to protected branches, or skip rollback restore-evidence checks.

## Current gates and constraints (evidence baseline)

The design must compose with the contracts already checked in:

| Existing contract | Current behavior | Implication for approvals/risk |
| --- | --- | --- |
| Promotion plan/apply and CAS ([promotion.md](../guides/promotion.md#apply-a-promotion)) | Apply re-plans server-side from live state, enforces request/key/ref/plan pins, requires `expectedDestinationHead`, refuses cross-repository promotion, and linearizes on `RetargetBranchExpected`. | Approval state is an additional precondition; the branch CAS remains the only linearization point and can still fail with `destination_head_changed`. |
| Validation and producer eligibility ([promotion.md](../guides/promotion.md#validation-outcomes), [revision-assessment.md](../guides/revision-assessment.md)) | Required quality/provenance/producer checks aggregate to `passed`/`failed`/`unavailable`; `require` blocks failed/unavailable; persisted assessments fail closed on unreadable or subject-mismatched evidence. | Risk gates consume these outcomes as evidence; approvals cannot convert a hard block into a pass. Missing/unavailable risk evidence must fail closed. |
| Quality gates and quarantine ([quality-gates.md](../reference/quality-gates.md#runtime-enforcement)) | Failed gates suppress production publication and quarantine per policy; report persistence failure fails closed; missing/corrupt report is never treated as passed. | Quality evidence hashes and contract bindings are part of the approval evidence snapshot; tampering invalidates approval. |
| Destination environment policy ([promotion.md](../guides/promotion.md#workspace-environment-promotion-policy)) | Environment `validationPolicy` is a floor (`require` cannot be weakened), `allowEmpty`/`requireContracts` participate, and `allowOverride: false` refuses overrides with `promotion_override_not_allowed` (403) before audit reservation. | Approval/risk policy is resolved by the same destination-policy pattern; approval can only add requirements. Overrides remain governed by `allowOverride`. |
| Exceptional override ([promotion.md](../guides/promotion.md#exceptional-override-default-off)) | `override: {actor, reason}` is bounded, trimmed, recorded in plan/request hashes and the audit manifest before CAS; `actor` is caller-supplied text. | Approval treats an override as elevated risk requiring an approver distinct from the override actor; `actor` cannot stand in for an authenticated approver. |
| Idempotency and reconciliation ([promotion.md](../guides/promotion.md#idempotency-lost-responses-and-reconciliation)) | Deterministic promotion IDs, request hash, replay of terminal outcomes, `idempotency_conflict`, startup/lazy reconciliation, open records finalized `aborted` and never auto-applied. | Approval request/decision/consumption must use the same deterministic-key and reconciliation pattern; interrupted applications must not release or reuse a consumed approval. |
| Audit manifest ([promotion.md](../guides/promotion.md#audit-manifest-and-persistence)) | Immutable terminal record embeds plan/evidence snapshots under `<state>/promotions/`; authoritative, backed up, never age-pruned, GC-protected. | Approval reference/snapshot is persisted before CAS; approval records follow the same authority/backup/GC/protection model. |
| Rollback and downstream policies ([promotion.md](../guides/promotion.md#rollback-downstream-policies), [rollback-runbook.md](../operations/rollback-runbook.md#choose-a-downstream-policy)) | Rollback uses the same plan/apply/CAS/idempotency/audit path; `none`/`recompute`/`restore` have distinct side effects; `restore` refuses before mutation when evidence is missing; no downstream notification for rollback. | Rollback requires its own approval bound to the rollback plan and policy; `recompute`/`restore` can trigger elevated risk requirements; approvals do not propagate to downstream pipelines. |
| Workflow invariants ([workflow-invariants.md](../contributing/workflow-invariants.md#stages-and-asserted-invariants), [workflow-invariants.md](../contributing/workflow-invariants.md#intermediate-boundary-fault-matrix)) | Long-chain and boundary-fault harnesses assert exactly-once promotion/rollback across stale heads, after-CAS crashes, retries, restore, and replay. | Approval consumption must be crash-safe and replay-safe; same-key retries must not require or create a second approval, and restored state must not duplicate consumption. |
| Events and webhooks ([events.md](../reference/events.md#webhook-delivery-semantics), [adr/0012-event-bus.md](../adr/0012-event-bus.md#2-event-envelope-and-type-registry)) | Durable, redacted, additive event types; `promotion.completed`/`promotion.rolled_back`; optional actor with `principal`; at-least-once webhooks with deterministic event IDs and idempotency keys; no secrets. | Additive `approval.*` events can notify external approval tooling, but the event bus is never the source of truth and approvals cannot be derived from or authorized by events. |
| Workspace boundary ([workspace-model.md](../concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary)) | Workspace ownership is operational scope, not authorization; the bounded opt-in `rbac` slice exposes partial route authorization, while `disabled`/`legacy-basic` remain single-principal/trusted-LAN modes; mutation audit records actor/scope/decision where auth is wired. | Configured principal-based approval stages still depend on full approval actor-resolver wiring to RBAC session/token principals; otherwise they fail closed. Risk-gate evaluation itself cannot rely on ownership as an access control. |
| Threat model ([sandman-threat-model.md](../concepts/sandman-threat-model.md#the-seven-deferral-conditions-2026-11-24-memo), [sandman-threat-model.md](../concepts/sandman-threat-model.md#when-full-rbactenancy-becomes-required)) | Tenancy/RBAC deferred only while seven conditions hold; principal-level audit attribution is an explicit trigger. | Approvals are not a substitute for RBAC; the identity prerequisite is governed by the same deferral conditions and triggers. |
| Audit/usage surfaces ([state-ownership.md](../operations/state-ownership.md#daemon-state-directory-state), [usage-attribution.md](../reference/usage-attribution.md#storage-and-immutability)) | Mutation audit is best-effort, value-free observability; usage is measured/derived job and pipeline attribution with explicit unknown values and no principal fields. | Approval state transitions need authoritative durable records, not best-effort audit alone. Usage accounting is unchanged and cannot fabricate principal or monetary attribution. |

Qualification, reference-application, and benchmark evidence boundaries constrain what this design may claim:
[qualification-matrix.md](../contributing/qualification-matrix.md#summary) records all 23
implemented features with 0 at L6, `auth-security-secrets` at L3 with no
independent security audit, and bounded L4/L5 evidence for promotion/
operator flows; the clean-environment operator baseline covers six
workflows and does not include approval workflows
([operator-experience-metrics.md](../contributing/operator-experience-metrics.md#metric-definitions),
[clean-environment-qualification.md](../contributing/clean-environment-qualification.md));
Reference-application evidence is same-repository branch CAS promotion
with an explicitly bounded process-backend run
([reference-document-intelligence.md](../guides/reference-document-intelligence.md#11-non-goals-and-limits));
and operations benchmark/qualification captures are single-sample or bounded and
do not establish a live-cluster or multi-principal baseline
([benchmark-history.md](../contributing/benchmark-history.md#checked-in-history),
[qualification-evidence.md](../contributing/qualification-evidence.md#explicit-limitations)).
This record is therefore a design contract only. Any implementation must
bring its own deterministic tests, workflow-invariant extensions, and
qualification evidence; it cannot inherit an L5/L6 claim from existing
promotion or operator coverage.

## Roles and principals

Approval roles are **authorization principals**, distinct from workspace
ownership labels and from the existing self-declared override actor.

| Role | Responsibility | Requirements and limits |
| --- | --- | --- |
| Requester / applying principal | Requests a promotion or rollback approval and applies the gated transition. | Authenticated operator or scoped service principal with the existing promotion permission under the ADR 0013 permission matrix. Cannot approve their own request or act as the required distinct approver. |
| Approver | Approves or rejects one active stage of one approval request. | Authenticated principal with an explicit approval permission (proposed additive permission `promote.approve`, granted workspace- or environment-scoped) plus any stage role/permission constraint. Separate principals satisfy quorum; one principal cannot fill multiple required slots unless policy explicitly allows it (default: disallow). Must differ from the requester and any override actor. Service principals may approve only when explicitly granted; `system` and `worker` principals can never satisfy a human approval stage. |
| Policy owner (`owner`/`admin`) | Declares environment risk-gate and approval-stage policy; may cancel/revoke pending requests; may configure `allowOverride`. | Workspace/environment policy changes require the ADR 0013 owner/admin permission and are audited. Policy owners cannot silently bypass their own declarations; a policy/workspace version change invalidates affected pending approvals through the policy hash. |
| System reconciler | Evaluates deterministic risk gates, expires stale requests, emits reconciliation events, and runs existing promotion/rollback paths. | Cannot approve human stages, cannot invent approvals, and cannot move a branch except through the existing guarded promotion/rollback apply contract. |
| Viewer / auditor | Reads redacted approval status, decisions, risk findings, and promotion audit manifests. | Read-only; complete workspace/environment authorization filtering follows the pending route-inventory work (bounded `rbac` authorization is partial). |

### Dependency on project-scoped identity (hard prerequisite)

The full multi-principal approval actor model is not yet wired to RBAC
principals:

- The bounded opt-in `rbac` slice exists (local operator/service principals,
  salted password and token hashes, scoped workspace/environment/project role
  bindings, in-memory sessions/OIDC, and partial route authorization), but
  approval request/decision/cancel/revoke actor resolution still falls back to
  the legacy HTTP Basic compatibility principal (`basic-operator`) rather than
  RBAC session/service-token principals.
- That single compatibility principal maps to `owner` on all workspaces and
  cannot represent distinct requester/approver principals; RBAC
  session/token principals are not yet wired into approval actor resolution
  and promotion/approval route permission checks remain in the partial route
  inventory.
- Mutation audit records operation, source IP, status, and duration, and
  records actor/scope/decision attribution where authentication is wired;
  approval decisions are authoritative only in the durable approval record.
- `override.actor` is bounded caller-supplied text, not authenticated
  identity. Accepting it as an approver would make every approval forgeable
  and would contradict the workspace/identity boundary.

**Decision:** policy validation and promotion apply must refuse to satisfy
principal-bound approval stages when authenticated principal identity and
scoped permissions are unavailable. Without an actor, approval endpoints
return `approvals_require_identity` (403) and must not fall back to a single
credential or self-declared actor. Single-stage, single-approver policy is
still subject to this rule because requester/approver separation cannot be
proven with one principal; with only the legacy compatibility principal,
distinct-principal stages fail closed and cannot be satisfied. Automated risk
gates over deterministic plan evidence are exempt from the identity
prerequisite and are implemented. Full production reliance requires wiring
RBAC session/token principals into approval actor resolution and complete
route permission parity
([feature-boundaries.md](feature-boundaries.md#approvals-and-risk-gates)).

Group/team approver lists, OIDC/forward-proxy group claims, and external
approval-system identities are deferred to the identity design; v1 approver
selectors are authenticated principal IDs and role/permission bindings.

## Stages and transitions

### Deployment stages versus approval stages

A **deployment stage** is a workspace environment: `development`, `staging`,
`production`, or `custom` as declared in the workspace definition
([workspace-model.md](../concepts/workspace-model.md#environment-scoped-feature-integration),
[workspace.schema.json](../workspace.schema.json)). Environments own
repositories, pipelines, and project deployment bindings, and a repository is
owned by at most one environment. Because promotion is same-repository branch
CAS only and cross-repository promotion is unsupported:

- An approval-gated transition is always **one source revision to one
  destination branch in the same repository** (promote or rollback).
- A destination environment's policy gates transitions into repositories it
  owns. A staging approval does not authorize a production transition; the
  production environment resolves and enforces its own policy.
- A workspace deployment binding that groups multiple repositories/pipelines
  yields independent promotion transitions. v1 does not add an atomic
  multi-repository or multi-branch deployment transaction.
- No approval token, policy, or evidence shortcut crosses a workspace,
  environment, repository, or daemon boundary.

An **approval stage** is an ordered authorization checkpoint inside one
transition request. Stages are declared in destination environment policy and
activated by the computed requirement set for that exact plan snapshot:

1. **Plan (read-only):** the existing plan endpoint recomputes the plan
   server-side and evaluates risk gates. The response gains an additive
   `approval` block describing applicable stage requirements, risk findings,
   `policyHash`, and `evidenceDigest`. Plan remains side-effect free and
   writes no approval or mutation-audit record, matching the existing plan
   contract.
2. **Request:** a mutating request creates a durable approval request bound
   to the plan snapshot, policy hash, evidence digest, action, destination,
   expected heads, and optional rollback fields/override. The request
   computes the requirement set server-side from live state; it never trusts
   a client-supplied plan or requirement list.
3. **Stage decisions:** stages activate strictly in declared order. A stage
   opens only after all prior stages are approved. Its stage quorum may be
   collected in any order/parallelism among eligible approvers.
4. **Apply:** when every applicable stage is approved and no blocking risk
   finding remains, apply accepts the approval reference and re-plans from
   live state. Any mismatch invalidates the approval. Existing preconditions
   and CAS still run and still fail closed.

### Illustrative policy sketch (not a schema change)

The eventual schema is closed/strict and additive under
`environments.<env>.policies.promotion`. Names and bounds below are
illustrative; the exact schema, defaults, and RFC error codes are deferred to
implementation.

```yaml
policies:
  promotion:
    validationPolicy: require
    allowOverride: false
    requireContracts: true
    riskGates:
      - id: large-change
        when:
          any:
            - totalChangesAtLeast: 1000
            - deltaBytesAtLeast: 1073741824
        action: require-stage
        stage: data-owner
      - id: rollback-downstream
        when:
          actionIn: [rollback]
          downstreamPolicyIn: [recompute, restore]
        action: require-stage
        stage: release-owner
      - id: override-used
        when:
          validationOverridden: true
        action: require-stage
        stage: release-owner
      - id: missing-evidence
        when:
          provenanceIncomplete: true
        action: block
    approvalStages:
      - id: data-owner
        requiredApprovals: 2
        approvers:
          permissions: [promote.approve]
        distinctFromRequester: true
        distinctAcrossStages: true
        expiresAfter: 24h
      - id: release-owner
        requiredApprovals: 1
        approvers:
          roles: [owner, admin]
        distinctFromRequester: true
        distinctAcrossStages: true
        expiresAfter: 4h
```

Rules for the policy model:

- An absent approval/risk block means no approval stages and no risk-gate
  requirements; current plan/apply behavior is unchanged.
- Unknown fields, unknown criteria, duplicate stage IDs, unknown roles,
  invalid bounds, `requiredApprovals < 1`, zero/overlong TTLs, and stage
  references that do not exist are refused at workspace validation/apply.
- `block` findings are terminal refusals. `require-stage` findings add the
  named stage to the requirement set (matching a statically declared stage or
  declaring an inline stage). `advisory` findings are allowed only when
  explicitly configured and are still recorded; the default for unavailable
  or evaluation-error evidence is block.
- Risk gates are pure functions of the frozen plan/evidence and resolved
  policy snapshot. They may only reference fields that already exist in the
  promotion/rollback plan, validation checks, quality/contract evidence,
  producer assessment, and downstream evidence. If a desired signal is not
  present in the plan, the criterion is unavailable and blocks (or is
  rejected at validation), not inferred from a history scan, command, or
  unenforced workspace field.
- Risk-gate evaluation and approval requirements are recorded in the plan
  (`approval` block) and re-evaluated server-side at apply.

## Approval state machine

An approval request is one durable record per idempotency key.

| State | Meaning | Allowed transitions |
| --- | --- | --- |
| `pending` | Request is durable; one active stage is collecting decisions; later stages are not yet open. | `approved` (all stages met), `rejected` (any stage reject), `cancelled`, `expired`, `invalidated`, `revoked` |
| `approved` | All applicable stages satisfied; no further decisions accepted; valid until expiry/consumption. | `consumed`, `cancelled`, `expired`, `invalidated`, `revoked` |
| `consumed` | Atomically bound to one promotion/rollback apply attempt; terminal, single-use. | Terminal |
| `rejected` | An eligible approver rejected the active stage; terminal. | Terminal |
| `cancelled` | Requester or policy owner cancelled before consumption; terminal. | Terminal |
| `expired` | TTL elapsed before consumption; terminal. | Terminal |
| `invalidated` | Bound plan/evidence/policy/expected head/source commit/downstream snapshot changed before consumption; terminal. | Terminal |
| `revoked` | Explicit owner/admin or permission-loss revocation before consumption; terminal. | Terminal |

Transition rules:

- **Decision validation:** only a `pending` request with a currently active
  stage accepts decisions. A decision from the requester, override actor, or
  an ineligible/self principal is refused; a duplicate decision from the same
  principal for the same stage does not double-count quorum and is replayed
  idempotently or refused on conflicting content. Rejection terminates the
  request immediately; remaining decisions cannot reopen it.
- **Distinct principal accounting:** quorum counts distinct principal IDs.
  Default policy disallows one principal filling multiple slots or stages,
  preventing a single compromised credential from satisfying a multi-stage
  gate. Policy may explicitly allow reuse only where the identity model can
  enforce it; design default remains strict.
- **Expiry:** TTL is evaluated against durable request timestamps; expiry is
  applied lazily on read/decision/apply and by reconciliation, so a missed
  timer never leaves an expired approval usable. Expiry invalidates all
  remaining stages.
- **Invalidation:** apply always re-resolves policy, re-plans from live
  state, and compares the approval's policy hash, evidence digest, plan hash,
  expected destination head, source pin, downstream snapshot/digest, and
  rollback-specific fields. Any difference is `approval_invalidated`
  (terminal) and no branch mutation occurs. A moved destination branch or
  changed evidence also makes the underlying plan stale; both checks must
  pass.
- **Consumption:** immediately before CAS, apply durably reserves the
  promotion record and marks the approval `consumed` in one ordered,
  crash-safe sequence bound to the deterministic promotion ID/request hash.
  If the process crashes after consumption but before CAS, existing promotion
  reconciliation finalizes the open record as `aborted`/`completed` per the
  live head; the consumed approval is **never** released or auto-reused.
  A consumed approval cannot authorize a second apply under a different
  promotion idempotency key.
- **Terminal records:** approval evidence and decisions are immutable; only
  status/lifecycle fields advance with timestamps and consumption linkage.
  Once terminal, a new request with a new idempotency key (and therefore new
  deterministic ID) is required.

## Risk criteria and fail-closed behavior

Risk criteria consume existing plan evidence. Representative categories:

| Category | Evidence source | Typical outcome |
| --- | --- | --- |
| Evidence completeness/integrity | `provenance.complete`, `provenance.unavailable[]`, quality report/contract hashes, persisted assessment anchors, validation check evidence | Missing, unreadable, mismatched, wrong-revision, or tampered evidence blocks (`risk_evidence_unavailable`/existing validation refusal). Never passes by default. |
| Producer eligibility and quality | `provenance.producerJobs[]` state/eligibility/blocking reasons/quality state/`partialOutput`, quality checks, dataset contract checks in the quality report | Existing `require` hard blocks remain hard blocks. Approvals cannot waive them; only the existing audited override path (when `allowOverride` permits) can address overridable validation/eligibility blocks, and an override triggers elevated approval risk. |
| Change magnitude/shape | Diff counts (`added`/`modified`/`deleted`), `totalChanges`, `baseBytes`/`headBytes`/`deltaBytes`, `truncated`, destination `openCommits` | Thresholds can require an additional stage. Counts/byte totals remain exact even when the file list is truncated. |
| Downstream impact and rollback side effects | `downstream[]`, `downstreamSummary` (`willTrigger`, `estimatedJobs`, `inconsistent`, `recompute`, `restore`), `rollbackPolicy`, restore targets, `delivery` preview | Elevated approval for large triggered fan-out, inconsistent downstream datasets, or non-default rollback policies. Restore evidence gaps remain hard refusals. |
| Policy and action context | Action (`promote`/`rollback`), rollback-of promotion, override presence, effective `validationPolicy`, `allowEmpty`, protected branch, no-op | Overrides and rollback side effects trigger elevated stages. No-op plans create no approval requirement or branch mutation. |
| Policy/configuration validity | Destination environment declaration, policy resolver result, workspace version, schema validation | Unreadable/invalid policy, unknown criteria, or resolver error fails closed; never behaves as "no policy configured" for an explicit declaration. |

Fail-closed obligations:

- **Hard blockers stay hard:** approvals cannot satisfy `source_empty` without
  `allowEmpty`, missing/tampered quality/provenance evidence under `require`,
  rollback restore-evidence refusal, cross-repository promotion, stale
  expected heads/plans, or `allowOverride: false`.
- **No degradation on error:** failure to read approval records, policy
  state, evidence, or durable approval transition writes aborts before any
  branch mutation. Approval persistence is authoritative, unlike the
  best-effort mutation audit trail.
- **No trust in caller evidence:** all requirements, findings, hashes, and
  approvals are recomputed/validated server-side from durable state. Client
  plan documents, actor strings, and event payloads are not authority.
- **Unenforced workspace fields are not evidence:** fields listed in
  [workspace-model.md](../concepts/workspace-model.md#environment-scoped-feature-integration)
  as validated/persisted but not consumed by runtime (`config` defaults,
  `attribution`, `policies.contracts`, `policies.quality`, `policies.jobs`)
  must not be silently treated as enforced risk controls until their
  integration lands.
- **No policy means legacy behavior:** absence of an approval/risk block is
  not an error; an explicit but broken policy is.

## Idempotency, retry, replay, and reconciliation

Approval operations follow the promotion idempotency contract:

- **Request creation:** `Idempotency-Key` is required and validated like the
  promotion apply key. The approval ID is deterministic from the key, for
  example `approval-<first 32 lowercase hex of sha256("sandman-approval" ||
  NUL || idempotencyKey)>`. `requestHash` covers normalized action,
  workspace/environment, source/destination refs and pins, expected heads,
  plan hash, rollback `downstreamPolicy`, effective approval policy hash,
  evidence digest, and any override/reason fields that affect the plan.
  Same key + same hash returns the stored record with response-only
  `replayed: true`; same key + different hash is `idempotency_conflict` (409)
  and leaves the record untouched.
- **Decisions:** each decision carries an idempotency key scoped to the
  approval/stage/principal. Same key + same decision replays the stored
  decision without double-counting quorum; same key + different decision is
  `idempotency_conflict` (409). Invalid/stale attempts never mutate the
  approval record.
- **Apply binding:** the promotion/rollback apply request adds an additive
  approval reference (ID plus expected approval hash/digest) when policy
  requires it. That reference is part of the promotion request hash. Same
  promotion idempotency key + same body replays the stored promotion outcome
  even after the approval is consumed; same promotion key + different body
  remains `idempotency_conflict`; a different promotion key reusing a
  consumed approval is refused (`approval_consumed`).
- **Crash and concurrency:** durable approval writes use atomic
  temp-file-and-rename under the authoritative state root before responses
  or branch mutation. Concurrent decisions serialize under the approval
  record lock; concurrent applies with the same approval race at CAS, where
  the loser gets `destination_head_changed` with expected/current heads and
  no second branch move. Consumption is not rolled back on failure.
- **Recovery:** startup/lazy reconciliation reconciles `consumed` links
  against promotion records and destination heads using existing promotion
  recovery rules; interrupted promotions become `aborted` or `completed` and
  are never auto-applied. Approval state is durable domain state, not an
  event-bus projection; a missed event is re-emitted with a deterministic ID
  by the same derived-state reconciliation pattern as ADR 0012, without
  changing approval state.
- **Replay semantics:** event-log replay/reset re-delivers notifications
  only and cannot reopen, approve, expire, or re-consume an approval. Job
  replay/backfill outputs are normal candidate revisions; they gain no
  approval credit and must pass the same destination gates before promotion.
  Replaying a historical approval decision is a response replay of the stored
  record, never a new decision.
- **Backup/restore:** approval records are included in authoritative backups
  and restored with their deterministic IDs; same-key retries and restored
  daemon startup replay stored outcomes and must not create duplicate
  approval consumption, promotion records, deliveries, or jobs.

## Rollback, overrides, and downstream policies

- **Rollback is gated:** rollback uses the same plan/apply/CAS/idempotency/
  audit engine and the destination environment's `policies.promotion`
  ([promotion.md](../guides/promotion.md#rollback-downstream-policies)). When approval
  or risk policy is configured, rollback requires its own approval bound to
  action `rollback`, `rollbackOf` promotion ID, expected destination head,
  rollback revision, `downstreamPolicy`, downstream consistency/restore
  snapshot, and policy/evidence hashes. A prior promotion approval never
  authorizes rollback, and a rollback approval never authorizes re-promotion.
- **Restore evidence stays mandatory:** `downstreamPolicy: restore` still
  refuses before mutation/audit reservation with
  `rollback_restore_unavailable` when targets or evidence are missing,
  mismatched, or unreadable. Approval cannot override that refusal. Any
  recomputed restore snapshot difference invalidates the approval before CAS.
- **Downstream policy risk:** `recompute` schedules durable downstream jobs
  after destination CAS and `restore` CASes downstream output branches after
  destination CAS; both are higher-risk than `none` and should map to
  elevated approval stages in destination policy. Approvals are not inherited
  by triggered downstream pipelines; those pipelines' own output moves or
  promotions remain separately governed. Approval evidence should record the
  selected `downstreamOutcome`, `restoreTargetRevision`, and recompute job ID
  references after apply in the promotion manifest, as the existing contract
  does.
- **Rollback default:** operators who need fast incident rollback configure a
  bounded emergency stage (for example a single specifically authorized
  environment-scoped approver with short TTL) rather than relying on an
  implicit bypass. There is no unapproved break-glass path in v1; any future
  break-glass must be policy-scoped, bounded, and audited, not silently
  enabled.
- **Overrides:** the existing exceptional override remains unchanged and
  governed by `allowOverride` and `invalid_override` validation. When an
  override is present and allowed, risk gates treat it as elevated risk and
  require an approval stage whose approver(s) are distinct from both the
  requester and the override actor. An approval does not authorize an
  override that destination policy refuses, and the original validation/
  producer evidence remains preserved in the plan and audit manifest.
- **Protected branches:** approvals authorize only the guarded promotion/
  rollback CAS path. Direct branch retarget/delete remains refused on
  protected branches unless `allowDirectPushes: true`; approval records do
  not change that branch policy.

## Audit evidence, redaction, and usage

### Authoritative approval evidence

Each approval record embeds a frozen snapshot so later state changes cannot
erase what was approved:

| Area | Fields (illustrative) |
| --- | --- |
| Identity/scope | `schemaVersion`, deterministic `id`, idempotency key, `requestHash`, workspace/environment (or implicit `default/default`), destination repo/branch, action, `rollbackOf` when applicable |
| Transition pins | Source ref/revision, result revision, expected destination head, rollback revision, effective validation policy, override/allowEmpty, rollback downstream policy |
| Policy/risk snapshot | `policyHash`, workspace/environment version or resolver source, `evidenceDigest`, risk findings, required/applicable stage list, TTL/expiry |
| Evidence snapshot | Plan hash, validation outcome/check refs, producer assessment/eligibility refs, quality/contract hashes, diff summary, downstream impact/consistency refs |
| Decisions | Ordered stages, stage status, approver principal ID/kind/role, decision (`approved`/`rejected`), bounded redacted reason, timestamps, decision idempotency keys |
| Lifecycle | Status, expiry, invalidation/revocation/cancellation reason, `consumedBy` promotion ID/request hash and timestamps, event/correlation IDs |

The existing promotion audit manifest persists the approval summary/reference
(including approval digest and stage decisions) before any branch CAS, so
every applied/rejected/conflicted promotion remains explicable even if
approval indexes or events are unavailable. Approval records are
authoritative state: backup included, reset wiped, GC-protected, not
age-pruned in the initial design, strict schemaVersion 1 with additive fields
and refusal of newer unknown schema versions. The `approvals` root is
declared in `internal/stateinventory` and in generated
[state-ownership.md](../operations/state-ownership.md#daemon-state-directory-state)
by the bounded implementation; no state root is added by this design note
itself.

### Mutation audit and redaction

- The existing mutation audit trail (`<state>/audit/mutations.jsonl`) remains
  best-effort observability and records operation, method, path (no query),
  source IP, status, and duration, with no bodies, headers, or credentials.
  Denied/failed approval HTTP mutations (including 401/403/409 attempts) are
  still observed there; successful and denied security decisions are
  authoritative only when the approval record exists.
- Additive principal fields (`principal`, `principalKind`, `workspace`,
  `environment`) are recorded where authenticated actor identity is wired
  (currently the legacy compatibility principal in the production path);
  RBAC session/token actor resolution and complete route authorization remain
  pending. Request-body `actor` strings are never treated as authenticated
  identity.
- Approval reasons use the same bounded free-text discipline as promotion
  overrides (trimmed, no control characters, bounded length; actor 256 bytes
  and reason 2048 bytes for overrides). Before persistence or emission,
  configured secret values and credential-shaped material are redacted using
  the existing event/usage redaction approach; reasons are operator text and
  must not be able to leak a secret into audit, events, or webhook payloads.
- Approval API/CLI/event payloads carry IDs, counts, hashes, status, stage,
  principal ID, decision, and redacted reason only. They never carry request
  headers, credentials, tokens, request/response bodies, file contents, raw
  logs, or host paths. Webhook subscriptions keep `secretRef` names only and
  receive redacted payloads; HMAC signatures authenticate integrity but not
  freshness, so receivers deduplicate on the deterministic event ID and
  idempotency key like other webhooks.
- No new secret-handling surface is introduced: approval principals and
  permissions must not be configured through secret values, workspace
  variables, or project files; tokens remain out of configuration and cannot
  be echoed in approval evidence.

### Usage and attribution

Usage attribution remains a measured job/pipeline contract
([usage-attribution.md](../reference/usage-attribution.md#storage-and-immutability)): no
approval changes job usage, rates, or cost estimates; approval records carry
no fabricated monetary cost, CPU, or GPU attribution. Current usage documents
contain hardware and execution measurements, not principal attribution, and
workspace `attribution` tags are validated/persisted but not yet consumed by
runtime enforcement ([workspace-model.md](../concepts/workspace-model.md#environment-scoped-feature-integration)).
Approval counts, pending age, and rejection/expiry rates are summarized in
environment health from durable approval records where that bounded
integration is implemented; they are not added to usage reports or priced in
this design.

## Events and webhooks

Approval lifecycle notifications use additive event-bus types, not changes to
existing promotion events:

- Additive types implemented and registered in ADR 0012 and
  `event-bus.schema.json`:
  `approval.requested`, `approval.stage.approved`, `approval.stage.rejected`,
  `approval.approved`, `approval.rejected`, `approval.expired`,
  `approval.invalidated`, `approval.revoked`, `approval.cancelled`,
  `approval.consumed`.
- Subject kind `approval` is added additively to the event subject/type
  registry; payloads carry bounded IDs/hashes/stage/decision/status/reason
  and scope (`workspace`/`environment`) only. `actor.principal` is populated
  from authenticated identity when available and never from caller-supplied
  override text alone.
- Events are emitted only after the authoritative approval state write
  completes and are reconciled from durable approval state by deterministic
  event IDs if an append is missed, matching ADR 0012. Events never
  authorize decisions, consume approvals, or replace durable approval state.
- Existing `promotion.completed`/`promotion.rolled_back` payloads remain
  unchanged for compatibility; additive approval fields may be included in
  promotion manifests/events only under the additive field rules and must
  stay redacted.

## Workspace integration, API, and CLI sketch

### Workspace integration

- Policy is resolved from the destination repository's owning workspace and
  environment, the same way destination promotion policy is resolved today.
  Unowned legacy resources resolve to `default/default` and retain legacy
  behavior unless an explicit workspace/environment opts in.
- Environment health (`GET /api/v1/workspaces/{name}/environments/{environment}/health`,
  `sandman workspace health`) surfaces scoped pending approval counts/oldest
  pending age, expired/invalidated requests, and policy-resolution warnings
  through the existing `health.owner`/`health.runbook` alert view, filtered to
  owned resources. Missing/unknown inputs are reported explicitly, never as
  zero.
- Workspace validation (`sandman workspace validate`, `workspace plan`,
  `workspace apply`) strictly validates approval/risk declarations and
  reports policy errors before apply. Changing approval policy in a workspace
  advances workspace/policy version and invalidates pending approvals whose
  bound policy hash differs.
- No new ownership/authorization semantics are added: ownership remains
  metadata/scope, not a permission boundary; approvals rely on identity/RBAC
  separately.

### HTTP API (bounded implementation; schema-versioned paths)

| Endpoint | Purpose |
| --- | --- |
| `POST /api/v1/promotions/plan` (existing) | Read-only plan; response adds `approval` requirement/risk findings/policyHash/evidenceDigest when policy applies. No writes/audit record. |
| `POST /api/v1/promotions/approvals` | Create durable approval request from action/source/destination/expected heads/options; server recomputes plan and requirements; requires `Idempotency-Key`. |
| `GET /api/v1/promotions/approvals/{id}` / `GET /api/v1/promotions/approvals/by-key/{key}` | Inspect request, stages, decisions, risk findings, expiry/consumption; redacted. |
| `GET /api/v1/promotions/approvals` | Bounded newest-first list filtered by destination/environment/status/action; `truncated` marks omissions. |
| `POST /api/v1/promotions/approvals/{id}/decisions` | Record `{stage, decision: approve|reject, reason}` for the active stage; requires authenticated principal, permission, and idempotency key. |
| `POST /api/v1/promotions/approvals/{id}/cancel` | Requester or policy owner cancels pending/approved request before consumption. |
| `POST /api/v1/promotions/approvals/{id}/revoke` | Policy owner revokes a pending/approved request (or permission-loss invalidation path). |
| `POST /api/v1/promotions` (existing apply) | Request adds optional `approvalId`/`expectedApprovalHash`; verifies approved+valid+evidence match, consumes atomically, then runs existing plan/preconditions/CAS/idempotency/audit flow. |

Implemented refusal codes include `invalid_approval_policy` (400),
`approval_not_found` (404), `approval_required` (409),
`approval_invalidated` (409), `approval_expired` (409),
`approval_consumed` (409), `approval_stage_not_active` (409),
`approvals_require_identity` (403), `approval_forbidden` (403),
`risk_gate_blocked`/`risk_evidence_unavailable`, and
`approval_evidence_unavailable` (409). Existing promotion error codes and
HTTP statuses remain unchanged where approval is not configured.

### CLI sketch

```sh
# Preview: plan shows any required stages and risk findings, no writes.
sandman promote plan extract@candidate --to extract@production --json

# Request approval for the exact destination/action/head/policy snapshot.
sandman promote approval request extract@candidate --to extract@production \
  --expect-head <commit> [--action rollback --downstream none|recompute|restore] \
  --expect-plan <plan-hash> --idempotency-key <key> --json

sandman promote approval list [--status pending] [--json]
sandman promote approval show <approval-id> [--json]
sandman promote approval approve <approval-id> --stage <stage> \
  --reason "<bounded reason>" --idempotency-key <key> --json
sandman promote approval reject <approval-id> --stage <stage> \
  --reason "<bounded reason>" --idempotency-key <key> --json
sandman promote approval cancel <approval-id> --idempotency-key <key> --json

# Apply with the approved record; existing head/plan pins still required.
sandman promote apply extract@candidate --to extract@production \
  --expect-head <commit> --expect-plan <plan-hash> \
  --approval <approval-id> --expect-approval <approval-hash> \
  --idempotency-key <key> --json
```

CLI behavior follows the shared product contract: usage/parse errors are
`usage_error` exit 2, denials/refusals exit 1 with the shared JSON error
envelope and additive identifiers, ambiguous connection/5xx outcomes retry
the same key and never compensate, and configured credentials are redacted
from stdout/stderr. SDK wrappers and dashboard/editor affordances remain
deferred; the documented API/CLI slice is implemented as recorded in
[feature-boundaries.md](feature-boundaries.md#approvals-and-risk-gates).

## Compatibility and migration

- **Legacy behavior by default:** workspaces without approval/risk policy
  behave exactly as today. Promotion plan/apply/rollback fields, hashes, and
  statuses remain unchanged when no approval policy resolves; the approval
  block is emitted only when policy applies, so existing plan hashes and
  idempotency tests are not perturbed by empty/default fields.
- **Additive records:** approval fields in promotion records are optional;
  existing schemaVersion 1 promotion records continue to parse and remain
  rollbackable. Historical promotions are never retroactively marked
  approved and no synthetic approval records are created for them. Rollback
  of a historical promotion resolves current destination policy at rollback
  plan/apply time and requires approval only if that policy requires it.
- **Workspace documents:** the workspace schema has optional, strictly
  validated fields under `policies.promotion`. Older daemons with
  strict decoding may reject unknown fields, so operators must upgrade the
  daemon before applying workspace documents that declare approval policy.
  `sandman workspace validate`/`plan` are the preflight surfaces. Existing
  workspace documents remain valid unchanged.
- **State/backups:** the bounded implementation adds an authoritative state
  root through `internal/stateinventory`, includes it in backup/restore, wipes it
  on reset, protects it from GC, and updates generated
  [state-ownership.md](../operations/state-ownership.md) via the registry sync guard.
  Existing promotion/assessment/audit contracts remain; approval records
  must not be silently lossy under retention.
- **Identity rollout dependency:** implementation is phased:
  1. Implemented: deterministic blocking risk gates over existing plan
     evidence (no principal dependency), durable approval records/state
     machine, apply consumption, events, API/CLI, and environment-health
     integration.
  2. Remaining: wiring RBAC session/service-token principals (with scoped
     roles and `promote.approve`) into approval actor resolution and complete
     route permission parity. Until then, principal-bound stages fail closed
     or cannot prove distinct requester/approver accountability in
     `rbac`/Bearer deployments; the legacy compatibility principal cannot
     satisfy multi-principal policy.
- **No qualification claim:** the bounded implementation slice does not
  change the qualification matrix, milestone status, expansion ranking dispositions,
  or claim a production-ready/qualified multi-stage approval capability. Full
  multi-stage approvals remain gated behind complete identity/actor
  resolution and qualification; this document specifies the full contract
  without reopening the deferral.

## Non-goals

- Implementing full RBAC/route authorization, OIDC/forward-proxy
  authentication, or complete scoped principal attribution in this ADR (the
  bounded opt-in `rbac` slice is separate).
- Cross-repository, cross-environment, cross-workspace, or cross-daemon
  promotion/approval tokens, replication, or federated execution.
- Deployment execution/orchestration (Kubernetes rollouts, service rollout,
  traffic shifting, scaling) or any new runtime/workload semantics.
- Atomic multi-repository/multi-branch deployment transactions.
- A general policy scripting engine, command execution, or arbitrary
  user-defined expressions; criteria are a closed, bounded declarative set.
- Replacing, weakening, or re-implementing existing CAS, validation,
  quality/quarantine, contract, revision-assessment, override, rollback,
  idempotency, or webhook contracts.
- Break-glass approval bypass, self-approval shortcuts, or treating the
  self-declared override `actor` as an authenticated approver.
- Using the event bus, notification delivery state, or webhook responses as
  authorization or approval state.
- Job-replay/backfill output auto-approval or waiver of destination gates.
- Cost/pricing/usage attribution for approvals or principal-based
  attribution in usage reports.
- Retroactive approval stamps for historical promotion records.

## Risks and mitigations

| Risk | Impact | Mitigation |
| --- | --- | --- |
| Legacy single credential or auth-disabled mode is mistaken for approval identity | Forgeable or meaningless approvals; audit cannot attribute decisions | Hard identity prerequisite; fail closed on configured stages (`approvals_require_identity`); never convert override actor to principal; ADR 0013 §6 and threat-model triggers govern rollout. |
| Approval becomes a rubber stamp / operational bottleneck | Delayed deployments, fatigue, emergency bypass pressure | Bounded stage count/TTLs, policy scoped per environment, risk gates only elevate where configured, environment health shows pending/aging, emergency rollback configured with explicit fast stage rather than bypass. |
| TOCTOU between approval and apply | Approving one plan while a different revision or evidence set is applied | Bind approval to plan hash, policy hash, evidence digest, expected heads, source/destination pins, rollback/downstream snapshot; re-plan server-side and re-check all hashes at apply; any change invalidates; CAS remains final linearization. |
| Stale/tampered evidence or policy | Approval based on evidence that no longer exists | Evidence hashes and persisted assessment/quality contract bindings; missing/corrupt/tampered evidence blocks; policy resolution fails closed; approvals stored with frozen snapshot. |
| Approval record/audit loss or partial write | Enforcement gap or branch move without evidence | Authoritative atomic durable approval writes before CAS; promotion manifest embeds approval evidence; approval persistence failure aborts; backup/restore and reconciliation cover crashes; mutation audit remains supplementary. |
| Approval consumption race/crash | Duplicate branch move or burned/ reusable approval | Deterministic IDs, request-hash conflict detection, atomic consume with promotion reservation, CAS as linearization, consumed never released on interrupt, startup reconciliation and replay tests from workflow invariants. |
| Single principal satisfies multiple stages | Quorum bypass | Distinct-principal accounting, self-approval/override-actor exclusion, default distinctness across stages, permission/role checks at decision and apply; service/system/worker limits. |
| Sensitive text leaks through reasons, events, or audit | Secret exposure | Bounded sanitized reasons, secret/credential-shaped redaction before persistence/emission, value-free mutation audit, redacted events/webhooks with `secretRef` and no bodies/headers/logs. |
| Policy schema/older daemon mismatch | Workspace apply refused or policy silently ignored | Additive strict schema, validation/plan preflights, fail closed on unreadable/unknown policy, explicit migration notes; no policy omission for explicit broken declarations. |
| Risk criteria create false confidence or false blocks | Unsafe promotion or blocked legitimate work | Criteria limited to existing verified plan fields; unavailable evidence blocks; explicit documented thresholds; advisory only by opt-in; tests cover allow/block/override matrices. |
| Event/webhook retries duplicate approval notifications | Downstream tooling acts twice | Deterministic event IDs, at-least-once delivery contract, idempotency keys, receivers dedupe, events never authorize or mutate approval state. |
| Unbounded approval history growth | State/storage pressure | Initial records are protected authoritative evidence like promotions; monitor storage via existing accounting; future retention policy requires explicit contract change, not silent pruning. |

## Open questions

1. **Final permission model:** Additive permission name (`promote.approve`
   versus role-based approver grants), whether service principals are allowed
   by default, and how environment-scoped grants interact with ADR 0013's
   role list require agreement with the identity/RBAC design.
2. **Approver selectors:** Whether v1 allows only principal IDs and
   role/permission bindings or also OIDC/group selectors; group resolution
   depends on the deferred identity provider choice.
3. **Policy schema shape/bounds:** Exact `riskGates`/`approvalStages` field
   names, criteria catalog, default thresholds, maximum stage count,
   `requiredApprovals` ceiling, TTL bounds, and whether inline stages are
   allowed. Must be closed/strict and added to `workspace.schema.json` during
   implementation.
4. **Record storage layout:** New `approvals` state root versus embedding
   approval records under `promotions/`; either way requires a stateinventory
   decision, deterministic IDs, backup semantics, and reconciliation tests.
5. **Stage ordering:** Whether parallel stage groups are ever needed, or
   strictly sequential stages suffice for v1; current decision is sequential
   with parallel decisions inside one stage.
6. **Rollback threshold:** Whether rollback should always require approval
   when a policy exists, or only when risk criteria (downstream
   `recompute`/`restore`, inconsistency, override) match; emergency rollback
   latency tradeoff needs an explicit owner decision.
7. **Break-glass:** Whether a policy-scoped, time-bounded, audited emergency
   path is ever acceptable, and if so how it avoids becoming an unreviewed
   bypass; current design has none.
8. **Cross-repository/multi-target deployments:** Whether a later milestone
   needs coordinated approval across several repositories inside one
   environment or across environments; current constraints make each
   promotion independent.
9. **Event names and webhook/notification adapter support:** Final additive
   `approval.*` type registry entries, payload fields, and whether the
   notifications adapter projects approval events or only the durable event
   bus does.
10. **Retention of expired/invalidated records:** Whether terminal
    never-consumed approval records may eventually be compacted into
    tombstones after a documented retention period, while consumed/rejected
    records remain authoritative like promotion manifests.
11. **UI/SDK ergonomics:** Dashboard/editor approval inbox, approval request
    badges, and SDK wrappers; deferred until API contracts land.
12. **Interaction with environment policy warnings/health:** Which approval
    metrics become alerts by default and whether policy owners can tune
    thresholds without changing enforcement.

## Evidence citations

Primary contracts and contracts this design composes with:

- [promotion.md](../guides/promotion.md): plan/apply/rollback contract, server-side
  re-plan, CAS, idempotency (`replayed`, `idempotency_conflict`,
  `destination_head_changed`, `promotion_aborted`), downstream delivery
  exactly-once, immutable audit manifest and persistence, validation outcomes,
  producer eligibility, exceptional override (`actor` 256 bytes/reason 2048
  bytes, `allowOverride: false` 403 before audit reservation), rollback
  `none`/`recompute`/`restore`, workspace destination policy floor.
- [adr/0004-dataset-promotion.md](../adr/0004-dataset-promotion.md): promotion
  rationale, idempotency pattern, and existing delivery/audit primitives.
- [adr/0009-revision-assessment.md](../adr/0009-revision-assessment.md) and
  [revision-assessment.md](../guides/revision-assessment.md): immutable
  production-eligibility assessment, subject binding, evidence anchors, and
  fail-closed unverified classification.
- [quality-gates.md](../reference/quality-gates.md) and
  [quality-gates.schema.json](../quality-gates.schema.json): runtime quality
  gate, quarantine/partial-output policies, zero-datum handling, fail-closed
  missing/corrupt report behavior.
- [dataset-contracts.md](../guides/dataset-contracts.md#quality-gate-integration):
  dataset contract evaluation reports, quality integration, contract evidence
  hashes, and promotion-relevant contract checks.
- [workflow-invariants.md](../contributing/workflow-invariants.md): long-chain promotion/
  rollback/restore/replay invariants and the after-CAS promotion/rollback
  fault matrix requiring exactly-once recovery and replayed retries.
- [rollback-runbook.md](../operations/rollback-runbook.md): rollback policy tradeoffs and
  evidence/refusal behavior for `none`/`recompute`/`restore`.
- [events.md](../reference/events.md), [adr/0012-event-bus.md](../adr/0012-event-bus.md),
  [event-bus.schema.json](../event-bus.schema.json): durable event envelopes,
  additive type registry, actor principal fields, outbox/redaction, webhook
  at-least-once delivery, idempotency keys, HMAC signatures, and replay
  semantics.
- [workspace-model.md](../concepts/workspace-model.md), [workspace.schema.json](../workspace.schema.json),
  [adr/0013-workspace-environments.md](../adr/0013-workspace-environments.md),
  [project-definition.md](../guides/project-definition.md): environment ownership,
  exclusive resource ownership, deployment bindings, environment-scoped
  policy resolution, and the single-principal/RBAC boundary (ADR 0013 §6).
- [state-ownership.md](../operations/state-ownership.md): authoritative promotion and
  assessment roots, audit root semantics, workspace state, backup/restore,
  GC protection, and state-inventory registration/regeneration rules.
- [usage-attribution.md](../reference/usage-attribution.md): measured job/pipeline usage,
  explicit unknown values, hardware-only participant metadata, and no
  principal/rate fabrication.
- [security/sandman-threat-model.md](../concepts/sandman-threat-model.md):
  principal risks, mutation-audit limits, seven deferral conditions, and
  triggers requiring full identity/RBAC/tenancy.
- [operations.md](../operations/operations.md#owners-and-approvals):
  owner/reviewer approval roles (data owner, pipeline owner, release owner,
  security reviewer) and evidence surfaces for promotion/override/quality
  policy decisions.
- [expansion-priorities.md](expansion-priorities.md#decision-summary):
  ranking disposition deferring multi-stage approvals behind identity/
  project-scoped access, and the reference-application evidence for
  same-repository branch CAS promotion and quality/quarantine gates.
- [reference-document-intelligence.md](../guides/reference-document-intelligence.md#4-quality-quarantine-promotion-and-rollback):
  concrete multi-stage pipeline promotion flow, quality/quarantine failures,
  rollback audit/verification, and explicit same-repository promotion limit.
