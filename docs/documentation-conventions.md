# Documentation maturity and metadata conventions

Status: Stable — active documentation convention.

This convention defines how capability documentation in `docs/` states its
maturity, what readers may rely on at each level, and how labels are reviewed.
It complements the [docs home](README.md) status legend, the
[naming and archive policy](naming-and-archive-policy.md), and the
[public/private boundary](contributing/public-private-boundary.md).

It applies to user, operator, reference, and contributor documentation that
describes a capability, contract, procedure, or its evidence. Architecture
decision records keep their own ADR status vocabulary (`Proposed`,
`Accepted`, `Superseded`) as shown in the docs home; when an accepted ADR
describes a contract, the capability doc that describes current behavior
carries one of the maturity labels below. Frozen records under
`docs/audits/archive/` are exempt from adding metadata; they remain
`Historical` evidence.

## Authoritative sources and ownership

Each fact has one owning source. Other pages link to it or generate a view
from it; they do not restate mutable status, counts, levels, or support claims.

| Question | Authoritative source | Derived views and summaries |
| --- | --- | --- |
| What capabilities exist, and what is their maturity, activation, supported environments, restrictions, recovery, and compatibility guarantee? | [`docs/capability-support-matrix.json`](capability-support-matrix.json) (capability registry) | [`capability-support-matrix.md`](reference/capability-support-matrix.md) is generated from the JSON; the docs home and feature pages link to it rather than copying its fields. |
| How do I use or operate a capability, and what are its current limits and failure procedure? | The behavior-named feature guide or contract page under `docs/guides/`, `docs/reference/`, or `docs/operations/` | Intro paragraphs and other guides link to the owning page; do not duplicate its procedure or limit tables. |
| Why is a durable design or boundary this way? | An accepted ADR under [`docs/adr/`](adr/) | Design pages, feature boundaries, and guides cite the ADR; they do not restate its rationale as a second authority. |
| What qualification level and evidence does a feature have? | [`docs/qualification-registry.json`](qualification-registry.json) for the recorded level; [`docs/contributing/qualification-evidence.md`](contributing/qualification-evidence.md) and the archive for dated supporting evidence | [`qualification-matrix.md`](contributing/qualification-matrix.md) and `qualification-matrix.json` are generated from the registry. Dated evidence is supporting detail, never the status source. |
| What compatibility promise, support window, and migration path apply? | [`compatibility-support-policy.md`](contributing/compatibility-support-policy.md) and [`compatibility.md`](reference/compatibility.md) | Capability pages link to the policy instead of restating windows or version rules. |
| What is deferred, planned, or currently being worked on? | [`scope-deferrals.md`](architecture/scope-deferrals.md), [`feature-boundaries.md`](architecture/feature-boundaries.md), and [`expansion-priorities.md`](architecture/expansion-priorities.md) for scope; the issue tracker for work item state, assignment, and acceptance | Issues record transient work status and are not durable authority for current behavior. Land durable outcomes in the owning contract, ADR, or registry and close the issue; do not mirror issue state into Markdown. |

Ownership follows the owning document: capability and contract owners maintain
the registry entry and feature guide together, the architecture owner maintains
ADRs, the release owner maintains qualification and compatibility policy, and
the documentation maintainer owns navigation and docs-home consistency. When a
fact changes, update the authoritative source and regenerate or fix its derived
views in the same change rather than editing multiple summaries.

## Maturity labels

Every capability document carries exactly one label. Do not claim a higher
maturity than the weakest major surface the page describes; if a page mixes
current behavior with a larger proposal, label its primary subject and state
the boundary explicitly, or split the document.

