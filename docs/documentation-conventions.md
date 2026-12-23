# Documentation conventions

Status: Stable — single authoritative documentation policy for audience,
placement, naming, maturity, history, navigation, and generated docs.

This convention governs tracked documentation under `docs/`, the root
[`README.md`](../README.md), [`CONTRIBUTING.md`](../CONTRIBUTING.md), and
[`SECURITY.md`](../SECURITY.md), checked-in example READMEs, and documentation
embedded in scripts or workflows. It applies to current product, operator,
reference, and contributor pages; frozen records under `docs/audits/archive/`
follow the archive rules below.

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
| `docs/audits/archive/` | Frozen historical evidence only; see [engineering archive](audits/archive/README.md). |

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
  [docs/connectors/README.md](connectors/README.md); archived records are
  indexed only from the [engineering archive index](audits/archive/README.md).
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
  checker. Frozen archive prose keeps its original anchors, but relative file
  targets in archive Markdown must resolve; repair only the file target when a
  file moves.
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
| What qualification level and evidence does a feature have? | [`docs/qualification-registry.json`](qualification-registry.json) for the recorded level; [`docs/contributing/qualification-evidence.md`](contributing/qualification-evidence.md) and the archive for dated supporting evidence | [`qualification-matrix.md`](contributing/qualification-matrix.md) and `qualification-matrix.json` are generated from the registry. Dated evidence is supporting detail, never the status source. |
| What compatibility promise, support window, and migration path apply? | [`compatibility-support-policy.md`](contributing/compatibility-support-policy.md) and [`compatibility.md`](reference/compatibility.md) | Capability pages link to the policy instead of restating windows or version rules. |
| What is deferred, planned, or currently being worked on? | [`scope-deferrals.md`](architecture/scope-deferrals.md), [`feature-boundaries.md`](architecture/feature-boundaries.md), and [`expansion-priorities.md`](architecture/expansion-priorities.md) for scope; the issue tracker for work item state, assignment, and acceptance | Issues record transient work status and are not durable authority for current behavior. Land durable outcomes in the owning contract, ADR, or registry and close the issue; do not mirror issue state into Markdown. |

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
carries one of the maturity labels below. Frozen records under
`docs/audits/archive/` are exempt from adding metadata; they remain
`Historical` evidence.

Every capability document carries exactly one label. Do not claim a higher
maturity than the weakest major surface the page describes; if a page mixes
current behavior with a larger proposal, label its primary subject and state
the boundary explicitly, or split the document.

| Label | Meaning | Compatibility expectation | Support and use expectation |
| --- | --- | --- | --- |
| **Stable** | Implemented current behavior, authoritative contract, or active policy for its stated scope. It is the default or recommended path unless the page limits it. | Documented interfaces, flags, schemas, and state follow the applicable compatibility rules in [compatibility.md](reference/compatibility.md) and [json-contracts.md](reference/json-contracts.md). Breaking changes require the repository's normal versioning, deprecation, migration, and documentation-update handling. | Regressions are ordinary bugs. Safe to rely on for automation and operator procedures within the documented scope. Tests and docs should match running behavior. |
| **Preview** | Implemented but bounded, opt-in, or incomplete relative to a larger design. The page must state the implemented slice, configuration/opt-in gate, and remaining limitations. | The documented slice is a real contract and should remain usable, but it may change as the capability stabilizes. Breaking changes in the slice need an explicit release note, migration guidance where feasible, and updated docs/tests. Deferred parts of the design carry no compatibility promise. | Usable with the documented caveats and opt-in requirements. Not a claim that the full design or qualification ladder is complete. Link the current boundary/design record and the implemented slice. |
| **Experimental** | Prototype, implementation spike, or bounded harness not presented as a production capability; it may be unwired, partial, or use a test-only backend. | No compatibility or migration guarantee. Behavior, APIs, flags, and state may change or be removed without a deprecation path. | Evaluation and development only. Do not depend on it for production or external automation. Report limitations on the page. |
| **Design** | Proposal, design record, or decision brief. It describes intended behavior and is not evidence of current runtime behavior. | No compatibility expectation; design text is not a runtime contract. If an opt-in implementation exists, it has its own `Preview` or `Stable` document. | No runtime support. Use for review and planning. Superseded design records become `Historical` or are archived/deleted under this policy. |
| **Historical** | Dated evidence, point-in-time analysis, audit record, retired capability note, or superseded record retained for provenance. | Not a current contract and not updated to track behavior. Corrections or follow-up evidence are new dated records. | Not supported as current behavior or procedure. Active docs may link it only as clearly labeled historical evidence. Archive placement follows the archive boundary below. |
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
  applicable, what supersedes them. Do not add metadata to frozen archive
  files unless a coordinated archive policy update requires it.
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
6. **Superseded or dated record:** `Historical`; move frozen audit/planning
   material to the engineering archive as required below.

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

