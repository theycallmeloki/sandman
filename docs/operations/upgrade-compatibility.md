# Upgrade compatibility and verified configurations

Status: Stable — operator policy for supported versions, mixed-version
behavior, upgrade recovery compatibility, and published verified-combination
reports.

This page is the operator view of Sandman's cross-release compatibility
contract. It states what an operator may rely on when upgrading a daemon,
CLI, or worker fleet, how backup and recovery behave across versions, and how
to read the verified-combinations record published for each release. The
normative support policy, moving scenario requirements, and result/reporting
contract remain in the
[compatibility support policy](../contributing/compatibility-support-policy.md);
this page does not replace it or expand its guarantees.

Related authorities:

- [Cross-release compatibility matrix](../reference/compatibility.md) —
  contract-fixture wire, state, backup, and rollback outcomes.
- [Released-binary compatibility matrix](../contributing/compatibility-binary-matrix.md)
  — executable harness, selection modes, scenario cases, and observed
  fixed-pair evidence.
- [Compatibility and mixed-version interoperation](../architecture/compatibility.md)
  — architecture guarantees, refusal semantics, and non-goals.
- [Metadata schema registry and migrations](migrations.md),
  [Upgrade and interrupted-migration recovery](upgrade-recovery.md),
  [Rolling worker upgrades](rolling-upgrades.md), and
  [Scheduled backups, retention, and verification](backup.md) — the procedures
  referenced below.
- [Worker and daemon capabilities](../reference/capabilities.md) — protocol,
  version, and capability negotiation fields.

## Supported versions

A **published release** is a non-draft, non-prerelease `v*` tag with published
`sandman-<os>-<arch>` binaries and matching `.sha256` assets. Draft,
prerelease, withdrawn, and yanked tags are not supported releases.

The support window is the **current release and the two immediately preceding
published releases**:

| Role | Meaning |
| --- | --- |
| Current (`N`) | The release being qualified. For release qualification this is the tag under publication; for scheduled qualification it is the latest published release. It is always an immutable tag. |
| Previous (`N-1`) | The published release immediately preceding `N` in release order. |
| Oldest supported (`N-2`) | The published release two places before `N`; after two newer releases are published it immediately leaves the window. |

- The window is defined by release order, not by interpreting pre-1.0
  semantic versions.
- If fewer than three published releases exist, the oldest supported release
  is the earliest published release and the resolved window is recorded
  explicitly in the qualification result and report.
- Selection never resolves to a mutable branch, an unversioned working-tree
  build, or a floating `latest` label without recording the concrete tag.
- There is no long-term-support branch, backport line, or extended window.
- `linux-amd64` is the required platform for release qualification. Other
  platforms are separate evidence only when matching release fixtures and a
  host exist; they do not inherit `linux-amd64` results.

Releases **older than `N-2` are unsupported** for rolling upgrades, mixed
daemon/worker fleets, backup-restore guarantees, and live moving-window
qualification. Historical fixture releases (`v0.3.9`, `v0.3.18`, `v0.3.21`)
retain checked-in state, backup, and wire fixtures as contract evidence only;
they predate harness isolation flags and are never selected as moving-window
partners. An unsupported combination must refuse explicitly or be recorded as
`unsupported` with its reason; it is never reported as a passing compatibility
result.

## Mixed-version behavior

Compatibility is a tested contract, not an incidental property of the binary.
Within the support window, upgrades necessarily run mixed daemon, CLI, and
worker versions for a short period. The behavior below is bounded by the
required scenarios; combinations inside the window that are not named by a
required scenario are governed by protocol negotiation and explicit refusal
rules, but are not individually qualified and must not be cited as tested.

### Daemon and persisted state

- Run migrations **offline**: stop the old daemon and any workers that can
  write to the state directory, take and verify a pre-upgrade backup, then
  start the new daemon on the state. Never run old and new daemons, or a live
  mixed daemon fleet, against the same state directory.
