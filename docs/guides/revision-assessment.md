# Revision assessment and production eligibility

This document explains the immutable revision-assessment model defined by
[ADR 0009](../adr/0009-revision-assessment.md) and its normative JSON Schema
[revision-assessment.schema.json](../revision-assessment.schema.json). The model
gives terminal job output one durable, addressable eligibility decision instead
of requiring every consumer to reconstruct eligibility from job, manifest,
quality, policy, and commit artifacts.

> Implementation status: durable immutable assessment persistence is
> implemented for terminal job settlement under `<state>/assessments/<jobId>.json`
> with job-record `assessmentId` / `assessmentHash` anchors. Promotion
> eligibility consumes persisted assessments (strictly decoded and subject
> bound) and derives a read-only legacy assessment from the same classifier
> rules for unassessed terminal records; destination environment policy and
> explicit override authorization are resolved separately and recorded in the
> plan/audit manifest. Operator/SDK surfaces expose the additive assessment
> summary through job inspection (`GET /api/v1/jobs/{id}`, `sandman job
> inspect`), explain job/commit (`GET /api/v1/explain/{job,commit}/{id}`,
> `sandman explain job|commit`), and promotion plan producer evidence
> (`provenance.producerJobs[]`, `sandman promote plan`). Deep-check validation
> remains tracked by the revision-assessment tasks.
>
> Permanent revision-assessment, promotion/destination-policy, and
> operator/SDK surface fixtures and commands are mapped in
> [`promotion-quality-recovery-fixtures.md`](../contributing/promotion-quality-recovery-fixtures.md) and selected by
> `make qualify-promotion-quality`; evidence/results and the remaining deep-check
> validation gap are in
> [archived verification record](../audits/archive/fourth/verification-evidence.md).

## What an assessment answers

An assessment is written once per terminal producing job. It records:

1. **Subject identity** — repository, pipeline/version/spec commit, job id,
   output commit/branch, execution-plan hash, execution-identity key, manifest
   id, image digest, and optional input-binding/replay/backfill identity.
2. **Execution and datum outcome** — terminal state/outcome/reason, timestamps,
   timeout flag, zero-datum category, and total/processed/recovered/failed/
   skipped/retried datum counts plus `partialOutput`.
3. **Evidence anchors** — frozen input bindings/commits, commit provenance,
   artifact manifest reference, quality declaration/contract/report/mirror
   state, and digests for manifest, quality report/contract, execution plan,
   pipeline version, commit, and artifact manifest.
4. **Policy snapshot** — whether valid evidence is required (always `true`),
   historical/replay isolation, quality requirement/policy hash,
   partial-output policy, quarantine policy, and side effects.
5. **Publication result** — outcome, managed output-commit lifecycle, reason,
   and quarantine evidence.
6. **Decision** — `classification`, explicit `productionEligible`, sorted
   structured `reasons[]` (`code`, `blocking`, `message`), and warnings.

Arrays are always JSON arrays, never `null`; only explicitly nullable fields
such as `imageDigest` and absent digest anchors are `null`. The document never
contains environment/secret values, file contents, SQL rows, or unbounded logs.

## Classification precedence

The first matching rule wins. Later rules never overwrite an earlier evidence
failure.

| Order | Classification | Predicate (summary) | `productionEligible` |
| --- | --- | --- | --- |
| 1 | `unverified` | Required evidence missing/unreadable, identity/digest mismatch, tampered quality evidence, unavailable required plan/version, unsupported schema/rules | `false` |
| 2 | `quality_rejected` | Verified quality failure (`failed`, `quarantined`, `quarantine_failed`) | `false` |
| 3 | `execution_failed` | Terminal state not `success` or `partialOutput` true | `false` |
| 4 | `no_output` | Terminal success with no output commit (including accepted empty/zero-datum jobs) | `false` (not a revision) |
| 5 | `not_published` | Output commit was suppressed, retained, quarantined, abandoned, discarded, unfinished, or absent from the output repo | `false` |
| 6 | `production_ready` | Success, no partial output, complete verified evidence, quality passed or `absent_policy`, output commit published and finished, no blocking reasons | `true` |

`productionEligible` is true **iff** classification is `production_ready` and
no blocking reason exists. Every non-ready classification carries at least one
blocking reason; warnings never make a ready revision ineligible.

### Stable reason codes

Blocking codes include `manifest_missing`, `execution_plan_missing`,
`pipeline_version_unavailable`, `quality_evidence_unavailable`,
`quality_evidence_wrong_revision`, `quality_evidence_mismatched_hash`,
`evidence_digest_mismatch`, `subject_mismatch`,
`assessment_schema_unsupported`, `quality_rejected`, `producer_failed`,
`producer_killed`, `producer_skipped`, `partial_output`, `not_published`,
`output_commit_unfinished`, `output_commit_unpublished`, `no_output_commit`,
and `zero_datum_empty`. Non-blocking warnings include
`quality_policy_absent` and `empty_output_commit`. Reason codes are stable and
deduplicated/sorted by `(code, message)`; existing promotion blocking codes are
accepted projections so API/CLI consumers do not regress.