## Behavior-based naming

Name a current product surface by what it does, what contract it implements,
or which release/protocol version it belongs to. Do not name current product
surfaces after the development process that produced them: audit rounds,
milestone or gate codes, bead/issue IDs, sprints, batches, prompts, worktrees,
or individual contributors' task labels. This applies to files, docs,
headings, anchors, code, tests, benchmarks, fixtures, schemas, testdata, the
`Makefile`, CI job/step names, scripts, and published-contract notes.

Two questions decide the case:

1. Would a user, operator, or new contributor who never saw the planning
   process understand the name from the running product or contract? If not,
   rename it.
2. Does the term describe runtime behavior, a product contract, or an external
   version, or does it describe how the team organized the work? Keep or
   create the first; archive or remove the second.

What may be named and protected when sweeping repository-wide:

- **Allowed naming:** numbered ADR paths and decision titles; release tags,
  API paths, schema/protocol versions, persisted paths, CLI flags, and
  environment variables; product audit semantics (mutation audit trail,
  promotion audit manifest and audited override, federation bounded audit,
  identity/security audit stream, backup-schedule audit, document-intelligence
  audit chain); regression assertions named after the invariant or scenario;
  product domain terms and proper names (job phase, worktree checkout, data
  batch, priority tiers, image formats, connector/cloud product names); and
  neutral factual provenance such as dates, commit SHAs, and toolchain
  versions.
- **Protected terms:** `sandman-<word>` product and artifact names
  (`sandman-worker`, `sandman-threat-model`, `sandman-qualification`, release
  asset names); product audit semantics; fixture payload strings and domain
  tokens that only look process-like; release/API/schema/protocol versions,
  wire field names, CLI flags, environment variables, persisted state paths,
  and schema identifiers; and historical records inside `docs/audits/archive/`.
  Never rename a published product identifier in a terminology sweep.
- **Automated guard:** [`scripts/check-terminology.sh`](../scripts/check-terminology.sh)
  checks active Markdown and non-test Go product strings for development-history
  terminology and runs inside
  [`scripts/check-lifecycle-docs-policy.sh`](../scripts/check-lifecycle-docs-policy.sh).
  Its exceptions are scoped path/term-class rows with rationale, owner, and
  removal condition in
  [`scripts/terminology-allowlist.txt`](../scripts/terminology-allowlist.txt).
  Do not duplicate the pattern lists in prose; update the checker and
  allowlist when a rule changes.

## Current documentation and historical records

Active documentation states what the product, API, schema, operator
procedure, or contributor workflow does **now**. Write it in the present tense,
update it when behavior changes, and keep it accurate for the current tree.

- Every current guarantee, contract, default, limit, or required operator step
  has one authoritative active home: a behavior- or contract-named document
  under `docs/`, an ADR for a durable decision, or a generated contract named
  with its source. A historical record may never be the only place a current
  requirement exists.
- A stale active claim is a documentation bug. Correct the active document and
  the tests that assert the behavior; do not preserve the obsolete claim as
  history in place.
- Dated provenance that reproducibility genuinely needs (capture date, commit,
  toolchain, observed command result) is allowed in active documents when kept
  neutral and factual. It does not make the surrounding page a contract if the
  page is labeled `Historical`.
- The [docs home](README.md) `Status:` labels and inline metadata make authority
  explicit: `Stable` and `Preview` pages are current; `Design` pages are
  proposals; `Historical` pages are evidence or superseded records.

### Engineering-archive boundary

Point-in-time development records are **non-authoritative**; they preserve
what was investigated, observed, decided, or signed off at a particular time.

