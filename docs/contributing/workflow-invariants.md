# Long-chain workflow invariant harness

`TestWorkflowInvariantLongChain` (`workflow_invariant_test.go`) is a bounded,
deterministic in-process qualification fixture that exercises the production
daemon HTTP API, store, publication/delivery path, quality gates, promotion,
backfill, replay, backup/restore, rollback, and GC as one continuous workflow
chain. `TestWorkflowInvariantBoundaryFaults`
(`workflow_boundary_fault_test.go`) is its companion bounded fault-injection
matrix: it injects one deterministic failure at each intermediate boundary
(ingest, train, validate, promote, backfill, backup, restore, rollback, GC)
and verifies recovery/reconciliation, idempotent retry/restart, and
invariant preservation with the same stage-labelled failures.
`TestWorkflowInvariantRetainedRevisionsAndProvenance`
(`workflow_revision_invariant_test.go`) asserts retained-revision
readability, complete reverse provenance and quality evidence, no rejected
auto-promotion, replay equivalence, attribution, and non-duplicated restored
operations across retention and backup/restore.

```text
ingest -> train -> validate -> promote -> backfill -> replay
       -> backup -> restore -> rollback -> GC -> replay again
```

It is the long-chain workflow invariant gate for the consistency
qualification set. A failure names the stage (`workflow invariant stage
"<stage>"`) and the broken invariant. The canonical invariant-to-test and
qualification-gate index is
[`regression-coverage-map.md`](regression-coverage-map.md); this page remains
the detailed harness and stage-invariant map.

## Command

```sh
make test-workflow-invariants
# equivalent direct invocations (bounded, deterministic, in-process):
CGO_ENABLED=0 go test -count=1 -timeout 5m \
  -run '^TestWorkflowInvariantLongChain$' .
CGO_ENABLED=0 go test -count=1 -timeout 5m \
  -run '^TestWorkflowInvariantBoundaryFaults$' .
CGO_ENABLED=0 go test -count=1 -timeout 5m \
  -run '^TestWorkflowInvariantRetainedRevisionsAndProvenance$' .
```

The same target is wired into `make release-qualify`,
`scripts/release-check.sh` (per-gate label `workflow invariant harness
(long-chain, boundary faults, retained revisions)`), the CI `correctness`
job (`.github/workflows/go.yml`, 10-minute
step timeout), the nightly `consistency-qualification` job
(`.github/workflows/nightly.yml`), and the release workflow's
`consistency-qualification` job (`.github/workflows/release.yml`), whose
`release` job depends on it. It is not folded into
`make qualify-consistency`: CI, nightly, and
release qualification each run `make test-workflow-invariants` as one
separate step, so the three suites run once per pass and a failure blocks the
gate with a non-zero exit and stage/invariant-labelled test output. There are
no retries or `continue-on-error` settings; `-count=1` defeats the test
cache.

## Stages and asserted invariants

The harness starts one daemon on a temporary state directory with the
process execution backend and a deterministic image digest, then runs the
real HTTP routes through the Go client. No Docker, Kubernetes, network, or
external service is used.

