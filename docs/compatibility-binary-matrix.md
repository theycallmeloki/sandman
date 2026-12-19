# Released-binary compatibility matrix

This document covers the executable compatibility harness in
`scripts/compat-matrix.sh` and its fixture provenance. It complements the
contract-fixture matrix in [compatibility.md](compatibility.md): that matrix
pins wire/record shapes from tagged releases, while this harness downloads and
executes **actual released binaries** from GitHub releases.

Default pair:

| Role | Release | Commit | Asset fixture |
| --- | --- | --- | --- |
| previous | `v0.3.30` | `c1bcd8b9c304fa14b0b6d087e1a546494309d3a7` | `testdata/compatibility/release-v0.3.30.json` |
| current | `v0.3.31` | `2388e68c99336a4b741ef76215e51356ab7c6f00` | `testdata/compatibility/release-v0.3.31.json` |

The release workflow builds `sandman-<os>-<arch>` with
`-ldflags "-X main.Version=${GITHUB_REF_NAME#v}"` and publishes a matching
`sandman-<os>-<arch>.sha256` asset next to it. The fixtures pin the published
sha256 for `linux-amd64`, `linux-arm64`, `darwin-amd64`, and `darwin-arm64`.

## Running

```sh
# Full matrix against the default v0.3.30 -> v0.3.31 pair (downloads assets).
scripts/compat-matrix.sh --results /tmp/compat-results.json

# Reuse a verified download cache and retain logs/case outputs for inspection.
scripts/compat-matrix.sh \
  --cache-dir /tmp/sandman-compat-cache \
  --keep-work \
  --results /tmp/compat-results.json

# Lifecycle/download/verification only (no daemons or cases).
scripts/compat-matrix.sh --prepare-only --results /tmp/compat-prepare.json

# Offline deterministic self-test (fake release assets, no external network).
scripts/compat-matrix-test.sh
```

Requirements: Bash 4+, `curl`, `awk`, `sed`, `grep`, `tr`, `wc`, and either
`sha256sum` or `shasum`. `python3` or `perl` is used when present to pick a
free loopback port; there is a Bash fallback. The offline self-test additionally
requires `python3` for its stub binaries and JSON assertions.

Flags:

| Flag | Meaning |
| --- | --- |
| `--previous TAG`, `--current TAG` | Release tags (defaults `v0.3.30`, `v0.3.31`). Each tag needs a pinned fixture `release-<tag>.json` in the fixtures directory. |
| `--release-base-url URL` | Download base; assets are fetched from `<base>/<tag>/sandman-<os>-<arch>[.sha256]`. Defaults to `https://github.com/theycallmeloki/sandman/releases/download`. |
| `--release-fixtures-dir DIR` | Pinned release fixture directory (default `testdata/compatibility`). |
| `--platform OS-ARCH` | Asset platform (default derived from `uname`, e.g. `linux-amd64`). |
| `--cache-dir DIR` | Optional asset cache. Cached binaries and checksum files are reverified on every run; corruption fails instead of silently reinstalling. |
| `--results FILE` | Result JSON path (default `./compat-matrix-results.json`; `-` writes JSON to stdout and progress to stderr). |
| `--work-dir DIR` | Use a new/empty work directory and retain it (daemon logs, state dirs, per-case outputs). |
| `--keep-work` | Retain the auto-created temp work directory. Without it, the temp directory is removed on exit. |
| `--prepare-only` | Download, verify, record asset lifecycle, and exit before starting daemons. |
| `--startup-timeout SECONDS` | Daemon readiness timeout (default 20). |

## Lifecycle and isolation

1. **Fixture validation.** For each tag the harness reads
   `release-<tag>.json`, requires `format: sandman-release-fixture`,
   `version: 1`, matching `tag`, matching `versionNumber`, and a 64-hex
   `sha256` for the selected platform.
2. **Download.** The binary and its `.sha256` asset are downloaded (or taken
   from `--cache-dir`) into per-tag directories. Downloads use temporary files
   and atomic rename.