| Record | Destination |
| --- | --- |
| Current guarantees, contracts, procedures, reference material, and durable decisions | Active behavior-named docs under `docs/`, or numbered ADRs under `docs/adr/`. |
| Investigation, audit, verification, recheck, acceptance, planning, sprint, and manual-test evidence that still has traceability or provenance value | [`docs/audits/archive/`](audits/archive/README.md), using `<era>/<artifact>[-<YYYY-MM-DD>].md` with a date for dated captures, rechecks, or findings. |
| Superseded plans, one-off working notes, and reports with no remaining evidence value | Delete from the tree; git history and pull requests retain them. |
| Current, point-in-time repository analyses (for example terminology or reachability inventories) | `docs/audits/*.md` outside `archive/`, descriptive and explicitly non-contractual; supersede or archive them when findings land or go stale. |
| Designated dated evidence pages already listed in the catalogue or docs home (for example benchmark baselines or qualification evidence) | Retain at their documented paths with a `Historical` status; they are evidence pages, not current contracts and not a destination for new investigation records. |

Archive records are frozen: preserve their dates, reviewed commits, historical
labels, observed results, worktree paths, and private-tracker references as
evidence. Do not rewrite an archived record to track new behavior. Corrections
and follow-up evidence are new dated records. The [public/private
boundary](contributing/public-private-boundary.md) applies to the archive as
well as active docs: never archive credentials, private endpoints, customer or
business data, or personal data.

### What belongs in the archive

- Point-in-time audit evidence: earlier audit scope, verification,
  recheck, acceptance, and sign-off records after any still-binding operator
  procedure has been extracted to a current behavior-named document.
- Planning and process records: README migration plans, implementation/test
  matrices and prompt scaffolding from design records, sprint/milestone maps,
  and manual testing findings.
- Dated raw evidence with temporary or worktree-specific provenance, including
  benchmark capture caveats and qualification captures that cannot be made
  neutral without losing their meaning.

### What must not be archived

- Normative invariants, contracts, operator procedures, release gates, or
  regression fixture maps that still govern current behavior. Extract the
  content into a current behavior-named document first, then archive the
  historical remainder.
- Active code, tests, schemas, qualification registries, and CI gates. Rename
  them in place; do not move product surfaces to the archive.
- Duplicate or superseded planning text with no remaining evidence value.
  Delete it after maintainer review instead of archiving it, and remove its
  inbound links.

### Stop creating audit, closure, and completed-work documents

Do not create new numbered or sequentially named audit documents,
point-in-time inventories of completed work, closure or sign-off records, or
new numbered review series under active docs or in the archive just to hold a
report. Do not add another process or policy layer when an existing policy,
checklist, ADR, or release ticket can carry the rule.

1. If the work changes behavior, update the owning active behavior or contract
   document and its tests.
2. If it settles a durable design choice, record an ADR with behavior-scoped
   `Scope:`/`Related:` text instead of process metadata.
3. If point-in-time evidence is worth keeping, file one dated record in the
   appropriate existing engineering-archive area following the layout above.
   Do not leave a report in the active reading path.
4. If nothing lasting remains, keep the record in git history and the pull
   request; do not add a permanent document.

A completed-work inventory, closure status list, or summary of a review is
derived state, not authority: the qualification registry, capability support
matrix, feature boundaries, and issue tracker already own it. When a summary
is still useful, generate it from its source or link to the owning source
rather than writing a new page that will drift.

### Extract lasting guarantees before archiving

1. **Separate contract from evidence.** Identify invariants, operator
   procedures, defaults, limits, compatibility promises, and regression or
   fixture obligations that still apply. Ignore the review narrative, status
   tracker, worktree provenance, and sign-off trail.
2. **Place the current obligation in its active home.** Put behavior contracts
   in [`correctness-invariants.md`](architecture/correctness-invariants.md) or
   the owning feature/reference doc; operator steps in the appropriate
   `docs/operations/` procedure; harness, fixture, and qualification rules in
   the owning `docs/contributing/` document; and durable decisions in an ADR
   under `docs/adr/`.
3. **Rewrite in current terms.** State the guarantee in the present tense using
   behavior or contract language. If the guarantee is executable, update or add
   the test that asserts it in the same change.
4. **Update inbound references atomically.** Update every Markdown link and
   anchor, policy script reference, CI selector, and doc cross-reference that
   pointed at the historical location. Do not leave duplicate copies of the
   same current guarantee in both an active doc and an archived record.
5. **Archive or delete only the historical remainder.** If the remainder still
   has evidence value, move it into the archive with its provenance intact. The
   archived record may link to the active behavior document for current
   behavior; the active document must not depend on the archive record to state
   its guarantee. If no evidence value remains, delete it.

