# Evidence and qualification levels (L1-L6)

This document defines Sandman's evidence ladder and qualification levels for
major features. The machine-readable feature matrix is
[`qualification-registry.json`](../qualification-registry.json); this page
defines the level semantics, the rules for assigning a level, and the process
for keeping the registry honest.

The ladder is deliberately evidence-based. A feature's recorded level is the
highest level whose required evidence exists and is verifiable in the
repository. It is not a roadmap, a marketing claim, or a guess. Missing
runs, manual-only procedures, and deferred environment coverage are recorded
as explicit gaps rather than promoted to a level.

Related documents:

- [`release-qualification.md`](release-qualification.md): bounded release
  gates and CI/release-check wiring.
- [`benchmarks.md`](benchmarks.md), [`benchmark-history.md`](benchmark-history.md):
  measured benchmark evidence, budgets, and provenance rules.
- [`operator-experience-metrics.md`](operator-experience-metrics.md):
  operator workflow metric definitions and the deterministic baseline
  procedure (`scripts/operator-experience-baseline.sh`).
- [archived verification record](../audits/archive/third/verification-evidence.md) and
  [`correctness-invariants.md`](../architecture/correctness-invariants.md): existing verification
  evidence and invariant contracts cited by the registry.
- [`qualification-evidence.md`](qualification-evidence.md): collected real
  daemon/CLI, isolated operator, multi-process fleet, and mixed-version
  compatibility evidence with commands, observed results, and limitations.
- [capability support matrix](../reference/capability-support-matrix.md):
  per-capability maturity, supported environments, restrictions, recovery,
  compatibility, evidence, and trusted-network assumptions; qualification
  levels are orthogonal to capability maturity.

## Level definitions

Levels are cumulative: a feature at `Ln` must satisfy the entry, evidence,
and completion criteria for every level `L1` through `Ln`. The registry lists
evidence per level rather than only a single summary sentence, and the
validator rejects a feature whose `observedLevel` is unsupported by its
recorded evidence.

| Level | Name | Entry criteria | Required evidence | Completion criteria |
|---|---|---|---|---|
| **L1** | Documented contract | The feature is a user-visible or operator-visible capability that needs a stable contract. | Authoritative documentation (`docs/*.md`, an ADR, or a checked-in JSON schema) describing behavior, limits, failure modes, and links to related contracts. | The contract document exists, is linked from the relevant index or README, and its relative links/policy checks pass. |
| **L2** | Deterministic component verified | L1 is met, and the component can be tested in-process or with a bounded unit harness. | Named deterministic unit or in-process tests with source paths, a bounded `-count=1` command, and wiring into a Make target or CI step. CLI/JSON contract tests may count when they exercise the component boundary without external infrastructure. | The cited tests pass deterministically with no network, Docker, or cluster requirement (or an explicitly documented skip condition). Test names are recorded in the registry. |
| **L3** | Integrated boundary verified | L2 is met, and the feature crosses a real daemon, CLI, store, HTTP, or worker boundary. | Black-box conformance, CLI end-to-end, API/JSON contract, or workflow tests that drive the real client/CLI/daemon surfaces. Evidence includes test names, paths, bounded commands, and CI/target wiring. | The integrated tests pass in a documented bounded gate or CI job; error envelopes and exit codes are asserted where the surface is machine-readable. |
| **L4** | Deep or boundary verified | L3 is met, and the feature has a meaningful non-happy-path risk (crash, restart, concurrency, corruption, scale, or semantic consistency). | At least one of: (a) semantic/deep consistency verification; (b) crash, fault-injection, corruption, boundary, or concurrency recovery tests with deterministic assertions; (c) a recorded scaled benchmark baseline with provenance, environment, and caveats (`docs/contributing/benchmarks.md`, `docs/contributing/benchmark-baselines.md`, or benchmark history). | The deep/boundary evidence is reproducible and deterministic, or the benchmark baseline is recorded with its command/environment/caveats. Unrun scale targets or environment limits are stated as gaps, not silently omitted. |
| **L5** | Clean-environment operator qualified | L4 is met, and the feature has a documented operator workflow that can run in a clean isolated environment. | A recorded operator-experience baseline (from `scripts/operator-experience-baseline.sh` or a documented equivalent) with time, command count, and verified outcome for the feature's workflow, plus runbook/restore/upgrade/rollback coverage and explicit manual/stopwatch limitations. | The isolated clean-environment procedure passes end to end and its measurement artifact or record is checked in under the repository's provenance conventions. Manual-only steps are listed with their stopwatch procedure rather than claimed as automated. |
| **L6** | Release-gate qualified | L5 is met, and the feature's risk is represented in the release process. | Automated evidence wired into a release-qualification gate (for example `make release-qualify`, CI, or `scripts/release-check.sh`) plus a recorded release review/checklist result for the feature. | A release qualification run records a passing gate result and no unrun critical blockers for the feature. Regressions fail the gate without manual interpretation. |

