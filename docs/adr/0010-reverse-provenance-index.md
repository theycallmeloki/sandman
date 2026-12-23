# ADR 0010: Durable reverse provenance index

- Status: Accepted (derived projection writes, deterministic rebuild/backfill, corruption recovery, and format migration via lazy rebuild implemented; consumer/query integration remains additive)
- Date: 2026-12-19
- Scope: Durable reverse provenance index for revision-to-source and evidence queries.
- Related:
  [`0001-input-binding-late-binding-replay.md`](0001-input-binding-late-binding-replay.md)
  (bindings, manifests, commit derivation),
  [`0002-immutable-execution-plan.md`](0002-immutable-execution-plan.md)
  (plan identity),
  [`0004-dataset-promotion.md`](0004-dataset-promotion.md)
  (promotion provenance and audit),
  [`0007-deep-consistency-check.md`](0007-deep-consistency-check.md)
  (read-only consistency graph and historical allowances),
  [`0008-source-connectors.md`](0008-source-connectors.md)
  (connector commit provenance and source manifests),
  [`0009-revision-assessment.md`](0009-revision-assessment.md)
  (immutable producer assessment),
  [dataset analysis contracts](../reference/dataset-analysis-contracts.md),
  [promotion](../guides/promotion.md),
  [recovery indexes](../operations/recovery-indexes.md),
  [JSON contracts](../reference/json-contracts.md),
  [migrations](../operations/migrations.md),
  [state ownership](../operations/state-ownership.md),
  [log retention](../operations/log-retention.md), and
  [correctness invariants](../architecture/correctness-invariants.md).

## Context

Sandman's durable state already contains all provenance links, but the
answer to “which producer, pipeline version, execution plan, quality
evidence, source commitments, and artifacts produced this output commit?” is
reassembled by directory scans and per-query reads:

- `internal/scheduler.OutputIndex` is an in-memory `output commit -> job ids`
  map rebuilt at startup from every job record; it has no pipeline, plan,
  quality, source, artifact, or connector details and is lost on restart.
- `lineage` historically resolves a producer through the output index with a
  sorted job-directory scan fallback (`lineageJobLookup`), then loads the job,
  manifest, and commit per hop. `impact`, `trace`, promotion planning,
  rollback inconsistency checks, and explain each assemble subsets of the same
  graph.
- The rebuildable job index (`<state>/indexes/jobs.jsonl`, format
  `sandman.job.index` v1) accelerates job listing and has an in-memory
  `byOutput` bucket, but it is a job-listing projection, not a revision
  provenance projection: it does not carry quality/plan/artifact/connector
  evidence, does not model commit lifecycle/provenance, and cannot answer a
  revision->source/evidence query without repeated loads and scans.
- Promotion/lineage correctness requires all producing jobs and explicit
  evidence gaps, not just the smallest job id; a missing/corrupt evidence
  record must be reported, never silently treated as absent producer.

The provenance index contract requires query indexes that remove historical scans and meet
benchmark fixtures, while preserving the invariant that derived indexes are
never authoritative: job records, commits, quality evidence, manifests,
artifacts, assessments, pipelines, and connector state remain the sources of
truth. Recovery indexes (delivery `.index`, orphan checkpoint, job index)
already establish the pattern: a derived index can be invalidated and rebuilt
without changing authoritative state.

This ADR defines a durable, versioned, checksummed reverse provenance index
keyed by output commit `(repo, commit)` that projects every producer and its
pipeline version, execution plan, assessment/quality evidence, source
commitments, artifacts reference, and connector provenance, with a bounded
update path, self-healing rebuild/backfill, and stable query contracts.

## Decision

### 1. A rebuildable projection, not authoritative state

- **Key:** `(repo, output commit id)`. The commit id is the 16-lowercase-hex
  Id used by commits/jobs; commit-id-only lookups that are ambiguous across
  repositories must name a repository or return a structured ambiguity error
  (same rule as ADR 0007).
- **Value:** a deterministic `ProvenanceEntry` describing the commit record,
  every known producer, each producer's evidence references/summaries, source
  commitments, artifact manifest reference, assessment/eligibility summary,
  connector provenance when applicable, completeness, and gaps.
- **Authority:** `ProvenanceEntry` is always a cache of authoritative
  records. Authoritative writes never depend on index success. Every query
  verifies matched entries against authoritative digest anchors (bounded by
  producer count) and repairs stale entries; the index is never used to prove
  that evidence is absent without authoritative confirmation.