Behavior-named regression and fixture maps that still serve as executable
contracts or policy anchors remain active; they are not archived merely
because they originated during an investigation.

### Linking archive records

- Label the link clearly as archived or historical evidence and say what it
  preserves. Never present an archived record as the authority for a current
  guarantee or procedure. Pointing a reader to an archived record for a current
  requirement is a documentation bug.
- Do not make an archive path, anchor, or archived assertion a required
  dependency of tests, CI gates, policy scripts, Make targets, release steps,
  or operator procedures. Current requirements live in active docs and
  executable checks.
- Do not reintroduce process labels into active docs as cross-reference keys.
  Refer to current behavior by its active heading or contract name, and use
  neutral factual provenance where reproducibility needs a date, commit, or
  toolchain.
- Keep the archive out of the current navigation path; the docs home links it
  once as a clearly separated historical section.
- Do not create redirect stubs for archived files unless an external-link
  exception below requires one.

### Migration, renames, and compatibility

Renames are atomic across callers: make the archive moves, normative-doc
renames and policy anchors, subject/comment labels, test renames, Make/CI/
benchmark renames, and residual process names in one coordinated change, not
independent find-and-replace passes.

- **Docs and anchors:** update every Markdown link and heading anchor, code
  comment, script, and doc cross-reference in the same change. When a
  lifecycle/state or correctness doc or its anchors change, update
  [`scripts/check-lifecycle-docs-policy.sh`](../scripts/check-lifecycle-docs-policy.sh)
  and the affected docs together and run `scripts/check-lifecycle-docs-policy.sh --static-only`.
- **Tests and selectors:** rename test files/functions together with the
  `Makefile` `-run` regexes, `.github/workflows/*.yml` selectors, and docs that
  name them. Keep the behavior covered by the test unchanged.
- **Make targets and CI jobs:** rename targets and jobs with every caller in
  `Makefile`, workflows, `scripts/release-check.sh`, and docs. A CI job rename
  can change a branch-protection/required-check name; coordinate with the
  maintainer and record the old-to-new mapping in the change.
- **Schemas, testdata, and generated artifacts:** change emitters, JSON
  fields, testdata, test assertions, and docs atomically. When
  `docs/qualification-registry.json` or its paths change, regenerate
  `docs/qualification-matrix.json`/`.md` and pass
  `scripts/qualification-matrix.sh --check`. Keep testdata and
  [`compatibility-binary-matrix.md`](contributing/compatibility-binary-matrix.md)
  aligned with the compatibility result schema.
- **Benchmarks and budgets:** rename the benchmark function, workloads,
  artifact filenames, budget YAML (`scripts/benchmark-budgets/*.yaml`),
  scripts, docs, and anchors together; preserve date/commit/toolchain
  provenance as metadata or an archive record.

Compatibility rules for moves and renames:

- **Published product contracts:** never let a terminology sweep rename release
  tags, API/JSON wire fields, CLI flags, environment variables, persisted state
  paths, or schema versions. If a product identifier must change, use a separate
  change with compatibility/deprecation handling.
- **External consumers of machine-readable files:** additive fields and a
  documented deprecation window are preferred; otherwise bump the schema or
  artifact version. Internal testdata/scripts and the external surface must move
  in the same reviewed change.
- **External links and references:** git history and old tags keep old paths.
  For a moved path known to be published outside the repository, record the
  inbound reference and either coordinate the migration or keep a minimal
  pointer at the old path until the next release, with a removal condition.
- **External issue references:** keep a non-Sandman issue/PR reference only when
  the destination is public, stable, and explains product behavior; otherwise
  replace it with the behavioral rationale.
- **Archived evidence:** historical SHAs, dates, worktree paths, round labels,
  and bead IDs in `docs/audits/archive/` are data, not active naming, and are
  not compatibility-rename candidates. Keep raw qualification captures'
  required path/shape fields intact unless a neutral replacement preserves the
  claim.

### Exceptions

A development-history term may remain in an active product surface only as a
written, maintainer-approved exception. Valid reasons are limited to:

1. A published external contract or link that cannot change in this release.
2. A temporary migration window where a policy script, CI required check, or
   test selector still requires the literal old string.
3. Literal fixture/test data or a protected product domain term.
4. A product feature name that merely collides with a process token.

