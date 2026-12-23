# Full consolidation verification matrix

> [!NOTE]
> Archived engineering record (frozen history). This is a dated verification
> record for the complete bounded consolidation matrix: broad Go packages,
> web/CLI surfaces, documentation policy and link/terminology guards,
> qualification and capability matrices, selected-test inventory and
> zero-selection guards, compatibility and release-notes self-tests, reference
> examples, secret scan, release hygiene, and the release-check gate set. It is
> historical evidence, not current product or operator documentation. Current
> gate contracts remain in
> [`release-qualification.md`](../../../contributing/release-qualification.md),
> [`qualification-levels.md`](../../../contributing/qualification-levels.md),
> and [`test-environment.md`](../../../contributing/test-environment.md).

## Provenance and environment

| Field | Value |
| --- | --- |
| Verification date | 2026-12-23 (UTC) |
| Worktree / revision | `/tmp/sandman-fifth-g1912`, detached at `e4ce8c60dcd49b9ee71d5cce57bebddbbe5c6546` |
| Working tree at start | Clean |
| Working tree change | This dated verification report only; no production, test, shared `README.md`, `docs/README.md`, archive index, or Beads change |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; GNU Make 4.4.1; Node v26.15.1; Python 3.14.4; Bash; `CGO_ENABLED=0` for targeted Go checks |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; no Kubernetes or release-publishing operation |

## Method

Ran the entire bounded consolidation matrix from the worktree root: the broad
Go package suite (root, internal, client, and docker-gated CLI packages), node
web and k8s hook tests, targeted CLI/help surface tests, documentation policy
and link/terminology guards plus their fixture self-tests, qualification
registry/matrix and capability support matrix validators plus their
self-tests, selected-test inventory and zero-selection guard self-tests,
compatibility harness/report and release-notes self-tests, reference example
wrappers, secret scan, release hygiene, and a full `scripts/release-check.sh`
run at the pinned worker version. Each command was run once with `-count=1`
where Go selectors apply; no retry was needed.

## Observed matrix results

All commands exited 0. Logs were kept outside the repository under
`/tmp/matrix-g1912/` during the run.

| Area | Command | Observed result | Exit |
| --- | --- | --- | --- |
| Broad Go suite | `CGO_ENABLED=0 go test -count=1 -timeout 15m . ./internal/... ./cli/... ./client/...` | 38 packages `ok`, 0 failures, 0 skips; `sandman/cli` ran container-backed tests in 28.577s (Docker daemon available) | 0 |
| Web tests | `node --test web/test/*.test.mjs` | 21 tests, 21 pass, 0 fail, 0 skipped | 0 |
| K8s hook tests | `node --test deploy/k8s/test/sync.test.js` | 18 tests, 18 pass, 0 fail, 0 skipped | 0 |
| Root CLI help parity | `CGO_ENABLED=0 go test -count=1 . -run 'TestRoot\|TestHelp\|TestNoDivergence'` | `ok sandman 0.615s` | 0 |
| CLI help surface/registry | `CGO_ENABLED=0 go test -count=1 ./internal/cli -run 'TestCLIHelp\|TestCommandRegistry\|TestApplyCommandMetadata\|TestStaticUsage'` | `ok sandman/internal/cli 9.834s` | 0 |
| Link guard | `scripts/check-markdown-links.sh` | `link-check: OK: scanned 208 Markdown files, checked 5774 internal link(s) and 816 heading anchor(s)` | 0 |
| Link guard self-test | `scripts/check-markdown-links-test.sh` | `check-markdown-links-test: OK` | 0 |
| Terminology guard | `scripts/check-terminology.sh` | `terminology: OK: scanned 219 Markdown docs and 510 non-test Go product files with 24 allowlist rule(s)` | 0 |
| Terminology self-test | `scripts/check-terminology-test.sh` | `check-terminology-test: OK` | 0 |
| Lifecycle/state docs policy | `scripts/check-lifecycle-docs-policy.sh` | Link, terminology, state-inventory, state-ownership, and lifecycle alignment guards passed; `lifecycle-docs-policy: OK` | 0 |
| Docs policy self-test | `scripts/check-lifecycle-docs-policy-test.sh` | `check-lifecycle-docs-policy-test: OK` | 0 |
| Qualification registry | `scripts/check-qualification-registry.sh` | `OK: 23 features (L1=0, L2=1, L3=3, L4=14, L5=5, L6=0) using docs/qualification-registry.json` | 0 |
| Qualification matrix freshness | `scripts/qualification-matrix.sh --check` | `qualification-matrix: OK: docs/qualification-matrix.json and docs/contributing/qualification-matrix.md up to date (23 features ...; implemented=23)` | 0 |
| Qualification matrix self-test | `scripts/qualification-matrix-test.sh` | `qualification-matrix-test: OK` | 0 |
| Capability support matrix | `scripts/check-capability-support-matrix.sh` | `OK: 50 capabilities, 23 qualification feature references` | 0 |
| Capability matrix self-test | `scripts/check-capability-support-matrix-test.sh` | `OK: positive matrix and negative fixture diagnostics passed` | 0 |
| Test inventory parity | `scripts/check-test-inventory --check` | `test-inventory: OK (selectors=4 tests=133 benchmarks=12)` | 0 |
| Inventory tool tests | `CGO_ENABLED=0 go test -count=1 -timeout 5m ./scripts/testinventory` | `ok sandman/scripts/testinventory 5.491s` | 0 |
| Zero-selection guard self-test | `scripts/run-selected-tests-test.sh` | `run-selected-tests-test: OK` | 0 |
| Compatibility lib self-test | `scripts/compat-matrix-lib-test.sh` | `compat-matrix-lib-test: OK (common, artifacts, results, environment, scenarios)` | 0 |
| Compatibility lib components | `scripts/compat-matrix-lib-components-test.sh` | `compat-matrix-lib-components-test: OK (common, artifacts, results, environment, scenarios)` | 0 |
| Released-binary harness self-test | `scripts/compat-matrix-test.sh` | `compat-matrix-test: OK (full matrix lifecycle/results, cache, tamper rejection)`; runs lib, selection, and report self-tests first | 0 |
| Verified-combinations report self-test | `scripts/compat-verified-combinations-test.sh` | `OK (report, staging, and workflow config validated)` | 0 |
| Release-notes self-test | `scripts/release-notes-test.sh` | `OK (classification, overrides, filtering, and section rendering validated)` | 0 |
| Qualification release-notes self-test | `scripts/qualification-release-notes-test.sh` | `qualification-release-notes-test: OK` | 0 |
| Reference examples | `make test-reference-examples` | Built fresh temporary CLI; `test-reference-examples: all reference examples passed` (local document-intelligence, data-engineering, distributed GPU) | 0 |
| Secret scan | `scripts/secret-scan.sh --tree` | `no leaks found`; `secret-scan: clean` | 0 |
| Release hygiene | `scripts/release-hygiene.sh` | `release-hygiene: passed with warnings`; pre-existing accepted RFC1918 warning (159 tracked lines); no blocking findings | 0 |
| Release-check (full build path) | `scripts/release-check.sh 0.3.73` | All 22 labeled gates passed; `sandman -version reports 0.3.73`; `release-check: OK` | 0 |

