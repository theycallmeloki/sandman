# Capability maturity and support-matrix completeness verification

> [!NOTE]
> Archived engineering record (frozen history). This is a dated verification
> record for the capability support matrix source, generated view, validator,
> and documentation navigation. It is historical evidence, not current product
> or operator documentation. Current capability support information remains in
> [`capability-support-matrix.md`](../../../reference/capability-support-matrix.md),
> its schema [`capability-support-matrix-schema.md`](../../../reference/capability-support-matrix-schema.md),
> and the source [`capability-support-matrix.json`](../../../capability-support-matrix.json).

## Provenance and environment

| Field | Value |
| --- | --- |
| Verification date | 2026-12-23 (UTC) |
| Worktree / revision | `/tmp/sandman-fifth-g199`, detached at `bbde8401948fb17e1ddaf4494961598489fa43b5` |
| Changed files | `docs/capability-support-matrix.json`, regenerated `docs/reference/capability-support-matrix.md`, and cross-links in `docs/reference/capabilities.md`, `docs/reference/compatibility.md`, and `docs/contributing/qualification-levels.md` |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; GNU Make; Bash; Python 3; `CGO_ENABLED=0` for targeted Go checks |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; no Docker, Kubernetes, network service, or release operation |

## Completeness and linkage audit

The matrix source was validated against
[`capability-support-matrix-schema.md`](../../../reference/capability-support-matrix-schema.md)
and audited for every required field on every capability entry:

- **Maturity, environments, restrictions, recovery, compatibility, test
  evidence, and trusted-network guidance:** all 50 capabilities carry the
  required fields and pass the validator's maturity invariants. Every
  qualification feature id in `docs/qualification-registry.json` (23 features)
  is referenced by at least one capability entry.
- **Restrictions:** the audit found one Stable entry with an empty
  `knownRestrictions` array despite documented operational limits.
  `replay-reproduce` now records historical side-effect isolation,
  unsandboxed transform external writes, and legacy failed-only unreplayable
  datums, each citing the authoritative guide.
- **New significant capability:** unified revision comparison
  (`sandman compare`, `sandman explain revision`, the dataset page Compare tab,
  and `GET /api/v1/datasets/compare`) is documented as a Stable operator
  workflow and API contract but entered the matrix after the initial populated
  matrix landed. A `revision-comparison` capability entry now records its
  maturity, environments, restrictions, recovery, compatibility, executable
  test evidence, trusted-network assumptions, and links to the guide, contract,
  analysis, promotion, and revision-assessment documents. The generated view
  was regenerated with `scripts/check-capability-support-matrix.sh --write`.
- **Generated view and anchors:** every capability appears in the generated
  view summary with a resolving entry link; every related-capability link,
  restriction reference, recovery procedure, and evidence path resolves.
- **Navigation:** `README.md` and `docs/README.md` both retain resolving links
  to the generated matrix view (enforced by the validator's navigation check).
  Per schema Stage 3, the capability, compatibility, and qualification pages
  now cross-link the matrix: `docs/reference/capabilities.md`,
  `docs/reference/compatibility.md`, and
  `docs/contributing/qualification-levels.md` were updated. The generated
  qualification matrix was intentionally left unchanged because it is
  reproduced from the qualification registry.

## Observed gate results

Commands were run from the worktree root with the environment above.

| Command | Observed result | Exit |
| --- | --- | --- |
| `scripts/check-capability-support-matrix.sh --write` | `check-capability-support-matrix: OK: validated 50 capabilities and wrote .../docs/reference/capability-support-matrix.md` | 0 |
| `scripts/check-capability-support-matrix.sh` | `check-capability-support-matrix: OK: 50 capabilities, 23 qualification feature references` | 0 |
| `scripts/check-capability-support-matrix-test.sh` | `check-capability-support-matrix-test: OK: positive matrix and negative fixture diagnostics passed` | 0 |
| `scripts/check-markdown-links.sh` | `link-check: OK: scanned 200 Markdown files, checked 5699 internal link(s) and 816 heading anchor(s)` | 0 |
| `scripts/check-terminology.sh` | `terminology: OK: scanned 211 Markdown docs and 510 non-test Go product files with 28 allowlist rule(s)` | 0 |
| `scripts/check-lifecycle-docs-policy.sh` | link/terminology/state-inventory/state-ownership/lifecycle guards; `lifecycle-docs-policy: OK` | 0 |
| `scripts/check-qualification-registry.sh` | `check-qualification-registry: OK: 23 features (L1=0, L2=1, L3=3, L4=14, L5=5, L6=0)` | 0 |
| `scripts/qualification-matrix.sh --check` | `qualification-matrix: OK: docs/qualification-matrix.json and docs/contributing/qualification-matrix.md up to date` | 0 |
| `scripts/secret-scan.sh --tree` | `secret-scan: clean` | 0 |
| `CGO_ENABLED=0 go test -count=1 -run '^(TestRevisionCompareCrossSurfaceAPIClientCLIParity|TestRevisionCompareBreakingMultiProducerAndDestination)$' .` | `ok sandman` | 0 |
| `CGO_ENABLED=0 go test -count=1 -run '^TestRevisionCompareClientQueryAndJSONShape$' ./client` | `ok sandman/client` | 0 |

## Result and residual limits

The capability support matrix is complete for its required per-capability
guidance and linked from the root README and docs home; the validator and its
negative fixture suite pass, and the documentation, qualification, lifecycle,
and secret gates are clean.

Residual limits:

- Unified revision comparison has executable test evidence in the matrix but no
  dedicated qualification-registry feature; adding one would change the
  qualification registry and its generated matrix and is left as a separate
  qualification decision.
- The validator is static and offline: it checks structure, references, test
  identifiers, bounded selectors, links, and authority status alignment, not
  runtime execution of every cited test or full `./conformance`.
- `docs/audits/archive/README.md` was not edited; the parent indexes this
  report.