- Forward startup migration is ordered, idempotent, and resumable. The
  authoritative version record is `<state>/metadata/versions.json`; an
  interrupted step leaves a recovery hint in `<state>/metadata/migration.json`
  and is resolved by restarting the same binary. See
  [migrations.md](migrations.md) and [upgrade-recovery.md](upgrade-recovery.md).
- State written by a newer release or record schema is **refused without
  rewriting state** (`migrations.ErrNewerVersion`); a corrupt registry or an
  unsupported migration path is refused explicitly before serving. Do not
  edit or delete `metadata/`, the journal, or records to force a load.
- Upgrading from an unsupported release (older than `N-2`) is a documented
  recovery path, not a rolling-upgrade guarantee: take and verify a
  pre-upgrade backup, do not run a mixed fleet with current workers, start the
  current daemon on the state through its forward migrations, and roll back
  by restoring the backup rather than downgrading in place.

### CLI

- An older CLI against a current daemon and a current CLI against a previous
  daemon are qualified within the required scenarios for pre-existing
  endpoints and additive response fields.
- Features or endpoints introduced after an older peer return an explicit
  HTTP `404` or typed client error; a rejected unknown field such as a
  promotion override is surfaced as an error with no mutation. There is no
  silent fallback.
- Feature availability and response fields vary by release capabilities.
  Check the peer's advertised version/capabilities instead of assuming a
  newer feature exists on an older daemon.

### Workers and rolling replacement

- Workers and daemons advertise `version`, `protocol`, and `capabilities` at
  registration. Legacy registrations omitting them are accepted as protocol
  `0` with `legacyProtocol: true` and an explicit warning; same-major
  minor/patch skew or unparseable versions negotiate with an explicit skew
  warning.
- Unsupported protocol versions and cross-major declarations are refused with
  HTTP `426` before registry mutation. A worker without the shared token
  meeting a token-enforcing daemon fails clearly before registration or
  execution.
- Rolling replacement is supported: drain an older worker with the wait or
  cancel policy, replace it with a current worker, converge the fleet, and
  account for jobs with no loss or duplication. Optional features such as
  input cache, streaming input, and draining are used only when advertised.
- Verify rolled hosts with `sandman nodes --json` and `sandman host status
  --json`: check the expected version, `compatible: true`, and any skew or
  legacy warnings. Stop the rollout if a host registers with a refusal or
  unexpected warning. See [rolling-upgrades.md](rolling-upgrades.md) and
  [worker-draining.md](worker-draining.md).

### Backups and rollback

- **Backup before upgrading is mandatory.** Take the backup with the running
  release while the daemon is stopped, require `sandman backup verify` exit
  `0`, run `sandman backup restore-drill --json` (require success,
  `stateInventoryOk: true`, and an empty `invalidRecords` list), and copy the
  archive off-host.
- Current backups include the `metadata` root and preserve
  `metadata/versions.json`. A restored backup therefore preserves the schema
  versions and downgrade-refusal state from the time of the backup. Secrets
  and operator-managed fleet configuration are excluded by design and must be
  recreated or re-attached after restore; see
  [state-ownership.md](state-ownership.md) and [backup.md](backup.md).
