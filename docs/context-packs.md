# Context packs

Status: v1 (Phase A). A context pack is a small, versioned description of
what a class of subject means, what evidence is required for it, and what
would settle each missing piece. Sandman evaluates a pack against a subject
record and reports coverage, gaps, and the next actions. It is deterministic,
offline, and has no database or model dependency.

The public repository owns the mechanism, the schema, and the evaluator.
Domain content — a deployment's terms, requirements, thresholds, and settling
actions — lives in that deployment's own pack. A pack is data, not code.

## What it answers

1. What does this subject mean? (`terms.json`)
2. What is it connected to? (`relations.json`)
3. What is required for it? (`requirements.json`)
4. What evidence do we have, with what grade and age? (subject record)
5. What is missing, and what would settle it? (coverage report)
6. What changed since a claim was certified? (Phase B: claims and drift)

Questions 1–5 are deterministic. Question 6 adds evidence-bound claims in
Phase B; it is not part of the v1 evaluator.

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
  "thresholds": {"answerable": 0.75}
}
```

`terms.json`:

```json
{
  "terms": [
    {
      "id": "coverage",
      "name": "Evidence coverage",
      "definition": "Weighted share of required evidence that is present and current.",
      "synonyms": ["evidence coverage"],
      "unit": "fraction",
      "owner": "data",
      "source": "context/requirements.json",
      "status": "certified"
    }
  ]
}
```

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
| `claim` | `predicate`, `minGrade` | a matching claim exists, is not stale, and meets the grade |
| `artifact` | `artifact`, `digest` | the named artifact is recorded (and has a digest when `digest` is true) |
| `relation` | `predicate`, `minCount` | at least `minCount` (default 1) relations exist |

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
| `stale` | present but older than `maxAgeDays`, or a claim marked stale |

`unknown` and `missing` are deliberately distinct: “we have not measured it”
is not “the value is zero”.

Coverage is `sum(weight of satisfied) / sum(weight)`; a pack with no
requirements is fully covered. `answerable` is coverage at or above the
pack's `thresholds.answerable`, else all requirements satisfied.

## CLI

```sh
sandman context validate --pack ./context
sandman context list     --pack ./context
sandman context coverage --pack ./context --subject ./subject.json
sandman context coverage --pack ./context --subject ./subject.json --json
```

`coverage` prints the weighted result, the per-requirement statuses, and the
`next` actions for every unmet requirement. `--as-of YYYY-MM-DD` fixes the
reference date for age checks; the default is today (UTC).

## Determinism

- Pack files are decoded strictly; unknown fields are rejected.
- Report items follow the requirements file order; `next` is sorted by weight
  (descending) then id (ascending).
- The same pack, subject, and `--as-of` date produce byte-identical JSON.
- The evaluator never reads the network, a database, or the environment.

## Public/private boundary

The public repository contains this contract, the evaluator, CLI, tests, and
neutral examples only. A deployment's pack — terms, requirements, thresholds,
settling actions, subject records — is private state. Do not commit customer
names, supplier data, private endpoints, credentials, or economics to the
public pack examples.

## Phase B: claims and drift

A claim binds a statement to the exact evidence and definitions it was
certified against. When any bound input changes, the claim becomes `stale`
and coverage drops until it is re-verified. The v1 subject record already
carries claims so the evaluator contract does not change; Phase B adds the
binding hashes, verification command, and evidence trace.
