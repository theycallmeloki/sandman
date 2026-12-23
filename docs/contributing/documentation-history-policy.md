# Documentation history and archive policy

Status: Stable — active policy for separating current documentation from
historical records.

This policy defines how Sandman documentation separates **current guarantees**
from **development history**. It complements the
[naming and engineering-archive policy](../naming-and-archive-policy.md), which
governs behavior naming and archive placement, and the
[documentation maturity and metadata conventions](../documentation-conventions.md),
which govern `Status:` labels. Where those documents define names and maturity
labels, this policy defines what belongs in current documentation, what belongs
in history, and how material moves between them.

It applies to tracked Markdown documentation under `docs/`, the root
[`README.md`](../../README.md) and [`CONTRIBUTING.md`](../../CONTRIBUTING.md),
and other tracked documentation pages. Frozen records under
`docs/audits/archive/` follow the freeze rules in sections 2 and 6 and the
[engineering archive index](../audits/archive/README.md).

## 1. Current docs describe current guarantees and behavior

An active document outside the engineering archive states what the product,
API, schema, operator procedure, or contributor workflow does **now**. Write it
in the present tense, update it when behavior changes, and keep it accurate for
the current tree.

- Every current guarantee, contract, default, limit, or required operator step
  has one authoritative active home: a behavior- or contract-named document
  under `docs/`, an ADR for a durable decision, or a generated contract named
  with its source.
- If a reader must rely on a rule to use, operate, qualify, or contribute to
  Sandman, state that rule in the active document. A historical record may not
  be the only place a current requirement exists.
- A stale active claim is a documentation bug. Correct the active document and
  the tests that assert the behavior; do not preserve the obsolete claim as
  history in place.
- Dated provenance that reproducibility genuinely needs — capture date,
  commit, toolchain, observed command result — is allowed in active documents
  when kept neutral and factual under the naming policy. It does not make the
  surrounding page a contract if the page is labeled `Historical`.