- **State root/file:** `<state>/indexes/provenance.jsonl` under the existing
  rebuildable `indexes` root (declared in `internal/stateinventory` as
  rebuildable, excluded from backups, rebuilt on restore, wiped by reset,
  GC-protected). No new top-level root and no authoritative migration are
  required. The root description in `internal/stateinventory` is updated in
  the implementation to name both `jobs.jsonl` and `provenance.jsonl`.
- **Compatibility of storage:** the file lives beside `jobs.jsonl` and uses
  the same append-only, checksummed-log pattern with a versioned header. An
  older binary that does not know the file ignores it and never interprets it
  as authoritative; a newer binary treats a missing/corrupt/wrong-version
  file as rebuildable. Because the projection is derived, no metadata
  migration family or downgrade-blocking schema version is added.

### 2. File format and schema version 1

The file is a UTF-8 JSON line log:

```text
{"format":"sandman.provenance.index","version":1,"projectionVersion":1,"classifierRulesVersion":1}
{"crc":<crc32-ieee>,"payload":{...}}
{"crc":<crc32-ieee>,"payload":{...}}
```

- Header: `format = "sandman.provenance.index"`, `version = 1`,
  `projectionVersion = 1` (canonical projection shape/formula version), and
  `classifierRulesVersion = 1` (legacy-derived assessment rule set from
  ADR 0009; a change bumps this header and triggers rebuild). A header with a
  mismatched format/version/projection/rules value is unusable and rebuilt.
- Lines are `{crc, payload}` envelopes, CRC-32 (IEEE) over the exact compact
  canonical JSON bytes of `payload`, matching the existing job-index line
  convention. A blank line is ignored; a malformed checksum, invalid JSON, or
  a torn trailing line makes the whole file unusable and triggers rebuild
  (never partial trust).
- `payload` operations:
  - `{"op":"put","key":"<repo>/<16hex>","entry":<ProvenanceEntry>}` — full
    replacement of the keyed entry;
  - `{"op":"delete","key":"<repo>/<16hex>"}` — deterministic removal when a
    commit/repo was explicitly deleted.
- Lines are applied in file order; the last `put` for a key wins. Full
  replacement entries (never partial field patches) make replay/idempotence
  simple and avoid lost-update merges.
- Arrays are always arrays (`[]`), nullable fields are explicit `null`; all
  ordering is deterministic (see §3). Entry `recordHash` is the lowercase hex
  SHA-256 of the canonical compact JSON of the entry with `recordHash`
  omitted; it makes duplicate/no-op detection and tests stable.

#### `ProvenanceEntry` (schemaVersion 1)

| Area | Fields | Meaning |
|---|---|---|
| Identity | `schemaVersion: 1`, `repo`, `commit`, `recordHash` | Projection version and keyed identity. |
| Commit | `commitRecord{finished, empty, lifecycle?, lifecycleReason?, lifecycleAt?, managedJobId?, managedPipeline?, branch?, description?, createdAt?, parentId?, provenance[], provenanceComplete}` | Authoritative commit metadata needed for revision/append/rollback queries; `lifecycle` is `finished`/`finished`-implicit legacy or `abandoned`/`retained`/`discarded` as stored. `provenance` is sorted unique commit ids; `provenanceComplete` marks whether every referenced provenance commit exists/finished. |
| Producers | `producers[]` | Zero or more producing jobs/connectors, sorted by `(jobId, pipeline, kind)`; empty for external/manual commits. |
| Aggregate eligibility | `classification`, `productionEligible`, `assessmentOrigin` (`persisted`/`legacy_derived`/`absent`/`external`), `assessmentIds[]`, `assessmentHashes[]`, `reasons[]` | Revision-level aggregation using ADR 0009 rules (§4). For external commits: `classification:"external"`, `productionEligible:false`, reason `external_unassessed`; consumers retain existing external-commit promotion policy. |
| Evidence state | `complete`, `gaps[]` (`code`, `subject`, `message`), `evidenceDigests{...}` | Completeness and integrity anchors; `evidenceDigests` binds each producer and commit to authoritative record bytes/contract hashes (§5). |
| Timestamps | `projectedAt` (non-authoritative maintenance timestamp, excluded from `recordHash`? See below) | Optional diagnostics only; never used for eligibility/ordering. To keep `recordHash` deterministic and avoid wall-clock readings in projection, omit `projectedAt` from schema v1; use rebuild/status metadata for times. |

Producer object (`producers[]` entry):

