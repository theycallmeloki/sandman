# README positioning, structure, and length verification

> [!NOTE]
> Archived engineering record (frozen history). This is a dated verification
> record for the root [`README.md`](../../../../README.md) positioning,
> structure, length, and documentation-gate checks. It is historical evidence,
> not current product or operator documentation. Current positioning guidance
> remains in
> [`product-positioning.md`](../../../concepts/product-positioning.md), and the
> planned README target outline remains in the frozen
> [README migration map](../planning/readme-migration-map-2026-12-21.md).

## Provenance and environment

| Field | Value |
| --- | --- |
| Verification date | 2026-12-23 (UTC) |
| Worktree / revision | `/tmp/sandman-fifth-g191`, detached at `748f2602140a9ca30d947c828f0f854ec5791cea` |
| Working tree | New dated verification record and archive index row only; no `README.md` change |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; GNU Make; Bash; Python 3; `CGO_ENABLED=0` for targeted Go checks |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; no Docker, Kubernetes, network service, or release operation |

## README constraints and decisions

Line length and formatting on the verified revision:

- Line count: `250` (`wc -l README.md`), inside the 150-250-line target.
- Em dashes: `0` (`grep -c "—" README.md`).
- Non-ASCII characters: middle-dot separators only where the canonical
  first-screen next links use them; no typographic dashes.
- Top-level section order matches the target reader order: Installation, Run
  your first pipeline, Why Sandman, How it works, Common use cases, Capability
  maturity and limitations, Documentation, Contributing, Security, License.

Positioning, first-screen decision information, and entry links:

- The first screen leads with the canonical owned-machine sentence, names the
  single static binary, shows a local demo asset with descriptive alt text,
  and gives the four-command `init`/`validate`/`dev --once` path.
- Requirements versus optional integrations are explicit on the first screen
  and in `Why Sandman`: Linux or macOS plus Docker and the template image are
  required; Kubernetes, external databases, brokers, cloud accounts, object
  stores, and identity providers are not required for the core workflow.
- Trust is visible but scoped: one team on a private LAN, one control plane per
  LAN, daemon owns the Docker socket, and fabric ports stay private, with a
  link to the Security section.
- Exact role distinctions are stated: direct peer `run`/`run --worker`,
  isolated loopback `dev` control plane and worker, managed revision-triggered
  pipelines, worker participation, and external infrastructure.
- Capability maturity links the generated capability support matrix,
  qualification matrix, upgrade compatibility, compatibility support policy,
  and documentation home, and states Stable, Preview, Experimental, and Design
  scope plus key limitations.
- Contributor entry links `CONTRIBUTING.md`, issue/feature/pull-request
  templates, the conformance and public/private boundary guidance; the
  Documentation section indexes reader-intent destinations and the
  examples directory.
- No prohibited positioning phrases ("replaces Kubernetes", "cluster
  scheduler", "orchestrator", "production-grade multi-tenant", "secure by
  default", "serverless") appear in the README.

No README defect was found, so `README.md` was left unchanged.

## Observed gate results

Commands were run from the worktree root with the environment above.

| Command | Observed result | Exit |
| --- | --- | --- |
| `wc -l README.md` | `250 README.md` | 0 |
| `grep -c "—" README.md` | `0` | 0 |
| `scripts/check-markdown-links.sh` | `link-check: OK: scanned 194 Markdown files, checked 5612 internal link(s) and 801 heading anchor(s)` | 0 |
| `scripts/check-terminology.sh` | `terminology: OK: scanned 205 Markdown docs and 510 non-test Go product files with 28 allowlist rule(s)` | 0 |
| `scripts/check-lifecycle-docs-policy.sh` | Link guard OK, terminology guard OK, `internal/stateinventory` OK, root ownership guards OK, `internal/lifecycle` OK; `lifecycle-docs-policy: OK` | 0 |
| `scripts/check-capability-support-matrix.sh` | `check-capability-support-matrix: OK: 49 capabilities, 23 qualification feature references` | 0 |
| `scripts/check-qualification-registry.sh` | `OK: 23 features (L1=0, L2=1, L3=3, L4=14, L5=5, L6=0)` | 0 |
| `scripts/qualification-matrix.sh --check` | `OK: docs/qualification-matrix.json and docs/contributing/qualification-matrix.md up to date` | 0 |
| `scripts/release-hygiene.sh` | `release-hygiene: passed with warnings` (existing tracked RFC1918 references) | 0 |
| `scripts/secret-scan.sh --tree` | `secret-scan: scanning working tree`, `no leaks found`, `secret-scan: clean` | 0 |
| `CGO_ENABLED=0 scripts/run-selected-tests go test -count=1 -timeout 5m ./internal/cli -run '^TestCLIHelp(DocsCommandInventoryMatchesExecutable|RootBranding|TopLevelParity)$'` | `ok sandman/internal/cli` | 0 |

A repository search found no dedicated README-only policy script; the README
is covered by the Markdown link/anchor guard, terminology guard, capability
support matrix navigation check, and release hygiene/secret scanning above.
