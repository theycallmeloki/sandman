# Documentation style and navigation guide

Status: Stable — active contributor guide for writing, linking, and placing
documentation in this repository.

This is the practical how-to for contributors editing Markdown under `docs/`
and the root guides. It summarizes the conventions contributors apply while
authoring; the canonical policies it points to remain authoritative:

- [Documentation maturity and metadata conventions](../documentation-conventions.md)
  — canonical maturity labels and the inline `Status:` line.
- [Naming and engineering-archive policy](../naming-and-archive-policy.md) —
  behavior-based naming, archive placement, migration, and exceptions.
- [Documentation history and archive policy](documentation-history-policy.md) —
  current guarantees versus historical evidence and archive linking.
- [Internal Markdown link and anchor checking](link-checking.md) — checker
  scope, heading-slug rules, archive exemption, and failure fixes.
- [Public/private boundary policy](public-private-boundary.md) — content
  allowed in the repository and the archive.

## Choose the directory and navigation home

Place a page in the existing reader-journey directory that matches its
audience, and link it from the curated [docs home](../README.md). Do not create
a new top-level documentation directory for a single page.

| Directory | Use for |
| --- | --- |
| `docs/getting-started/` | First-run installation, quickstart, and local workflow paths. |
| `docs/guides/` | Task-oriented user and operator workflows. |
| `docs/concepts/` | Product positioning, workspace model, and threat model. |
| `docs/reference/` | Commands, schemas, JSON contracts, and compatibility contracts. |
| `docs/operations/` | Operator procedures, runbooks, retention, backup, and recovery. |
| `docs/architecture/` | System structure, lifecycle, invariants, and boundary records. |
| `docs/contributing/` | Contributor procedures, policies, harnesses, and evidence pages. |
| `docs/connectors/` | Source-connector documentation; start at the [connector landing index](../connectors/README.md). |
| `docs/adr/` | Numbered architecture decision records; add the record to the ADR table on the docs home. |
| `docs/audits/archive/` | Frozen historical evidence only; see [engineering archive](../audits/archive/README.md). |

The root holds only `README.md`, `CONTRIBUTING.md`, and `SECURITY.md`.
Application, operator, and contributor pages belong under `docs/`.

## Navigation, contents lists, and cross-links

- **Docs home is the primary navigation map.** When adding, renaming, moving,
  or reclassifying a capability page, update its row in the matching
  [docs home](../README.md) section and keep the row's status label aligned
  with the page's `Status:` line.
- **Use directory landing pages where they exist.** Connector docs link from
  [docs/connectors/README.md](../connectors/README.md); archived records are
  indexed only from the [engineering archive index](../audits/archive/README.md).
  Add a new page to the relevant landing page instead of linking a raw
  directory when an index exists.
- **Table of contents.** A per-page contents list is optional. Add one near
  the top (after the H1 and inline `Status:` line) when a page has several
  substantial sections and readers need to jump within it; use the GitHub
  heading anchors described below. Do not duplicate the full docs-home index
  in every page.
- **Cross-links.** Link the first useful mention of another concept, contract,
  or procedure to its active document, using a file link plus an anchor when
  pointing at a specific section. End longer pages with a short
  `## Related documents` list like the policy pages use.
- **Keep history out of the current reading path.** Link archived records only
  as clearly labeled historical evidence from an active document, never as the
  authority for current behavior.

## Headings and heading anchors

- Give each page one H1 that matches the title in the docs-home row. Use
  concise, descriptive headings that name behavior, not development history.
- Keep headings unique within a page. GitHub appends `-1`, `-2`, ... to
  duplicate headings, so a duplicate heading changes the anchor targets of the
  later sections.
- Heading anchors follow GitHub slugs: lowercase the heading text, remove
  punctuation (keep letters, digits, underscores, and existing hyphens),
  replace spaces with hyphens, and preserve inline-code text. For example,
  `## Persisted state root (`<state>/`)` links as
  `#persisted-state-root-state`.
- Link to a heading only when readers need that section. If you rename a
  heading, search for inbound `#anchor` links and update them in the same
  change. Do not add HTML anchor tags to work around a slug.

## Relative links

- Write links relative to the linking file's directory
  (`../architecture/feature-boundaries.md` from `docs/contributing/`).
  Leading `/` paths are resolved from the repository root by the checker, but
  ordinary relative paths are easier to review and move with the directory.
- Link to files, existing directories, or file-plus-anchor targets inside the
  repository. Never link to files outside the checkout or to local absolute
  paths.
- External URLs (`https://...`, `mailto:...`) are ignored by the internal link
  checker; code fences and inline code are not treated as links.
- When moving or renaming a file, update every inbound Markdown link, heading
  anchor, script reference, and policy anchor in the same change. Check the
  full repository with the link checker before submitting.
- Frozen prose under `docs/audits/archive/` is exempt from heading-anchor
  validation, but relative file targets in archive Markdown must still resolve.
  Fix only the file target for a moved archive file; do not rewrite historical
  prose or anchors.

## Maturity and inline `Status:` metadata

Every capability document carries exactly one plain-text `Status:` line as the
first metadata line after the H1 (one blank line is allowed):

