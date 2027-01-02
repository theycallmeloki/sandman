# Context packs

Status: Stable — current v2 context-pack contract. A context pack is a small,
versioned description of what a class of subject means, what evidence is
required for it, and what would settle each missing piece. Sandman evaluates a
pack against a subject record and reports coverage, gaps, and the next
actions. It is deterministic, offline, and has no database or model
dependency.

The public repository owns the mechanism, the schema, and the evaluator.
Domain content — a deployment's terms, requirements, thresholds, and settling
actions — lives in that deployment's own pack. A pack is data, not code.

## What it answers

1. What does this subject mean? (`terms.json`)
2. What is it connected to? (`relations.json`)
3. What is required for it? (`requirements.json`)
4. What evidence do we have, with what grade and age? (subject record)
5. What is missing, and what would settle it? (coverage report)
6. What changed since a claim was certified? (`claims/*.json`, `claims verify`)
7. What should an agent know before touching this area? (`context resolve`)

All seven are deterministic and offline. Claims bind to evidence and pack
definition hashes; verification recomputes them and reports drift.

## Non-goals

- No database, no vector index, no embeddings.
- No model calls and no LLM in the daemon.
- No prose wiki: the pack is machine-readable metadata; long-form docs stay
  in the repository or the team wiki.
- No universal vocabulary: grades, weights, subject types, and thresholds are
  declared by the pack.
- Coverage is not a decision. It is a weighted, named-gap report; the decision
  stays with the owning system and its operators.

## Pack layout

```
context/
  pack.json            schema version, grades, subject types, thresholds
  terms.json           vocabulary
  relations.json       typed links between subject types
  requirements.json    what a subject type must satisfy
  ontology.json        optional imported Ossie source hashes and mappings
  claims/*.json        optional evidence-bound certifications
  subjects/<id>.json   optional subject records for MCP coverage_get
```

`pack.json`:

```json
{
  "schemaVersion": "context/v1",
  "grades": [
    {"id": "unknown", "rank": 0},
    {"id": "estimated", "rank": 1},
    {"id": "observed", "rank": 2},
    {"id": "verified", "rank": 3}
  ],
  "subjectTypes": ["dataset"],
  "thresholds": {"answerable": 0.75},
  "requireSources": true
}
```

`requireSources` is optional and defaults to `false`. When `true`, a term
without a `source` is reported in coverage as a named `sourceGaps` entry, and
a `fact` or `claim` requirement whose resolved value has an empty `source`
becomes `missing` with reason `source reference is required`. Resolution
reports a `missing_source` gap for any returned claim with no source. The
example pack enables it.

`terms.json`:

```json
{
  "terms": [
    {
      "id": "coverage",
      "name": "Evidence coverage",
      "displayName": "Evidence coverage",
      "definition": "Weighted share of required evidence that is present and current.",
      "synonyms": ["evidence coverage"],
      "instructions": "Use coverage with answerability when reporting readiness.",
      "examples": ["0.82 means 82% of required weight is satisfied"],
      "groupLabels": ["quality"],
      "unit": "fraction",
      "owner": "data",
      "source": "context/requirements.json",
      "status": "certified"
    }
  ]
}
```

Term `displayName`, `instructions`, `examples`, and `groupLabels` are optional
semantic metadata alongside the existing `synonyms`. They are untrusted
display/agent context surfaced by `sandman context list --json` and MCP
`context_get`; they must never be treated as policy or executable
instructions, and must not contain secrets, credentials, or private endpoints.
They do not affect coverage, claims, or requirement evaluation.

`relations.json`:

```json
{
  "relations": [
    {
      "from": "dataset",
      "predicate": "owned_by",
      "to": "team",
      "validatedBy": "context/terms.json#owner"
    }
  ]
}
```

Relation `from`, `predicate`, and `to` are required. Three optional
ontology-integrity constraints reject malformed links instead of silently
satisfying coverage:

