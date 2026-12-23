# Moving release compatibility coverage and user-facing release notes verification

> [!NOTE]
> Archived engineering record (frozen history). This is a dated verification
> record for moving released-binary compatibility qualification, published
> verified-combinations reports, and user-facing release-note generation.
> It is historical evidence, not current product or operator documentation.
> Current contracts remain in
> [`compatibility-support-policy.md`](../../../contributing/compatibility-support-policy.md),
> [`compatibility-binary-matrix.md`](../../../contributing/compatibility-binary-matrix.md),
> and [`release-qualification.md`](../../../contributing/release-qualification.md).

## Provenance and environment

| Field | Value |
| --- | --- |
| Verification date | 2026-12-23 (UTC) |
| Worktree / revision | `/tmp/sandman-fifth-g197`, detached at `bbde8401948fb17e1ddaf4494961598489fa43b5` |
| Working tree | Verification only; this record is the only added file; no script, test, workflow, or existing documentation changed |
| Host | Linux 7.3.0-1004-oem x86_64 |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; GNU Bash; Python 3; `curl`; GNU Make |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; no Docker, Kubernetes, release, or live-state operations |
| Network use | Read-only GitHub releases metadata and release-asset downloads (`api.github.com`, `github.com/.../releases/download/...`); no writes to GitHub |

## Surfaces and properties verified

- `.github/workflows/release.yml` runs three release compatibility jobs:
  `compatibility-prepare` builds the current `linux-amd64` asset, stages it
  with the two preceding published releases through
  `scripts/compat-release-stage.sh`, resolves the moving support window with
  `scripts/compat-matrix-select.sh`, and fails unless the selection is a
  moving selection whose `current` tag matches the release ref.
  `compatibility-qualification` runs the five required moving scenarios plus
  the fixed historical regression pair (`previous-release-to-current`,
  `oldest-supported-to-current`, `current-daemon-previous-worker`,
  `previous-daemon-current-worker`, `historical-backup-to-current`,
  `fixed-historical-regression-pair`) on `linux-amd64` with Docker
  active-job preflight and strict per-result checks. `compatibility-report`
  generates the verified-combinations report with `--require-baseline`,
  validates it strictly, and uploads it; the `release` job depends on the
  qualification and report jobs and publishes `verified-combinations.json`
  as a release asset. `.github/workflows/nightly.yml` runs the same six
  scenarios, and the opt-in `compatibility-releases.yml` workflow remains
  fixed-pair diagnosis/regression evidence.
- Read-only GitHub releases metadata fetched on 2026-12-23 listed
  `v0.3.70`, `v0.3.71`, `v0.3.72`, and `v0.3.73` as published, non-draft,
  non-prerelease releases, each with 9 assets: four `sandman-<os>-<arch>`
  binaries, their four `.sha256` files, and `verified-combinations.json`.
- For each of `v0.3.70`–`v0.3.73`, the pinned fixture's `linux-amd64`
  SHA-256 matched the published asset digest reported by GitHub metadata and
  the published `verified-combinations.json` asset validated with
  `validate --release-tag <tag> --require-baseline --strict`.
- Building `v0.3.73` from the tagged source using the release workflow flags
  (`GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -buildvcs=false
  -ldflags "-X main.Version=0.3.73"`) reproduced the pinned fixture digest
  `7cf8d9be7c957d05feb0d39d63d4435580a37235e6603723cd241e721c0575ed`.
- Live offline-style staging with that built asset and read-only downloads of
  `v0.3.72`/`v0.3.71` verified both predecessor download/checksum pairs
  against their fixtures and produced
  `staged-window.json` with current `v0.3.73`, previous `v0.3.72`, and
  oldest-supported `v0.3.71`. Selection against the staged `releases.json`
  resolved every moving scenario to the expected roles and the fixed
  baseline to `v0.3.30 -> v0.3.31`.
- User-facing release-note generation for `v0.3.73` from the current script
  produced the same Markdown body as the published GitHub release (only a
  trailing-newline difference). Generated and published bodies for
  `v0.3.70`–`v0.3.73` contain all seven stable sections in order
  (`New functionality`, `Correctness fixes`, `Operational changes`,
  `Compatibility/migrations`, `Known limitations`, `Verified configurations`,
  `Full change history`). Scans found no bead/tracker identifiers,
  audit-round ordinals, milestone codes, worktree/subagent paths, ticket or
  session narration, or internal process labels in those bodies.
- The release-note self-check and offline fixture suite validate
  deterministic classification/section rendering, explicit and trailer
  overrides, internal-terminology filtering/translation (including
  `sandman-4c0g` bead IDs and `/tmp/sandman-*` paths), product false-positive
  preservation, compare-link retention, fail-closed inputs, and
  verified-combinations/qualification rendering.

### Recent published release evidence

| Tag | Published (UTC) | Resolved support window | Required scenarios + baseline | Release body | Verified-combinations asset |
| --- | --- | --- | --- | --- | --- |
| `v0.3.70` | 2026-12-22T21:09:38Z | current `v0.3.70`, previous `v0.3.69`, oldest `v0.3.68` | 6/6 `pass` (5 moving + baseline) | 7 sections, no tracker/process terms | present; strict validation `OK` |
| `v0.3.71` | 2026-12-22T22:11:18Z | current `v0.3.71`, previous `v0.3.70`, oldest `v0.3.69` | 6/6 `pass` (5 moving + baseline) | 7 sections, no tracker/process terms | present; strict validation `OK` |
| `v0.3.72` | 2026-12-22T23:18:37Z | current `v0.3.72`, previous `v0.3.71`, oldest `v0.3.70` | 6/6 `pass` (5 moving + baseline) | 7 sections, no tracker/process terms | present; strict validation `OK` |
| `v0.3.73` | 2026-12-23T00:05:34Z | current `v0.3.73`, previous `v0.3.72`, oldest `v0.3.71` | 6/6 `pass` (5 moving + baseline) | 7 sections, no tracker/process terms | present; strict validation `OK` |

