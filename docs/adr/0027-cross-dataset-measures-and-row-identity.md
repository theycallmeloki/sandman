# ADR 0027: Cross-dataset measures and duplication-free row identity for revision evidence

- Status: Proposed (design decision; no evaluator code, contract schema, assessment schema, or state migration is part of this record)
- Date: 2027-01-01
- Scope: Scope decision for declarative cross-dataset metrics in contract
  evaluation, revision comparison, assessment evidence, and operator
  investigation surfaces. It compares no metrics, single-dataset derived
  metrics, and same-repository cross-dataset measures with fixed row identity.
- Related: [`0011-dataset-contracts.md`](0011-dataset-contracts.md),
  [`0009-revision-assessment.md`](0009-revision-assessment.md),
  [`0004-dataset-promotion.md`](0004-dataset-promotion.md),
  [`0010-reverse-provenance-index.md`](0010-reverse-provenance-index.md),
  [`0022-quality-gated-outcomes-and-managed-output-disposition.md`](0022-quality-gated-outcomes-and-managed-output-disposition.md),
  [dataset contracts](../guides/dataset-contracts.md),
  [revision assessment](../guides/revision-assessment.md),
  [dataset analysis](../guides/dataset-analysis.md),
  [revision comparison and promotion](../guides/revision-comparison-and-promotion.md),
  [dataset analysis contracts](../reference/dataset-analysis-contracts.md),
  [revision comparison contracts](../reference/revision-comparison-contracts.md),
  [quality gates](../reference/quality-gates.md),
  [dataset profiling](../reference/dataset-profiling.md),
  [JSON contracts](../reference/json-contracts.md),
  [state ownership](../operations/state-ownership.md),
  [product proposal guardrails](../contributing/product-guardrails.md),
  [feature boundaries](../architecture/feature-boundaries.md),
  [scope and review triggers](../architecture/architecture.md#scope-and-review-triggers),
  [dataset contract schema](../dataset-contract.schema.json),
  [revision assessment schema](../revision-assessment.schema.json).

## Summary and recommendation

Sandman evaluates contracts, profiles, drift, and model-evaluation expectations
over one dataset view at a time. Operators who need a business metric spanning
related datasets (for example revenue from `orders` joined to `line_items`, or
a ratio of two datasets) compute it in a container transform and commit the
result, or run ad hoc SQL outside the contract and revision-evidence model.
Cross-dataset joins are also where fan-out and chasm traps silently multiply
rows and produce wrong aggregates.

This note compares three scopes:

1. **No metrics.** Keep container transforms and ad hoc SQL as the only way to
   compute cross-dataset values; record the row-identity invariant for any
   future aggregation feature.
2. **Single-dataset derived metrics only.** Add declarative aggregate/derived
   measures over one dataset revision, reusing the existing single-dataset
   evaluator and evidence model; do not add relationships or joins.
3. **Same-repository cross-dataset measures with duplication-free row
   identity.** Add declarative measures defined on fixed source-row multisets
   and declared relationships between datasets in one repository, evaluated
   over pinned committed revisions with deterministic evidence.

**Recommendation: adopt option 3's semantics, delivered as a bounded,
read-only, opt-in first slice; do not ship option 2 as a separate intermediate
product surface.** Single-dataset contracts already own view-local checks, and
a new general single-dataset aggregate grammar would create a second
aggregation convention without solving the motivating join. Option 1 remains
the current behavior until a slice implementing option 3 is accepted through
the [product proposal guardrails](../contributing/product-guardrails.md); this
ADR by itself changes no runtime behavior and does not authorize
implementation.

The bounded first slice is limited to same-repository datasets, explicit
pinned commit tuples, strict declarative measure definitions, declared row
keys and functional (many-to-one) relationships, a closed aggregate and
arithmetic set with no SQL or arbitrary code, bounded deterministic
evaluation, and additive read-only evidence. Promotion gating, cross-repo or
replicated/federated measures, wide-table BI queries, and a general SQL
service are explicitly deferred.

## Context: what single-dataset surfaces already own

Current behavior is single-dataset by construction:

- **Dataset contracts** ([ADR 0011](0011-dataset-contracts.md),
  [dataset contracts guide](../guides/dataset-contracts.md)) are immutable,
  versioned declarations of format, schema, compatibility, expectations, and
  drift for one dataset selector. The contract schema already declares
  `primaryKey`, `uniqueKeys`, and `foreignKeys`, but `foreignKeys` is
  explicitly self-referential within one evaluated dataset view; there is no
  cross-dataset relationship declaration. Evaluation is bounded, deterministic,
  and keyed by the contract hash, revision, selector, baseline, evaluator
  version, and options as described in [ADR 0011](0011-dataset-contracts.md).
- **Expectations and drift** include counts, null/duplicate ratios,
  distributions, embeddings, `modelEvaluation`, freshness, schema
  compatibility, and revision-vs-revision drift. Every expectation is computed
  from the parsed records of the resolved single view; truncation and missing
  baselines are explicit evidence rather than silent passes
  ([dataset contracts guide](../guides/dataset-contracts.md),
  [dataset profiling](../reference/dataset-profiling.md)).
- **Revision assessment** ([ADR 0009](0009-revision-assessment.md),
  [revision assessment guide](../guides/revision-assessment.md),
  [revision assessment schema](../revision-assessment.schema.json)) is an
  immutable, write-once decision bound to one terminal producing job and its
  output commit. It references frozen evidence by identity and digest and
  never recomputes evidence at read time. Adding a field is an additive schema
  change under its versioning rules; existing assessments are not rewritten.
- **Revision comparison and investigation**
  ([revision comparison contracts](../reference/revision-comparison-contracts.md),
  [dataset analysis contracts](../reference/dataset-analysis-contracts.md),
  [dataset analysis guide](../guides/dataset-analysis.md)) emit deterministic
  read-only documents with pinned revision identities, closed evidence kinds,
  sorted `gaps[]`, `truncated`, and `complete` fields. Quality, schema, and
  contract-evaluation deltas are already evidence kinds; there is no metric
  evidence kind.
- **Promotion and quality gates**
  ([quality gates](../reference/quality-gates.md),
  [promotion guide](../guides/promotion.md),
  [ADR 0004](0004-dataset-promotion.md)) consume a job's quality report and
  assessment for a single output revision. Nothing evaluates a relationship
  between two datasets' revisions, and Sandman deliberately has no SQL or
  query service, listener, or arbitrary SQL execution surface.

The workaround is therefore a container transform that writes a committed
output (opaque result, duplicated logic, no contract/assessment evidence) or
an ad hoc SQL quality command (engine-specific semantics outside the evidence
model). The gap is real: there is no deterministic, provenance-native
declaration that a metric is evaluated over pinned revisions and surfaced with
the existing gap/truncation honesty rules. The counter-pressure is equally
real: cross-dataset evaluation introduces multi-revision identity, relationship
semantics, and aggregate semantics that can silently produce wrong evidence if
implemented as ordinary join-then-aggregate.

## Duplication-free row identity

Any accepted cross-dataset measure must evaluate against a **fixed row
identity**, following the same relational invariant as Apache Ossie's Layer 2
relational query interface: a measure aggregates a fixed multiset of source
rows identified where the measure is defined; a query's joins, grouping, and
filters cannot change that row identity, and each source row contributes at
most once per output group (`AGG(m)`). Layer 3 query lowering is not in scope;
the invariant is the part compatible with Sandman's evidence model.

### Definitions

- **Source row identity.** A measure is defined over a named source dataset in
  an exact pinned revision `(repo, commit)`. Each source row has a stable
  identity derived deterministically from that revision's resolved view:
  sorted relative path, row ordinal within that file, and the declared key
  columns (`primaryKey` or a named `uniqueKeys` entry from the dataset's
  contract, or an explicit key tuple in the measure definition when no
  contract is bound). The physical `(commit, path, ordinal)` tuple makes each
  row countable once; the declared key validates grain and resolves
  relationships. If a declared key is missing, null where it must be unique,
  or duplicated for a source used by a measure, the evaluation reports an
  explicit row-key gap or failure rather than silently deduplicating rows.
- **Fixed multiset.** A measure declaration fixes its source dataset, revision,
  row identity, aggregation, and optional filter. Every instance of a measure
  in a metric or comparison refers to that same multiset. Relationships are
  used to select or group source rows through declared key predicates; they do
  not re-expand the measure's row multiset.
- **Functional grouping.** For the bounded slice, grouping or dimension
  attribution through a relationship must be functionally determined: each
  qualifying source row maps to at most one output group (a many-to-one path
  from the measure's source grain to the dimension). Relationship filters are
  semijoins: a source row is included once if any related row satisfies the
  predicate. A relationship path that would place one source row into several
  output groups is rejected as an explicit ambiguous-mapping gap; no implicit
  allocation or fan-out rule is invented.
- **Separate measures, late combination.** A derived metric (ratio,
  difference, weighted sum) combines already-aggregated measures at compatible
  group keys. It never combines aggregates computed over a pre-join that
  multiplied rows. Each measure keeps its own source multiset across the
  entire metric tree.
- **Empty and missing groups.** Empty input sets and groups with no
  contributing rows are explicit states. `count` over an empty multiset is a
  defined zero count; aggregates without an identity element (`sum`, `min`,
  `max`, `mean`, ratios with a zero denominator) evaluate to an explicit
  `undefined`/`empty` result unless the declaration states a documented empty
  policy. Missing groups are never emitted as fabricated zero values, and a
  missing, unreadable, or truncated input is a gap, never an empty result.

### Why this prevents fan-out double counting

Consider `orders` with two rows (`order_id` 1 total 100; `order_id` 2 total
50) and `order_items` with three rows for order 1 and one row for order 2.
A conventional join-then-aggregate computes `sum(orders.total)` over four
joined rows, producing `100 + 100 + 100 + 50 = 350` instead of the true
order revenue `150`.

Under fixed row identity, `revenue = sum(orders.total)` is defined on
`orders` with row identity `(orders commit, path, ordinal, order_id)`. The
measure's multiset is always the two order rows. Filtering "orders that
contain product A" is a semijoin over declared relationship
`order_items.order_id -> orders.order_id`: order 1 is selected once and
contributes 100 once. Grouping by a functional order attribute (date or
customer) assigns each order row to exactly one group. Grouping order-grain
revenue by a product-grain dimension is rejected as ambiguous unless an
explicit allocation measure (defined at the appropriate grain) exists; it
cannot silently multiply order rows.

### Why this prevents chasm double counting

A chasm trap occurs when one query joins two independent one-to-many branches
from a central source (for example `orders` to `shipments` and `orders` to
`order_items`) and then aggregates. A single source row appears once per
Cartesian combination of the two branches, so an order total can be summed six
or more times.

With fixed row multisets, `order_revenue` is defined over `orders`,
`shipped_units` over `shipments`, and `item_quantity` over `order_items`.
Each aggregate is computed over its own fixed multiset, and a derived metric
combining them evaluates at a shared functional group key (for example
customer or date) after each measure has been aggregated. The two one-to-many
paths are never joined into one intermediate row set before aggregation, so
neither branch multiplies the other's rows or the central row. A ratio such as
revenue per shipped unit is `AGG(order_revenue) / AGG(shipped_units)`, with a
zero denominator reported as explicit `undefined`, not zero.

### How fixed identity applies to revision evidence

- **Pinned revision tuple.** An evaluation names every source revision by
  immutable `(repo, commit)` identity, resolved once at request time. The
  evaluation key is the hash of the canonical measure definition, the sorted
  pinned revision identities, the evaluator version, and any explicit options.
  Re-evaluating unchanged inputs produces byte-identical evidence; changing a
  source revision produces a different key and a new document.
- **Identity is frozen in the document.** Evidence records the definition
  hash, pinned revisions, resolved row counts (`inspected`, `qualifying`,
  `excluded`), per-group values or explicit states, `gaps[]`, `truncated`, and
  `complete`, matching the existing deterministic JSON conventions. Row
  identity is evaluated from the pinned revisions, so a later branch move,
  companion revision, or different query filter cannot change an already
  recorded result. Old evidence remains bound to the revision tuple it
  described and is never silently recomputed.
- **Deterministic bounds and honest gaps.** Evaluation enforces bounded
  files, rows, bytes, and time and emits explicit gaps for exhausted bounds,
  unavailable revisions, missing/duplicate keys, unsupported definitions, and
  ambiguous relationships. A truncated evaluation does not present a partial
  aggregate as a complete value and cannot claim a passing result.
- **Additive surfaces only.** Evidence is derived, immutable once written (or
  deterministically recomputable under its key), and exposed as an additive
  read-only surface in comparison and investigation. It does not mutate
  contracts, existing quality reports, or immutable revision assessments; a
  persisted assessment may later reference it by identity and digest as an
  additive evidence anchor, never as a read-time recomputation.

## Option comparison

| Dimension | (a) No metrics | (b) Single-dataset derived metrics only | (c) Same-repo cross-dataset measures |
| --- | --- | --- | --- |
| Solves orders + line-items / ratio workload | No; remains transform or ad hoc SQL | No; still requires an upstream joined output | Yes, when relationships and row identity are correctly declared |
| Fan-out / chasm risk inside Sandman | None in Sandman (operator code owns it) | No joins, so no fan-out; risk remains in upstream transforms | Prevented only if fixed row identity and functional relationship semantics are enforced; otherwise worse than ad hoc SQL because wrong values look authoritative |
| Reuses existing single-dataset surfaces | Yes | Yes: contracts, expectations, evaluator bounds, assessment/report evidence | Reuses contracts for key validation, revision resolution, comparison evidence envelope, and gap/truncation conventions; requires new relationship and measure evaluation |
| New trust/security surface | None | Untrusted declarative document evaluated in-process; no new listener or code execution | Same, plus reading multiple pinned same-repo views; bounded evaluator; no SQL engine, arbitrary code, network, or filesystem access beyond existing resolved views |
| Compatibility and migration cost | None | Additive contract version/schema fields; no state root if evaluation stays derived | New measure definition model, evaluator, evidence document/version, and possibly a new state root or committed artifact convention; existing schemas additive or unchanged; needs state ownership/migration decisions if persisted |
| Evidence model fit | No metric evidence; opaque outputs | Fits contract evaluation records naturally per revision | Spans multiple revisions from potentially different producers, so attachment to per-job assessment is indirect; comparison/investigation keyed by revision tuple is the natural first surface |
| Promotion/quality gating | N/A | Could gate a revision on its own contract, similar to expectations | Gating couples a destination revision to companion revisions; requires separate policy design and is not safe to add implicitly |
| Relative scope | Zero | Medium, but creates a parallel aggregation surface not asked for | Larger; bounded slice must be narrow to avoid becoming a query engine |

### (a) No metrics

Keep computation in container transforms or quality commands and record the
duplication-free row-identity invariant for any future aggregation feature.

- **Strengths:** Preserves Sandman's scope boundary as a pipeline/revision
  system rather than a BI or query service; no new schema, evaluator, state
  root, qualification ladder, or trust surface. Operators retain full
  expressiveness in transforms for arbitrary business logic, and there is no
  risk that declarative semantics mislead about fan-out.
- **Weaknesses:** Cross-dataset logic remains duplicated across pipelines and
  invisible to contract/drift/journey/assessment evidence; ad hoc SQL
  semantics outside the evidence model persist; the same invariant must be
  re-derived if aggregation is later added.
- **When adequate:** If maintainers decide metrics are not a product surface,
  this ADR still records the invariant so a future aggregation implementation
  cannot ship join-then-aggregate semantics by accident.

### (b) Single-dataset derived metrics only

Add declarative aggregate and derived measures over one dataset revision (for
example sum/mean/count-distinct over declared columns, ratios of aggregates),
evaluated by the existing single-dataset contract evaluator and bound to
contract evaluation/assessment evidence.

- **Strengths:** Bounded and deterministic; reuses existing parsed-record
  evaluation, limits, baseline hashes, and evidence integration. Fixed row
  identity is trivial because there is exactly one row multiset, though the
  evaluator still needs an explicit row-identity and null/empty policy.
  Additive schema evolution is straightforward.
- **Weaknesses:** Does not satisfy the motivating cross-dataset workload; an
  upstream transform must still join datasets and can still double-count
  before Sandman sees the output. It also introduces a second declarative
  aggregation grammar alongside existing expectations (`recordCount`,
  `modelEvaluation`, distribution statistics), with overlap and ambiguity
  about which surface owns a derived value. Building it first risks locking a
  syntax that cross-dataset measures later have to supersede.
- **Verdict:** Not recommended as a separate milestone. Reuse its single-view
  measure calculations inside option 3's source evaluation where they overlap,
  rather than exposing a parallel product surface.

### (c) Same-repository cross-dataset measures with duplication-free row identity

Add strict declarative metric definitions over multiple datasets in one
repository, with explicit row keys and relationships, fixed source multisets,
closed aggregates and arithmetic, pinned-revision evaluation, bounded
deterministic execution, and read-only revision evidence.

- **Strengths:** Solves the stated workload with one declaration reused across
  revisions; makes duplication-free semantics explicit instead of relying on
  operator SQL; produces deterministic evidence that can be surfaced in
  comparison and investigation with existing gap/truncation honesty; keeps
  evaluation inside the trusted daemon/worker boundary with no new listener
  or arbitrary code surface. Same-repository scope preserves the existing
  single-authority, immutable-revision model and avoids replication,
  federation, and cross-installation trust questions.
- **Weaknesses:** Much larger than (b): relationships (and cross-dataset key
  validation) do not exist in the current contract model; a metric spans
  multiple revisions, so per-job assessment cannot simply absorb it; a new
  evaluator and evidence document need deterministic limits and
  schema/versioning; definition storage, relationship cardinality, empty/null
  semantics, promotion gating, and qualification all need decisions. A naive
  implementation would reproduce the exact fan-out/chasm bugs the invariant
  exists to prevent, with the added credibility of "contract evidence".
- **Verdict:** Recommended target semantics with a tightly bounded first
  slice; no general BI/query interface or SQL service.

## Recommended bounded first slice

If maintainers accept a slice under the
[product proposal guardrails](../contributing/product-guardrails.md), implement
only the following first slice, opt-in and read-only:

1. **Strict definition document.** A new immutable declarative document (for
   example a versioned strict JSON schema with canonical hash) defines named
   datasets in the same repository (repository + path selector + pinned key
   contract or explicit key columns), named relationships between declared
   keys, and named measures/metrics using a closed deterministic set:
   `count`, `countDistinct`, `sum`, `min`, `max`, `mean` over declared typed
   columns, plus arithmetic/ratio composition of measures with explicit
   null/empty policy. Unknown fields, duplicate keys, unsupported types,
   templates, SQL fragments, and executable code are rejected. Definition
   storage (committed repository artifact versus a new versioned control-plane
   resource) is an open question below; either way, evaluation pins the exact
   definition content hash, and no existing `DatasetContract` schema is
   rewritten. If a definition binds to a dataset contract, its key columns and
   types are validated against that contract; otherwise the definition declares
   them explicitly and evaluation fails closed when they are absent.
2. **Fixed-identity evaluator.** In-process, bounded evaluation over resolved
   immutable views of the same repository's pinned commits (row/file/byte/time
   caps, deterministic sorted-path and row-order traversal, no network, no
   shell, no arbitrary code). Enforce source row identity from the pinned
   revision and declared keys; compute each measure over its fixed multiset;
   use relationship predicates only as semijoins for filtering and only
   functional many-to-one relationships for grouping. Reject ambiguous
   multi-group mappings, missing/duplicate keys, unsupported relationship
   shapes, and truncated inputs with explicit gaps. Produce a canonical
   deterministic result document keyed by definition hash, pinned revision
   tuple, evaluator version, and options, with `gaps[]`, `truncated`, and
   `complete`.
3. **Read-only evidence surface.** Expose evaluation through a read-only API
   and CLI (`GET`/`check` style, no mutation) and add an additive metric
   evidence kind to revision comparison and investigation, with pinned
   source revision ids in `evidence[]` and honest gaps. Do not modify existing
   contract drift reports, quality reports, or immutable assessments in this
   slice; an optional assessment evidence reference is deferred until the
   multi-revision anchor model is accepted. Do not add promotion blocking or
   destination policy in this slice.
4. **Explicit non-goals.** No wide-table/BI query interface, no general SQL
   service or arbitrary SQL execution surface in the daemon, no external BI
   tool integration, no cross-repository or replicated/federated measures, no
   live/uncommitted inputs, no allocation across non-functional
   relationships, no user-defined functions or plugins, no new listener or
   auth path, and no automatic recomputation of existing immutable evidence.

A useful acceptance test for the slice is a checked-in fixture that computes
the orders/line-items revenue example and a chasm example over two branches:
naive join-then-aggregate would differ, while fixed-identity evaluation
matches hand-computed values and reports identical bytes across repeated runs.
Additional deterministic tests cover duplicate/missing row keys, non-functional
grouping rejection, empty and zero-denominator results, truncated bounds, and
unavailable companion revisions.

## Consequences

- **Contract and assessment compatibility:** existing single-dataset contract,
  drift, quality, and assessment documents remain readable and unchanged in
  the bounded slice. New evidence is additive and versioned; if metrics later
  become persisted authoritative state, the root must be declared in
  `internal/stateinventory` and [state ownership](../operations/state-ownership.md)
  regenerated, with migration/backup/retention/reset/GC rules as required by
  the [documentation conventions](../documentation-conventions.md) and
  [product proposal guardrails](../contributing/product-guardrails.md).
- **Evidence trust:** metric evidence is derived, deterministic, and
  rebuildable; a missing record is never treated as passing evidence. It is
  not a substitute for producer assessment, quality gates, or promotion
  validation.
- **Operator outcome:** operators can declare a cross-dataset measure once,
  evaluate it over pinned revisions, and inspect values plus explicit gaps in
  comparison/investigation without running ad hoc SQL; they still use
  container transforms for arbitrary logic, allocation, or external data.
- **Cost and qualification:** implementation requires schema tests, golden
  fixtures, determinism and bound tests, and an explicit qualification level
  and capability-matrix status before any current-quality claim; this ADR is
  design-only (L1 evidence, not runtime behavior).
- **No implicit scope expansion:** this record does not reopen multi-tenant,
  query-service, or BI deferrals, does not add a SQL engine, and does not
  change the trust boundary. A future promotion-gating or cross-repo extension
  needs its own accepted decision.

## Open questions

1. **Definition ownership and storage.** Should metric definitions be
   committed repository artifacts (naturally immutable, versioned by commits,
   no new authoritative state root, but which repository owns a definition
   spanning datasets?) or a new versioned control-plane resource alongside
   contracts (uniform lifecycle, but adds state inventory, backup, migration,
   and binding semantics)? The first slice should choose one; a committed
   artifact minimizes state/migration cost.
2. **Relationship declaration source.** Should cross-dataset keys and
   cardinality come from a new explicit relationship block in the metric
   definition, a future contract extension validated against both sides, or
   imported semantic-model artifacts? The current contract `foreignKeys` is
   self-referential and cannot express these relationships unchanged.
3. **Revision tuple selection.** For a metric evaluated while investigating a
   revision, how are companion dataset revisions chosen: explicit commit ids
   only, same commit-time/lineage-consistent selection, or branch-head
   resolution frozen at request time? Silent ambient branch resolution would
   make evidence non-reproducible, so any resolution must be pinned and
   recorded; explicit pinned commits are the safest first slice.
4. **Evidence attachment and retention.** Should metric results live only in a
   derived cache/response keyed by the evaluation key, or become durable
   evidence referenced by revision assessment/comparison? Assessment is
   per-job and single-output; a multi-revision evidence anchor needs an
   additive schema decision and retention/GC rules.
5. **Relationship cardinality and grouping policy.** The slice permits only
   functional many-to-one grouping and semijoin filtering. Do operators need
   declared allocation or many-to-many bridge semantics later, and if so what
   evidence semantics prevent accidental fan-out?
6. **Null and empty semantics.** Confirm the closed aggregate behaviors for
   null values, empty inputs, zero denominators, and whether any measure may
   explicitly declare zero-on-empty; defaults must remain explicit, not
   inferred.
7. **Promotion and quality gating.** Should cross-dataset metrics ever block
   promotion, and if so which revision/policy owns the result when a companion
   revision changes independently? This is deliberately deferred beyond the
   first slice.
8. **External semantic-model compatibility.** Whether an imported Ossie-style
   semantic model artifact is a definition format, an import-only input, or
   out of scope; Layer 3 wide-table lowering and query interfaces remain
   outside Sandman's product boundary.
9. **Performance and bounds.** What default row/byte/file/time limits and
   sampling prohibitions apply, and whether large evaluations need a worker
   container path (with existing worker trust boundaries) or stay in-process
   bounded.

## Related documents

- [ADR 0011: Versioned dataset contracts, compatibility, expectations, and drift detection](0011-dataset-contracts.md)
- [ADR 0009: Revision assessment](0009-revision-assessment.md)
- [ADR 0010: Reverse provenance index](0010-reverse-provenance-index.md)
- [Dataset contracts and drift](../guides/dataset-contracts.md)
- [Revision assessment and production eligibility](../guides/revision-assessment.md)
- [Dataset analysis: investigate, diff, lineage, and impact](../guides/dataset-analysis.md)
- [Revision comparison contracts](../reference/revision-comparison-contracts.md)
- [Quality gates](../reference/quality-gates.md)
- [Product proposal guardrails](../contributing/product-guardrails.md)
- [Feature boundaries](../architecture/feature-boundaries.md)
- [State ownership](../operations/state-ownership.md)