| Area | Fields | Meaning |
|---|---|---|
| Identity/state | `kind` (`job` or `connector`), `jobId` (empty for connector), `pipeline`, `pipelineVersion`, `pipelineVersionRef`, `specCommit`, `state`, `reason?`, `started?`, `finished?`, `outputCommit`, `replayOf?`, `backfillId?` | Producing job/execution identity. For connector commits, `jobId` is empty and the connector block carries identity. |
| Pipeline version | `pipelineVersionRef` (`pipeline:<name>@<version>`), `pipelineVersionAvailable`, `pipelineVersionDigest` | Resolved archive identity/digest (`pipelines/versions/<name>/<version>.json`), or explicit unavailable gap. |
| Execution plan / identity | `executionPlanHash`, `executionPlanAvailable`, `executionPlanMode?`, `executionIdentityKey`, `image?`, `imageDigest` (explicit `null` when unknown), `manifestId`, `manifestAvailable`, `manifestDigest` | Frozen plan/identity and reproducibility manifest reference. |
| Execution/datums | `outcome{execution, dataQuality, publication, partialOutputPolicy?, publicationReason?, outputCommitLifecycle?, quarantine?}`, `datums{total, processed, recovered, failed, skipped, partialOutput}`, `zeroDatumCategory?` | Existing three-dimensional outcome plus counts. |
| Quality evidence | `quality{evidenceState, required, declared, policyHash?, reportHash?, contractOutcome?, contractRequired?, reportAvailable, protectedMirrorAvailable, failedChecks[]}` | Six-state quality classification and hash anchors; full report remains at `jobs/<jobId>/quality.json` and protected mirror. |
| Assessment | `assessment{available, origin, id?, assessmentHash?, rulesVersion?, classification?, productionEligible?, reasons[]}` | Persisted ADR 0009 assessment summary, or legacy-derived read-only classification; no fabricated persisted assessment. |
| Source commitments | `sourceCommitments[]`, `inputCommits[]` | For a job: each input binding as `{kind:"input", path?, key, name?, repo?, branch?, commit}` in declaration order (empty commit means explicitly empty side), plus sorted unique non-empty `inputCommits[]`. For a connector: `{kind:"connectorManifest", connector, version, specHash, sourceIdentityHash, runId?, manifestDigest, beforeCheckpointDigest?, afterCheckpointDigest?}` plus the commit provenance ids in `inputCommits[]` where applicable. |
| Artifacts | `artifacts{manifestAvailable, manifestDigest, count}` | Reference to `artifacts/<jobId>/manifest.json`, digest over its canonical content, and entry count. Artifact entry payloads are expanded on demand (§6) rather than duplicated into every index line. |
| Gaps | `gaps[]` (`code`, `subject`, `message`) | Per-producer missing/unreadable/corrupt evidence codes (for example `manifest_missing`, `quality_evidence_unavailable`, `artifact_manifest_unavailable`, `pipeline_version_unavailable`, `assessment_unavailable`, `job_record_unreadable`). Missing evidence is explicit, never silently omitted. |

Representative entry (abridged):

```json
{
  "schemaVersion": 1,
  "repo": "stage2",
  "commit": "0123456789abcdef",
  "commitRecord": {
    "finished": true,
    "empty": false,
    "lifecycle": "finished",
    "managedJobId": "job-123",
    "managedPipeline": "stage2",
    "branch": "master",
    "createdAt": "2026-12-19T00:00:00Z",
    "provenance": ["aaaaaaaaaaaaaaaa"],
    "provenanceComplete": true
  },
  "producers": [
    {
      "kind": "job",
      "jobId": "job-123",
      "pipeline": "stage2",
      "pipelineVersion": 2,
      "pipelineVersionRef": "pipeline:stage2@2",
      "specCommit": "bbbbbbbbbbbbbbbb",
      "state": "success",
      "outputCommit": "0123456789abcdef",
      "pipelineVersionAvailable": true,
      "pipelineVersionDigest": "sha256:...",
      "executionPlanHash": "cccc...",
      "executionPlanAvailable": true,
      "executionIdentityKey": "dddd...",
      "image": "registry/stage2:v2",
      "imageDigest": "sha256:eeee...",
      "manifestId": "manifest-...",
      "manifestAvailable": true,
      "manifestDigest": "sha256:...",
      "outcome": {
        "execution": "success",
        "dataQuality": "passed",
        "publication": "published",
        "outputCommitLifecycle": "finished"
      },
      "datums": {"total": 10, "processed": 10, "recovered": 0, "failed": 0, "skipped": 0, "partialOutput": false},
      "quality": {
        "evidenceState": "passed",
        "required": true,
        "declared": true,
        "policyHash": "ffff...",
        "reportHash": "1111...",
        "reportAvailable": true,
        "protectedMirrorAvailable": true,
        "failedChecks": []
      },
      "assessment": {
        "available": true,
        "origin": "persisted",
        "id": "ra-...",
        "assessmentHash": "2222...",
        "rulesVersion": 1,
        "classification": "production_ready",
        "productionEligible": true,
        "reasons": []
      },
      "sourceCommitments": [
        {"kind": "input", "key": "raw", "repo": "raw", "branch": "master", "commit": "aaaaaaaaaaaaaaaa"}
      ],
      "inputCommits": ["aaaaaaaaaaaaaaaa"],
      "artifacts": {"manifestAvailable": true, "manifestDigest": "sha256:...", "count": 2},
      "gaps": []
    }
  ],
  "classification": "production_ready",
  "productionEligible": true,
  "assessmentOrigin": "persisted",
  "assessmentIds": ["ra-..."],
  "assessmentHashes": ["2222..."],
  "reasons": [],
  "complete": true,
  "gaps": [],
  "evidenceDigests": {
    "scheme": "sha256-raw-v1",
    "commit": "sha256:...",
    "producers": [
      {"subject": "job-123", "job": "sha256:...", "manifest": "sha256:...", "qualityReport": "sha256:...", "assessment": "sha256:...", "artifactManifest": "sha256:...", "pipelineVersion": "sha256:...", "commit": "sha256:..."}
    ]
  },
  "recordHash": "..."
}
```

