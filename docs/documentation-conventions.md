# Documentation conventions

Status: Stable — single authoritative documentation policy for audience,
placement, naming, maturity, history, navigation, and generated docs.

This convention governs tracked documentation under `docs/`, the root
[`README.md`](../README.md), [`CONTRIBUTING.md`](../CONTRIBUTING.md), and
[`SECURITY.md`](../SECURITY.md), checked-in example READMEs, and documentation
embedded in scripts or workflows. It applies to current product, operator,
reference, and contributor pages.

## Audience and directory placement

Write for the reader who must use, operate, qualify, or contribute to Sandman
now. Place a page in the existing reader-journey directory that matches its
audience, and link it from the curated [docs home](README.md). Do not create a
new top-level documentation directory for a single page.

| Directory | Use for |
| --- | --- |
| `docs/getting-started/` | First-run installation, quickstart, and local workflow paths. |
| `docs/guides/` | Task-oriented user and operator workflows. |
| `docs/concepts/` | Product positioning, workspace model, and threat model. |
| `docs/reference/` | Commands, schemas, JSON contracts, and compatibility contracts. |
| `docs/operations/` | Operator procedures, runbooks, retention, backup, and recovery. |
| `docs/architecture/` | System structure, lifecycle, invariants, and boundary records. |
| `docs/contributing/` | Contributor procedures, policies, harnesses, and evidence pages. |
| `docs/connectors/` | Source-connector documentation; start at the [connector landing index](connectors/README.md). |
| `docs/adr/` | Numbered architecture decision records; list the record in the generated catalogue. |

The repository root holds only `README.md`, `CONTRIBUTING.md`, and
`SECURITY.md`. Application, operator, and contributor pages belong under
`docs/`.

### Navigation, headings, and relative links

- **Docs home is the primary navigation map.** It lists curated primary
  destinations and links the generated [documentation
  catalogue](reference/documentation-catalogue.md) for the complete index. When
  adding, renaming, moving, or reclassifying a capability page, update its row
  in the matching [docs home](README.md) section; the page's `Status:` line is
  authoritative for its maturity.
- **Use directory landing pages where they exist.** Connector docs link from
  [docs/connectors/README.md](connectors/README.md).
- **One H1 and unique descriptive headings.** Match the H1 to the title used in
  the catalogue. Keep headings unique within a page and name behavior, not
  development history. A per-page contents list is optional; add one near the
  top (after the H1 and `Status:` line) for long pages.
- **GitHub slugs.** Heading anchors lowercase the text, remove punctuation
  except letters, digits, underscores, and existing hyphens, replace spaces
  with hyphens, and append `-1`, `-2`, ... to duplicate headings. Link to a
  section only when readers need it, and update inbound `#anchor` links when a
  heading changes. Do not add HTML anchor tags to work around a slug.
- **Relative links.** Write links relative to the linking file's directory.
  Link only to files, existing directories, or file-plus-anchor targets inside
  the repository; never link outside the checkout or to absolute local paths.
  External URLs (`https://`, `mailto:`) and code spans are ignored by the
  checker.
- **Cross-links.** Link the first useful mention of another concept, contract,
  or procedure to its active document. End longer pages with a short `Related
  documents` list like the policy pages use.
- **Link checking.** [`contributing/link-checking.md`](contributing/link-checking.md)
  documents checker scope, slug rules, failure diagnostics, and self-tests.

## Authoritative sources and ownership

Each fact has one owning source. Other pages link to it or generate a view
from it; they do not restate mutable status, counts, levels, or support claims.