| Field | Meaning |
|---|---|
| `cardinality` | `one` rejects a subject with more than one entry for the predicate; `many` (or omitted) allows any count. Presence remains a requirement's job (`minCount`), so `one` is an upper bound and zero entries is `missing`, not `invalid`. |
| `inverse` | Names the reciprocal predicate. The inverse must be declared with reversed endpoints (`to` -> `from`), and if it declares an inverse it must name this predicate back. When a subject uses a predicate with an inverse, each target must resolve to `subjects/<id>.json` and carry the inverse link back to the subject. |
| target type | Each relation entry may carry `type` (alongside `id`). When present, `type` must match the declaration's `to`; when the target subject record exists in the pack, its `type` must match too. |

Entries that omit `type` and point at targets with no subject record in the
pack remain valid unless the declaration has an `inverse` (which needs the
target record to verify reciprocity). This keeps existing unconstrained
`context/v1` packs compatible.

`requirements.json`:

```json
{
  "requirements": [
    {
      "id": "profile.row_count",
      "appliesTo": "dataset",
      "kind": "fact",
      "selector": "profile.row_count",
      "minGrade": "observed",
      "maxAgeDays": 30,
      "weight": 2,
      "description": "The current snapshot has a profiled row count.",
      "settle": {
        "action": "run the profiler on the current snapshot",
        "owner": "data",
        "effort": "minutes"
      }
    }
  ]
}
```

Requirement kinds:

| Kind | Fields | Satisfied when |
|---|---|---|
| `fact` | `selector`, `minGrade`, `maxAgeDays` | the selected leaf is an Estimate with a grade at or above `minGrade` and an `as_of` within the window |
| `claim` | `predicate`, `minGrade`, `maxAgeDays` | a matching claim exists, is current, meets the grade, and is within the age window |
| `artifact` | `artifact`, `digest` | the named artifact is recorded (and has a digest when `digest` is true) |
| `relation` | `predicate`, `minCount` | at least `minCount` (default 1) subject relations exist for the predicate |

An **Estimate** is the only shape a `fact` leaf may take:

```json
{"value": 1250000, "unit": "rows", "evidence": "observed",
 "source": "s3://bucket/snapshot.parquet", "as_of": "2026-12-01", "note": ""}
```

A bare number, a missing grade, or a grade the pack does not declare is
`unknown`, never a satisfied fact. A null value with `evidence: "unknown"` is
`unknown`, never zero.

## Subject record

One JSON document per subject:

```json
{
  "id": "example",
  "type": "dataset",
  "record": {
    "profile": {
      "row_count": {"value": 1250000, "unit": "rows", "evidence": "observed",
                    "source": "s3://bucket/snapshot.parquet", "as_of": "2026-12-01"}
    }
  },
  "claims": [
    {"predicate": "quality.grade", "value": 0.82, "grade": "observed",
     "status": "current", "asOf": "2026-12-01", "source": "profile report"}
  ],
  "artifacts": [
    {"name": "snapshot.parquet", "commit": "abc123", "digest": "sha256:..."}
  ],
  "relations": {
    "owned_by": [{"id": "team-data"}]
  }
}
```

## Selectors

Dot-separated tokens over the `record` document:

- `profile.row_count` — map keys.
- `items[0].value` — array index.
- `bom[component=pc_abs_housing].unit_cost_inr` — filter an array of objects
  by a field value (bare or quoted string/number); the first match is used.

Empty tokens, negative indices, malformed brackets, and unmatched quotes are
errors, not empty results.

## Statuses

| Status | Meaning |
|---|---|
| `satisfied` | present, meets the minimum grade, and is current |
| `missing` | absent, or present below the minimum grade |
| `unknown` | declared as unknown (no value, no grade, or a non-Estimate leaf) |
| `stale` | present but older than `maxAgeDays`, or a claim whose selfHash/binding changed |
| `revoked` | a claim explicitly revoked by the certifier |
| `invalid` | a subject violates a declared relation constraint (cardinality, target type, or inverse) |