Each exception records the exact term or path, the reason, the owner, the
affected consumers, and the removal condition or date. Terminology exceptions
live in `scripts/terminology-allowlist.txt`; the remaining path exception for
frozen archive evidence is:

| Term/path | Scope | Reason | Owner | Removal condition |
| --- | --- | --- | --- | --- |
| Historical archive terms | `docs/audits/archive/**` | Frozen engineering evidence, not active naming | repository maintainer | Permanent (archive is exempt from active naming sweeps) |
| Policy definition | `docs/documentation-conventions.md` | Defines documentation naming, history, and archive rules | repository maintainer | Permanent (policy definition) |

Exceptions never permit credentials, private endpoints, customer or business
data, personal data, or private tracker identifiers anywhere in the repository,
active or archived.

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

Run the checks that cover the files you changed and report the exact commands
and results:

```sh
scripts/check-lifecycle-docs-policy.sh --static-only   # links, anchors, terminology
scripts/check-lifecycle-docs-policy.sh                  # plus Go sync/alignment guards
scripts/check-markdown-links.sh
scripts/check-terminology.sh
scripts/documentation-catalogue.sh --check

scripts/check-markdown-links-test.sh                    # checker self-tests
scripts/check-terminology-test.sh
scripts/check-lifecycle-docs-policy-test.sh
scripts/check-binary-install-docs.sh

make check-qualification-registry                      # when registry/matrix changes
scripts/qualification-matrix.sh --check
scripts/release-hygiene.sh                             # public/private boundary
scripts/secret-scan.sh --tree
```

See [`release-qualification.md`](contributing/release-qualification.md) for the
full gate inventory and CI wiring, and
[`link-checking.md`](contributing/link-checking.md) for diagnosing link or
anchor failures.

## Review checklist

Apply to every change that adds, renames, moves, or edits documentation or a
current product surface:

- [ ] New or changed active content describes current behavior, a contract,
      procedure, or a durable decision in current terms; no current guarantee
      exists only in a historical record.
- [ ] The page is in the matching reader-journey directory, linked from the
      docs home or owning landing index, and its `Status:` label agrees with
      the docs home and the actual behavior.
- [ ] Lasting guarantees were extracted to an active behavior-named document
      or ADR, with executable assertions updated where applicable.
- [ ] No new numbered or sequentially named audit document, review series,
      planning record, sprint narrative, inventory-of-completed-work, or
      closure record was added, and no new process layer was added when an
      existing policy or ticket carries the rule.
- [ ] Point-in-time investigation, audit, recheck, acceptance, or planning
      records are in the engineering archive or deleted to git history;
      archived records are frozen and follow the dated archive layout.
- [ ] Links to the archive are clearly labeled historical evidence and are not
      required to operate, release, test, or understand current behavior.
- [ ] Files, docs, headings, anchors, tests, benchmarks, targets, CI jobs,
      scripts, and schema/test fields describe behavior, capability, contract,
      or version; no development-history terminology or private tracker
      identifiers were added; the terminology guard passes.
- [ ] Product audit semantics, release/API/schema versions, ADR numbering, and
      protected product terms are preserved.
- [ ] Renames update every inbound Markdown link and anchor, code comment,
      test selector, Make target, CI job, script, and generated artifact in the
      same change.
- [ ] No product wire/version/state/flag identifier changed; externally
      consumed JSON/docs/CI-check names have an additive migration,
      coordinated update, or recorded exception.
- [ ] Relative Markdown links and anchors resolve; generated pages were
      regenerated from their sources; the relevant checks above pass.
- [ ] The [public/private boundary](contributing/public-private-boundary.md)
      holds for active changes and any archive record: no credentials, private
      endpoints, customer or business data, or personal data.
- [ ] Any retained exception has an owner, reason, affected consumers, and
      removal condition recorded above or in the terminology allowlist.

## Related documents

- [Sandman documentation home](README.md)
- [Generated documentation catalogue](reference/documentation-catalogue.md)
- [Internal Markdown link and anchor checking](contributing/link-checking.md)
- [Public/private boundary policy](contributing/public-private-boundary.md)
- [Correctness invariants](architecture/correctness-invariants.md)
- [Cross-release compatibility matrix](reference/compatibility.md)
- [JSON output and scripting contracts](reference/json-contracts.md)
- [Feature boundaries](architecture/feature-boundaries.md)
- [Engineering archive index](audits/archive/README.md)
- [Contributing guide](../CONTRIBUTING.md)