| Question | Authoritative source | Derived views and summaries |
| --- | --- | --- |
| What capabilities exist, and what is their maturity, activation, supported environments, restrictions, recovery, and compatibility guarantee? | [`docs/capability-support-matrix.json`](capability-support-matrix.json) (capability registry) | [`capability-support-matrix.md`](reference/capability-support-matrix.md) is generated from the JSON; the docs home and feature pages link to it rather than copying its fields. |
| How do I use or operate a capability, and what are its current limits and failure procedure? | The behavior-named feature guide or contract page under `docs/guides/`, `docs/reference/`, or `docs/operations/` | Intro paragraphs and other guides link to the owning page; do not duplicate its procedure or limit tables. |
| Why is a durable design or boundary this way? | An accepted ADR under [`docs/adr/`](adr/) | Design pages, feature boundaries, and guides cite the ADR; they do not restate its rationale as a second authority. |
| What qualification level and evidence does a feature have? | [`docs/qualification-registry.json`](qualification-registry.json) for the recorded level; [`docs/contributing/qualification-evidence.md`](contributing/qualification-evidence.md) for dated supporting evidence | [`qualification-matrix.md`](contributing/qualification-matrix.md) and `qualification-matrix.json` are generated from the registry. Dated evidence is supporting detail, never the status source. |
| What compatibility promise, support window, and migration path apply? | [`compatibility-support-policy.md`](contributing/compatibility-support-policy.md) and [`compatibility.md`](reference/compatibility.md) | Capability pages link to the policy instead of restating windows or version rules. |
| What is deferred, planned, or currently being worked on? | [scope and review triggers](architecture/architecture.md#scope-and-review-triggers), [`feature-boundaries.md`](architecture/feature-boundaries.md), and [expansion priorities](architecture/feature-boundaries.md#expansion-priorities) for scope; the issue tracker for work item state, assignment, and acceptance | Issues record transient work status and are not durable authority for current behavior. Land durable outcomes in the owning contract, ADR, or registry and close the issue; do not mirror issue state into Markdown. |

Ownership follows the owning document: capability and contract owners maintain
the registry entry and feature guide together, the architecture owner maintains
ADRs, the release owner maintains qualification and compatibility policy, and
the documentation maintainer owns navigation and docs-home consistency. When a
fact changes, update the authoritative source and regenerate or fix its derived
views in the same change rather than editing multiple summaries.

## Maturity labels and inline `Status:` metadata

This convention defines how documentation in `docs/` states maturity, what
readers may rely on at each level, and how labels are reviewed. Architecture
decision records keep their own ADR status vocabulary (`Proposed`,
`Accepted`, `Superseded`) in the ADR's status line; when an accepted ADR
describes a contract, the capability doc that describes current behavior
carries one of the maturity labels below.

Every capability document carries exactly one label. Do not claim a higher
maturity than the weakest major surface the page describes; if a page mixes
current behavior with a larger proposal, label its primary subject and state
the boundary explicitly, or split the document.

| Label | Meaning | Compatibility expectation | Support and use expectation |
| --- | --- | --- | --- |
| **Stable** | Implemented current behavior, authoritative contract, or active policy for its stated scope. It is the default or recommended path unless the page limits it. | Documented interfaces, flags, schemas, and state follow the applicable compatibility rules in [compatibility.md](reference/compatibility.md) and [json-contracts.md](reference/json-contracts.md). Breaking changes require the repository's normal versioning, deprecation, migration, and documentation-update handling. | Regressions are ordinary bugs. Safe to rely on for automation and operator procedures within the documented scope. Tests and docs should match running behavior. |
| **Preview** | Implemented but bounded, opt-in, or incomplete relative to a larger design. The page must state the implemented slice, configuration/opt-in gate, and remaining limitations. | The documented slice is a real contract and should remain usable, but it may change as the capability stabilizes. Breaking changes in the slice need an explicit release note, migration guidance where feasible, and updated docs/tests. Deferred parts of the design carry no compatibility promise. | Usable with the documented caveats and opt-in requirements. Not a claim that the full design or qualification ladder is complete. Link the current boundary/design record and the implemented slice. |
| **Experimental** | Prototype, implementation spike, or bounded harness not presented as a production capability; it may be unwired, partial, or use a test-only backend. | No compatibility or migration guarantee. Behavior, APIs, flags, and state may change or be removed without a deprecation path. | Evaluation and development only. Do not depend on it for production or external automation. Report limitations on the page. |
| **Design** | Proposal, design record, or decision brief. It describes intended behavior and is not evidence of current runtime behavior. | No compatibility expectation; design text is not a runtime contract. If an opt-in implementation exists, it has its own `Preview` or `Stable` document. | No runtime support. Use for review and planning. Superseded design records become `Historical` or are removed. |
| **Historical** | Dated evidence, point-in-time analysis, audit record, retired capability note, or superseded record retained for provenance. | Not a current contract and not updated to track behavior. Corrections or follow-up evidence are new dated records. | Not supported as current behavior or procedure. Active docs may link it only as clearly labeled historical evidence. |
| **Generated** | Mechanically derived from code, a registry, or another source; hand edits are lost on regeneration. | Inherits the compatibility expectations of the contract or source it represents. | Edit the source and regenerate; a source/generated mismatch is a bug. The status line names the source and warns against hand-editing (for example `state-ownership.md` and `qualification-matrix.md`). |

### Metadata convention

Use one plain-text `Status:` line as the first metadata line after the H1 (a
blank line is allowed between them):

```markdown
# Worker input caching

Status: Stable — current implementation contract for the local input cache.
```

Use inline metadata rather than YAML frontmatter or image badges: it is
visible in plain Markdown and on GitHub, stays next to the title, and is easy
to review and check with shell/grep without a YAML parser or new dependency.

Rules:

- Exactly one `Status:` line per capability document, placed directly after
  the H1. Use plain text, not bold, code span, or an image badge.
- Start with one of the six canonical labels, capitalized exactly as above.
  Add an em dash and a short scope/qualifier sentence when useful:
  `Status: <Label> — <qualifier>.`
- Do not put status metadata only in a table, badge, or prose paragraph. A
  document with an existing free-form `Status:` line keeps its useful scope
  text and changes only the leading label.
- For generated documents name the source:
  `Status: Generated — derived from <source>; do not edit by hand.`
- For historical documents state what they are evidence of and, when
  applicable, what supersedes them.
- The page's `Status:` line is authoritative for the page's maturity. The docs
  home status cell must agree with it and may add a short parenthetical
  qualifier.

Machine-readable shape used by checks: the first non-empty line after the H1
matching `^Status:[ \t]+(Stable|Preview|Experimental|Design|Historical|Generated)([ \t]+[—-].*)?$`.
The captured label is the maturity; the remaining text is free-form qualifier
prose. Do not use a different spelling or casing for a canonical label.

### Classification, promotion, and review

Classify at authoring time from what is in the tree, not from intent:

1. **New idea or design record:** `Design` until an implemented slice exists.
2. **Spike or prototype:** `Experimental` while it is unwired, partial, or
   test-only.
3. **Bounded implementation:** `Preview` once the implemented slice, opt-in
   gate, limitations, and tests are documented.
4. **Authoritative current contract:** `Stable` once the documented behavior is
   implemented and tested, the page is linked from the appropriate index, and
   compatibility expectations are clear.
5. **Derived artifact:** `Generated` when a script or test emits the file from
   a source; never hand-edit it.
6. **Superseded or dated record:** retain as `Historical` only if it helps a current reader.

Review triggers and required updates:

- **Pull requests that add or change capability docs** update the `Status:`
  line, any catalogue/home row, and inbound links in the same change.
  Reviewers verify the label against code, tests, and the current
  boundary/qualification records rather than trusting the prose alone.
- **Promotion:** `Design` to `Preview` requires a documented opt-in
  implementation with tests and limits; `Preview` to `Stable` requires the full
  documented contract to be implemented and tested, with remaining caveats
  removed or stated as out of scope. Link the evidence (tests, qualification
  records, or [feature boundaries](architecture/feature-boundaries.md)).
- **Demotion or retirement:** changing `Stable` to a lower label or
  `Historical` needs maintainer review and an explicit note about what
  changed, any deprecation/migration path, and updated inbound links. Do not
  silently leave a stable claim pointing at retired behavior.
- **Design records:** when implementation lands, keep the design as `Design`
  with a link to the implemented `Preview`/`Stable` page, or mark it
  `Historical` if superseded. Active docs must not cite a design page as the
  authority for current behavior.
- **Generated docs:** regenerate from the source whenever the source changes;
  do not update their status or body by hand. A stale generated file fails the
  owning sync check or review.
- **Release and boundary refresh:** re-check labels when releasing, when
  `feature-boundaries.md` or the qualification registry changes, and when a
  capability is removed. Treat a stale maturity label as a documentation bug.
- **Ownership:** the author or capability owner proposes the label; a reviewer
  confirms it. `Stable` and `Preview` promotions or demotions need maintainer
  sign-off. Label migrations must be based on actual behavior, not mechanical
  find-and-replace.

## Decisions and history

Use names readers can find by task, behavior or contract. Keep private tracker
identifiers, milestone labels and review notes in the issue or pull request.
Preserve published identifiers, schema keys and version numbers.

- Describe the running system and its boundaries in [architecture](architecture/architecture.md).
  Put commands and examples in the relevant guide or reference.
- Use an ADR when a choice has lasting trade-offs. Record the decision,
  alternatives, consequences and status. Link to the current contract.
  Acceptance of a decision does not establish implementation or support.
- When a design changes, identify what superseded it. Move remaining guarantees
  and limitations to the owning page, update inbound links and remove redundant
  plans and completion reports. Git retains earlier versions.
- Keep reproducible qualification evidence with its command, environment and
  limitations. A dated run only demonstrates the conditions it exercised.

## Generated documents

Never hand-edit a generated file; edit the source and regenerate it. A
generated page's `Status:` line starts with `Generated`, names its source, and
warns against hand-editing.

- `docs/operations/state-ownership.md` is generated from
  `internal/stateinventory`:

  ```sh
  UPDATE_STATE_OWNERSHIP_DOC=1 go test ./internal/stateinventory -run '^TestStateOwnershipDocInSync$'
  ```

- `docs/contributing/qualification-matrix.md` and
  `docs/qualification-matrix.json` are generated from
  `docs/qualification-registry.json`:

  ```sh
  scripts/qualification-matrix.sh --write
  scripts/qualification-matrix.sh --check
  ```

- `docs/reference/capability-support-matrix.md` is generated from
  `docs/capability-support-matrix.json`; regenerate from its owning source and
  verify with the matrix check target.

- `docs/reference/documentation-catalogue.md` is generated from page titles
  and `Status:` metadata across `docs/` and the checked-in example READMEs:

  ```sh
  scripts/documentation-catalogue.sh --write
  scripts/documentation-catalogue.sh --check
  ```

## Validation

Run `scripts/check-lifecycle-docs-policy.sh --static-only` for document presence,
relative links and heading anchors. Run `make check-lifecycle-docs-policy` for
state inventory and lifecycle alignment as well. See [link checking](contributing/link-checking.md)
for diagnostics. Regenerate affected indexes and check that commands and examples
match the shipped interface.