3. **Verification.** The `.sha256` file must be lowercase 64-hex with the
   binary asset label; the computed binary digest must equal both the published
   checksum and the pinned fixture digest. Any failure is recorded in the
   lifecycle section and stops the run before daemon startup.
4. **Isolated daemons.** Previous and current daemons are started with:
   - unique temporary `-state` directories under the work directory;
   - loopback bind `-bind 127.0.0.1` and dynamically allocated free ports
     (never the default 4242);
   - `-no-mdns` (no LAN discovery/advertisement);
   - `-runner process`, `-job-retention 0`, `-job-view-retention 0`;
   - `SANDMAN_*` control/auth/worker-token/state/update environment variables
     removed, isolated `HOME`/`TMPDIR`, and isolated daemon names.

   Readiness is polled via `GET /api/v1/version`; the reported version must
   match the release tag.
5. **Cases.** The matrix runs the cases below. Every command's exit code,
   stdout, and stderr are captured as ordered `steps` in the result JSON.
6. **Cleanup.** Daemons are killed and waited on via an EXIT trap. Auto-created
   work directories are removed unless `--keep-work`; `--work-dir` is retained.
   Live state (`/var/lib/sandman`, default daemon port, mDNS) is never touched.

## Results schema and outcomes

Result JSON format `sandman-binary-compatibility-results` version `1`:

- `status`: `pass` when lifecycle verification succeeded and every case matched
  its expected outcome; otherwise `fail` (harness exits non-zero).
- `lifecycle.assets[]`: per-release role, tag, asset, URLs, `cacheHit`,
  `downloaded`, `sha256`, `checksumSha256`, `fixtureSha256`, `computedSha256`,
  `checksumVerified`, `fixtureVerified`, `status`, and `error` on failure.
- `lifecycle.daemons[]`: role, tag, binary, isolated `stateDir`, loopback
  `host`/`port`, daemon `args`, observed `versionObserved`, `status`, log path,
  and a bounded `logTail`.
- `lifecycle.isolation`: loopback host, mDNS disabled, process runner,
  retention disabled, state dirs under the work directory.
- `cases[]`: `id`, `bead`, `dimension`, `from`, `to`, `expectedOutcome`,
  `outcome`, `matched`, `detail`, and `steps[]` (`command`, `exitCode`,
  `stdout`, `stderr`, truncation flags). Captured text is sanitized/capped at
  4096 bytes per stream; full outputs are in the work directory when retained.
- `summary`: counts of `total`, `pass`, `fail`, `unsupported`, `matched`, and
  `mismatches`.

Outcome categories follow [compatibility.md](compatibility.md):

- **pass**: the command/contract succeeded as asserted.
- **fail**: the combination is expected to fail explicitly (404, unknown field,
  rejected flag) and the case pins that failure. A matched `fail` is a harness
  success; it means no silent fallback or silent success is allowed.
- **unsupported**: the combination cannot be executed or is not applicable in
  this harness; the precondition is verified and the limitation is recorded.
  It is not counted as passing compatibility.

`matched` is independent of the outcome category: an unexpected failure in a
`pass` case, or an error without the required contract wording, records
`matched: false` and fails the run.

## Matrix cases

Bead `sandman-xix` (previous CLI -> current daemon):

| Case id | Expected | What is executed/checked |
| --- | --- | --- |
| `prev-cli-version-current-daemon` | pass | Previous CLI reports its build and reaches current daemon version. |
| `prev-cli-capabilities-current-daemon` | pass | Previous CLI decodes current `/api/v1/capabilities` JSON. |
| `prev-cli-repo-commit-file-current-daemon` | pass | Previous CLI creates repo/commit, puts and gets a file, lists repos on current daemon. |
| `prev-cli-tag-secret-current-daemon` | pass | Previous CLI tag put/list/get and secret create/list against current daemon. |
| `prev-cli-status-ps-current-daemon` | pass | Previous CLI `status` and `ps --json` against current daemon. |
| `prev-cli-promotion-plan-current-daemon` | pass | Previous CLI promotion plan request accepted; applyable plan returned by current daemon. |
| `prev-cli-backup-verify-current-daemon` | pass | Previous CLI downloads current-daemon backup; current verifier accepts it. |
| `prev-cli-missing-repo-error-current-daemon` | fail | Missing repo returns readable `repo "..." not found (404)`. |
| `prev-cli-missing-job-error-current-daemon` | fail | Missing job returns readable `job "..." not found ... (404)`. |
| `prev-cli-override-flags-unavailable` | unsupported | v0.3.30 CLI has no `--override-actor`/`--override-reason`; flags are rejected locally (`unknown flag`). |