### Release-check gate coverage

`scripts/release-check.sh 0.3.73` passed every labeled gate in one run:
lifecycle/state docs policy; historical-execution cross-feature suite;
promotion-quality qualification suite; deep-check consistency fixtures; backup
property and fault-injection fixtures; lifecycle model properties; workflow
invariant harness; local-first offline quickstart smoke; JSON output contracts;
dataset contract and drift fixtures; architecture boundary tests; compatibility
matrix; compatibility harness library self-test; released-binary compatibility
harness self-test; release-note generation and compatibility publication tests;
bounded qualification benchmark profile; benchmark history tool tests;
reference document-intelligence workflow; reference examples; qualification
registry declarations; qualification matrix freshness; and capability support
matrix. The run also built a temporary binary and confirmed `sandman -version`
reports the pinned version `0.3.73`.

## Flakes, retries, and defects

- No flakes or retries were needed; every command passed on its first run.
- No defects were found, so no production, test, script, documentation, or
  generated file was changed beyond adding this verification record.
- `release-hygiene` reported only the existing accepted warning for 159 tracked
  RFC1918 address lines; no blocking finding and no new baseline entry.
- Re-ran the documentation guards after adding this record:
  `scripts/check-markdown-links.sh` reported `link-check: OK: scanned 209
  Markdown files, checked 5777 internal link(s) and 816 heading anchor(s)`,
  `scripts/check-terminology.sh` reported `terminology: OK`, and
  `scripts/check-lifecycle-docs-policy.sh` reported `lifecycle-docs-policy: OK`.

## Unrun limitations

- The full/10 GiB benchmark suite and `make benchmark-smoke` were not run (not
  part of the bounded consolidation matrix; `benchmark-qualification` and
  budget-config validation ran through release-check).
- The Docker-backed `./conformance/` suite was not run as a separate shard.
- The opt-in network/Docker moving compatibility matrix
  (`make test-compatibility-releases`, nightly `compatibility-qualification`)
  and its published `sandman-verified-combinations` report were not run;
  only the offline compatibility harness and workflow self-tests ran.
- The clean-environment operator qualification baseline
  (`scripts/qualify-clean-env.sh` / `operator-experience-baseline.sh`) and
  Kubernetes cluster smoke (`make smoke-k8s`) were not run.
- No release was tagged, published, or pushed; `scripts/release-check.sh` was
  run locally with the pinned version only, and its `--no-build` mode was not
  separately exercised because the full build path passed.
- No live daemon/operator workflow outside the broad Go suite and reference
  examples was exercised, and no manual stopwatch qualification was performed.
