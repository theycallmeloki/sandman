# Long-chain workflow invariant harness

`TestWorkflowInvariantLongChain` (`workflow_invariant_test.go`) is a bounded,
deterministic in-process qualification fixture that exercises the production
daemon HTTP API, store, publication/delivery path, quality gates, promotion,
backfill, replay, backup/restore, rollback, and GC as one continuous workflow
chain:

```text
ingest -> train -> validate -> promote -> backfill -> replay
       -> backup -> restore -> rollback -> GC -> replay again
```

It is the long-chain workflow invariant gate for the fourth-audit/M14
qualification set. A failure names the stage (`workflow invariant stage
"<stage>"`) and the broken invariant.

## Command

```sh
make test-workflow-invariants
# equivalent direct invocation (bounded, deterministic, in-process):
CGO_ENABLED=0 go test -count=1 -timeout 5m \
  -run '^TestWorkflowInvariantLongChain$' .
```

The same target is wired into `make release-qualify`,
`scripts/release-check.sh`, the CI `correctness` job
(`.github/workflows/go.yml`), the nightly qualification job
(`.github/workflows/nightly.yml`), and the release workflow's qualification
job (`.github/workflows/release.yml`). There are no retries or
`continue-on-error` settings; `-count=1` defeats the test cache.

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

## Boundaries

- The harness uses the process execution backend and in-process daemon
  handlers over loopback HTTP; it does not run containers, a real worker
  fleet, Kubernetes, or external services.
- It exercises bounded state (two data revisions, two backfill items, small
  files) to stay fast and deterministic in PR CI. Scale, crash-injection,
  and long-duration behavior remain covered by their dedicated gates
  (`docs/deep-check.md`, `docs/backup.md`, `docs/benchmarks.md`,
  `docs/sustained-workload.md`, `docs/lifecycle-models.md`).
- Determinism refers to stage order, inputs, transform commands, and
  asserted content/lineage relationships; generated job IDs and timestamps
  are intentionally not fixed.