Bead `sandman-ajr` (current CLI -> previous daemon):

| Case id | Expected | What is executed/checked |
| --- | --- | --- |
| `cur-cli-version-prev-daemon` | pass | Current CLI reports previous daemon version. |
| `cur-cli-capabilities-prev-daemon` | pass | Current CLI decodes previous daemon capability document in JSON and human modes, including every advertised capability. |
| `cur-cli-repo-commit-file-prev-daemon` | pass | Current CLI creates repo/commit, puts and gets a file, lists repos on previous daemon. |
| `cur-cli-status-ps-prev-daemon` | pass | Current CLI `status` and `ps --json` against previous daemon. |
| `cur-cli-promotion-plan-legacy-response-prev-daemon` | pass | Current CLI decodes the previous daemon's legacy promotion plan response (without v0.3.31 additive fields) and reports applyable. |
| `cur-cli-promotion-apply-prev-daemon` | pass | Current CLI promotion plan + apply against previous daemon moves the target branch to the resulting head. |
| `cur-cli-backup-verify-prev-daemon` | pass | Current CLI downloads a previous-daemon backup; current verifier accepts `sandman-backup v1`. |
| `cur-cli-missing-job-error-prev-daemon` | fail | Missing job returns the previous daemon's readable 404. |
| `cur-cli-promotion-override-plan-prev-daemon` | fail | Current CLI sends v0.3.31 `override` field; previous daemon explicitly rejects it as unknown (`400`), surfaced as an error. |
| `cur-cli-promotion-override-apply-prev-daemon` | fail | Current CLI override apply is rejected as unknown field; target branch remains at its prior head (no mutation, no silent fallback). |
| `cur-cli-absent-capabilities-endpoint-prev-daemon` | unsupported | v0.3.30 already serves `/api/v1/capabilities`, so an absent-endpoint fallback cannot be executed with this pair. |

## Explicit limitations

- This harness covers the CLI/daemon command, error, and capability matrix
  only. Mixed workers, host registration/worker-token negotiation, state
  migration, backup restore/downgrade, and rolling upgrades are covered by the
  contract matrix in [compatibility.md](compatibility.md) and remain separate
  follow-up harness work.
- For the default pair both releases advertise the same daemon capability
  vocabulary and both implement `/api/v1/capabilities`. The absent-capability
  endpoint fallback is therefore recorded as `unsupported` rather than
  simulated. Older releases such as v0.3.21 predate `-no-mdns` and `-bind` and
  are intentionally not started by this isolated harness.
- Backup cases download from a daemon and run the current local verifier. They
  do not restore an archive into a state directory or run a previous binary
  against current state.
- Network access happens only when `scripts/compat-matrix.sh` runs. The offline
  self-test (`scripts/compat-matrix-test.sh`) uses `file://` fake release assets
  and verifies the same lifecycle, cache, tamper rejection, isolated daemon,
  outcome recording, and result schema paths. It never downloads real releases.
- The harness requires `release-<tag>.json` fixtures for custom tags. For a new
  release pair, add the new fixture from the published `.sha256` assets and pass
  `--previous`/`--current`.
- This harness is not wired into `Makefile` or `.github/workflows` by default
  because it downloads release assets and executes binaries. The offline
  self-test is safe for CI; a network-enabled release-qualification job should
  invoke `scripts/compat-matrix.sh` explicitly and archive its result JSON.
