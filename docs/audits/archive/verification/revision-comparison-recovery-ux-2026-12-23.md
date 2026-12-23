# Unified revision comparison and failure-recovery UX acceptance

> [!NOTE]
> Archived engineering record (frozen history). This is a dated verification
> record for the unified revision-comparison and failed-job recovery UX
> acceptance. It is historical evidence, not current product or operator
> documentation. Current workflow documentation remains in
> [`revision-comparison-and-promotion.md`](../../../guides/revision-comparison-and-promotion.md),
> [`failure-recovery.md`](../../../guides/failure-recovery.md),
> [`dataset-exploration.md`](../../../guides/dataset-exploration.md), and
> [`failed-job-recovery-summary.md`](../../../architecture/failed-job-recovery-summary.md).

## Provenance and environment

| Field | Value |
| --- | --- |
| Verification date | 2026-12-23 (UTC) |
| Worktree / revision | `/tmp/sandman-fifth-g1911`, detached at `bbde840` |
| Changed code | `web/views/Job.js`, `web/recovery.js`, `revision_recovery_acceptance_test.go`, `web/test/recovery.test.mjs`, and current comparison/recovery reference and guide documents |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; Node.js; Bash; Go `CGO_ENABLED=0` |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; bounded local daemon with `--runner process`; no Docker, Kubernetes, network, release, or full conformance run |

## Surfaces and properties verified

- **Live local-process flow (bounded `--runner process`).** A repository and
  pipeline were driven through the real daemon and compiled CLI: base commit,
  successful pipeline output, `GET /api/v1/datasets/compare`, `sandman compare
  --json`/human, `sandman explain revision --json`, then a real failed pipeline
  job and its recovery summary through API, CLI human/JSON, and the dashboard
  view models.
- **Revision comparison cross-surface consistency.** The API document, Go
  client, CLI JSON, CLI human output, and dashboard `comparisonModel` agreed on
  resolved base/head, bounds, answer statuses, promotion verdict, destination
  projection, and evidence targets. The API response was byte-identical across
  repeated reads; every non-POST evidence target returned HTTP 200. The
  checked-in dashboard fixture remains lossless against the client wire shape.
- **Failed-job recovery cross-surface consistency.** A real process-backend
  job with one successful datum and one failed datum produced identical
  `recovery` objects on `GET /api/v1/jobs/{id}` and `GET /api/v1/explain/job/{id}`,
  matching CLI `job inspect`/`explain job` `--json` and human output: failure
  category/reason/source, conserved counts, output state/lifecycle/publication,
  blocked promotion reasons/warnings, preserved work, and ordered suggested
  actions with the fixed replay `safetyNote`. Read-only suggested action
  commands (`explain job`, `logs`, `datum list`, `explain commit`) were executed
  against the live daemon and succeeded; the mutating `--failed-only` replay
  was deliberately not executed.
- **Dashboard job view.** Failed/killed jobs now render the same read-only
  recovery block on the job page from `GET /api/v1/jobs/{id}` through a
  fail-closed `recoveryModel`; suggested actions are displayed as copyable
  commands and never executed by the page.
- **Documentation accuracy.** Stale legacy-only Compare descriptions, missing
  comparison CLI/JSON reference rows, the non-existent `changed-files` CLI
  token, partial-output publication wording for pipelines without a quality
  block, and the skipped/carried-only fail-closed state were corrected or
  documented. Lifecycle/documentation policy and link/anchor checks pass.

## Findings and fixes

1. **Dashboard job page omitted the recovery summary.** The API returned
   `recovery`, but the browser job view ignored it. Added `web/recovery.js`
   (deterministic, fail-closed normalization of `schemaVersion: 1` failure/killed
   summaries), rendered it in `web/views/Job.js`, and added
   `web/test/recovery.test.mjs`. Updated the recovery guide, architecture
   contract, observing guide, and JSON-contracts note to state that the job
   view renders the same read-only block and copyable actions.
2. **Dataset exploration and page API docs still described Compare as
   legacy-only.** Updated `docs/guides/dataset-exploration.md` and
   `docs/reference/dataset-page-api.md` to describe the unified
   `/datasets/compare` review plus the parallel legacy changed-files/diff table
   and old-daemon fallback, and added the compare bounds/error row and
   `destination` hash query state.