| Label | Meaning | Compatibility expectation | Support and use expectation |
| --- | --- | --- | --- |
| **Stable** | Implemented current behavior, authoritative contract, or active policy for its stated scope. It is the default or recommended path unless the page limits it. | Documented interfaces, flags, schemas, and state follow the applicable compatibility rules in [compatibility.md](reference/compatibility.md) and [json-contracts.md](reference/json-contracts.md). Breaking changes require the repository's normal versioning, deprecation, migration, and documentation-update handling. | Regressions are ordinary bugs. Safe to rely on for automation and operator procedures within the documented scope. Tests and docs should match running behavior. |
| **Preview** | Implemented but bounded, opt-in, or incomplete relative to a larger design. The page must state the implemented slice, configuration/opt-in gate, and remaining limitations. | The documented slice is a real contract and should remain usable, but it may change as the capability stabilizes. Breaking changes in the slice need an explicit release note, migration guidance where feasible, and updated docs/tests. Deferred parts of the design carry no compatibility promise. | Usable with the documented caveats and opt-in requirements. Not a claim that the full design or qualification ladder is complete. Link the current boundary/design record and the implemented slice. |
| **Experimental** | Prototype, implementation spike, or bounded harness not presented as a production capability; it may be unwired, partial, or use a test-only backend. | No compatibility or migration guarantee. Behavior, APIs, flags, and state may change or be removed without a deprecation path. | Evaluation and development only. Do not depend on it for production or external automation. Report limitations on the page. |
| **Design** | Proposal, design record, or decision brief. It describes intended behavior and is not evidence of current runtime behavior. | No compatibility expectation; design text is not a runtime contract. If a bounded implementation slice exists, it has its own `Preview` or `Stable` document. | No runtime support. Use for review and planning. Superseded design records become `Historical` or are archived/deleted under the naming policy. |
| **Historical** | Dated evidence, point-in-time analysis, audit record, retired capability note, or superseded record retained for provenance. | Not a current contract and not updated to track behavior. Corrections or follow-up evidence are new dated records. | Not supported as current behavior or procedure. Active docs may link it only as clearly labeled historical evidence. Archive placement follows the naming and archive policy. |
| **Generated** | Mechanically derived from code, a registry, or another source; hand edits are lost on regeneration. | Inherits the compatibility expectations of the contract or source it represents. | Edit the source and regenerate; a source/generated mismatch is a bug. The status line names the source and warns against hand-editing (for example `state-ownership.md` and `qualification-matrix.md`). |

### Mapping from existing docs-home labels

The [docs home](README.md) uses descriptive row labels for navigation. During
migration to canonical labels, map them as follows; after migration the page
`Status:` line and the docs-home row should use the same canonical label.

| Existing docs-home label or wording | Canonical label |
| --- | --- |
| `Current` | `Stable` |
| `Current (...)` where the page is the active authority for that procedure, harness, fixture, or policy | `Stable` with a qualifier naming the document type |
| `Bounded / opt-in`, `Current (bounded)` | `Preview` |
| `Bounded / implementation spike`, `Bounded / opt-in prototype` | `Experimental` |
| `Proposed / design`, including a design that notes a bounded slice exists | `Design` (link the implemented slice; do not label the design `Stable`) |
| `Historical / evidence`, `Historical / analysis`, `Historical / audit inventory` | `Historical` |
| `Generated` | `Generated` |
| `Stale / superseded` | Not a maturity label: archive or delete under the naming policy; if retained for traceability, use `Historical` with the superseded relationship stated |

Illustrative classifications (not a relabeling of those pages): `s3-connector.md`
and `cli-reference.md` are `Stable`; `dataset-replication.md`,
`shared-object-storage.md`, and `disk-pressure.md` are `Preview`;
`broker-adapter.md` and `federated-execution-prototype.md` are `Experimental`;
`producer-disposition-design.md` and `streaming-transfer.md` are `Design`;
`benchmark-baselines.md` and `persistence-classification.md` are `Historical`;
`state-ownership.md` and `qualification-matrix.md` are `Generated`.

## Metadata convention: inline `Status:` line

Use one inline `Status:` line immediately after the document's H1 heading
(a blank line is allowed between them):

```markdown
# Worker input caching

Status: Stable — current implementation contract for the local input cache.

Body text starts here.
```

Choose inline metadata over YAML frontmatter:

- Existing active docs already use a `Status:` line, and the docs home already
  displays a status column; this extends the repository's established pattern
  instead of introducing a second one.
- It is visible in plain Markdown and on GitHub without a frontmatter-aware
  renderer, and it stays next to the title readers see.