| Stage | What runs | Invariants asserted |
| --- | --- | --- |
| Setup | Creates the `raw` repository and three quality-gated pipelines (`ingest`, `train`, `validate`) on candidate output branches. | Pipeline creation succeeds; no work runs before input exists. |
| Ingest | Commits `sample.txt` on `raw@master` and waits for the automatically triggered `ingest` job. | Job succeeds; quality summary/report/contract are bound to job, pipeline, and output commit; all declared checks pass; output files are byte-exact; `ingest@candidate` points at the output commit. |
| Train | The `ingest` output triggers `train`. | Same quality/report/contract assertions; deterministic `model.txt` and `metrics.json` content; `train@candidate` head equals the output commit. |
| Validate | The `train` output triggers `validate`. | Same quality assertions; deterministic `model.txt` and `validation.json`; `validate@candidate` head equals the output commit. |
| Promote | A second raw revision (v2) repeats ingest/train/validate while production is bootstrapped at v1. A promotion plan and apply move `validate@candidate` v2 to `validate@production`. | Plan is dry-run, applyable, bound to source/destination/rollback heads and plan hash, with every required validation check passed; apply completes, moves the branch v1->v2, records rollback revision v1 and complete eligible producer evidence; same-key retry returns the stored record (`replayed`) without another branch move or delivery; production serves v2 bytes. |
| Backfill | A backfill over `raw@master` from v1 to v2 re-executes `ingest` into `ingest@backfill` with concurrency 1. | Accepted backfill has schema version and 2 planned items; both items succeed with job/output evidence and backfill execution plans; destination commits are on `ingest@backfill` with source provenance; the backfill destination head serves v2; normal candidate and source branch heads are unchanged. |
| Replay | The v2 train job is replayed in full mode. | Replay result links the original job, uses full mode, a distinct isolated replay branch, matching plan comparison, and a replay execution plan; new job succeeds with pinned image digest, manifest lineage/attempts, byte-identical output, and quality evidence; original candidate head is untouched; repeating the request is deduplicated to the same job. |
| Backup | A live backup is streamed through the API and verified. | Archive is non-empty and verifies (manifest entries, checksums, semantic reference graph); manifest includes the promotion record, backfill record, original/replay job records, production ref, and backfill ref. |
| Restore | A restore drill extracts the archive into an isolated target with `--deep`, then a fresh daemon starts on the restored state. | Drill reports success, full file restoration, valid state inventory, semantic verification, checked records with no invalid records, and a complete deep check with zero violations/checks failed; restored daemon serves all branch heads, promotion/backfill/replay/job/quality records, and output bytes; restored quality reports remain contract-bound. |
| Rollback | A rollback plan and apply restore `validate@production` from the promoted v2 to v1. | Plan is dry-run, applyable, names the promotion and rollback revision; apply completes as a rollback of the promotion, moves production v2->v1, leaves candidate/backfill/replay branches intact; same-key retry is replayed without another branch move; production serves v1 bytes. |
| GC | An unreferenced orphan blob is planted in the restored state; GC plan is inspected, ID dry-run verified, then garbage collection is applied through the API. | Plan is read-only (whole state tree unchanged), reports exactly the orphan unreferenced candidate, and does not delete it; apply deletes the orphan, preserves reachable blobs/branches/jobs/quality evidence, leaves no further blob candidates, serves all revisions, and passes the metadata `check`. |
| Replay again | After restore, rollback, and GC, the v2 validate job is replayed in full mode on the restored daemon. | New replay job succeeds with pinned digest, manifest lineage, byte-identical validation output, and quality evidence; replay branch head equals the new output while production stays rolled back to v1 and candidate/replay branches are unchanged. |

## Retained revision, provenance, and restore invariants

`TestWorkflowInvariantRetainedRevisionsAndProvenance` reuses the same
in-process daemon/client fixture and adds a bounded retention and
backup/restore pass over retained revisions and a deliberately
quality-rejected output branch:

| Area | Invariants asserted |
| --- | --- |
| Rejected output branch | A quality-rejected job on a production output branch settles `failure` with a failed `requiredPaths` check, abandons its managed output commit, leaves the production branch at its prior head, creates no promotion record, and produces a quality-rejected, non-eligible provenance entry; planning and applying an explicit promotion of the rejected revision are refused without moving the branch. |
| Retained revisions | After retention prunes job scratch/logs and collects an unreferenced orphan blob, every retained raw/live/backfill/replay revision remains readable with byte-exact file sets and unchanged branch heads; protected quality evidence remains present and GC reports no remaining blob candidates. |
| Provenance and quality evidence | Every retained produced revision resolves through the reverse provenance index with `complete` true, no gaps, one matching producer job, frozen input bindings/commit provenance, manifest/pipeline-version/execution-plan evidence digests, and an assessment bound to a passing quality contract; external source revisions stay explicit external non-eligible entries. |
| No rejected auto-promotion | Rejected revisions and their promotion attempts never advance production or create applied promotion/delivery state; a rejected promotion record remains rejected after restore. |
| Replay equivalence | Replaying the v2 train job yields a distinct output commit with byte-identical files, matching plan comparison, matching frozen input bindings and manifest intent/datum counts (modulo the pinned image reference), and identical quality-check outcomes; repeated replay requests deduplicate to the same job. |
| Restore and no duplicate operations | A deep restore drill and freshly started daemon preserve branch heads, retained revision bytes, provenance, quality evidence, promotion/backfill/replay records, and the exact job set. Same-key promotion retry on the restored daemon replays the stored record without moving a branch, adding a delivery, job, or promotion record; repeated replay deduplicates without adding jobs; completed backfill items are not re-dispatched. |
| Attribution | Per-job usage documents measure timing/transfer/storage with explicit CPU measurement or unavailable state, live pipeline usage counts only live jobs (historical replay/backfill excluded), the usage report reconciles live/historical flags and totals, storage attribution reconciles to storage totals, and all of these survive retention and restore. |

