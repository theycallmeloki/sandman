# Product proposal guardrails

Status: Stable — active policy for evaluating product, roadmap, and
process-document proposals.

This policy tells contributors how to evaluate a proposal before adding a
capability, reopening a deferred area, or creating a new process document. It
applies to issues, pull requests, design notes, and edits that change active
scope or documentation. It does not add features or change scope:
[scope deferrals](../architecture/scope-deferrals.md),
[feature boundaries](../architecture/feature-boundaries.md),
[expansion priorities](../architecture/expansion-priorities.md), the
[threat model](../concepts/sandman-threat-model.md), and the generated
[qualification matrix](qualification-matrix.md) remain authoritative for
current scope and evidence.

The default disposition is **consolidation, discoverability, and operability
before expansion**. A proposal that cannot show a concrete user, operator, or
security need that existing surfaces do not satisfy is rejected or narrowed to
a documentation, test, or operability improvement.

## Priorities and existing alternatives

### 1. Consolidation first

- Prefer fixing or extending an existing capability, contract, or procedure
  over adding a second one. Keep one authority per topic: update
  [feature boundaries](../architecture/feature-boundaries.md),
  [scope deferrals](../architecture/scope-deferrals.md), an owning contract
  page, or an ADR rather than creating a parallel record.
- Strengthen an existing trigger, placement rule, quota, pipeline chain,
  backfill path, connector, promotion/quality gate, or operator surface before
  proposing a new abstraction. [Product positioning](../concepts/product-positioning.md)
  states the execution roles and non-goals; do not invent another role.
- Do not create a permanent roadmap, milestone-planning, sprint, or numbered
  audit/review tree, and do not add an inventory of completed work, closure or
  sign-off record, or another process/policy layer. Record durable design
  choices as ADRs under [`docs/adr/`](../adr/), current scope in the boundary
  and deferral records, schedules and approvals in release change tickets,
  and dated planning evidence, when it still has provenance value, in the
  [engineering archive](../audits/archive/README.md). Active work state and
  acceptance belong in the issue tracker, not mirrored into Markdown.
- Prefer deletion, simplification, and editorial judgment over preserving a
  document. Extracting a lasting rule into its owning contract or ADR and
  leaving the rest to git history is usually the right change.
- Reduce duplicate or contradictory procedures and claims instead of adding
  a page that restates them. A capability page that mixes current behavior
  with a larger proposal must separate or split the boundary per the
  [documentation conventions](../documentation-conventions.md).

### 2. Discoverability second

- If a capability already exists but is hard to find, fix the navigation:
  add or repair the [docs home](../README.md) row, a landing index such as
  the [connector landing index](../connectors/README.md), a cross-link, or a
  maturity label. Discoverability work is not a feature proposal.
- Add a new document only when no existing document owns the subject. Place it
  in the matching reader-journey directory from the
  [documentation style and navigation guide](documentation-style-and-navigation.md),
  give it one canonical `Status:` line, link it from the relevant index and
  the docs home, and update the docs-home row in the same change. Do not use
  an analysis or audit page as an accidental navigation hub.
- Keep development history out of the active reading path. Link archived
  records only as clearly labeled historical evidence.

### 3. Operability third

- State the observable operator outcome: the command, report, limit, failure
  mode, recovery step, or decision a user or operator can perform after the
  change. A capability without a documented procedure, bounded limits, and
  recovery behavior is not ready for a current-quality claim.
- New state or lifecycle behavior needs the owning [state ownership](../operations/state-ownership.md)
  entry (regenerate from its source), migration, backup/restore, retention,
  reset/GC, and deep-check coverage together with tests.
- Prefer default-off or opt-in, additive, compatibility-preserving delivery.
  State the remaining limitations and gaps explicitly rather than presenting
  a partial opt-in implementation as the full design.

## Decision checklist

Apply this checklist before implementing or merging a proposal. A "no" answer
narrows the proposal or routes it to the owning record instead.

- [ ] **Scope and trigger.** The proposal names the affected capability or
      deferral. If it reopens a deferred area, it names the matching row and
      its activation/review trigger, and shows concrete evidence that the
      trigger fired. No trigger means the deferral stays in force.
- [ ] **Need.** The problem is described in user or operator terms with a
      reproducible command, test, benchmark, incident record, operator report,
      or security finding. Missing demand, a preference, or a single
      unverified intuition is not enough.
