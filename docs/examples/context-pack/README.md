# Context-pack example: decision, fix, convention, and resolve

Status: Example — runnable spike for task-scoped context resolution over the v2 context-pack contract.

This directory is a small neutral pack that shows the Potpie-style record
types layered on existing context-pack primitives, plus the deterministic
`context resolve` spike. It adds no new storage, service, embedding model, or
graph database.

## What is in the pack

```
context-pack/
  pack.json           context/v1, component/decision/fix/convention types, requireSources: true
  terms.json          resolve and source-reference terms (both sourced)
  relations.json      governs, depends_on, owned_by declarations
  requirements.json   component test count and owner relation checks
  claims/*.json       graded claims on the decision, fix, and convention records
  observations/*.md   evidence files bound by the claims
  subjects/*.json     component, decision, fix, and convention subject records
```

- **Decision / fix / convention records** are ordinary subject records whose
  `type` is `decision`, `fix`, or `convention`. Their `relations.governs`
  entries point at the component subjects they govern. Their rationale or rule
  is a graded pack claim with a `source` and an evidence/definition binding, so
  it can go `stale` or `revoked` through the existing `claims verify` path
  instead of living forever as prose.
- **Required sources** are enabled with `"requireSources": true`. All terms
  have a source; `component.export` intentionally records a test count with an
  empty source so coverage shows a named `missing` gap with reason
  `source reference is required` rather than silently trusting the number.
- **Relations** connect records to governed components: the decision and fix
  govern `component.resolve`, the convention governs `component.context` and
  `component.export`, and `component.resolve` depends on `component.context`.
  A two-hop resolve from `component.resolve` therefore reaches the convention
  through the dependency edge.

## Try it

From the repository root:

```sh
go run . context validate --pack docs/examples/context-pack
go run . context claims verify --pack docs/examples/context-pack --json
go run . context resolve --pack docs/examples/context-pack --query "resolve source" --as-of 2027-01-01
go run . context resolve --pack docs/examples/context-pack --subject component.resolve --as-of 2027-01-01 --json
go run . context coverage --pack docs/examples/context-pack \
  --subject docs/examples/context-pack/subjects/component.export.json --as-of 2027-01-01
```

`sandman context resolve` matches query keywords against subject ids, record
strings, and claim values, adds named `--subject` seeds, follows subject
relations up to two hops, and returns decisions/fixes/conventions grouped with
their claims, verified state, source references, and gaps. See
[context-packs.md](../../guides/context-packs.md#task-scoped-resolve) for the
contract and ordering rules.

## Spike assessment

Tested against this repository's own history and docs: 1,202 commits, 285
commit subjects containing "fix", and 25 ADRs under `docs/adr/`.

**What works well**

- The mechanism is small and honest: decision/fix/convention need no new
  schema, and reusing graded pack claims means rationale freshness, revocation,
  and evidence drift work through the existing evaluator and `claims` CLI/MCP
  tools.
- Deterministic selection and ordering are easy to reason about and test:
  named seeds, keyword score, relation traversal, source refs, and named gaps
  all have stable order with no network or model dependency.
- `requireSources` makes the "every fact names its source" rule enforceable
  offline and turns omission into a settleable gap instead of a convention.
- Pre-task resolve is most useful for a handful of stable, cross-cutting
  conventions and decisions attached to a component (for example "verify
  claim bindings on every read" or "no embeddings in the daemon"), and for
  surfacing coverage gaps on governed components.

**Where it is weak or redundant**

- **Git already answers fixes.** In this repository, a fix is normally a
  commit with a descriptive subject and a diff; `git log`/`git blame` gives the
  change and path scope without hand-maintained records. A stored fix record
  duplicates that unless it captures the non-obvious rationale or operational
  consequence that the diff does not. The example's fix rationale is the only
  kind that earns its keep.
- **Keyword matching without embeddings is literal.** Tokens are lowercased
  and punctuation-split, with no stemming: a query for "retries" does not
  match "retry" unless the word appears in the record or claim text. Authors
  must write descriptive record titles/summaries (or synonyms) for discovery
  to work; there is no semantic recall for paraphrased task descriptions.
- **Relation traversal needs curation.** Traversal only follows relation
  entries whose `id` names another loaded subject. Missing, mistyped, or
  stale `governs` links silently reduce results, and on large packs a two-hop
  fan-out can pull in noisy neighbours because relevance is only token count.
  The record `--limit` bounds output but does not improve ranking.
- **Claim bindings are heavy for fast-moving records.** Because claims bind
  pack definition and evidence hashes, editing any bound pack file marks
  claims stale until resealed and re-certified. That is good for durable
  decisions, but friction for conventions that change often.
- **No recording workflow.** Potpie's `record --type fix/decision` has no
  counterpart here yet: creating a record means writing JSON and resealing
  claim hashes by hand.

**Recommendation**

Keep this as a bounded spike/example, not a new product surface with more
machinery. Follow up only if the criteria below are met; otherwise stop after
the spike and keep git/ADRs as the record of fixes and decisions.

**Kill criteria**

1. Resolve without embeddings returns mostly noise on a curated pack of
   roughly 50-100 records (keyword collisions, suffix misses, or two-hop
   fan-out) and pack authors will not maintain keywords/record text.
2. Recording a decision or fix is duplicative: the same thing is already
   answered by `git log`, issue/PR history, or an ADR, and nobody reads the
   pack before a task.
3. The example needs new mechanism beyond #37's relation constraints
   (cardinality, target-type checking, pack-change impact) to be useful, or
   requires an embedding model, graph database, or a new service boundary.

**Follow-up criteria (only if not killed)**

1. Keep relation declarations aligned with the merged #37 validation (`governs`
   targets are type-checked and missing targets are reported); this example
   does not yet opt into cardinality/inverse constraints in `relations.json`.
2. Add a small record-authoring path (CLI/agent workflow) only if source refs
   and claim resealing can be automated without a new daemon service; measure
   whether records are actually added during real PRs.
3. Revisit ranking (term synonyms, explicit record keywords, or a better
   deterministic score) only after real packs show measurable noise.

**Manual-finishing gaps in this spike**

- No `record`/write command or agent skill; example records and claims are
  authored by hand. Editing `pack.json`, `terms.json`, `relations.json`,
  `requirements.json`, or an observation requires updating the bound hashes
  and resealing claim `selfHash` values.
- Relation target-type checks are available via the merged #37 validation; this
  example's relations do not yet declare explicit cardinality/inverse fields.
- Keyword matching is exact token overlap; no stemming, fuzzy match, or
  synonym expansion from `terms.json` into subject search (terms appear in
  pack `context_get`, not in resolve matching).
- Resolve loads subject files from the pack directory per call; there is no
  daemon-side index or persistence, which is deliberate for this spike.