## Intermediate boundary fault matrix

`TestWorkflowInvariantBoundaryFaults` injects a bounded failure at each
intermediate workflow boundary, then asserts that durable state converges
without violating the chain invariants. Every subtest uses the same
`workflow invariant stage "<stage>": ...` failure label.

| Stage | Injected fault | Recovery/retry checks | Invariants preserved |
| --- | --- | --- | --- |
| Ingest | `publicationFault` fails the raw-to-ingest subscriber job save on commit finish. | The raw delivery stays unresolved with a failed subscriber and no ingest job; restart reconciliation creates exactly one ingest job, and the chain runs train/validate once. Repeated reconciliation is idempotent. | Raw head is the finished commit; ingest/train/validate outputs, quality reports/contracts, branch heads, and byte-exact files match the fault-free chain. |
| Train | `publicationFault` fails the train-to-validate subscriber job save on train output publication. | Train succeeds and is durable while the validate delivery is unresolved; restart creates exactly one validate job; repeated reconciliation does not duplicate work. | Train output commit, quality evidence, candidate head, and downstream validation output/head are preserved. |
| Validate | `publicationFault` stops validate output delivery after downstream notification. | The validate job and output stay durable with the delivery left mid-flight; restart reconciliation completes the delivery once; repeated reconciliation creates no jobs. | All three jobs/outputs/quality reports and branch heads are unchanged; raw/ingest/train deliveries remain delivered. |
| Promote | `promotionFault` stops promotion apply at the after-CAS boundary (destination branch already moved, durable record still open). | Restart reconciliation finalizes the completed promotion and delivery once; same-key retry is a replayed idempotent response; no second record or branch move. | Production moves v1->v2 exactly once; candidate and raw heads unchanged; rollback revision, producer eligibility evidence, delivery key, and byte-exact promoted files preserved. |
| Backfill | `backfillFault` stops the accepted backfill coordinator before dispatch. | The durable record keeps two pending items and creates no jobs; restart resumes both items with frozen backfill plans; repeated resume/restart reuses item/job identities and creates no duplicates. | Destination commit provenance, output bytes, job plans, source/candidate heads, and item progress invariants hold. |
| Backup | A faulting stream writer returns ENOSPC partway through the backup response. | The truncated stream fails archive verification; retry through the HTTP client produces a verified archive whose manifest covers jobs, pipelines, and refs. | Branch heads, jobs, output bytes, and metadata check stay intact across the failed backup. |
| Restore | A truncated archive is rejected before target creation, and an unavailable target path is rejected as `invalid_target`. | Both failures leave live state byte-identical and create no target; a retry into a fresh target passes the deep restore drill and starts a fresh daemon. | Restored branch heads, job/quality records, output bytes, and deep check bind to the pre-fault state. |
| Rollback | `promotionFault` stops rollback apply at the after-CAS boundary (production already rolled back, durable record still open). | Restart reconciliation finalizes the completed rollback; same-key retry is replayed with no new branch move, audit record, or delivery. | Production returns to v1 exactly once; candidate/raw heads, promoted delivery, rollback revision, and v1 bytes are preserved. |
| GC | An unreadable durable job record makes lineage evidence unavailable. | GC plan reports unknown reclaimability read-only with no candidates; collect refuses and deletes nothing; after repair retry collects only the orphan blob; repeated GC is idempotent. | Reachable blobs, branch heads, jobs, quality evidence, and output reads stay intact; metadata check passes. |

## Boundaries

- The harness uses the process execution backend and in-process daemon
  handlers over loopback HTTP; it does not run containers, a real worker
  fleet, Kubernetes, or external services.
- It exercises bounded state (two data revisions, two backfill items, small
  files) to stay fast and deterministic in PR CI. Scale, process-crash
  boundaries, and long-duration behavior remain covered by their dedicated
  gates (`docs/operations/deep-check.md`, `docs/operations/backup.md`, `docs/contributing/benchmarks.md`,
  `docs/contributing/sustained-workload.md`, `docs/architecture/lifecycle-models.md`).
- Determinism refers to stage order, inputs, transform commands, and
  asserted content/lineage relationships; generated job IDs and timestamps
  are intentionally not fixed.