Revision-level aggregation follows ADR 0009 §4: if there are no producers,
the entry is `external` (the commit itself may still exist and be returned);
with producers, all assessments must be `production_ready` for
`productionEligible: true`; otherwise the most severe classification in the
precedence order `unverified`, `quality_rejected`, `execution_failed`,
`not_published`, `no_output`, `production_ready` wins, and reasons are the
deduplicated union sorted by `(code, message)`. An unavailable/unreadable
assessment for a producing job forces `unverified` even if its legacy-derived
view would otherwise be eligible, so index/projection bugs fail closed at
 consumers. Connector producers have no job assessment; their eligibility is
 not fabricated—promotion's existing connector commit/policy behavior applies,
 and the entry exposes connector provenance instead (`assessmentOrigin:
 "absent"` for that producer unless another job producer has a persisted
 assessment). A revision with no job producer at all (manual or connector
 only) is `external` at the revision level (`assessmentOrigin: "external"`,
 `classification: "external"`, `productionEligible: false`, reason
 `external_unassessed`) while its connector producer details remain visible.

### 3. Update path and crash safety

All authoritative writes finish durably first; index observation happens
afterwards and never turns an authoritative success into a failure. The
projection is exposed through one internal API:

```go
// Exact package/type names are fixed by the implementation.
type Index interface {
    Lookup(ctx context.Context, repo, commit string, opts LookupOptions) (RevisionProvenance, error)
    Rebuild(ctx context.Context, opts RebuildOptions) (RebuildReport, error)
    Invalidate(repo, commit string) error // or whole-index invalidation
    Status(ctx context.Context) (IndexStatus, error)
}
```

**Single projection function.** `ProjectEntry(repo, commit)` deterministically
builds a `ProvenanceEntry` from authoritative records: commit record, every
producer associated with the commit, job records, embedded manifests,
quality reports + protected mirrors + contracts, execution plans, archived
pipeline versions, ADR 0009 assessments (or legacy-derived evaluation),
artifact manifests, and connector provenance/manifests. It reads no wall
clock and produces canonical sorted output. Re-projection of a key always
replaces the full entry from all current producers, so concurrent updates
converge regardless of event order.

**Observation hooks (after durable authoritative writes):**

| Authoritative event | Observer action |
|---|---|
| Terminal job save after outcome/assessment/manifest quality settlement | Re-project entry for `(output repo, output commit)` when non-empty; also update any previous output commit if the job's output link changed. For no-output jobs, assessments are discoverable by job endpoint, not in the commit-keyed index. |
| Job non-terminal save or output-commit change | Re-project old/new key if an output commit is present (bounded; keeps in-flight/duplicate data fresh). |
| Job explicit deletion | Remove the job from projection; if no producers remain, append a `put` with external/empty producers or `delete` when the commit itself is gone. |
| Quality report / protected mirror / contract write | Re-project the producer's output key (usually followed by terminal job save; hook makes partial order safe). |
| Assessment write (terminal settlement) | Re-project the producer's output key so assessment summary/hash is visible before publication/delivery. |
| Artifact manifest write/delete | Re-project affected key (artifact availability/digest/count). |
| Commit finish / lifecycle transition (`finish`, `abandoned`, `retained`, `discarded`) | Re-project the commit key so commit lifecycle/eligibility matches. |
| Commit deletion (and descendants) | Append delete/put entries for affected keys and remove from any producer links. |
| Pipeline version archive create/update | Version archives are immutable; if a job references a newly written archive, the job hook/rebuild reads it. A dedicated observer may re-project entries referencing that version when known, but a full version scan is never required. |
| Connector run commit publication/checkpoint/manifest | Re-project connector-produced commit keys using the run/commit provenance and immutable connector manifest (ADR 0008); connector delete updates or invalidates affected entries per core policy. |
| Repo deletion / reset | Remove all entries for the repo (or invalidate/remove the index file atomically) so later queries rebuild only live data. |