- It is simple to review and check with shell/grep and needs no YAML parser or
  new build dependency. Image badges are not used: they add a hosted asset and
  are less accessible and reviewable than text.

Rules:

- Exactly one `Status:` line per capability document, placed directly after
  the H1 as the first metadata line. Use plain text, not bold, code span, or an
  image badge.
- Start with one of the six canonical labels, capitalized exactly as above.
  Add an em dash and a short scope/qualifier sentence when useful:
  `Status: <Label> — <qualifier>.`
- Do not put status metadata only in a table, badge, or prose paragraph. A
  document with an existing free-form `Status:` line keeps its useful scope
  text and changes only the leading label.
- For generated documents name the source:
  `Status: Generated — derived from <source>; do not edit by hand.`
- For historical documents state what they are evidence of and, when
  applicable, what supersedes them. Do not add metadata to frozen archive
  files unless a coordinated archive policy update requires it.
- The page's `Status:` line is authoritative for the page's maturity. The docs
  home status cell must agree with it and may add a short parenthetical
  qualifier.

Machine-readable shape used by checks: the first non-empty line after the H1
matching `^Status:[ \t]+(Stable|Preview|Experimental|Design|Historical|Generated)([ \t]+[—-].*)?$`.
The captured label is the maturity; the remaining text is free-form qualifier
prose. Do not use a different spelling or casing for a canonical label.

## Classification, review, and updates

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
6. **Superseded or dated record:** `Historical`; move frozen audit/planning
   material to the engineering archive as required by the naming policy.

Review triggers and required updates:

- **Pull requests that add or change capability docs** update the `Status:` line
  and the matching docs-home row in the same change. Reviewers verify the label
  against code, tests, and the current boundary/qualification records rather
  than trusting the prose alone.
- **Promotion:** `Design` to `Preview` requires a documented bounded slice with
  tests and limits; `Preview` to `Stable` requires the full documented contract
  to be implemented and tested, with any remaining caveats removed or stated as
  out of scope. Link the evidence (tests, qualification records, or
  [feature boundaries](architecture/feature-boundaries.md)).
- **Demotion or retirement:** changing `Stable` to a lower label or `Historical`
  needs maintainer review and an explicit note about what changed, any
  deprecation/migration path, and updated inbound links. Do not silently leave
  a stable claim pointing at retired behavior.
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

## Use by docs/README and automated checks

- **Docs home:** the [docs home](README.md) status legend is the reader-facing
  summary of these labels. Every linked capability row uses the canonical label
  (plus an optional qualifier) matching the page `Status:` line. Design rows
  must be clearly separated from current behavior, and generated rows should
  note that the source is authoritative.
- **Existing gates:** all Markdown remains subject to the terminology guard
  (`scripts/check-terminology.sh`) and the naming/archive rules; changed or
  newly added docs must have resolving relative links. The lifecycle/state
  policy gate (`scripts/check-lifecycle-docs-policy.sh --static-only`) checks
  its fixed document set. New docs must not add credentials, private endpoints,
  or personal data per the public/private boundary.
- **Metadata checks:** an automated check can locate the inline `Status:` line
  with the pattern above, reject missing/unknown/duplicate labels on capability
  docs, require a named source for `Generated`, verify that docs-home rows
  match page labels, and flag `Design` pages cited as current authority. The
  archive is exempt. Until a full-tree metadata check is wired into CI, use
  this convention in review and keep checks additive so un-migrated legacy
  status lines do not turn existing docs into failures.

## Related documents

- [Sandman documentation home](README.md)
- [Documentation style and navigation guide](contributing/documentation-style-and-navigation.md)
- [Naming and engineering-archive policy](naming-and-archive-policy.md)
- [Public/private boundary policy](contributing/public-private-boundary.md)
- [Cross-release compatibility matrix](reference/compatibility.md)
- [JSON output and scripting contracts](reference/json-contracts.md)
- [Feature boundaries](architecture/feature-boundaries.md)
- [Evidence and qualification levels](contributing/qualification-levels.md)
- [Docs tree reachability audit](audits/docs-tree-reachability-audit.md)