### What does not count

- A design document alone is L1, never L2 or higher.
- A unit test with no integrated boundary is L2, never L3.
- A passing happy-path test with no fault, boundary, or scale evidence is L3,
  never L4. A single unretried happy-path conformance test is not "deep".
- A smoke benchmark is not a substitute for an unrun full-scale target; cite
  the actual size and mark the full target as unrun when applicable.
- A manual stopwatch walkthrough is not an automated baseline. Record the
  limitation and the procedure instead.
- CI wiring alone does not upgrade a feature past a missing prerequisite
  level; the ladder is cumulative.

## Registry schema

[`qualification-registry.json`](../qualification-registry.json) is the source of
truth for the current matrix. Top-level fields:

| Field | Meaning |
|---|---|
| `schemaVersion` | Registry schema version; currently `1`. |
| `kind` | Always `sandman-qualification-registry`. |
| `levels` | Ordered `L1`-`L6` definitions, each with `id`, `name`, `summary`, and `requiredEvidence[]`. |
| `features` | Array of feature entries. |

Each feature entry contains:

| Field | Meaning |
|---|---|
| `id` | Stable lowercase identifier used by tooling and release reports. |
| `name` | Human-readable feature name. |
| `area` | Broad ownership area (`data-plane`, `execution`, `operations`, etc.). |
| `observedLevel` | Highest fully satisfied level (`L1`-`L6`). |
| `summary` | Short description of the qualified scope. |
| `evidence` | Object keyed by level (`L1` through `observedLevel`), each a non-empty list of evidence records. Each record has `kind` and `path` (plus `name`/`command`/`note`/`caveat`/`doc` as applicable). Kinds currently used: `doc`, `schema`, `adr`, `test`, `benchmark`, `script`, `gate`, `ci`, `baseline`. |
| `gaps` | Explicit list of missing evidence, unrun scenarios, or manual-only limitations for the next levels. |

The validator (`scripts/check-qualification-registry.sh`) enforces the shape,
requires evidence for every level from `L1` through `observedLevel`, rejects
evidence above `observedLevel`, verifies that every cited repository path
exists, and verifies that named test/benchmark identifiers occur in the cited
file.

## Current observed matrix

Observed levels as of this registry revision (updated with the 2026-12-21
bounded sustained/upgrade/rollback/DR evidence pass):

- **23 features** registered.
- **L5: 5** features (`dataset-promotion`, `local-project-workflows`,
  `backup-restore`, `recovery-transactions`, `observability-diagnostics`)
  whose documented operator workflows are measured in the checked-in
  three-sample clean-environment artifact
  [`testdata/qualification/clean-env-2026-12-21-cd3f1a2.json`](../../testdata/qualification/clean-env-2026-12-21-cd3f1a2.json)
  (E18) with runbook/rollback/restore coverage and explicit manual/stopwatch
  limitations in [`operator-experience-metrics.md`](operator-experience-metrics.md).
- **L4: 14** features with documented contracts, deterministic tests,
  integrated boundaries, and deep/fault/scale evidence.
- **L3: 3** features (`auth-security-secrets`, `dataset-analysis`, `dataset-contracts`).
- **L2: 1** feature (`python-sdk`; real-daemon integration tests are opt-in
  and not wired into the default SDK gate).
- **L6: 0** features. No feature-level release review/checklist signoff record
  is committed yet, so release-gate qualification remains unearned. Bounded
  upgrade/rollback, migration-recovery, DR, and sustained-workload evidence for
  the remaining L5 gaps is recorded in
  [`qualification-evidence.md`](qualification-evidence.md) (E15-E19); the gaps
  arrays name each feature's remaining missing/manual/unrun evidence.