3. **CLI and JSON reference docs omitted unified comparison.** Added
   `sandman compare`, `sandman explain revision`, and the
   `client.RevisionComparison` JSON-contract row in
   `docs/reference/cli-reference.md` and `docs/reference/json-contracts.md`.
4. **Comparison guide listed a non-existent `changed-files` CLI verb.** Changed
   the drill-down row to `GET /api/v1/datasets/changed-files` and named the
   actual CLI commands.
5. **Recovery guide wording for partial output.** Documented that a pipeline
   without a quality block publishes historical partial output, and that a
   failed job whose only non-failed datums were skipped/carried remains
   fail-closed (`unknown`) rather than `partial`/`complete`, matching observed
   output and the normative precedence rules.
6. **Added deterministic local-process acceptance tests.** New
   `revision_recovery_acceptance_test.go` covers a real process-backend
   successful comparison across API/client/CLI and evidence targets, and a
   real failed job across API/CLI/actions; `web/test/recovery.test.mjs` covers
   dashboard recovery normalization and Job-view wiring.

## Observed command results

All commands were run in the worktree above on the candidate revision.

| Check | Command | Observed result |
| --- | --- | --- |
| Formatting | `gofmt -l revision_recovery_acceptance_test.go` | **PASS**: no output |
| Targeted root comparison/recovery/acceptance | `CGO_ENABLED=0 go test -count=1 . -run 'TestRevisionCompare|TestRevisionComparison|TestRecovery|TestFailureRecoveryLocalProcess|TestRevisionComparisonLocalProcess'` | **PASS**: `ok sandman 0.548s` |
| Targeted client and CLI | `CGO_ENABLED=0 go test -count=1 ./client ./internal/cli -run 'TestRevisionCompare|TestRevisionComparison|TestExplainRevision|TestRecovery|TestJobInspect.*Recovery|TestRecoverySummary'` | **PASS**: `ok sandman/client 0.010s`, `ok sandman/internal/cli 5.148s` |
| Web tests | `node --test web/test/*.test.mjs` | **PASS**: 21 tests, 0 failures (includes new recovery model and Job-view tests) |
| Broad Go suite excluding conformance | `CGO_ENABLED=0 go test -count=1 -timeout 15m . ./client/ ./internal/...` | **PASS**: 37 packages `ok` |
| Lifecycle/state docs policy | `make check-lifecycle-docs-policy` | **PASS**: `lifecycle-docs-policy: OK` (200 Markdown files, 5,677 links, 809 anchors) |
| Public secret scan | `scripts/secret-scan.sh --tree` | **PASS**: `secret-scan: clean` |
| Live binary spot check | compiled daemon `--runner process`; CLI/API/dashboard checks | **PASS**: compare API and dashboard model agreed on eight fixed keys/statuses and head commit; failed run exited `1`; job API, CLI, and dashboard recovery model agreed on category/counts/output/promotion/reasons/actions; `/ui/views/Job.js`, `/ui/recovery.js`, and `/ui/views/Dataset.js` served embedded assets |

## Result and residual limits

The unified revision comparison and failed-job recovery acceptance paths agree
across API, Go client, CLI human/JSON, and the dashboard models; documented
examples and reference surfaces now match the observed behavior; and all
bounded checks above pass.

Limitations and residual boundaries:

- This is bounded local-process verification, not a full `./conformance` run
  (intentionally excluded) or container/cluster execution.
- The mutating `retry_failed` replay action is verified as a pinned command and
  safety note only; it was not executed during acceptance because it creates a
  new job and replay branch. The read-only suggested actions were executed.
- The dashboard job view renders recovery data and copyable actions but does
  not execute actions; browser automation was not used beyond served-asset and
  view-model checks.
- The live spot check intentionally exercised a pipeline without a quality
  block; that produced a published partial output for a fresh good/bad datum
  pair and a fail-closed `output.state: "unknown"` when the only good datum
  was skipped/carried and another failed. Both observed behaviors are now
  documented.
