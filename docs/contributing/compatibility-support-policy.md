# Compatibility support policy

Status: Stable — active policy for the compatibility support window, moving
released-binary scenarios, qualification gates, and result/reporting
contracts.

This policy states which cross-version combinations Sandman supports, which
moving compatibility scenarios must be qualified, how the support window
advances, what evidence blocks release qualification, and how results and
verified combinations are reported. It complements:

- the contract-fixture compatibility matrix in
  [compatibility.md](../reference/compatibility.md);
- the executable released-binary harness in
  [compatibility-binary-matrix.md](compatibility-binary-matrix.md);
- the schema and mixed-version decision in
  [ADR 0019](../adr/0019-schema-compatibility-and-mixed-version-interoperation.md);
- the persisted-state and rollback rules in
  [migrations.md](../operations/migrations.md);
- the upgrade, rollback, drain, and worker-capability contracts in
  [upgrade-recovery.md](../operations/upgrade-recovery.md),
  [rolling-upgrades.md](../operations/rolling-upgrades.md),
  [worker-draining.md](../operations/worker-draining.md), and
  [capabilities.md](../reference/capabilities.md);
- the deterministic gates and evidence layers in
  [release-qualification.md](release-qualification.md) and
  [qualification-evidence.md](qualification-evidence.md).

The product shape is a single-team control plane and worker fleet on a
trusted private network, upgraded by replacing workers and then the daemon
(see [product positioning](../concepts/product-positioning.md)). A rolling
upgrade necessarily runs mixed daemon, CLI, and worker versions, so
compatibility is a tested contract rather than an incidental property of the
binary.

## 1. Terms, evidence lanes, and outcome categories

### 1.1 Release terms

| Term | Meaning |
| --- | --- |
| Published release | A non-draft, non-prerelease `v*` tag with published `sandman-<os>-<arch>` binaries and matching `.sha256` assets. Draft, prerelease, withdrawn, and yanked tags are not supported releases. |
| Current release (`N`) | The release being qualified. For release qualification this is the tag under publication; for scheduled or nightly qualification it is the latest published release. It is always an immutable tag whose resolved value is recorded in the result document. |
| Previous release (`N-1`) | The published release immediately preceding `N` in release order. |
| Oldest supported release (`N-2`) | The published release two places before `N`, the oldest release inside the moving support window. |
| Historical fixture release | A released version whose state, backup, or wire shape is retained as a checked-in contract fixture but which is not a moving-window partner (for example `v0.3.9`, `v0.3.18`, and `v0.3.21`). |
| Fixed historical regression pair | The permanently pinned `v0.3.30` to `v0.3.31` pair, selected only by explicit baseline mode and never retargeted to newer tags. |

### 1.2 Evidence lanes

Compatibility evidence has deliberately separate lanes. A claim names the
lane that produced it and does not upgrade one lane into another.

1. **Contract-fixture lane** — `make test-compatibility` runs
   `TestCompatibilityMatrix*` against checked-in wire, record, state, and
   backup fixtures reconstructed from tagged releases and the current tree.
   It never executes old binaries and is deterministic and network-free.
2. **Offline harness self-test** — `make test-compatibility-binary` runs
   `scripts/compat-matrix-test.sh` against fake `file://` release assets,
   stub binaries, and a stub Docker command after the hermetic
   `scripts/compat-matrix-lib-test.sh` and
   `scripts/compat-matrix-lib-components-test.sh` tests cover the extracted
   `scripts/lib/compat/*` libraries (also available directly via
   `make test-compatibility-lib`). It verifies lifecycle,
   checksum/fixture/tamper handling, case expectations, active-job paths, and
   the result schema deterministically without network or Docker.
3. **Released-binary lane** — `scripts/compat-matrix.sh` downloads pinned
   release assets, verifies each binary against both the published checksum
   and the pinned release fixture, and executes isolated daemon, worker, and
   CLI processes. Real runs require network access and Docker for active-job
   cases.
4. **Manual or opt-in runs** — explicit tag overrides and local runs produce
   evidence, but count as qualification only when they match a required
   scenario's tags, platform, active-job image, and pass criteria and are
   reported as such.