**Ordering and failure rules:**

1. Write authoritative record(s) atomically and fsync/rename as today.
2. Acquire the index writer lock, ensure the index file is loaded/valid, and
   append one checksummed full-entry `put` line (or delete tombstone), then
   flush/close. The in-memory map is updated only after the durable append
   succeeds (or invalidated on failure). Per-key re-projection is serialized
   by a keyed lock so two producers for the same commit cannot append in a
   contradictory order; full-entry projection makes either order converge.
3. On any index append/read/marshal/write failure: log with repo/commit
   context, remove or mark the index unusable (invalidate), and **return
   success to the authoritative caller**. The next query/observer rebuilds or
   re-projects; no authoritative record is rolled back.
4. Crash windows are safe:
   - crash after authoritative write, before index append: entry is missing
     or stale; read verification (§5) detects it and repairs/reports;
   - crash during append: torn/invalid trailing line makes the file unusable
     and the next query/observer performs a rebuild;
   - crash after index append, before in-memory update: durable line is loaded
     on restart;
   - duplicate/replayed hooks append identical full entries (or no-op if
     `recordHash` matches in memory), so retries are idempotent.
5. **Compaction:** old put lines for the same key accumulate. When the file
   exceeds a configurable line/size ratio over live entries (or at explicit
   rebuild), rewrite a compact snapshot sorted by `(repo, commit)` to a
   same-directory temp file, fsync, and atomic rename. A crash leaves the old
   valid file or the new valid file; a retry is idempotent. Compaction never
   reads or mutates authoritative records differently than rebuild.
6. **Multi-process exclusion:** like the other daemon state roots, one daemon
   owns the state directory. No cross-process locking protocol is added;
   concurrent daemon access is unsupported already.