| Feature id | Observed | Key remaining gap(s) |
|---|---|---|
| `content-store` | L4 | L5 clean-environment operator baseline not recorded; L6 release signoff not recorded. |
| `pipeline-execution-datums` | L4 | L5 container/real-worker operator baseline; L6 signoff. |
| `quality-gates-outcomes` | L4 | L5 quality/quarantine operator baseline; L6 signoff. |
| `replay-reproduce` | L4 | L5 replay/reproduce operator baseline; L6 signoff. |
| `backfill` | L4 | 100k full lifecycle is extrapolated; L5 backfill operator baseline; L6 signoff. |
| `dataset-promotion` | L5 | Multi-sample clean-env promotion baseline E18 recorded; rollback/downstream extended workflows manual/stopwatch; L6 signoff. |
| `local-project-workflows` | L5 | Multi-sample clean-env first-run baseline E18 recorded; full Docker quickstart/remote worker manual/stopwatch; L6 signoff. |
| `backup-restore` | L5 | Multi-sample clean-env restore baseline E18 + bounded backup/verify/deep-drill/offline-restore/restart DR drill E19; live restore/off-host copy manual; L6 signoff. |
| `retention-gc-storage` | L4 | Full 1M `RetentionSweep` unrun; L5 retention/GC baseline; L6 signoff. |
| `recovery-transactions` | L5 | Multi-sample clean-env stale-head recovery E18 + restart/migration/DR evidence E15/E17/E19; full live crash/restart manual; L6 signoff. |
| `compatibility-migrations` | L4 | Recorded v0.3.30/v0.3.31 observed run not current; stub rollout/rollback E16 + migration recovery tests E17 + DR E19 pass but no clean-env upgrade/rollback baseline; L6 signoff. |
| `observability-diagnostics` | L5 | Multi-sample clean-env queue/failed-datum baseline E18 recorded; dashboard/web UI manual/stopwatch; L6 signoff. |
| `worker-fleet-placement-draining` | L4 | `worker-1` live node qualification deferred; stub rollout/rollback E16 passes but no live/clean-env fleet baseline; L6 signoff. |
| `watch-git-sources` | L4 | L5 ingestion operator baseline; L6 signoff. |
| `streaming-transfer-service-spout` | L4 | Full 50 GiB / 8 GiB cgroup streaming qualification unrun; L5 baseline; L6 signoff. |
| `python-sdk` | L2 | L3 real-daemon integration pass recorded (E8) but suite remains opt-in/not in default CI gate; L4-L6 gaps. |
| `auth-security-secrets` | L3 | L4 independent audit/fuzz/adversarial qualification; L5-L6 gaps. |
| `quotas-notifications` | L4 | L5 real-endpoint quota/notification operator baseline; L6 signoff. |
| `mcp-context-packs` | L4 | L5 clean-environment operator baseline; L6 signoff. |
| `dataset-analysis` | L3 | L4 fault/scale/deep qualification; L5-L6 gaps. |
| `dataset-contracts` | L3 | L4 fault/scale/deep or benchmark qualification; L5 clean-environment operator baseline; L6 release signoff. |
| `source-connectors-postgres` | L4 | L5 clean-environment operator baseline; L6 release signoff. |
| `source-connectors-s3` | L4 | L5 clean-environment operator baseline; L6 release signoff. |

## Validation and wiring

Run the static registry validator:

```sh
scripts/check-qualification-registry.sh
# Optional alternate path:
scripts/check-qualification-registry.sh --registry docs/qualification-registry.json
```

The validator is offline, static, and bounded. `make check-qualification-registry`
and `make check-qualification-matrix` are wired into `make release-qualify`,
`scripts/release-check.sh`, the CI `correctness` job, and release hygiene.
Keep `scripts/operator-experience-baseline.sh` as an opt-in qualification
measurement command, not a per-PR timing gate; capture and record its JSON
output with sanitized provenance (for example under `testdata/qualification/`)
before claiming L5. When a release review records L6 signoff, include the
registry revision, gate result, and any unrun gap acknowledgements in the
release checklist.

## Updating the registry

1. Run the feature's documented tests/benchmarks or baseline procedure; do
   not copy evidence from a different feature or infer a pass.
2. Add the exact evidence records (`kind`, `path`, `name`, `command`, and
   caveats) under the new level.
3. Raise `observedLevel` only when every lower level remains satisfied and
   the new level's completion criterion is met.
4. Update `gaps` to remove covered items and name any remaining unrun or
   manual items honestly.
5. Run `scripts/check-qualification-registry.sh` and update the summary table
   in this document if feature levels changed.
6. If a feature regresses or evidence becomes stale/unwired, lower the level
   or move the evidence to `gaps` in the same change; never leave a stale
   level claim in place.