## Checks run

| Check | Command | Observed result |
| --- | --- | --- |
| Release-note self-check | `./scripts/release-notes.sh --self-check` | **PASS**: `release-notes: self-check OK` |
| Release-note fixture tests | `./scripts/release-notes-test.sh` | **PASS**: classification, overrides, filtering, and section rendering validated (2.59 s) |
| Qualification release-note tests | `./scripts/qualification-release-notes-test.sh` | **PASS**: `qualification-release-notes-test: OK` |
| Compatibility selection tests | `./scripts/compat-matrix-select-test.sh` | **PASS**: discovery, scenarios, fixed baseline, overrides, failures, harness integration (4.11 s) |
| Verified-combinations/report/staging/workflow tests | `./scripts/compat-verified-combinations-test.sh` | **PASS**: report generation/validation/summary, negative paths, release staging, workflow configuration (2.33 s) |
| Compatibility library seam test | `./scripts/compat-matrix-lib-test.sh` | **PASS**: `compat-matrix-lib-test: OK` |
| Compatibility library component test | `./scripts/compat-matrix-lib-components-test.sh` | **PASS**: `compat-matrix-lib-components-test: OK` |
| Offline compatibility harness self-test | `./scripts/compat-matrix-test.sh` | **PASS**: full matrix lifecycle/results, cache lifecycle, tampered asset rejection; includes selector/report self-tests (50.48 s) |
| Live metadata selection | `./scripts/compat-matrix-select.sh select --scenario <six scenarios> --releases-file <GitHub releases JSON> --fixtures-dir testdata/compatibility --platform linux-amd64` | **PASS**: all scenarios `selected` with expected roles; fixed baseline `v0.3.30 -> v0.3.31`; no limitations |
| Live recent-release staging | build from `git archive v0.3.73`; `./scripts/compat-release-stage.sh --tag v0.3.73 --asset ... --checksum-file ... --output-dir /tmp/g197-stage-base --platform linux-amd64 --fixtures-dir testdata/compatibility` | **PASS**: staged `v0.3.73`, `v0.3.72`, `v0.3.71` (previous `v0.3.72`, oldest `v0.3.71`) in 70.76 s |
| Published report validation | `./scripts/compat-verified-combinations.sh validate --report <asset> --release-tag <tag> --require-baseline --strict` for `v0.3.70`–`v0.3.73` | **PASS**: all four reports `OK` (5 required scenarios + baseline `pass`) |
| Generated vs published notes | `./scripts/release-notes.sh --previous-ref v0.3.72 --current-ref v0.3.73 --repository theycallmeloki/sandman --verified-combinations <v0.3.73 report>`; `diff` against published body | **PASS**: identical except trailing newline |
| Release-note internal-term scan | scan generated and published bodies for `bead`/tracker IDs, milestone/audit labels, worktree/subagent/ticket/session/prompt terms | **PASS**: no matches for `v0.3.70`–`v0.3.73` |
| Docs policy and links | `make check-lifecycle-docs-policy` | **PASS** after this record was added |
| Public secret scan | `scripts/secret-scan.sh --tree` | **PASS**: `secret-scan: clean` after this record was added |

## Finding and fix

No defect was found in moving compatibility selection, release staging,
verified-combinations publication, release workflow wiring, or user-facing
release-note generation for the recent published releases. No scripts, tests,
or existing documentation were changed; this record is the only repository
change.

Observation beyond the recent window: the frozen published `v0.3.68` release
body (before later release-note filtering refinements) contains repository
tooling wording such as "mark release notes tests executable"; it contains no
tracker/bead identifiers. Published history and release assets are not
rewritten to satisfy the naming policy, and `v0.3.70`–`v0.3.73` are clean of
development-history identifiers and process narration.

## Result and residual limits

Moving release qualification is wired and exercised to include recent
published binaries and all required scenarios: the support window advances
through GitHub release metadata, staging verifies current and predecessor
assets against pinned fixtures, the six scenarios resolve to the expected
tags, and each recent published release carries a strict-valid
`verified-combinations.json` asset with five passing moving scenarios plus
the fixed baseline. User-facing release notes are generated with the seven
documented sections, retain the compare link, and omit bead/tracker and
internal development-history terminology.

Limitations and residual boundaries:

- Real released-binary daemon/worker/CLI execution was not rerun in this
  read-only verification (no Docker or live daemons); live staging,
  checksum/fixture verification, strict validation of published CI reports,
  and the offline harness/self-tests provide the observed evidence.
- GitHub metadata and assets were read at one point in time; future releases
  and future GitHub changes were not observed.
- Release-note inspection covered recent published releases `v0.3.70`–
  `v0.3.73` plus current-script regeneration and the offline fixture suite,
  not every historical release.
- The full `./conformance` suite, Kubernetes rollout, and release publishing
  operations were intentionally out of scope.