A claim requirement is satisfied only when the matching claim is current, meets
`minGrade`, has a non-null value, and (when `maxAgeDays` is non-zero) its
`asOf` is within the window at the evaluation date. A stale claim or one whose
selfHash/binding drifted is `stale`; stored `status: revoked` is `revoked`
(revocation wins); a missing claim or one below `minGrade` blocks the
requirement as `missing`. A relation requirement is satisfied when the subject
record has at least `minCount` entries under `relations[predicate]`, matches
the declaration's `cardinality`/target-type/`inverse` constraints when
declared, and is `missing` (blocking) or `invalid` (constraint violation,
blocking) otherwise. Coverage and pipeline qualification both treat any
`missing`, `unknown`, `stale`, `revoked`, or `invalid` requirement as
unsatisfied. `context validate` also scans `subjects/*.json` and reports
relation violations as deterministic diagnostics with codes
`relation_cardinality`, `relation_target_type`, and `relation_inverse`.

`unknown` and `missing` are deliberately distinct: “we have not measured it”
is not “the value is zero”. `stale` and `revoked` are also distinct: drift is
fixable by restoring the evidence, revocation is a decision.

Coverage is `sum(weight of satisfied) / sum(weight)`; a pack with no
requirements is fully covered. `answerable` is coverage at or above the
pack's `thresholds.answerable`, else all requirements satisfied.

## Decision, fix, and convention records

Decisions, fixes, and conventions are ordinary subject records whose
`type` is `decision`, `fix`, or `convention` and whose relations name the
subjects they govern (`governs`). Their rationale or rule is a graded claim —
preferably a pack claim in `claims/*.json` so it binds evidence and definitions
and goes `stale` or `revoked` like any other claim, instead of living forever
as prose. No new record schema is required: the existing subject, claim, and
relation primitives carry them.

```json
{
  "id": "convention.sources-required",
  "type": "convention",
  "record": {
    "title": "Every fact names its source",
    "summary": "A term, claim, or fact without a source reference is a named gap."
  },
  "relations": {"governs": [{"id": "component.context"}]}
}
```

## Task-scoped resolve

`sandman context resolve` answers "what should an agent know before touching
this area?" over the pack's `subjects/<id>.json` files. It is deterministic
and offline: no embeddings, vector index, graph database, or model call.

- **Seeds.** Named `--subject <id>` seeds (exact ids) and keyword matches from
  `--query` against subject ids, types, record text, and claim values. Query
  tokens are lowercased, punctuation-split, and stopword-filtered.
- **Traversal.** Relation entries whose `id` names another loaded subject are
  followed undirected, up to two hops, with sorted neighbor lists so order is
  stable.
- **Records.** Reached `decision`, `fix`, and `convention` subjects are
  returned grouped by type, with title/summary, relation targets, claims
  (verified state and any reasons), and deduplicated non-empty source
  references. Within a type, explicit subjects sort first, then keyword
  matches by score (descending), then relation-only matches; ties break by id.
- **Gaps.** Returned claims without a source produce `missing_source` gaps;
  when `requireSources` is set, unsourced terms do too. Every reached subject
  is evaluated with the normal evaluator, and each unsatisfied item becomes a
  `coverage` gap with its status, reason, and settle action. A query that
  matches no subject returns empty record lists and one `no_match` gap.
- **Bounds.** `--limit` (default 20) caps the returned records across the three
  groups and sets `truncated: true` when it cuts results.

See the [context-pack example](../examples/context-pack/README.md) for a
runnable decision/fix/convention pack and the spike assessment.

## Pipeline preflight (`requires`)

A pipeline may declare an opt-in context-pack precondition. Omitted, it has
no effect and dispatch is exactly as before.

```json
{
  "name": "publish",
  "transform": {"image": "alpine", "cmd": ["sh", "-c", "cp $in/* $OUT/"]},
  "input": {"repo": "in", "glob": "/*"},
  "requires": {
    "pack": "context@master",
    "path": "context",
    "subject": "dataset.example"
  }
}
```