- Ownership of each status and evidence fact follows the source model in the
  [documentation conventions](../documentation-conventions.md#authoritative-sources-and-ownership):
  the capability registry and generated support matrix, feature guides, ADRs,
  the qualification registry and evidence, the compatibility policy, scope
  records, and the issue tracker. Other pages link to those sources or generate
  a view from them instead of restating their mutable contents.

The [docs home](../README.md) `Status:` labels and the inline metadata
convention make the authority explicit: `Stable` and `Preview` pages are
current; `Design` pages are proposals; `Historical` pages are evidence or
superseded records, not current behavior.

## 2. Historical records live in the archive or git history

Point-in-time development records are **non-authoritative**. They preserve what
was investigated, observed, decided, or signed off at a particular time, and
they do not promise or define current behavior.

| Record | Destination |
| --- | --- |
| Current guarantees, contracts, procedures, reference material, and durable decisions | Active behavior-named docs under `docs/`, or numbered ADRs under `docs/adr/`. |
| Investigation, audit, verification, recheck, acceptance, planning, sprint, and manual-test evidence that still has traceability or provenance value | [`docs/audits/archive/`](../audits/archive/README.md), using the dated archive layout from the [naming and archive policy](../naming-and-archive-policy.md#5-engineering-archive-boundary). |
| Superseded plans, one-off working notes, and reports with no remaining evidence value | Delete from the tree. Git history and pull requests retain the record. |
| Current, point-in-time repository analyses (for example terminology or reachability inventories) | `docs/audits/*.md` outside `archive/`, descriptive and explicitly non-contractual; supersede or archive them when their findings land or go stale. |
| Designated dated evidence pages already listed in the docs home (for example benchmark baselines or qualification evidence) | Retained at their documented paths with a `Historical` status; they are evidence pages, not current contracts and not a default destination for new investigation records. |

Archive records are frozen: preserve their dates, reviewed commits, observed
results, and historical labels as evidence. Do not rewrite an archived record
to track new behavior. Corrections and follow-up evidence are new dated
records. The [public/private boundary](public-private-boundary.md) applies to
the archive as well as to active docs; never archive credentials, private
endpoints, customer or business data, or personal data.

### 2.1 Stop creating audit, inventory-of-completed-work, and closure documents

Do not create new numbered or sequentially named audit documents, point-in-time
inventories of completed work, closure or sign-off records, or new numbered
review series under active docs or in the archive just to hold a report. Do not
add another process or policy layer when an existing policy, checklist, ADR, or
release ticket can carry the rule. A review, audit, inventory, closure check,
or investigation is a development activity, not a product surface:

1. If the work changes behavior, update the owning active behavior or contract
   document and its tests.
2. If it settles a durable design choice, record an ADR with behavior-scoped
   `Scope:`/`Related:` text instead of process metadata.
3. If point-in-time evidence is worth keeping, file one dated record in the
   appropriate existing engineering-archive area following the naming policy.
   Do not leave a report in the active reading path.
4. If nothing lasting remains, keep the record in git history and the pull
   request; do not add a permanent document.

A completed-work inventory, closure status list, or summary of a review is
derived state, not authority: the qualification registry, capability support
matrix, feature boundaries, and issue tracker already own it. When a summary
is still useful, generate it from its source or link to the owning source
rather than writing a new page that will drift.

Do not name an active document, heading, or anchor after a review ordinal,
milestone or gate code, finding or batch label, tracker identifier, sprint, or
worktree. Use the behavioral capability or contract name required by the
[naming and archive policy](../naming-and-archive-policy.md#3-development-history-terms-to-remove-from-current-product-surfaces).

## 3. Extract lasting guarantees and ADRs before archiving

When a historical record contains content that still governs current behavior,
extract that content before archiving or deleting the record:

1. **Separate contract from evidence.** Identify invariants, operator
   procedures, defaults, limits, compatibility promises, and regression or
   fixture obligations that still apply. Ignore the review narrative, status
   tracker, worktree provenance, and sign-off trail.
2. **Place the current obligation in its active home.** Put behavior contracts
   in [`correctness-invariants.md`](../architecture/correctness-invariants.md)
   or the owning feature/reference doc; operator steps in the appropriate
   `docs/operations/` procedure; harness, fixture, and qualification rules in
   the owning `docs/contributing/` document; and durable decisions in an ADR
   under `docs/adr/`.
3. **Rewrite in current terms.** State the guarantee in the present tense using
   behavior or contract language. Remove review ordinals, milestone and gate
   codes, finding and batch labels, private tracker identifiers, and temporary
   worktree narration. If the guarantee is executable, update or add the test
   that asserts it in the same change.
4. **Update inbound references atomically.** Update every Markdown link and
   anchor, policy script reference, CI selector, and doc cross-reference that
   pointed at the historical location, as required by the
   [naming policy migration rules](../naming-and-archive-policy.md#6-migration-compatibility-and-exceptions).
   Do not leave duplicate copies of the same current guarantee in both an
   active doc and an archived record.
5. **Archive only the historical remainder.** If the remainder still has
   evidence value, move it into the archive with its historical provenance
   intact. The archived record may link to the active behavior document for
   current behavior; the active document must not depend on the archive record
   to state its guarantee. If no evidence value remains, delete it.

Behavior-named regression and fixture maps that still serve as executable
contracts or policy anchors remain active; they are not archived merely
because they originated during an investigation.

## 4. Link archive records without reintroducing process dependencies

Active documentation may reference the archive only as optional historical
evidence:

- Label the link clearly as archived or historical evidence and say what it
  preserves. Never present an archived record as the authority for a current
  guarantee or procedure.
- State the current guarantee in the active behavior-named document, then link
  there. Pointing a reader to an archived record for a current requirement is a
  documentation bug.
- Do not make an archive path, anchor, or archived assertion a required
  dependency of tests, CI gates, policy scripts, Make targets, release steps, or
  operator procedures. Current requirements live in active docs and executable
  checks.
- Do not reintroduce process labels into active docs as cross-reference keys.
  Refer to current behavior by its active heading or contract name, and use
  neutral factual provenance where reproducibility needs a date, commit, or
  toolchain.
- Keep the archive out of the current navigation path; the docs home and
  contributor indexes link it once as a clearly separated historical archive.
- Every archive move or rename updates inbound links and anchors in the same
  change. Do not add redirect stubs unless the external-link exception in the
  naming policy requires one.

Archive records themselves may retain historical terms and link back to active
documents for current behavior. That is evidence, not an active naming
surface.

## 5. Review rules

Apply these checks to every change that adds or edits documentation:

- [ ] New or changed active content describes current behavior, a contract,
      procedure, or a durable decision in current terms; no current guarantee
      exists only in a historical record.
- [ ] Lasting guarantees were extracted to an active behavior-named document
      or ADR, with executable assertions updated where applicable.
- [ ] No new numbered or sequentially named audit document, review series,
      planning record, sprint narrative, inventory-of-completed-work, or
      closure record was added to active docs, and no new process layer was
      added when an existing policy or ticket carries the rule.
- [ ] Point-in-time investigation, audit, recheck, acceptance, or planning
      records are in the engineering archive or deleted to git history;
      archived records are frozen and follow the dated archive layout.
- [ ] Links to the archive are clearly labeled historical evidence and are not
      required to operate, release, test, or understand current behavior.
- [ ] Active docs contain no newly introduced development-history terminology or
      private tracker identifiers; the terminology guard passes.
- [ ] Relative Markdown links and anchors resolve; moved or renamed paths update
      all inbound references in the same change.
- [ ] `Status:` metadata matches the
      [documentation conventions](../documentation-conventions.md) and the
      matching docs-home row.
- [ ] The [public/private boundary](public-private-boundary.md) holds for both
      the active change and any archive record.
- [ ] Any retained deviation has a recorded exception under section 7.

## 6. Migration rules

- **Move atomically.** A migration extracts normative content to its active
  home, moves or deletes the historical remainder, and updates all inbound
  links, anchors, scripts, and gates in one change. Do not leave old and new
  copies of a guarantee competing for authority.
- **Keep the archive frozen.** Archived evidence is not rewritten into
  behavior-named prose; preserve historical terms, dates, commit SHAs, and
  observed results. Link repair for a file move is the only rewrite applied to
  an existing record. Corrections are new dated records.
- **Prefer deletion over archiving.** Superseded planning text with no
  remaining evidence value is deleted after maintainer review, and its inbound
  links are removed. Git history preserves it.
- **Keep live contracts active.** Regression fixtures, qualification contracts,
  and policy anchors stay active under behavior-based names even when they
  document findings from an earlier investigation.
- **Protect referenced paths.** Do not move a path until every Markdown link,
  code comment, test selector, Make target, CI job, and script reference is
  updated in the same change, per the naming policy. Published links follow the
  compatibility and external-link rules there.
- **Protected documents and gates.** When a migration touches policy-protected
  lifecycle/state documents or their anchors, update
  `scripts/check-lifecycle-docs-policy.sh` and the affected documents together
  and run `scripts/check-lifecycle-docs-policy.sh --static-only`.

## 7. Exception rules

- Exceptions are narrow, maintainer-approved, and recorded under
  [section 6.3 of the naming and archive policy](../naming-and-archive-policy.md#63-exception-rules)
  with the term or path, reason, owner, affected consumers, and removal
  condition. Terminology exceptions also live in
  `scripts/terminology-allowlist.txt`.
- A temporary exception may keep a legacy active path or historical term while
  a migration is in progress. It never makes a historical record authoritative
  for current behavior and is removed when its owning migration lands.
- Designated historical-evidence pages already listed in the docs home may
  remain active with a `Historical` status. This is not a precedent for adding
  new investigation, recheck, sprint, or audit records outside the archive.
- Exceptions never permit credentials, private endpoints, customer or business
  data, personal data, or private tracker identifiers anywhere in the
  repository, active or archived.
- Reviewers reject requests to preserve a new process artifact in active docs
  when the lasting content can be extracted to an active contract or ADR and
  the remaining evidence can be archived or left to git history.

## 8. Related documents

- [Sandman documentation home](../README.md)
- [Naming and engineering-archive policy](../naming-and-archive-policy.md)
- [Documentation maturity and metadata conventions](../documentation-conventions.md)
- [Engineering archive index](../audits/archive/README.md)
- [Public/private boundary policy](public-private-boundary.md)
- [Correctness invariants](../architecture/correctness-invariants.md)
- [Contributing guide](../../CONTRIBUTING.md)