## Policy evaluation

- **Quality required or declared:** missing, wrong-revision, mismatched-hash,
  or tampered quality evidence classifies `unverified`, never eligible.
- **Quality failing:** verified failure classifies `quality_rejected`, even if
  the job otherwise succeeded.
- **Partial output:** with a quality block, the configured `partialOutput`
  policy (`retain` default, `quarantine`, or explicit `publish`) controls the
  publication outcome. `retain` and `quarantine` are `not_published` (and
  partial output is `execution_failed` precedence); only explicit `publish`
  with complete evidence can reach `production_ready`.
- **Cancellation/deadline:** timeout and cancellation take deterministic
  precedence over quality/egress/settlement; killed jobs are
  `execution_failed`, reason `producer_killed`.
- **Historical isolation:** replay/backfill executions never mutate live
  pipeline/dedup/publication state; their assessments record the historical
  policy and are evaluated without reading live mutable state.
- **External/manual commits:** commits not produced by a job have no job
  assessment; revision views report `external`, `productionEligible: false`,
  reason `external_unassessed`. Existing explicit promotion validation and
  `allowEmpty` policy still govern them.

## Examples

Production-ready producer (abridged):

```json
{
  "schemaVersion": 1,
  "id": "ra-2f0d...",
  "assessmentHash": "9b1c...",
  "rulesVersion": 1,
  "assessedAt": "2026-12-19T08:00:00Z",
  "subject": {
    "repo": "data", "pipeline": "train", "pipelineVersion": 2,
    "specCommit": "abcd...", "jobId": "job-1", "outputCommit": "c2...",
    "outputBranch": "master", "executionPlanHash": "plan-hash", "manifestId": "manifest-1"
  },
  "execution": {"state": "success", "outcome": "success", "timedOut": false},
  "datums": {"total": 2, "processed": 2, "failed": 0, "partialOutput": false},
  "quality": {"declared": true, "required": true, "evidenceState": "verified", "state": "passed", "passed": true},
  "publicationPolicy": {"requireValidEvidence": true, "partialOutputPolicy": "retain"},
  "publication": {"outcome": "published", "outputCommitLifecycle": "finished"},
  "evidence": {"complete": true, "gaps": []},
  "classification": "production_ready",
  "productionEligible": true,
  "reasons": [],
  "warnings": []
}
```

Quality-rejected producer (abridged):

```json
{
  "schemaVersion": 1,
  "classification": "quality_rejected",
  "productionEligible": false,
  "publication": {"outcome": "suppressed", "outputCommitLifecycle": "abandoned"},
  "reasons": [
    {"code": "quality_rejected", "blocking": true, "message": "quality gate failed"}
  ]
}
```

## Inspection, explain, and promotion summaries

Job inspection, explain, and promotion plan producer evidence expose an
additive, bounded **assessment summary** rather than embedding the full
assessment document:

```json
{
  "assessment": {
    "available": true,
    "origin": "persisted",
    "persisted": true,
    "id": "ra-2f0d...",
    "assessmentHash": "9b1c...",
    "rulesVersion": 1,
    "classification": "production_ready",
    "productionEligible": true,
    "reasons": [],
    "warnings": [
      {"code": "quality_policy_absent", "message": "no quality policy was declared; quality evidence is not required"}
    ]
  }
}
```

Summary fields:

| Field | Meaning |
| --- | --- |
| `available` | Whether an assessment decision could be loaded or derived. |
| `origin` | `persisted`, `legacy_derived`, `absent` (missing/unreadable/untrustworthy), or `external` (no producing job). |
| `persisted` | True only when the immutable persisted record was loaded and subject-bound. |
| `id`, `assessmentHash` | Persisted record identity; omitted for derived/absent/external views. |
| `rulesVersion` | Assessment rule-set version used by the decision. |
| `classification`, `productionEligible` | Closed classification and eligibility decision. |
| `reasons[]` | Structured `{code, blocking, message}` reasons; always an array. |
| `warnings[]` | Non-blocking `{code, message}` observations; always an array. |
| `disposition` | Optional additive producer-disposition summary (`client.DispositionSummary`) for the same producer/revision; fields are documented in [json-contracts.md](../reference/json-contracts.md#producer-disposition-summary-fields). |

Job inspection and `explain job` attach the read-only producer-disposition
summary as `disposition` and also as `assessment.disposition`; `explain commit`
and full `commit inspect`/`GET /api/v1/commits/{id}` expose it as `disposition`
for the revision (manual revisions report `ownership:"manual"`,
`required:false`, and no managed-missing error; managed revisions with missing
or unreadable evidence remain fail-closed with `ownership:"managed"` and the
explicit `producer_disposition_missing`/scanner reason). When a managed output
revision's producer job record is deleted, its durable disposition remains
inspectable and the revision is never reclassified as
`external`/`external_unassessed`; a still-present persisted assessment is
shown, otherwise the assessment summary is explicitly unavailable. Inspection
is read-only and never rewrites, normalizes, or deletes disposition records.
See [producer-disposition-design.md](../architecture/producer-disposition-design.md) for the
record schema and
[correctness-invariants.md](../architecture/correctness-invariants.md#producer-disposition-authority-and-retention)
for the permanent guarantees, lifecycle, retention/backup/backfill, and
limitations.

Absence and failure behavior:

- **Non-terminal jobs:** no assessment exists yet; `assessment` is omitted on
  job inspection and `explain job`.
- **Terminal legacy jobs:** a read-only assessment is derived with
  `origin: "legacy_derived"`, `persisted: false`, and no `id`/`assessmentHash`.
- **Missing, unreadable, tampered, or subject-mismatched persisted record:**
  the summary reports `available: false`, `origin: "absent"`,
  `classification: "unverified"`, `productionEligible: false`, and an
  explicit `assessment_unavailable` or `assessment_subject_mismatch` reason;
  it never silently substitutes a derived decision for a referenced record.
- **External/manual revisions:** `explain commit` reports
  `origin: "external"`, `classification: "external"`,
  `productionEligible: false`, and reason `external_unassessed`.
- **Multiple producers:** `explain commit` aggregates conservatively using
  the classification precedence above; `id`/`assessmentHash` are omitted
  because no single persisted record describes the revision.

Promotion plan `provenance.producerJobs[]` additionally exposes flat additive
fields `assessmentOrigin`, `assessmentId`, `assessmentHash`,
`classification`, and `productionEligible`. `classification` and
`productionEligible` mirror the assessment decision; they are not replaced
by destination-policy or explicit-override decisions, and the existing
`eligible`/`blockingReasons` fields remain the final promotion projection.
Running/queued producers have no terminal assessment yet and omit the
origin/classification/id/hash fields.

The CLI renders the same summary in human output (`sandman job inspect`,
`sandman explain job|commit`, `sandman promote plan`) and in `--json`
documents; `sandman job inspect <id> --json` emits the additive job record
with `assessmentId`, `assessmentHash`, and `assessment`. Summary output is
bounded and redacted like the rest of the JSON contracts.

## Relationship to existing surfaces

- **Promotion:** plan producer eligibility (`producerJobs[]` `eligible`,
  `blockingReasons[]`, `qualityState`, `qualityContract`) is routed through
  the revision assessment. Persisted assessments are authoritative and fail
  closed when unreadable, tampered, or subject-mismatched; terminal records
  without one receive a read-only legacy-derived assessment using the same
  classifier. Existing C1/C2/C5 refusal codes and quality evidence checks are
  preserved. Producer evidence additively carries `assessmentOrigin`,
  `assessmentId`, `assessmentHash`, `classification`, and
  `productionEligible`; destination environment policy is resolved by the
  pure policy resolver, which supplies defaults/floors, `allowEmpty`, and
  override authorization; an explicit override records `policyAllowed` and
  `policySource` alongside actor/reason in the plan and audit manifest.
  Quality evidence report-hash anchors are re-verified against the persisted
  assessment so post-assessment tampering still blocks. The combined producer
  eligibility decision is one pure promotion component over assessment,
  quality, manifest, execution, and durable disposition evidence; blocking
  reasons carry internal source attribution (`assessment`, `disposition`,
  `producer`, `quality`, `manifest`); duplicate codes keep the most
  authoritative source in that order, and the producer check status uses
  `failed > unavailable > passed` precedence. See
  [promotion.md](promotion.md#promotion-assessment-model-inputs-reasons-precedence)
  for the full input, reason, precedence, legacy-limitation, and
  producer-deletion model; the legacy promotion derivation remains the narrow
  verified-promotion view and is not claimed to match the full legacy
  derivation used here.
- **Producer dispositions:** the assessment is the detailed per-job decision
  keyed by job ID when the job record survives; the producer disposition is
  the minimal, immutable, output-commit-keyed baseline that outlives job
  deletion and drives promotion eligibility fail-closed. Promotion verifies
  agreement between the two when both survive (subject/state/outcome
  disagreement blocks); when the job/assessment is gone, the durable
  disposition plus surviving evidence still governs, and an absent assessment
  is never a reason to classify a managed revision as eligible or external.
  Direct manual revisions require no disposition; manual pipeline runs are
  managed. See
  [correctness-invariants.md](../architecture/correctness-invariants.md#producer-disposition-authority-and-retention).
- **Quality gates:** quality reports/contracts remain authoritative evidence;
  the assessment stores their digests/classification rather than duplicating
  full check output. Quarantine/retention rules are unchanged.
- **Backfill/replay:** historical jobs receive assessments under the same
  rules, isolated from live pipeline state; backfill plans retain their frozen
  execution policy.
- **Status/audit/UI:** status and revision pages expose aggregate revision
  assessment by combining sorted producer assessments (most severe precedence
  first), with explicit gaps when evidence was deleted or unavailable.
- **Deep consistency check:** assessment hash/identity, classification
  consistency with reasons, and evidence-anchor validation are pending (deep
  check does not yet validate assessments); historical deletion of
  authoritative evidence in the meantime follows the documented deep-check
  allowances and is never permission to mutate an assessment.

See [ADR 0009](../adr/0009-revision-assessment.md) for storage layout, migration,
compatibility, and enforcement details.