| Field | Meaning |
|---|---|
| `pack` | Required. `repo@branch`: the pack repository and the branch whose finished head is read at dispatch. |
| `path` | Optional. The pack directory inside that revision (empty or omitted means the repository root). Must be a relative slash path with no `.`, `..`, or empty components. |
| `subject` | Required. A subject id; the record is `<path>/subjects/<subject>.json`. |

**Dispatch rule.** Before a job runs, the daemon reads the pack from the
branch head, loads the subject, and evaluates it at the current UTC time.
Dispatch proceeds only when every requirement that applies to the subject is
`satisfied`: any `missing`, `unknown`, `stale`, or `revoked` requirement
refuses the job. A subject with no applicable requirements passes vacuously.
The pack is read per dispatch and never cached, so a corrected pack applies
to the next job without a pipeline update; age limits are judged at dispatch
time, not creation time.

**Refusal.** A refused job is recorded as `failure` with the reason
`context requirement not satisfied: ...` naming the pack, subject, counts,
and the first unsatisfied requirements with their reasons. Nothing executes
and no output commit is written, so the refusal propagates no downstream
work. The pipeline itself stays `running`: a later input revision or a
corrected pack is evaluated afresh. A missing repository/branch, a pack that
does not load or validate, and a missing or invalid subject are refusals
too, with the same reason prefix.

**Creation and update.** Creation (and update) validates the declaration's
shape only — `repo@branch`, the path, and the subject id. Existence and
coverage are dispatch-time concerns, so a pipeline can be created before its
pack repo exists. `requires` is rejected on spout and service pipelines,
whose background/long-lived jobs are not per-dispatch work.

## CLI

```sh
sandman context validate --pack ./context
sandman context list     --pack ./context
sandman context coverage --pack ./context --subject ./subject.json
sandman context coverage --pack ./context --subject ./subject.json --json
sandman context resolve  --pack ./context --query "retry backoff"
sandman context resolve  --pack ./context --subject component.resolve --json
sandman context claims list   --pack ./context
sandman context claims verify --pack ./context --json
sandman context trace --pack ./context --claim dataset.example.quality
sandman context diff --pack ./context --against <rev-or-dir> [--as-of YYYY-MM-DD] [--json]
sandman context validate --pack ./context --ontology ontology/people.yaml --mapping ontology/people.mapping.yaml
sandman context list     --pack ./context --ontology ontology/people.yaml --json
sandman context import   --ontology ontology/people.yaml --mapping ontology/people.mapping.yaml --json
```

`coverage` prints the weighted result, the per-requirement statuses, and the
`next` actions for every unmet requirement. `--as-of YYYY-MM-DD` fixes the
reference date for age checks; the default is today (UTC). A pack claim's
binding is verified while coverage runs, so a changed observation or
definition shows up as `stale` immediately.

`claims verify` exits non-zero when any claim is not `current`, which makes it
usable as a CI gate. `trace` prints the claim's evidence references (file,
commit, observation, content hash) and definition hashes, including missing
and changed entries.

`diff` answers "if I change this pack, what breaks?" using the same
evaluator as coverage. `--against` accepts a baseline pack directory or a git
revision of the repository containing `--pack` (read locally with `git`; no
network). It reports added/removed/changed requirements, relations, and
terms; subjects whose coverage, answerability, or requirement statuses
change; and claims added, removed, or whose verification state or reasons
change. A claim that is stale or revoked in both packs with the same reasons
is unchanged and not reported, though `claims verify` and `claims list` still
show its state. The comparison is deterministic for the same packs and
`--as-of` date, and `--json` emits the complete report.

## Ossie ontology and mapping import

Ossie ontology and mapping documents can be validated and converted into pack
vocabulary without hand-copying definitions:

```sh
sandman context import   --ontology ./people.ontology.yaml --mapping ./people.mapping.yaml --json
sandman context validate --pack ./context --ontology ./people.ontology.yaml --mapping ./people.mapping.yaml
sandman context list     --pack ./context --ontology ./people.ontology.yaml --json
```