Outcome categories are shared with
[compatibility.md](../reference/compatibility.md) and
[compatibility-binary-matrix.md](compatibility-binary-matrix.md):

- **`pass`** — the asserted compatible behavior succeeded.
- **`fail`** — the combination is expected to fail explicitly (for example
  HTTP 401/404/426, unknown-field rejection, backup verify rejection, or
  `migrations.ErrNewerVersion`), and the run pins that refusal. A matched
  `fail` is a harness success.
- **`unsupported`** — the precondition could not be met or the combination is
  outside what the harness can execute. The reason is recorded and the case
  is never counted as a compatibility pass.

`matched` is independent of the outcome category: an unexpected failure in a
`pass` case, or a refusal without the required contract wording, is a
mismatch and fails the run.

### 1.3 Implementation status

Release discovery and moving-scenario selection are implemented in
`scripts/compat-matrix-select.sh` and wired into `scripts/compat-matrix.sh`
through `--scenario`, `--fixed-baseline`, explicit tag overrides, and
`--print-selection`. Result documents now record `scenario`, `selection`,
`supportWindow`, and `baseline` additively while still emitting schema version
`1` with the temporary `bead` case field (see
[naming-and-archive-policy.md](../naming-and-archive-policy.md)). Each case
also emits the behavior `caseGroup` additively; readers map historical
bead-only cases deterministically and reject inconsistent or unknown groups. The default
invocation and the explicit fixed pair remain the fixed historical regression
baseline. The harness itself is a thin CLI over the sourced libraries in
`scripts/lib/compat/` (common, results, artifacts, environment, and five
scenario modules); the extraction is behavior-preserving, and
`scripts/compat-matrix-lib-test.sh` plus
`scripts/compat-matrix-lib-components-test.sh` cover those component seams.
Scenario filtering, pair-dependent predicates, and the schema version 2
migration remain separate follow-up work.

Verified-combinations reporting is implemented in
`scripts/compat-verified-combinations.sh` (`sandman-verified-combinations`
version `1`, with generate/validate/check-result/check-schema/summary subcommands) and
covered by the offline `scripts/compat-verified-combinations-test.sh` /
`make test-compatibility-report` self-test (also run by
`make test-compatibility-binary`). Release staging for a tag under
publication is handled by `scripts/compat-release-stage.sh`, which fails
closed on missing fixtures, predecessors, or checksum mismatches. The
required five moving scenarios and the fixed historical regression baseline
are wired into `.github/workflows/nightly.yml` and
`.github/workflows/release.yml` as `compatibility-prepare`,
`compatibility-qualification`, and `compatibility-report` jobs on
`linux-amd64` with Docker active-job cases required; release publishing
depends on the compatibility jobs and attaches the verified-combinations
report, and both workflows upload per-scenario results/work directories and
the report artifact on every outcome. The pull-request `correctness` job
remains deterministic, offline, and bounded, and the opt-in
`compatibility-releases.yml` fixed-pair workflow remains available.

The result schema version `2` removal of the temporary `bead` field (across
the emitter, self-test, observation fixture, docs, allowlist, and policy
exception) remains pending and must land atomically; until it does, version
`1` result documents with additive selection fields and additive `caseGroup`
(alongside the historical `bead`) are the current emitter output used by the
 qualification jobs. The strict result check reads historical bead-only cases
 through the deterministic bead -> caseGroup mapping; schema version `2`
 result documents require `caseGroup` and reject any historical `bead` field.
 The released-binary matrix workflow runs the same schema check fail-closed.
 Moving scenarios are qualified
only by required runs that record the selected scenario/window and execute the
required coverage; the fixed pair remains regression evidence, never
current-release moving qualification.

## 2. Supported-version window

### 2.1 Window

The moving support window is the **current release and the two immediately
preceding published releases**:

```
supported window = { N (current), N-1 (previous), N-2 (oldest supported) }
```

- A release enters the window when it is published and leaves the window
  after two newer releases are published. When `N+1` is published, the window
  becomes `{N+1, N, N-1}` and `N-2` immediately becomes unsupported.
- The window is defined by release order, not by interpreting pre-1.0
  semantic versions. In the current `v0.3.x` series these are consecutive
  release tags.