**No historical scans on the steady-state path:** resolving a commit uses the
in-memory/durable index map (O(1) key lookup) plus bounded authoritative
reads for its producers and their evidence anchors. Hooks discover sibling
producers from the existing in-memory `scheduler.OutputIndex` / job-index
`byOutput` bucket (or the projection's current producer set), never by
walking the jobs directory. Producer-less commit queries read the commit
record directly; they do not scan jobs.

### 4. Rebuild and backfill

**Trigger conditions:** missing file, corrupt header/checksum/torn line,
wrong format/version/projection/classifier rules, explicit operator rebuild,
complete index invalidation after a failed write or restore, or a query whose
targeted verification cannot resolve authoritative producer membership.

**Rebuild algorithm (full, deterministic, atomic):**

1. Enumerate producer/origin candidates once from authoritative roots:
   - all `jobs/<id>/job.json` records (sorted by job directory name; read
     output commit, pipeline, version, input bindings, manifest/quality/
     artifact references and assessment link);
   - connector definitions/runs/manifests (when ADR 0008 implementation
     exists) for connector-produced commit provenance;
   - ADR 0009 `assessments/<jobId>.json` records (or evaluate legacy jobs
     read-only per ADR 0009);
   - commit records for each discovered output commit (and commit id
     provenance for those commits) so `commitRecord` is authoritative.
   - Every input commit presence check is a direct commit-record read; the
     rebuild does not need to materialize full file trees/blobs.
2. Group candidates by `(repo, commit)` and call the same `ProjectEntry`
   function used by observers. Do not invent evidence for missing records;
   record explicit producer/entry gaps (`missing_producer_job`,
   `job_record_unreadable`, `quality_evidence_unavailable`, etc.).
3. Produce a temp snapshot file sorted by `(repo, commit)`, with a valid
   header and one checksummed `put` line per non-empty entry (plus deletes
   only as needed for compaction). Flush/fsync, then atomically rename over
   `indexes/provenance.jsonl`.
4. Only after rename, load the new file into memory and record status
   (entry count, coverage, last rebuild time, format/version). A crash before
   rename leaves the old/missing index; the next query retries rebuild. A
   crash after rename leaves a valid complete snapshot.

The rebuild is one-time legacy/backfill cost. It may stream in sorted
chunks/spill files if the job/output cardinality exceeds memory; deterministic
order and atomic swap are required. No partial snapshot is ever published as
complete. An explicit rebuild is allowed while daemon is running if it
produces a complete temp snapshot and swaps atomically; concurrent observers
append to the old file only before the swap, so the implementation holds the
index writer lock across the final swap/validation (or invalidates and
rebuilds again if an authoritative mutation arrives during rebuild).

**Backfill on upgrade:** no authoritative record rewrite is required.
After upgrading, the first provenance lookup (including promotion plan,
lineage, impact, trace, explain, or the new provenance API) builds the index
lazily if it is missing. An explicit rebuild CLI/API can prewarm large states
without blocking daemon startup/recovery. Backfill of legacy jobs runs the
same projection and legacy-derived assessment evaluator; missing historical
evidence is indexed as explicit gaps rather than blocking the whole rebuild.

**Scoped rebuilds:** v1 exposes only full rebuilds (optional future
`--repo` scoped rebuilds must mark coverage/partial status and are not
authoritative for missing keys). A full rebuild guarantees every discovered
producer is represented.

### 5. Freshness verification and integrity

Because authoritative writes and index appends are not one atomic
transaction, queries verify the entries they return:

- `evidenceDigests` stores, for the exact evidence projection used:
  - raw JSON byte SHA-256 of the commit record (`repos/<repo>/commits/<id>.json`),
    each producer job record (`jobs/<jobId>/job.json`), quality reports and
    protected mirrors when present, execution plan document/embedded plan
    field, pipeline version archive, artifact manifest, and assessment
    record;
  - intrinsic contract hashes already stored in records: manifest id/hash,
    quality `reportHash`/contract identity, assessment `assessmentHash`,
    artifact manifest digest, connector manifest digest.
  The scheme string (`sha256-raw-v1`) identifies the formula; a projection
  version change updates it and rebuilds.
- On a point lookup, after finding the index entry, the query reads the
  bounded set of authoritative records named by that entry and recomputes the
  anchors. If all match, the entry is fresh. If an anchor differs or a new
  producer is discovered through the commit/managed-job link or in-memory
  producer map, the query re-projects just that key, compares/append-updates
  the entry, and returns the fresh projection. If authoritative evidence is
  missing/unreadable, the response includes the corresponding `gaps[]` and
  `complete:false`; a previously indexed hash never substitutes for absent
  evidence.
- If the entry is missing entirely for a commit that exists in the store:
  read the commit record, resolve producer membership via commit
  `managedJobId`/`managedPipeline`, job-index `byOutput`, and in-memory
  `scheduler.OutputIndex`; project the entry; classify external if no
  producer is found. A normal lookup does not walk all job directories. If
  producer membership itself is unavailable/corrupt, return explicit gaps /
  `complete:false` or rebuild once; never report "no producer" silently.
- Index reads may rewrite derived state for self-repair; `sandman check
  --deep` is strictly read-only and reports index mismatch/staleness as a
  non-authoritative warning (`provenance_index_stale`/`index_repair_suggested`),
  never as an authoritative graph violation and never repairs it.

### 6. Query contracts

All product JSON follows [json-contracts.md](../reference/json-contracts.md):
camelCase, deterministic field/array ordering, explicit arrays,
`schemaVersion: 1`, redacted fields only, shared error envelope.

**Internal query contract:**

```go
type LookupOptions struct {
    ExpandArtifacts bool
    ArtifactLimit   int // default 200, max 1000
}

type RevisionProvenance struct {
    SchemaVersion int
    Repo, Commit  string
    Found         bool
    External      bool
    Classification string
    ProductionEligible bool
    AssessmentOrigin string
    AssessmentIDs, AssessmentHashes []string
    Reasons       []ProvenanceReason
    Commit        ProvenanceCommit
    Producers     []ProvenanceProducer
    Complete      bool
    Gaps          []ProvenanceGap
    Truncated     bool
}
```

- `Lookup(repo, commit)` returns one revision's entry. `repo` is required;
  invalid names/ids are `400`/`invalid_request`, missing repository/commit is
  `404`/`not_found`, ambiguous commit-only references (if a convenience route
  allows them) return `409` `commit_id_ambiguous` with candidate repos.
- `LookupByInput(repo, inputCommit, limit, cursor)` is an optional secondary
  posting-list query derived from `producers[].inputCommits` (future/short
  term) to answer “which outputs consumed this input commit?” for rollback
  impact; it never performs history scans after rebuild. The primary contract
  is output-commit keyed, matching the index scope.
- `BatchLookup(repo, commits)` returns entries in requested order with the
  same completeness rules; bounded count per call.
- `Status` returns format/projection/classifier versions, entry count,
  validity/rebuild-needed flag, last rebuild metadata, and file size; no
  authoritative data.

**HTTP surface:** `GET /api/v1/repos/{repo}/commits/{commit}/provenance`
(accept query `expand=artifacts&artifactLimit=N`) returns
`RevisionProvenance` with `schemaVersion: 1`. Additive fields are exposed on
existing promotion/lineage/impact/trace/explain responses only where helpful;
existing endpoints keep their current contracts and source their producer
lookup from the index. Read-only status/rebuild endpoints are added by the
implementation (`GET /api/v1/provenance/status`,
`POST /api/v1/provenance/rebuild` with idempotency/audit behavior matching
other maintenance mutations; rebuild is derived-state maintenance). Existing
`lineage`/`impact`/`trace` public shapes remain unchanged.

**Query semantics:**

- `producers[]` sorted by `(jobId, pipeline, kind)`; deterministic selection
  of "smallest job id" for legacy lineage consumers remains available from
  those sorted ids.
- `sourceCommitments[]` preserve job declaration order; `inputCommits[]`,
  `commitRecord.provenance[]`, `gaps[]`, and `reasons[]` are sorted
  deterministically; gaps de-duplicated per `(code, subject)`.
- `artifacts` always reports the authoritative manifest reference
  (`manifestAvailable`, `manifestDigest`, `count`). With `expand=artifacts`,
  entries are read from `artifacts/<jobId>/manifest.json`, ordered by path
  (stable), bounded by `artifactLimit` with `truncated`/`nextOffset` when
  exceeded; missing/corrupt manifest produces `artifact_manifest_unavailable`
  gap and no fabricated entries.
- `complete` is true only when the commit exists, every producer's required
  evidence was readable/consistent, and no gaps were recorded; `truncated`
  only reflects bounded expansion of artifact payloads (never incomplete
  producer membership).
- External commits return `external:true`, `producers:[]`,
  `classification:"external"`, `productionEligible:false`, reason
  `external_unassessed`, `complete:true` when the commit record is readable.
  The commit record's `provenance`/`lifecycle` are still returned.
- Connector-produced commits return a producer with `kind:"connector"` and
  the connector manifest/provenance details plus commit/provenance links;
  they are not given a job assessment.
- Promotion planning/apply and rollback consume the same lookup contract for
  producer evidence and revision assessment aggregation, replacing per-plan
  directory scans; refusal/blocking codes remain those in
  [promotion.md](../guides/promotion.md). Lineage/impact/trace/explain switch their
  producer lookup to the index while preserving their existing JSON shapes
  and gap vocabulary.

### 7. Compatibility, migration, and downgrade

- **Authoritative records unchanged:** no job, quality, manifest, artifact,
  assessment, commit, or pipeline record is rewritten to introduce the index.
  The optional additive job `assessmentId`/`assessmentHash` fields come from
  ADR 0009, not from the index.
- **Derived format versioning:** `provenance.index` format/projection/rules
  versions are independent of authoritative `schemaVersion`s. A mismatch or
  corruption rebuilds from current authoritative records. Added optional
  index fields within the same projection version are allowed for forward
  compatibility only if readers ignore unknown fields; semantic changes bump
  `projectionVersion` and rebuild. Because no authoritative migration is
  needed, the `indexes` metadata family stays at its baseline; the
  implementation updates `internal/stateinventory` description/consistency
  text and regenerates [state-ownership.md](../operations/state-ownership.md) through
  the documented command.
- **Backup/restore:** `indexes/` is excluded from backups by the existing
  state inventory; after restore a missing file rebuilds from restored
  authoritative roots. If a future backup includes it accidentally, header and
  freshness verification still reject/repair it; restore/verification never
  treats it as authority.
- **Downgrade:** older binaries ignore `indexes/provenance.jsonl`; they
  continue using their own job index/output index. A newer binary never reads
  an older/incompatible file as valid; it rebuilds. No framework downgrade
  refusal is introduced for derived state.
- **Reset/GC/retention:** reset wipes `indexes/`; GC and retention treat the
  file as derived metadata (accounted under storage, rebuildable, not a
  source of reachability for blobs/commits). Index removal never deletes
  authoritative evidence.

### 8. Rejected alternatives

- **Make the index authoritative for provenance.** Rejected: every
  authoritative write would need a second durable store coordinated
  transactionally; lost index updates would lose provenance, and rebuild
  semantics already satisfy query performance while keeping authoritative
  records single-source.
- **Extend `jobs.jsonl` with full provenance fields.** Rejected: job records
  are job-centric, do not represent external/connector commits cleanly, grow
  unbounded with embedded manifests/artifacts, and listing/retention queries
  should not pay provenance verification costs. A separate keyed projection
  keeps concerns and rebuild triggers independent.
- **Keep only an in-memory map rebuilt at startup.** Rejected: startup cost
  is proportional to all jobs, query paths still lack rich evidence, and
  daemon restarts/read-only tools cannot answer without full scans. The
  durable log removes startup scans on the steady-state path.
- **Scan jobs/commits on each query with caching.** Rejected: historical
  scans stay in the query path and benchmark tests cannot bound lookup cost;
  explicit gaps and targeted verification belong in the index contract.
- **Store artifact payload listings inside every index entry.** Rejected:
  large artifact manifests bloat/rewrite the log; the manifest digest/count
  reference plus bounded on-demand expansion provides the same information
  with authoritative validation.
- **Trust index absence as proof there is no producer/evidence.** Rejected:
  crash windows and explicit deletions make absence ambiguous; queries read
  the commit/authoritative links and report explicit gaps or rebuild.
- **Register an authoritative metadata migration for derived index files.**
  Rejected: would block downgrades and create migration work for data that is
  rebuildable; lazy rebuild plus format-version checks is sufficient.
- **Repair/rebuild during deep consistency check.** Rejected: ADR 0007
  requires deep check to be strictly read-only; index staleness is a derived
  warning, never an authority violation or mutation trigger.

### 9. Consequences and enforcement

- New internal package (proposed `internal/provenance` or equivalent) owns
  pure entry/projection types, canonical ordering/hash, format codec, and
  freshness verification; daemon wiring owns hooks, the durable file, locks,
  rebuild/backfill, and query endpoints. `scheduler.OutputIndex` remains for
  active scheduling decisions or is fed from the same producer map; legacy
  `lineage`/promotion paths consume the shared lookup API.
- Implementation must update `internal/stateinventory` root metadata (no new
  root) and regenerate state ownership docs through the documented command;
  persistence guarding must keep index writes explicitly best-effort/
  derived (they never fail authoritative writes, matching
  [persistence-classification.md](../architecture/persistence-classification.md)).
- Tests and fixtures:
  - format round-trip, CRC/header/torn-line corruption, last-put-wins,
    duplicate/concurrent hook updates, no-op `recordHash`, compaction crash
    safety, and stale-entry repair on query;
  - projection contract fixtures covering: successful job with quality pass,
    no-quality policy, failed/killed/skipped/partial outputs, quarantined/
    retained/abandoned commits, zero-datum no-output jobs (job endpoint, not
    commit entry), legacy job without plan/assessment (legacy-derived),
    missing/corrupt manifest/quality/artifact/pipeline-version gaps, multiple
    duplicate producers sorted deterministically, external/manual commits,
    connector commits with source manifest/checkpoint provenance, replay and
    backfill lineage, and assessment persistence/tamper;
  - update-path crash tests at every hook boundary (authoritative write done,
    index append absent/torn/after), rebuild atomic swap crash points,
    explicit job/commit/repo deletion tombstones, and reset/backup/restore;
  - parity tests comparing promotion/lineage/impact/trace/explain outputs
    before and after index-backed lookup (existing vocabulary and gap codes
    unchanged), deep-check read-only non-mutation test for stale/corrupt
    index;
  - backfill tests from pre-index state fixtures, format/projection/classifier
    version mismatch rebuild, and legacy record preservation;
  - benchmark fixtures for millions of jobs/commits demonstrating promotion
    provenance lookup, lineage, and the new provenance endpoint avoid
    historical job/commit scans; record measured baselines/after results in
    the repository benchmark docs per existing convention;
  - redaction/sentinel tests ensuring no secret/env values reach index lines,
    queries, gaps, or logs; source commitments include names/hashes/ids only.
- Ordering: index format + pure projection + durable writer/hook
  integration + query endpoint and lineage/promotion consumers first;
  rebuild/backfill + integrity verification/staleness repair +
  promotion/rollback integration and benchmark fixtures next; connector
  producer projection follows ADR 0008 connector implementation.