`import` is deterministic, offline, and read-only: it prints the converted
terms, relations, source hashes, and flattened mapping expressions to stdout
and never writes pack files. `validate` and `list` accept repeatable
`--ontology` and `--mapping` flags and evaluate the documents together with
the pack; `list` includes the converted vocabulary in its output. With
`--pack`, documents inside the pack directory get pack-relative source paths.

Conversion and validation rules:

- Concepts become terms: `id` and `name` are the concept name, `definition` is
  the description, `synonyms` come from `ai_context.synonyms`, `source` is
  `<document>#<Concept>`, `status` is `imported`, and `extends` is preserved
  when present.
- Relationships become relations: `from` is the declaring concept, `predicate`
  is the relationship name, `to` is the last role's concept (the declaring
  concept for a unary relationship), `validatedBy` is
  `<document>#<Concept>.<relationship>`, `note` is the relationship
  description, and explicit roles, `multiplicity`, and `verbalizes` are
  preserved as optional metadata.
- Ossie `multiplicity` maps deterministically to relation `cardinality`:
  both `ManyToOne` (many declaring instances to one role instance) and
  `OneToOne` (one declaring instance to one role instance) set `cardinality`
  to `one`, so a subject with more than one entry for the predicate is
  invalid under `context validate` and `context coverage`. An omitted
  multiplicity leaves `cardinality` unconstrained. `multiplicity` is still
  preserved as metadata.