- The compatibility window is not a security-fix window. Security fixes land
  only on the current development line and the newest published release, as
  defined in [SECURITY.md](../../SECURITY.md#supported-versions); being
  inside `{N, N-1, N-2}` promises compatibility qualification, not backports
  or security fixes for `N-1` or `N-2`. Operators should upgrade to the
  latest published release for security fixes.
- There is no long-term-support branch, backport line, or extended window.
  If fewer than three published releases exist, the oldest supported release
  is the earliest published release and the resolved window is recorded
  explicitly in the result document.
- `N` is always immutable and recorded. Selection never resolves to a mutable
  branch, an unversioned working-tree build, or a floating `latest` label
  without recording the concrete tag it resolved to.

### 2.2 Supported combinations

Within the window, the required combinations are the five moving scenarios
plus the fixed historical regression pair in section 3. They cover:

- forward upgrade from `N-1` and from `N-2` to current `N` (daemon, CLI,
  persisted state, backups, and mixed-fleet rolling replacement);
- mixed worker fleets in both directions: current daemon with previous
  worker, and previous daemon with current worker, plus the oldest-supported
  worker/daemon forms covered by the oldest-supported scenario;
- historical backup verification and restore into current;
- the fixed historical regression pair as permanent regression coverage.

Combinations inside the window that are not named by a required scenario are
governed by protocol negotiation and explicit refusal rules, but are not
individually qualified and must not be cited as tested.

### 2.3 Unsupported releases and fail-closed behavior

- Releases older than `N-2` are unsupported for rolling upgrades, mixed
  daemon/worker fleets, backup-restore guarantees, and live compatibility
  qualification.
- Current binaries may still load older persisted state through accumulated
  forward migrations or contract fixtures (for example the `v0.3.9`,
  `v0.3.18`, and `v0.3.21` fixtures). That is historical contract evidence,
  not a moving-window support commitment.
- Releases that predate the harness isolation flags (`-bind`, `-no-mdns`,
  process-runner and retention flags) are never selected as moving-window
  partners. They remain contract-fixture and historical-backup inputs only.
- An unsupported combination must either refuse explicitly or be reported
  `unsupported` with its reason. It must never be reported as a passing
  compatibility result or silently ignored.
- Operators upgrading from an unsupported release must take and verify a
  pre-upgrade backup, avoid running a mixed fleet with current workers, start
  the current daemon on the state through its forward migrations, and roll
  back by restoring that backup rather than downgrading in place. Newer state
  is fail-closed for older framework binaries (`migrations.ErrNewerVersion`);
  in-place downgrade across a migration boundary is not supported.

### 2.4 Deterministic selection and explicit overrides

- Moving-mode selection derives `N`, `N-1`, and `N-2` from published release
  order, requires published assets, checksums, and pinned fixtures for each
  selected tag, and records the resolved tags and window in the result.
  `scripts/compat-matrix-select.sh select --scenario ...` implements this
  resolution (and `scripts/compat-matrix-select.sh releases` lists discovered
  published releases); missing fixtures, asset/checksum metadata, or harness
  isolation support fails closed with a named limitation.
- If a required window release lacks assets, a pinned fixture, or harness
  isolation support, the required scenario fails closed with a named
  limitation. The scenario is not silently omitted and no `pass` is
  fabricated.
- Explicit `--previous`/`--current` overrides remain available for the fixed
  historical pair, historical diagnosis, and local reproduction. A run whose
  tags are outside the resolved moving window is labeled manual or historical
  and is not release qualification.
- The fixed pair is selected by an explicit baseline mode or label
  (`fixed-baseline-v0.3.30-v0.3.31`), not by moving-mode discovery. Fixed
  baseline selection is permanent: it validates the pinned `v0.3.30`/`v0.3.31`
  release fixtures for the selected platform offline, never reads release
  metadata or the network, is unaffected by moving-window settings such as
  `--minimum-isolation-tag`, and fails closed on missing/invalid fixtures or
  attempts to retarget it with `--previous`, `--current`,
  `--oldest-supported`, or a conflicting moving scenario.

### 2.5 Platform scope

`linux-amd64` is the required platform for release qualification. The harness
supports other platforms through `--platform` when matching release fixtures
and a host exist; those runs are recorded separately and are not required for
every release. No other platform inherits `linux-amd64` results.

## 3. Required moving compatibility scenarios

Each scenario is identified by the behavior name in the first column. The
case-group names in the third column are the behavior vocabulary that replaces
tracker identifiers in the result schema and active documentation (section
5.3).

| Scenario | Roles / resolved tags | Required case groups | Required coverage |
| --- | --- | --- | --- |
| `previous-release-to-current` | previous = `N-1`, current = `N` | All seven groups below, with `N-1` in the older role | Forward upgrade and mixed-operation matrix between the immediately previous release and current. |
| `oldest-supported-to-current` | oldest supported = `N-2`, current = `N` | All seven groups below, with `N-2` in the older role | Full forward/mixed matrix from the oldest supported release to current; an older peer lacking a newer capability records the declared `unsupported` or refusal expectation rather than a fabricated pass. |
| `current-daemon-previous-worker` | daemon = `N`, previous worker = `N-1` | `previous-worker-current-daemon` | Previous worker registration, legacy registration shape, placement/execution, active-job cancel/retry, and explicit version-skew warning. Must appear as its own scenario entry even when the same pair run also satisfies `previous-release-to-current`. |
| `previous-daemon-current-worker` | previous daemon = `N-1`, current worker = `N` | `current-worker-previous-daemon` | Current worker registration, placement/execution, previous-daemon protocol/major refusal before registry mutation, and explicit skew warning. Must appear as its own scenario entry even when the same pair run also satisfies `previous-release-to-current`. |
| `historical-backup-to-current` | backups from `N-1`, `N-2`, and historical fixture releases; current = `N` | `previous-state-backup-current-daemon` (backup verify/restore/startup/execution cases) and the contract-fixture backup cases | Current CLI verifies/restore-drills supported-window backups; extraction and current startup preserve state and execute work. Historical pre-framework backups are pinned as explicit verification failures or `unsupported` verifier cases plus successful extraction/startup migration. |
| `fixed-historical-regression-pair` | fixed previous = `v0.3.30`, fixed current = `v0.3.31` | All seven groups with the expectations pinned for this pair | Permanent regression baseline, never retargeted; selectable explicitly and reported as historical baseline, never as current-release qualification. |

### 3.1 Case groups

These seven behavior names are the target `caseGroup` values for result
documents, observation fixtures, and active documentation. They replace the
current temporary case identifier field and its tracker labels.

| Case group | Behavior covered |
| --- | --- |
| `previous-cli-current-daemon` | Older CLI reads/writes repositories, files, tags, secrets, status, jobs, and backups against the current daemon; newer features unavailable to the older CLI are declared `unsupported`; missing-resource and rejected-flag paths fail explicitly. |
| `current-cli-previous-daemon` | Current CLI decodes older version/capability/promotion responses, performs repository/file/job/promotion/backup operations, and fails explicitly on newer features or unknown fields the older daemon rejects, with no mutation on refusal. |
| `previous-worker-current-daemon` | Older worker registers (including legacy registration shape) with explicit skew/legacy warnings, is placed and executes work with exact output, and supports active-job cancel/retry where applicable. |
| `current-worker-previous-daemon` | Current worker registers on the older daemon with explicit skew warning, is placed and executes work, and the older daemon refuses unsupported protocol/major declarations before registry mutation. |
| `mixed-fleet-rolling-upgrade` | One current daemon with old and current workers: mixed registration, wait-drain and cancel/retry active jobs, old-worker deregistration and replacement convergence, and final job accounting with no loss or duplication. |
| `previous-state-backup-current-daemon` | Older daemon/CLI creates state and a backup; current daemon starts on the state through its migration path, preserves repository/file/job state, executes new work, verifies and restore-drills the older backup, and executes on restored state. |
| `current-state-backup-previous-binary` | Rollback coverage under the older binary: pre-upgrade backup restore and execution, current backup verification/restore where the older verifier supports the inventory, current-state read compatibility only when no migration boundary advanced, and fail-closed refusal of newer registry state with state bytes unchanged. |

### 3.2 Pair-dependent expectations

Scenario implementations must express expectations as capability, protocol,
or version predicates rather than hardcoding the fixed pair. The following
assumptions in the current harness vary across moving partners and must be
guarded or parameterized:

| Pair-dependent behavior | Expectation rule |
| --- | --- |
| CLI override flags on the older CLI | Pass when the older CLI supports the flags; otherwise the local unknown-flag rejection is the declared `unsupported`/`fail` expectation. Do not assume the flags are absent from every previous release. |
| Legacy promotion plan response | Treat additive promotion fields as present or absent by capability/version predicate; the older daemon's legacy response decodes on current CLI either way. |
| Capabilities endpoint on the older daemon | If the older daemon does not serve `/api/v1/capabilities`, the current CLI's absent-endpoint fallback is executed or declared per capability; do not assume the endpoint exists in every supported release. |
| Version-skew warning text | Match the parsed versions and warning semantics from the resolved tags, not a fixed `0.3.30`/`0.3.31` pattern. |
| Worker capability advertisement | Assert fields the older worker actually advertises (or legacy omission); never fabricate protocol/version fields. |
| State migration between the pair | Compare registered metadata family versions and assert no-op preservation only when the pair shares versions; otherwise assert the expected migration path, preserved records, and startup result. |
| Newer-registry refusal | Derive the synthetic newer version from the older binary's supported family version plus one, not a fixed literal. |
| Harness isolation flags | Exclude releases that predate the harness flags from moving selection; their state/backup/wire behavior stays in the contract-fixture lane. |
| Docker-backed active-job cases | Run them in required qualification; if Docker or the configured image is unavailable, the precondition fails the required run rather than degrading to `unsupported`. Case-level `unsupported` is reserved for declared pair/feature limitations. |

## 4. Qualification expectations

### 4.1 Per-run pass criteria

A moving-scenario run qualifies only when all of the following hold:

1. The resolved scenario, tags, support window, platform, active-job image,
   and selection mode are recorded in the result document.
2. Each release fixture is present and valid, and each downloaded asset digest
   equals both the published `.sha256` value and the pinned fixture digest.
3. Daemons and workers start in the documented isolated environment (private
   work directory, loopback ports, no mDNS, process runner, retention
   disabled, stripped `SANDMAN_*` environment) and report the expected
   version.
4. Every required case for the scenario is present and `matched: true`, the
   run status is `pass`, and `summary.mismatches` is `0`.
5. Expected `fail` cases record the specific contract refusal or error, with
   no state mutation where the scenario requires none. `unsupported` appears
   only for declared pair/feature limitations, never as a substitute for a
   required execution path.
6. Active-job cases execute with Docker available (`activeJobsAvailable:
   true`) in required release qualification.
7. The result JSON and retained work directory/logs are published on success
   and failure, with captured output bounded and secrets excluded.

Timing values in `metrics` are single-run observations, not thresholds or
pass/fail gates.

### 4.2 Scenario pass conditions

- **`previous-release-to-current`** — All seven case groups with `N-1` in the
  older role pass: older CLI and current CLI contract groups; previous worker
  and current worker groups; mixed-fleet rolling upgrade with exact output,
  drain/retry behavior, replacement convergence, and job accounting with no
  loss or duplication; previous state migration/startup and execution;
  previous backup verify/restore/execute; and rollback refusal of newer
  registry state without rewriting state.
- **`oldest-supported-to-current`** — The same seven groups pass with `N-2`
  in the older role. Differences caused by older capabilities are explicit,
  declared expectations; an undeclared mismatch or missing group fails the
  scenario.
- **`current-daemon-previous-worker`** — Previous worker registers with its
  version/protocol/capabilities and an explicit skew warning, legacy
  registration shape is accepted with `legacyProtocol` and warning, placement
  and execution produce exact output, and active-job cancel/retry succeeds
  with exactly the expected two unique jobs.
- **`previous-daemon-current-worker`** — Current worker registers on the
  previous daemon with an explicit skew warning, placement and execution
  produce exact output, and the previous daemon refuses incompatible
  protocol/major declarations with HTTP 426 before registry mutation.
- **`historical-backup-to-current`** — Current CLI verifies and restore-drills
  backups from `N-1` and `N-2`; extraction into a stopped state directory,
  current startup migration, state preservation, and new job execution
  succeed. Historical fixture backups (`v0.3.9` unversioned tar.gz;
  `v0.3.18`/`v0.3.21` older-inventory `sandman-backup` v1) pin explicit
  verify failures (`missing manifest.json` or missing state root) or
  `unsupported` legacy verifier outcomes, and extraction/current-startup
  success. Secrets remain excluded from backup restore and are recreated by
  the operator.
- **`fixed-historical-regression-pair`** — The pinned `v0.3.30`/`v0.3.31`
  expectations all match with zero mismatches, and its observation fixture is
  updated only with an explicit baseline refresh. It is a regression
  baseline, not evidence for a different current release.

### 4.3 Gates, blocking, and lanes

| Lane | Runs | Required behavior |
| --- | --- | --- |
| Pull request and push (`correctness` job) | `make test-compatibility` and `make test-compatibility-binary` | Required, deterministic, network-free, and bounded. The job ID `correctness` remains stable; the real network/Docker matrix is never a pull-request check or branch-protection requirement. |
| Nightly scheduled qualification | Deterministic gates plus released-binary moving scenarios for the latest published release window | Failures are visible and block the next release qualification until resolved. Uses the same result/reporting contract as release qualification. |
| Release qualification and publishing | Deterministic gates plus required moving released-binary scenarios for the tag being published, on `linux-amd64` with Docker active-job cases executed | Every required moving scenario (sections 3 and 4.2) must pass before the release is published. Any mismatch, missing required scenario, failed asset verification, unavailable Docker precondition, or non-zero exit blocks publishing. No retries and no `continue-on-error`. |
| Fixed historical regression baseline | Deterministic offline self-test on every gate; real released-binary run on schedule or explicit dispatch | Permanent regression coverage. A real-pair failure is a compatibility or harness regression and blocks release qualification until fixed or explicitly waived by maintainers with a recorded reason; the pair is never silently re-baselined. |
| Manual / opt-in local runs | `make test-compatibility-releases` or explicit tag overrides | Allowed for diagnosis and reproduction; labeled manual unless they satisfy a required scenario's tags, platform, active-job image, and pass criteria. |

Runtime stays bounded: moving-scenario selection must not erode the recorded
10-minute PR self-test step, 15-minute nightly self-test step, or the
release-qualification and compatibility-workflow timeouts. Harness changes
that add scenarios provide measured runtime evidence and keep the
deterministic self-test network-free; the real released-binary lane remains
opt-in outside release/nightly qualification.

## 5. Result and reporting contract

### 5.1 Current result schema (version 1)

The existing released-binary result document is format
`sandman-binary-compatibility-results`, version `1`. It contains `status`,
`generatedAt`, `documentation`, `platform`, `previous`, `current`,
`releaseBaseUrl`, `releaseFixturesDir`, `workDir`, `workDirRetained`,
`activeJobImage`, `activeJobsAvailable` (and its reason when false),
`lifecycle` (assets, daemons, workers, isolation), `cases`, and `summary`.
Each case records `id`, `caseGroup`, `bead` (temporary historical field),
`dimension`, `from`, `to`, `expectedOutcome`, `outcome`, `matched`, optional
`metrics`, `detail`, and ordered `steps`. `caseGroup` is one of the seven
vocabulary names in section 3.1; historical documents with only `bead` are
readable through the deterministic bead -> caseGroup mapping, and a document
whose `caseGroup` and `bead` disagree fails validation.

This policy does not remove the temporary `bead` field or change the
version `1` envelope; the additive `caseGroup` field and historical reader
are implemented in the emitter, validator, tests, fixture, and docs. Until
the atomic version `2` migration lands, those consumers continue to produce
version `1` with both `caseGroup` and the temporary `bead` field, which
remains a recorded exception in
[naming-and-archive-policy.md](../naming-and-archive-policy.md); the active
documentation already labels case groups by behavior and has no terminology
allowlist entry.

### 5.2 Target result schema direction (version 2)

Removing `bead` is a breaking schema change, not an additive alias. The
target schema is format `sandman-binary-compatibility-results`, **version
`2`**, migrated atomically across the emitter, offline self-test
assertions, observation fixture, active docs, allowlist, and policy exception
row:

- Per-case fields: `id`, `caseGroup` (replaces `bead`), `dimension`, `from`,
  `to`, `expectedOutcome`, `outcome`, `matched`, optional `metrics`,
  `detail`, and `steps`. `caseGroup` is one of the seven vocabulary names in
  section 3.1; `dimension` remains the finer behavior axis.
- Top-level fields: existing v1 fields are retained where still meaningful
  (`format`, `version`, `status`, `generatedAt`, `platform`, `previous`,
  `current`, `releaseBaseUrl`, `releaseFixturesDir`, `workDir`,
  `workDirRetained`, `activeJobImage`, `activeJobsAvailable` and reason,
  `lifecycle`, `cases`, `summary`), plus:
  - `scenario` — one of the six scenario names in section 3;
  - `supportWindow` — `{current, previous, oldestSupported}` resolved tags for
    moving scenarios;
  - `selection` — how tags were resolved (`moving`, `explicit-manual`, or
    `fixed-baseline`) and any explicit overrides;
  - `baseline` — `fixed-baseline-v0.3.30-v0.3.31` for the fixed historical
    scenario, which carries no moving-window claim.
- `documentation` points to the current documentation paths
  (`docs/contributing/compatibility-binary-matrix.md` and
  `docs/contributing/compatibility-support-policy.md`).
- Version `1` documents are rejected as moving-qualification evidence once
  this migration is complete; the harness does not emit both `bead` and
  `caseGroup` indefinitely and does not accept tracker identifiers in new
  fields. During the additive transition, version `1` documents emit
  `caseGroup` alongside `bead`, and the reader accepts historical bead-only
  documents via the deterministic mapping.
- The observation document format `sandman-binary-matrix-observation` moves
  to version `2` in the same change: `outcomes[].caseGroup` replaces
  `outcomes[].bead`, and provenance records scenario, support window, and
  resolved tags. Timings remain observations.

### 5.3 Published verified combinations and reporting

A qualification publishes two outputs:

1. **Per-scenario result documents** (`compat-matrix-results.json` per run)
   with the schema above, plus the retained work directory (daemon/worker
   logs, per-case steps, state directories, backups) on success and failure.
   Work is isolated under the work directory; live state is never touched.
2. **Verified-combinations report** for the release, format
   `sandman-verified-combinations`, version `1`: `generatedAt`, release tag,
   resolved support window, policy reference, and a `scenarios[]` entry for
   each required scenario with resolved tags, platform, active-job image,
   `activeJobsAvailable`, status, summary counts, and the result artifact or
   run reference. A `baseline` entry records the fixed historical pair when
   it ran. Missing required scenarios are listed explicitly with status
   `missing` and make the report status `fail`; they are never omitted.

`scripts/release-notes.sh` renders the user-facing `Verified configurations`
release-notes section from the verified-combinations report using
`scripts/compat-verified-combinations.sh summary`: which current, previous,
oldest-supported, mixed-worker, and backup restore combinations were verified,
on which platform, and where the full report/result artifacts can be
inspected. Report warnings or failures are stated plainly in
`Known limitations` (and `Verified configurations` shows the report status);
internal process labels and tracker identifiers do not appear. CI also writes
a compact human summary to the workflow step summary and uploads the result
JSON and retained work directory with bounded artifact retention on every
outcome. `make test-release-notes` (`scripts/release-notes-test.sh`) covers the
user-facing rendering of the report summary and report-derived known
limitations offline against fixture data.

### 5.4 Naming direction

- Replace `bead` with `caseGroup`; replace tracker-labeled case headings and
  allowed sets in active documentation, scripts, and tests with the seven
  behavior names in section 3.1.
- Name scenarios with the six behavior names in section 3 and name the
  baseline `fixed-baseline-v0.3.30-v0.3.31`.
- Do not rename release tags, release asset names, API/JSON wire fields, CLI
  flags, environment variables, persisted state paths, or schema identifiers
  for terminology cleanup; those are compatibility surfaces with their own
  versioning rules.
- When the atomic version `2` removal of `bead` lands, remove the
  compatibility `bead` exception row in the same change; the compatibility
  documentation no longer has a temporary `bead-id` allowlist entry.

## 6. Compatibility guarantees and non-goals

### 6.1 Guarantees within the supported window

For combinations required by the five moving scenarios and the fixed
historical regression pair:

- **Forward upgrade.** State and backups created by `N-1` and `N-2` load in
  current `N` through the registered migration path or are explicitly
  refused if newer than the reader supports; repository, file, job, and
  metadata state is preserved; current executes new work on the upgraded or
  restored state.
- **Mixed fleets.** Older and current CLIs, daemons, and workers interoperate
  over the additive wire contract for documented operations. Version/protocol
  skew negotiates with an explicit warning; unsupported protocol or major
  skew is refused with HTTP 426 before registry mutation; legacy registrations
  are accepted as protocol 0 with a compatibility warning. Features absent
  from an older peer fail explicitly (404, typed client error, rejected
  unknown field, or `unsupported` declared for the pair), never silently.
- **Rolling replacement.** A current daemon can drain an older worker with
  wait or cancel policy, replace it with a current worker, converge the
  fleet, and account for jobs with no loss or duplication.
- **Backup and rollback.** Current verifies and restores backups from
  supported releases (except historical pre-framework backups whose verify
  contract is explicitly limited as documented). Restoring a verified
  pre-upgrade backup and starting the previous binary is the supported
  rollback path. Current backups preserve the metadata registry; an older
  migration-framework binary refuses newer registry family state with
  `migrations.ErrNewerVersion` and does not rewrite state.
- **Historical baseline.** The fixed `v0.3.30` to `v0.3.31` pair remains a
  permanent regression contract with pinned expectations.

### 6.2 Non-goals

- No compatibility guarantee for releases outside the three-release window,
  including pre-framework releases (`v0.3.9`–`v0.3.21`) as live mixed-fleet
  or in-place downgrade targets; their fixtures exist for historical and
  contract coverage only.
- No in-place downgrade across a real state migration boundary, no registry
  editing to force a downgrade, no best-effort decode of newer records, and
  no silent fallback when an older peer lacks a feature or endpoint.
- No guarantee that a feature introduced after an older release is available
  in that older release; new CLI/worker combinations with an older daemon
  either negotiate supported features or fail explicitly.
- No support contract for cross-major versions or unsupported protocol
  versions; those are refused.
- No performance or timing guarantee from compatibility metrics; duration
  values are observations, not thresholds.
- No required qualification on platforms other than `linux-amd64`, no
  Kubernetes rollout orchestration or multi-physical-host requirement in the
  released-binary harness (separate rollout and drill evidence covers those
  procedures), and no compatibility guarantee for unversioned development
  builds.
- No restoration guarantee for backup-excluded roots such as secrets or
  operator-managed fleet configuration; operators recreate them after
  restore by design.

## 7. Related documents

- [Upgrade compatibility and verified configurations](../operations/upgrade-compatibility.md) — operator view of the support window, mixed-version behavior, upgrade recovery, and report interpretation
- [Cross-release compatibility matrix](../reference/compatibility.md)
- [Released-binary compatibility matrix](compatibility-binary-matrix.md)
- [Release qualification gates](release-qualification.md)
- [Qualification evidence](qualification-evidence.md)
- [ADR 0019: Persisted schema compatibility and mixed-version interoperability](../adr/0019-schema-compatibility-and-mixed-version-interoperation.md)
- [Metadata schema registry and migrations](../operations/migrations.md)
- [Upgrade and interrupted-migration recovery](../operations/upgrade-recovery.md)
- [Rolling worker upgrades](../operations/rolling-upgrades.md)
- [Worker draining](../operations/worker-draining.md)
- [Backup, restore, and verification](../operations/backup.md)
- [Worker and daemon capabilities](../reference/capabilities.md)
- [Naming and engineering-archive policy](../naming-and-archive-policy.md)
- [Product positioning](../concepts/product-positioning.md)
- [Security policy](../../SECURITY.md)