- Current verification accepts supported-window backups. Historical
  pre-framework backups have explicit verify limitations: `v0.3.9` archives
  have no `manifest.json`, and `v0.3.18`/`v0.3.21` manifests declare a state
  inventory that predates newer roots. Current `backup verify` rejects those
  archives explicitly; extracting into a stopped state directory followed by
  current startup migration is the documented contract-tested path. See
  [compatibility.md](../reference/compatibility.md#backup-and-manifest-compatibility).
- **Supported rollback:** restore the verified pre-upgrade backup into a
  stopped state directory (or an empty directory) and start the previous
  binary. In-place downgrade across a migration-framework boundary is refused
  by older framework-aware binaries (`ErrNewerVersion`), and restoring a
  current backup into them is likewise refused. In-place downgrade to
  pre-framework releases is contract-limited and not protected; restore the
  pre-upgrade backup instead. See
  [migrations.md](migrations.md#rollback-and-downgrade-constraints) and
  [upgrade-recovery.md](upgrade-recovery.md#rollback-boundaries).

## Required compatibility scenarios

Release qualification runs six required scenario entries: five moving-window
scenarios derived from the resolved `{N, N-1, N-2}` window, plus the
permanently pinned fixed historical regression pair. The authoritative
definitions, case groups, expectations, and pass criteria are in
[compatibility support policy](../contributing/compatibility-support-policy.md)
section 3 and section 4; the executable cases are enumerated in the
[released-binary compatibility matrix](../contributing/compatibility-binary-matrix.md).

| Scenario | Resolved roles | Coverage |
| --- | --- | --- |
| `previous-release-to-current` | previous `N-1`, current `N` | Forward upgrade and mixed-operation matrix across all seven case groups with `N-1` in the older role. |
| `oldest-supported-to-current` | oldest supported `N-2`, current `N` | Full forward/mixed matrix from the oldest supported release; older capabilities must be declared `unsupported` or expected refusals, never fabricated passes. |
| `current-daemon-previous-worker` | daemon `N`, previous worker `N-1` | Previous worker registration (including legacy shape), placement/execution, active-job cancel/retry, and explicit version-skew warning. |
| `previous-daemon-current-worker` | previous daemon `N-1`, current worker `N` | Current worker registration and execution on the previous daemon, plus HTTP `426` refusal of incompatible protocol/major declarations before registry mutation. |
| `historical-backup-to-current` | backups from `N-1`, `N-2`, and historical fixture releases; current `N` | Current verification/restore-drill of supported-window backups and extraction/startup migration; pre-framework backups pin explicit verify failures or declared `unsupported` verifier outcomes. |
| `fixed-historical-regression-pair` | fixed previous `v0.3.30`, fixed current `v0.3.31` | Permanent pinned regression baseline with its own case expectations; never retargeted and never current-release moving qualification. |

The seven case groups used by the matrix are `previous-cli-current-daemon`,
`current-cli-previous-daemon`, `previous-worker-current-daemon`,
`current-worker-previous-daemon`, `mixed-fleet-rolling-upgrade`,
`previous-state-backup-current-daemon`, and
`current-state-backup-previous-binary`. The fixed baseline is selected only by
its explicit baseline mode (`fixed-baseline-v0.3.30-v0.3.31`), validates its
pinned fixtures offline, ignores moving-window discovery, and fails closed on
missing or invalid fixtures or attempts to retarget it.

A case outcome is one of:

- **`pass`** — the compatible behavior succeeded.
- **`fail`** — the combination is expected to refuse explicitly (for example
  HTTP `401`/`404`/`426`, unknown-field rejection, backup verification
  rejection, or `migrations.ErrNewerVersion`) and the refusal matched the
  contract. A matched `fail` is a harness success and proves no silent
  fallback.
- **`unsupported`** — a declared pair/feature limitation or an unexecutable
  precondition, recorded with its reason. It is never counted as a passing
  compatibility result and never replaces a required execution path.

## Verified-combinations publication

Qualification publishes two outputs:

1. **Per-scenario result documents** (`compat-matrix-results.json` for a run)
   with the scenario, resolved selection/support window, platform, active-job
   image and availability, lifecycle data, ordered case steps, summary counts,
   and retained work directory of daemon/worker logs, state directories, and
   backups. Result schema format and version are defined by the support policy;
   the current emitter writes `sandman-binary-compatibility-results` version
   `1` with additive selection fields and additive `caseGroup` (alongside the
   historical `bead`) while the version `2` removal remains pending. Raw
   result documents are qualification evidence only when the strict result
   check accepts them; historical bead-only cases are read through the
   deterministic bead -> caseGroup mapping. Schema version `2` documents
   require `caseGroup` and reject any `bead` field; unknown versions fail
   closed.
2. **Verified-combinations report** with format
   `sandman-verified-combinations`, version `1`: status, `generatedAt`,
   release tag, resolved support window, policy reference, platform,
   active-job image, run reference, `requiredScenarios`, a `scenarios[]` entry
   for every required scenario (resolved tags/roles, selection, platform,
   active-job image/availability, summary counts, result artifact or run
   reference, and error when missing/failed), the `baseline` entry, and
   `missingRequiredScenarios`.

Publication by workflow:

- **Release qualification** (`compatibility-prepare`,
  `compatibility-qualification`, `compatibility-report` jobs in the release
  workflow) stages the current tag asset and the two preceding published
  assets, runs the six required scenarios on `linux-amd64` with active-job
  cases executed (pinned image `alpine:3.21`), validates each scenario result
  strictly, generates the report with `--require-baseline`, validates it with
  `--require-baseline --strict`, and writes a compact summary to the workflow
  step summary. The report, selection plan, per-scenario results, and retained
  work directories are uploaded as the workflow artifact
  `release-verified-combinations-<tag>-<run_id>-<run_attempt>` on success and
  failure. The release job depends on the qualification and report jobs and
  attaches the report to the published release assets as
  `verified-combinations.json`; a missing or failed scenario, failed
  asset/checksum verification, unavailable Docker precondition, or blocked
  selection prevents publishing.
- **Nightly qualification** resolves the latest published `{N, N-1, N-2}`
  window, runs the same six scenarios, and uploads the report as
  `compatibility-verified-combinations-<run_id>-<run_attempt>`. A nightly
  failure is visible and the same required scenarios must pass for a release
  window before publication; nightly output is not release qualification for a
  specific tag.
- **Opt-in fixed-pair runs** (`make test-compatibility-releases` or the
  `compatibility-releases` workflow) are diagnosis and regression evidence for
  the pinned historical pair. They do not substitute for a release
  verified-combinations report.

The support policy also defines a user-facing release compatibility summary
derived from the report; when present, interpret it against the published
report rather than internal job labels. The report `releaseTag` and support
window identify exactly which release and predecessor tags were qualified.

### Interpreting a report

A published report is a qualification claim only when all of the following
hold:

- `status` is `pass`, `missingRequiredScenarios` is empty, and every entry in
  `requiredScenarios` appears in `scenarios[]` with `status: pass`.
- The fixed `baseline` entry is present with `status: pass` (release and
  nightly reports require it); its pair is always `v0.3.30` → `v0.3.31`.
- Every scenario reports the required `platform` (`linux-amd64`),
  `activeJobsAvailable: true`, matching `activeJobImage`, `summary.mismatches`
  equal to `0`, and non-zero matched cases.
- Moving scenario resolved tags match the recorded `supportWindow`, and the
  window's `current` tag equals the report `releaseTag`. Explicit overrides or
  `explicit-manual` selection are rejected as moving qualification.
- The report policy reference is
  `docs/contributing/compatibility-support-policy.md`.

A `status: fail` report, a missing required scenario listed as `missing`, a
non-empty `error`, or a missing `verified-combinations.json` release asset for
the release is **fail-closed**: do not claim the moving window is verified for
that release, and do not derive a qualification claim from the fixed-pair
observation, the contract-fixture matrix, the offline self-test, a nightly run
for another window, or a manual/override run. Continue to follow the
backup-first upgrade and rollback procedures in this document and the linked
runbooks.

Operators and release reviewers can inspect or report a report locally with:

```sh
# Compact scenario/status summary.
scripts/compat-verified-combinations.sh summary \
  --report verified-combinations.json

# Strict validation (use --require-baseline for release/nightly reports).
scripts/compat-verified-combinations.sh validate \
  --report verified-combinations.json --require-baseline --strict

# Strict per-scenario result check.
scripts/compat-verified-combinations.sh check-result \
  --scenario previous-release-to-current \
  --result compat-matrix-results.json \
  --platform linux-amd64 --active-job-image alpine:3.21
```

When reporting a compatibility problem, include the release tag, the resolved
support window and scenario role tags, platform and active-job image, report
status, any missing/failed scenario and its error, the result artifact or
workflow run reference, and whether the result came from a release report,
nightly report, opt-in fixed-pair run, or manual run. Do not cite a
combination that is not named by a passing required scenario as tested, and do
not present `unsupported` cases or timing metrics as passes or thresholds.

## Upgrade recommendations

1. **Select a supported source and target.** Prefer upgrading from `N-1` or
   `N-2` to the current release `N`, and check the release's
   `verified-combinations.json` report against the window you are actually
   running. If your source is older than `N-2`, treat the upgrade as the
   unsupported-source recovery path: mandatory verified backup, no mixed fleet
   with current workers, offline start of the current daemon through its
   migrations, and rollback by restore only.
2. **Back up, verify, and drill first.** Stop the daemon, take a backup, require
   `backup verify` exit `0`, run `backup restore-drill --json`, copy the
   archive off-host, and keep the previous binary available. Record the
   current release and `<state>/metadata/versions.json` with the upgrade
   record.
3. **Upgrade workers before the daemon, one at a time.** Drain each host with
   the documented wait/cancel policy, replace one worker, wait for readiness
   and the expected version, undrain, and verify `sandman nodes --json` shows
   `compatible: true` with the expected version and any skew warning. Do not
   run daemon state migrations against a live mixed daemon fleet.
4. **Upgrade the daemon offline and validate.** Stop the daemon and workers
   that can write state, start the new daemon, check startup logs and that
   `metadata/migration.json` is absent, confirm `metadata/versions.json`
   matches the supported family versions in
   [migrations.md](migrations.md#registered-families), run `sandman check
   --json` and `sandman doctor`, then take and verify a fresh post-upgrade
   backup. See [upgrade-recovery.md](upgrade-recovery.md#post-upgrade-validation).
5. **Roll back by restore, not downgrade.** If the upgrade fails or state is
   refused, stop writers, preserve diagnostics, verify the pre-upgrade archive
   again, extract it into a stopped or empty state directory, reconstruct
   secrets and static peers, start the previous binary, and validate. For a
   worker-only rollback, drain the affected host and roll the worker image or
   binary back one at a time; see [rolling-upgrades.md](rolling-upgrades.md).

## Limitations and non-claims

- Compatibility claims are bounded by evidence lane and scenario. The
  contract-fixture matrix does not execute old binaries; the offline harness
  self-test uses stub binaries and fake release assets; the released-binary
  lane executes pinned assets. No claim upgrades from one lane to another.
- The checked-in `v0.3.30`/`v0.3.31` observation is historical regression
  evidence for the fixed baseline, not current-release qualification. A
  checked-in passing moving-window report is produced per release and is not
  fabricated or inferred when absent.
- Only the combinations named by the required scenarios are individually
  qualified. Other combinations inside the window rely on protocol
  negotiation and explicit refusal and are not individually tested.
- Active-job cases require Docker and the configured image; release
  qualification fails closed on an unavailable Docker/image precondition
  instead of recording `unsupported` as a substitute. Timing values in results
  are single-run observations, not thresholds or performance guarantees.
- Historical pre-framework release behavior (`v0.3.9`–`v0.3.21`) is contract
  limited: backups and old-binary execution have the explicit limitations in
  [compatibility.md](../reference/compatibility.md), and those releases are
  not live mixed-fleet or in-place downgrade targets.
- No compatibility guarantee exists for unversioned development builds,
  releases outside `{N, N-1, N-2}`, long-term-support/backport lines,
  cross-major worker/daemon versions, unsupported protocol versions,
  platforms without matching fixtures and a host, or secrets/peers excluded
  from backups.

## Related documents

- [Compatibility support policy](../contributing/compatibility-support-policy.md)
- [Released-binary compatibility matrix](../contributing/compatibility-binary-matrix.md)
- [Cross-release compatibility matrix](../reference/compatibility.md)
- [Compatibility and mixed-version interoperation](../architecture/compatibility.md)
- [Upgrade and interrupted-migration recovery](upgrade-recovery.md)
- [Rolling worker upgrades](rolling-upgrades.md)
- [Metadata schema registry and migrations](migrations.md)
- [Scheduled backups, retention, and verification](backup.md)
- [Worker draining](worker-draining.md)
- [Worker and daemon capabilities](../reference/capabilities.md)
- [Release qualification gates](../contributing/release-qualification.md)