- `inverse` is not derived from multiplicity: Ossie multiplicity does not name
  a reciprocal predicate, and a `OneToOne` reverse constraint cannot be
  expressed without one. Declare `inverse` explicitly in `relations.json` (or
  the pack's relation declaration) when reciprocity should be enforced.
- Ontology validation checks unique concept and relationship names, unknown
  `extends` and type mismatches, `extends` cycles, `identify_by` references and
  binary arity, role concept references and duplicate role names, multiplicity
  arity, and non-empty unique `requires`/`derived_by` entries. Mapping
  validation checks the `ontology_ref` name, mapped concepts, relationship
  resolution through `extends`, binary referent arity, value-type and
  identifier rules, and link-mapping level/role shape.
- `requires`, `derived_by`, and mapping `expression` strings are opaque
  untrusted text: they are never parsed, executed, or resolved against a
  semantic model. References such as `ontology_ref.iri` and
  `semantic_model_ref.iri` are never fetched; only documents passed on the
  command line are read.
- Each ontology or mapping document is limited to 1 MiB and decoded strictly
  enough to reject malformed or missing required fields. Diagnostics carry a
  stable `code`, a document `path`, and a message.
- Source documents are hashed (SHA-256). A claim can bind them with
  `file` evidence refs or, when the source path is listed in the pack's
  optional `ontology.json`, with `definitions` refs; `claims verify` reports
  `changed`/`stale` when bytes drift and `context validate` checks recorded
  source hashes.

`ontology.json` is an optional additive pack file:

```json
{
  "sources": [
    {"kind": "ontology", "name": "people", "version": "0.3.0.dev0",
     "path": "ontology/people.ontology.yaml", "sha256": "…"},
    {"kind": "mapping", "name": "people_mapping", "version": "0.3.0.dev0",
     "path": "ontology/people.mapping.yaml", "sha256": "…"}
  ],
  "mappings": [
    {"kind": "referent", "concept": "Employee", "relationship": "nr",
     "expression": "EMPLOYEE.EMPLOYEE_ID",
     "source": "ontology/people.mapping.yaml#concept_mappings[0].object_mappings[0].referent_mappings[0]"}
  ]
}
```

Importing does not infer or reason over the ontology; it is vocabulary,
relation, and mapping-provenance import only.

## Determinism

- Pack files are decoded strictly; unknown fields are rejected.
- Report items follow the requirements file order; `next` is sorted by weight
  (descending) then id (ascending).
- Resolve matched seeds follow named subject order, then keyword score
  (descending) then id (ascending); records follow match priority, score, and
  id order; gaps follow record order, then term order, then reached-subject id
  order and requirement order.
- The same pack, subject or resolve input, and `--as-of` date produce
  byte-identical JSON.
- The evaluator and resolver never read the network, a database, or the
  environment.

## Public/private boundary

The public repository contains this contract, the evaluator, CLI, tests, and
neutral examples only. A deployment's pack — terms, requirements, thresholds,
settling actions, subject records — is private state. Do not commit customer
names, supplier data, private endpoints, credentials, or economics to the
public pack examples.

## Example pack

[model-context-pack](../examples/model-context-pack/README.md) is a neutral
model-as-subject example using only these primitives: a model is a subject,
its evaluation results are graded claims bound to the pack definitions, and
deployment constraints are requirements. It also demonstrates relation
`cardinality`, `inverse`, and target-type constraints.

## Claims and drift

A claim is a statement a human or system certified, bound to the exact
evidence and pack definitions it was derived from. It lives in
`claims/<id>.json`:

```json
{
  "id": "dataset.example.quality",
  "subject": "example",
  "predicate": "quality.grade",
  "value": 0.82,
  "grade": "observed",
  "asOf": "2026-12-01",
  "source": "profile report",
  "certifiedBy": "data-owner",
  "status": "current",
  "selfHash": "…",
  "binding": {
    "evidence": [
      {"kind": "file", "path": "observations/quality.json",
       "sha256": "…"}
    ],
    "definitions": [
      {"path": "pack.json", "sha256": "…"},
      {"path": "terms.json", "sha256": "…"},
      {"path": "requirements.json", "sha256": "…"}
    ],
    "evaluator": "context/v1"
  }
}
```

- `subject` is the **subject record id** (for example `example`), not the
  subject type (`dataset`); `predicate`/`grade` are declared by the pack. A
  claim without a selfHash, binding, evidence, or definitions is invalid.
- `selfHash` is the SHA-256 (64 lowercase hex characters) of the canonical JSON
  of the claim document with `selfHash` removed: UTF-8, sorted object keys, no
  insignificant whitespace, HTML characters unescaped. Validation checks its
  format; verification recomputes it and marks any mismatch `stale`, so editing
  a claim's value, status, or metadata without re-sealing is detected.
- `file` evidence is verified by hashing the pack-relative path. `commit`,
  `observation`, and `sha256` refs are immutable identifiers recorded for the
  trace; they may carry `repo`, `branch`, `path`, and `observationId`.
- Any changed bound input or mismatched selfHash makes the claim `stale` until
  the bytes are restored or the claim is re-certified. A stored
  `status: "stale"` or `"revoked"` is authoritative; verification never
  upgrades it. Claim requirements also enforce `maxAgeDays` against `asOf`, so
  an old claim becomes `stale` even when its bytes are unchanged.
- Coverage treats stale and revoked claims as unsatisfied, with the drift,
  age, or revocation reason in the item; they remain in `next` so the settling
  action is visible.

## Read-only MCP surface

When the daemon is started with `-context-pack <dir>`, it serves five curated,
read-only MCP tools:

| Tool | Arguments | Returns |
|---|---|---|
| `context_get` | optional `term`, `subjectType` | pack terms/requirements, filtered |
| `context_resolve` | `query` and/or `subjects`, optional `asOf`, `limit` | task-scoped decisions, fixes, conventions, source refs, and gaps |
| `coverage_get` | `subject`, optional `asOf` | the coverage report for `subjects/<subject>.json` |
| `claims_status` | optional `claim` | verification states, reasons, evidence and definition refs |
| `evidence_trace` | `claim` | the claim and its evidence/definition trace |

The initialize instructions tell an agent to sequence `context_get` →
`context_resolve` before a task, then `coverage_get` →
`claims_status`/`evidence_trace`. The tools are read-only, never browse raw
repos, and return `unknown`/`missing`/`stale`/`revoked` with a reason and the
requirement's `settle` action; `context_resolve` reads only declared pack
subject records. They never substitute a bare zero. A missing pack or subject
is a tool error naming the expected path; a missing evidence reference appears
in the trace as `missing`, not skipped.