```markdown
# Worker input caching

Status: Stable — current implementation contract for the local input cache.
```

Use the canonical labels `Stable`, `Preview`, `Experimental`, `Design`,
`Historical`, or `Generated` with exact capitalization, followed by an em dash
and a short scope qualifier when useful. Do not use bold, code spans, image
badges, YAML frontmatter, or a table in place of the inline line. The page
`Status:` line is authoritative; the docs-home status cell must agree with it
and may add a short parenthetical. ADRs keep their own `Proposed`, `Accepted`,
and `Superseded` vocabulary. See
[documentation-conventions.md](../documentation-conventions.md) for the full
label definitions, promotion/demotion review rules, and generated-document
metadata.

## Behavior-based naming

Name current docs, headings, anchors, tests, Make targets, CI jobs, and
scripts by behavior, capability, contract, or release/version. Do not put
development-process names in active product surfaces: audit-round ordinals,
milestone or gate codes, finding/phase/batch labels, private tracker
identifiers, or ephemeral worktree/process narration. Historical records in
the archive keep their original terms as evidence and are exempt.

Apply the review checklist in the
[naming and archive policy](../naming-and-archive-policy.md#7-review-checklist)
when adding or renaming anything in a current surface, and migrate all callers
and inbound links atomically.

## Current documentation, history, and the archive

- Active docs describe what the product, contract, or contributor workflow
  does now, in the present tense, with one authoritative active home.
- Dated investigation, audit, verification, planning, and sprint records are
  not current documentation. Extract any lasting guarantee into an active
  behavior-named doc or ADR first, then move only the historical remainder to
  the [engineering archive](../audits/archive/README.md) using the dated layout
  in the naming policy, or delete it to git history when it has no remaining
  evidence value.
- Do not create new numbered or sequentially named audit documents,
  completed-work inventories, closure/sign-off records, or new process layers.
- Link the archive only as optional historical evidence; do not make archive
  paths or anchors required dependencies of tests, gates, scripts, or
  procedures.
- State each status, maturity, qualification, compatibility, and scope fact
  from its owning source in the
  [documentation conventions](../documentation-conventions.md#authoritative-sources-and-ownership).
  Prefer linking to the capability registry, feature guide, ADR, qualification
  registry, compatibility policy, scope record, or issue over copying its
  mutable content; generate a view only when a script owns the source.

## Generated documents

Never hand-edit a generated file; edit the source and regenerate it.

- `docs/operations/state-ownership.md` is generated from
  `internal/stateinventory`. Regenerate and verify with:

  ```sh
  UPDATE_STATE_OWNERSHIP_DOC=1 go test ./internal/stateinventory -run '^TestStateOwnershipDocInSync$'
  ```

- `docs/contributing/qualification-matrix.md` and
  `docs/qualification-matrix.json` are generated from
  `docs/qualification-registry.json`. Regenerate with
  `scripts/qualification-matrix.sh --write` and verify with
  `scripts/qualification-matrix.sh --check`.

- `docs/reference/documentation-catalogue.md` is generated from page titles
  and `Status:` metadata across `docs/` and the checked-in example READMEs.
  Regenerate with `scripts/documentation-catalogue.sh --write` and verify with
  `scripts/documentation-catalogue.sh --check`.

A generated page's `Status:` line starts with `Generated` and names its source
and no-hand-edit warning.

## Validation commands

Run the checks that cover the files you changed. Exact commands:

```sh
# Full documentation policy gate (static checks plus Go sync/alignment guards)
scripts/check-lifecycle-docs-policy.sh
make check-lifecycle-docs-policy

# Static-only policy checks (docs existence, fixed anchors, links, terminology)
scripts/check-lifecycle-docs-policy.sh --static-only

# Individual guards
scripts/check-markdown-links.sh
scripts/check-terminology.sh

# Checker and policy self-tests
scripts/check-markdown-links-test.sh
scripts/check-terminology-test.sh
scripts/check-lifecycle-docs-policy-test.sh

# Documentation sync Go tests (also run by the full policy gate)
go test -count=1 ./internal/stateinventory -run '^TestStateOwnershipDocInSync$'
go test -count=1 . -run '^(TestStateOwnershipRegistryGuard|TestStateOwnershipOperatorDocLinks)$'

# Qualification records, when the registry or matrix changes
make check-qualification-registry
scripts/qualification-matrix.sh --check
scripts/qualification-matrix-test.sh

# Public/private boundary and secret scan before publishing content
scripts/release-hygiene.sh
scripts/secret-scan.sh --tree
```

Report the exact commands and results in the pull request. See
[release-qualification.md](release-qualification.md) for the full gate
inventory and CI wiring, and [link-checking.md](link-checking.md) for
diagnosing link or anchor failures.

## Related documents

- [Sandman documentation home](../README.md)
- [Documentation maturity and metadata conventions](../documentation-conventions.md)
- [Naming and engineering-archive policy](../naming-and-archive-policy.md)
- [Documentation history and archive policy](documentation-history-policy.md)
- [Internal Markdown link and anchor checking](link-checking.md)
- [Public/private boundary policy](public-private-boundary.md)
- [Engineering archive index](../audits/archive/README.md)
- [Contributing guide](../../CONTRIBUTING.md)