- [ ] **Existing alternative.** The proposal shows why current triggers,
      placement, quotas, pipeline chains, backfill, connectors, promotion or
      quality gates, CLI/API/SDK/MCP/events, or documentation cannot satisfy
      the need, and why consolidating them is insufficient.
- [ ] **Boundary.** The proposal identifies whether it is a bounded/opt-in
      slice or full activation, names compatibility and schema/migration
      effects, and does not change a trust boundary without security review.
- [ ] **Authority and documentation.** Current guarantees live in one active
      behavior-named document or ADR, and status/evidence facts use the source
      model in the
      [documentation conventions](../documentation-conventions.md#authoritative-sources-and-ownership);
      summaries link to or are generated from the owning source rather than
      duplicating mutable counts, levels, or work status. Any docs change
      follows the
      [documentation history policy](documentation-history-policy.md),
      [naming and archive policy](../naming-and-archive-policy.md), and
      [link checking](link-checking.md) rules. No new process document or
      process layer is added unless the route below explicitly approves it.
- [ ] **Evidence and qualification.** The proposal names the deterministic
      tests, benchmark provenance, operator baseline, or security review it
      will add, the qualification level it targets under
      [qualification levels](qualification-levels.md), and every remaining
      gap. Evidence is recorded in the owning docs/registry, not just in the
      pull request.
- [ ] **Ownership and review.** Role owners from
      [operations owners and approvals](../operations/operations.md#owners-and-approvals)
      and the affected boundary record have reviewed the proposal. Approval
      record, reviewer, date, and evidence link belong in the release change
      ticket, not in repository prose.

## Evidence and qualification requirements

- **Use checked-in, current-tree evidence.** Cite a failing or missing
  contract, a named test command, a benchmark capture with environment and
  provenance, an operator measurement, a qualification gap, or a threat-model
  condition that fired. A design document alone is L1 and never proves a
  higher level.
- **Keep limits visible.** Single-host, loopback, process-backend, tmpfs, or
  single-sample captures do not establish multi-host, full-scale, or
  production claims. Unrun targets remain explicit gaps in
  [qualification evidence](qualification-evidence.md) and the generated
  [qualification matrix](qualification-matrix.md); they are not rewrite or
  expansion triggers by themselves.
- **Earn levels through the ladder.** A feature's recorded level is the
  highest level whose required evidence exists in the repository. A design
  record, a happy-path test, a manual stopwatch procedure, or CI wiring alone
  does not promote a level. Update `docs/qualification-registry.json` and
  regenerate the matrix in the same change when evidence changes. Link the
  [qualification matrix](qualification-matrix.md) and
  [capability support matrix](../reference/capability-support-matrix.md)
  instead of restating current counts or levels in a proposal or summary.
- **Preserve contracts and recovery.** Additive schema fields, migrations,
  backup/restore, mixed-version compatibility, state ownership, retention,
  and deep-check coverage are part of the evidence for any stateful change.
  A proposal that invalidates existing migration, backup, or correctness
  contracts needs an accepted replacement design, not an assumption.
- **Respect the trust boundary.** The [threat model's seven deferral
  conditions](../concepts/sandman-threat-model.md#the-seven-deferral-conditions-2026-11-24-memo)
  stay in force unless a security review records a gap and the owning record
  changes. Identity, multi-tenancy, shared storage, replication, and
  federation each have additional gates in
  [expansion priorities](../architecture/expansion-priorities.md) and
  [scope deferrals](../architecture/scope-deferrals.md); a partial
  implementation does not satisfy those gates.
- **Separate current rules from history.** A durable choice goes to an ADR, a
  current guarantee to its active contract page, and point-in-time evidence to
  the frozen engineering archive. Do not preserve a current rule only in a
  historical record, and do not cite a `Design` or `Historical` page as the
  authority for current behavior.

## Acceptable and rejected proposals

| Proposal | Disposition | Why |
| --- | --- | --- |
| Add a connector index link, docs-home row, authority map, or cross-link between overlapping operator, benchmark, or qualification pages. | Accept | Consolidates navigation and discoverability without adding capability or a second contract. |
| Fix a stale active claim, missing `Status:` label, broken relative link, or undocumented limit in the owning page. | Accept | A stale active claim or broken link is a documentation bug; correct it in place. |
| Add deterministic tests or a clean-environment/operator baseline for an existing feature, then update its registry evidence. | Accept | Closes an operability and qualification gap using the existing contract. |
| Record that a deferral trigger fired, convene the listed owners, and update the boundary record, ADR, state lifecycle, and qualification evidence together. | Accept as a recorded review | A trigger starts review; the review decision and required contract changes precede implementation. |
| Ship a bounded, default-off or opt-in slice inside an existing deferral when owners accept it and the active contract, tests, state ownership, and limits are updated. | Accept only with review | The slice must preserve the full deferral, cannot close it implicitly, and must state its limitations. |
| Create a new roadmap, milestone-planning, sprint, or numbered audit/review document in active docs or the archive. | Reject | [Scope deferral 4](../architecture/scope-deferrals.md#4-roadmap-and-milestone-planning-documents) and the [documentation history policy](documentation-history-policy.md) route durable decisions to ADRs, schedules to release tickets, and dated evidence to the archive. |
| Claim complete identity, RBAC, TLS, or tenant isolation because a partial opt-in implementation exists, without a threat-model trigger. | Reject | Broad multi-tenancy remains deferred; partial implementations do not close deferrals or establish tenant isolation. |
| Add worker direct-read or worker-to-worker shared object transfer without the ADR 0014 gates and full-scale transfer evidence. | Reject | [ADR 0014](../adr/0014-transfer-and-locality-decision.md) requires a measured multi-host bottleneck, qualified full-scale evidence, and security/operational review. |
| Add an external scheduler, autoscaler, workflow engine, or DAG coordinator without a concrete workload and accepted single-authority lifecycle design. | Reject or narrow to existing triggers/placement/quotas/chains | The product positioning excludes preemption, autoscaling, and a cross-pipeline resource broker; a new abstraction would duplicate settlement and placement authority. |
| Replace the embedded read-only console with a frontend SPA or full browser administration surface without a measured usability/accessibility gap and accepted build/asset-trust design. | Reject or narrow to bounded API/console fixes | The CLI/API/SDK/MCP surfaces are authoritative; a redesign adds frontend, supply-chain, accessibility, and qualification cost. |
| Rewrite the daemon, state, or orchestration architecture because one benchmark is unrun or single-sample. | Reject | An evidence gap is not a measured structural bottleneck; use incremental extraction, schema versions, migration, and measured optimization first. |
| Add a new connector family without a recurring owner-backed source, compatible secret/TLS and checkpoint model, bounded limits, deterministic tests, and evidence budget. | Reject or defer | Connector families are source-only and already have shared limits and qualification gaps; no connector has clean-environment or release evidence. |
| Add a process report for one review or session, an inventory of completed work, a closure/sign-off page, another process or policy layer, duplicate feature-boundaries or qualification content on a new page, or link an archive record as current authority. | Reject | Active docs state current guarantees once; completed status is derived from the registry, matrix, boundaries, and issue tracker; point-in-time narrative belongs in git history or the frozen archive, never as a second authority. Prefer deleting or simplifying over adding a page. |

## Reopening a deferred area or adding a process document

### Reopening a deferred area

1. Locate the area in [scope deferrals](../architecture/scope-deferrals.md) and
   its implementation status in [feature boundaries](../architecture/feature-boundaries.md);
   check any additional gate in [expansion priorities](../architecture/expansion-priorities.md),
   the [threat model](../concepts/sandman-threat-model.md), or the owning ADR.
2. Verify the cadence or event trigger. The scope record is reviewed during
   release planning and release qualification and at least every six months
   (next scheduled review: 2027-06-22), and immediately when an activation
   trigger fires or a listed contract, boundary, or registry changes.
3. Gather current-tree evidence for the trigger and request a recorded review
   from the owner roles listed for that deferral. The review may decline the
   proposal, authorize a partial opt-in implementation, or identify full-activation
   prerequisites. An activation trigger starts review; it does not approve the
   work by itself.
4. Record the decision and update the owning contract/ADR, boundary record,
   state lifecycle, tests, and qualification evidence together. Absence of a
   new decision does not approve a deferred bet, and a spike or prototype does
   not substitute for the recorded review.

### Adding a new process document

The default is **no new process document** and no new process layer. First
route the content to an existing active policy, an ADR, a release change
ticket, the issue tracker, or the engineering archive:

- a durable design choice → numbered ADR under `docs/adr/`;
- current scope → [feature boundaries](../architecture/feature-boundaries.md)
  or [scope deferrals](../architecture/scope-deferrals.md);
- readiness → the qualification registry and matrix;
- a dated handoff or historical record → the archive's dated layout;
- a one-off schedule, approval, or status update → the release change ticket
  or pull request.

A new process document is allowed only after explicit review by the
documentation maintainer, release owner, and architecture owner, supported by
a concrete recurring need that cannot live in an existing record and uses an
existing reader-journey directory. It must be behavior-named, state a current
rule in the present tense, avoid a dated plan or report format, be linked from
the docs home and the relevant index, and replace or merge any superseded
text rather than creating a parallel authority.

## Review owners and triggers

| Decision | Owner roles | Review triggers |
| --- | --- | --- |
| Reopen a deferral or change product scope | The owner roles listed for that row in [scope deferrals](../architecture/scope-deferrals.md) and [feature boundaries](../architecture/feature-boundaries.md), plus architecture owner; security reviewer for trust/secret changes; release owner for qualification. | Activation trigger fires; release planning/qualification; scheduled six-month review; boundary, expansion-priority, threat-model, connector, scheduling, execution, or dashboard contract change; incident, benchmark, operator report, or security review identifies a concrete gap. |
| Add or restructure a process or policy document | Documentation maintainer, release owner, and architecture owner. | Proposal adds a process document or new active page; docs-home or navigation review shows current scope is hard to find; a policy migration or new guarantee needs a home. |
| Evaluate or review a new capability proposal | Capability/area owner roles from [operations owners and approvals](../operations/operations.md#owners-and-approvals) and [runbook-alerts](../operations/runbook-alerts.md); architecture owner for boundaries; data/pipeline owner for workload and quality evidence; security reviewer for authentication, transport, or secrets; release owner for qualification. | Proposal or design record; qualification matrix or registry change; release qualification; recorded operator or security finding. |

Role names follow the current owner tables; personal names, dates, and
approval records belong in the release change ticket, not in this repository.
A review decision is recorded once in the owning active record (or release
ticket for approval metadata), and no decision means the existing deferral,
boundary, or documentation default remains in force.

## Relationship to other records

- **Scope and priority records.** [Scope deferrals](../architecture/scope-deferrals.md)
  defines what is deliberately not built, the current alternatives, activation
  triggers, and cadence. [Expansion priorities](../architecture/expansion-priorities.md)
  records the evidence-based ranking and the rule that partial implementations
  do not close deferrals. [Feature boundaries](../architecture/feature-boundaries.md)
  is the implemented-versus-deferred map. Update those records and their
  contracts together; do not create a competing roadmap.
- **Documentation history and archive policy.** Active documentation states
  current guarantees in the present tense with one authority and no
  development-history terms; durable decisions go to ADRs, dated evidence to
  the frozen archive, and no new numbered audit, completed-work inventory,
  closure, or planning series is created. Archive links are optional
  historical evidence, never required authority for a current rule. The
  [documentation conventions](../documentation-conventions.md#authoritative-sources-and-ownership)
  own the source model: capability registry, feature guide, ADR, qualification
  registry/evidence, compatibility policy, scope records, and issue tracker.
  Summaries link to or are generated from those sources rather than copied.
- **This policy is not an approval record.** It does not promote a
  qualification level, activate a deferred area, or authorize new process
  documentation by itself. It routes a proposal through the existing review
  and evidence records.

## Related documents

- [Product positioning](../concepts/product-positioning.md)
- [Feature boundaries](../architecture/feature-boundaries.md)
- [Expansion priorities](../architecture/expansion-priorities.md)
- [Scope deferrals](../architecture/scope-deferrals.md)
- [Sandman threat model](../concepts/sandman-threat-model.md)
- [Operations owners and approvals](../operations/operations.md#owners-and-approvals)
- [Documentation maturity and metadata conventions](../documentation-conventions.md)
- [Documentation style and navigation guide](documentation-style-and-navigation.md)
- [Documentation history and archive policy](documentation-history-policy.md)
- [Naming and engineering-archive policy](../naming-and-archive-policy.md)
- [Link and anchor checking](link-checking.md)
- [Evidence and qualification levels](qualification-levels.md)
- [Feature qualification matrix](qualification-matrix.md)
- [Qualification evidence](qualification-evidence.md)
- [Engineering archive index](../audits/archive/README.md)
