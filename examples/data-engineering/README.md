# Data-engineering example

A small, bounded, deterministic single-machine workflow that takes a fixed
PostgreSQL source table through incremental cursor ingestion, transformation,
schema and quality checks, a versioned dataset contract, quarantine
investigation, recovery, and promotion onto a production branch.

The example runs on one loopback host with a disposable process-backend
daemon, a generated deterministic fake PostgreSQL protocol server, and host
Python 3. It requires no Docker, Kubernetes, network access, cloud account,
real PostgreSQL server, or S3 service. It intentionally exercises two
failures: a source schema change that blocks ingestion with `schema_changed`,
and an incremental update carrying a non-positive amount that the pipeline
quality gate rejects and quarantines.

- **Design and expected-results contract:**
  [data-engineering example specification](../../docs/examples/data-engineering-example-specification.md)
- **Connector contracts:**
  [PostgreSQL source connector](../../docs/connectors/postgres-connector.md) and
  [S3-compatible source connector](../../docs/connectors/s3-connector.md)
- **Quality, contracts, and promotion:**
  [quality gates](../../docs/reference/quality-gates.md),
  [dataset contracts](../../docs/guides/dataset-contracts.md),
  [promotion](../../docs/guides/promotion.md), and
  [failure recovery](../../docs/guides/failure-recovery.md)

## Run the verification

From the repository root:

```sh
make test-data-engineering-example
```

The target builds a fresh temporary `sandman` binary and runs
`scripts/data-engineering-example-test.sh`, which invokes
`examples/data-engineering/run_example.py --json`. You can also run the driver
directly against an existing binary:

```sh
python3 examples/data-engineering/run_example.py \
  --sandman ./sandman --json
```

Requirements: Linux or macOS, the built `sandman` CLI, Python 3, POSIX
utilities, and free loopback ports. The driver starts the fake PostgreSQL
server and a disposable daemon on `127.0.0.1` with temporary state, waits for
readiness, and terminates and removes them on exit (pass `--keep-work` to
retain the temporary work directory and logs for inspection).

When the checkout itself lives under `/tmp`, the driver exposes the example
assets through a stable non-`/tmp` symlink because the process backend
translates container-style `/tmp` path arguments to the job temporary
directory. Generated projects set `PYTHONDONTWRITEBYTECODE=1`,
`PYTHONHASHSEED=0`, `TZ=UTC`, `LC_ALL=C.UTF-8`, and `LANG=C.UTF-8`.

`--outcomes <path>` overrides the expected-outcomes manifest, for example to
verify that a corrupted expected digest fails the run. `--connector s3`
validates the optional S3-compatible connector declaration offline and reports
the substitution as unverified; the default driver executes the PostgreSQL
scenario.

## What the driver verifies

1. **Offline checks and setup:** `connector validate` for
   `connectors/orders-postgres.yaml` and `connectors/orders-s3.yaml`;
   `contract validate` for `contracts/orders-curated-v1.json` (canonical hash
   `8c06739dea2ee4ca17868a8e339e9b7c1e7d6871d8ad33223e912b8a988f883d`);
   contract apply/bind; out-of-band `pg-password` secret creation; connector
   creation and status; generated project validation and apply.
2. **Initial dataset (v1):** cursor ingestion of the int4 fixture produces
  the raw tree digest
  `74b2c678cf96809a25a5585aaafd85e3dd5af2ebaa3d59e5bf3b990af76c13ed` with
  three shards and four rows; the `curate` job transforms three datums and
  passes the `orders-quality` gate; the curated tree digest is
  `30bd66a4b9f2a123cc9b75fd99befdb9e856448cf167ec04c32b8f62db6d7095`
   (4 records); the path-scoped contract check passes; `curate@master` is
   bootstrapped from the verified candidate. A repeated unchanged source run
   publishes no commit, moves no branch, and triggers no downstream job.
3. **Schema change, investigation, and reset recovery:** the int8 fixture
   causes a failed connector run with `error.code: schema_changed`,
   `error.retryable: false`, an empty `targetCommit`, an unchanged checkpoint
   and branch head, and no downstream job. Read-only status/runs/inspect
   checks confirm the prior committed schema fingerprint. Explicit
   `connector reset-checkpoint --confirm` clears the checkpoint and records
   history; the next run succeeds as a fresh baseline with raw tree digest
  `0b08cd7e4ad657a43221c4c8b30b003e2ef96d25613cf35db163b9a1086de6f2`
  and a new manifest/schema fingerprint, while the curated candidate tree
   digest remains the v1 digest.
4. **Quality failure, quarantine, and recovery:** the quality-failure fixture
   incrementally updates row `1002` and adds row `1005` with
   `amount_cents: 0`, producing raw tree digest
   `358d535da32355310370ba9d4fb854f05c7993c6dac274682d132abc132e3cd1`.
   The `curate` job settles `failure` with `quality.state: "quarantined"`,
   `failedChecks` containing `orders-quality`, and quality-check logs
   containing `check_orders: orderId=1005 amount_not_positive (0 <= 0)` and
   `check_orders: FAILED with 1 error(s)`. The recovery summary reports
   `quality_rejected`, an abandoned output, and blocked promotion. The
   quarantine commit on `quarantine@quarantine-out` under `.quarantine`
   contains the four staged files (5 records) with payload digest
   `619f1d46ceeff69cee57efdac728621af37958bb68777ee5dee8e4e718c59b66`;
   the quarantine contract check fails on `amountCents`. `curate@candidate`
   and `curate@master` do not move. Replacing the fixture with the repaired
   source state produces the single changed row (raw tree digest
   `966a2c798f7eb547d0b4cd70509c9d2e490faa81734f83835e735bceb1cd9d08`),
   a passing `curate` job, curated tree digest
   `64d7938ac605a41b0af240523ecc21dc9555bbdf1e07d985242333c553c90cf5`
   (5 records), and a passing contract check.
5. **Promotion:** `promote plan` reports an applyable plan with the v1
   destination head, v2 result revision, passed validation, and a plan hash;
   `promote apply` completes with reviewed head/plan pins and idempotency key
   `data-engineering-orders-v2`, moves `curate@master` to the v2 commit,
   records prior/resulting heads, and is visible through `promote inspect`
   and `promote list`.

The driver exits `0` only when every assertion passes and emits one
schema-versioned JSON summary with checks, digests, commits, promotion
records, and the optional S3 validation result. A failed assertion exits
non-zero naming the failing check and the expected/actual digest or field.

## Expected digests

| State | Raw tree SHA-256 | Curated tree SHA-256 | Records |
| --- | --- | --- | --- |
| v1 | `74b2c678cf96809a25a5585aaafd85e3dd5af2ebaa3d59e5bf3b990af76c13ed` | `30bd66a4b9f2a123cc9b75fd99befdb9e856448cf167ec04c32b8f62db6d7095` | 4 |
| schema change (fresh baseline) | `0b08cd7e4ad657a43221c4c8b30b003e2ef96d25613cf35db163b9a1086de6f2` | `30bd66a4b9f2a123cc9b75fd99befdb9e856448cf167ec04c32b8f62db6d7095` | 4 |
| quality failure | `358d535da32355310370ba9d4fb854f05c7993c6dac274682d132abc132e3cd1` | rejected (quarantine payload `619f1d46...9b66`) | 5 |
| recovered (v2) | `966a2c798f7eb547d0b4cd70509c9d2e490faa81734f83835e735bceb1cd9d08` | `64d7938ac605a41b0af240523ecc21dc9555bbdf1e07d985242333c553c90cf5` | 5 |

Commit IDs and timestamps vary between runs; assertions use content tree
digests, manifest digests, branch heads relative to captured pre/post
commits, and audit fields.

## Scope and limitations

The fake PostgreSQL server implements only the protocol slice the connector
uses for trust authentication, read-only setup, schema introspection, and
keyset pages over `(updated_at, id)`; it is not a PostgreSQL release, TLS,
role-grant, or SQL execution claim. Cursor mode relies on unique, non-null,
monotonically increasing `(updated_at, id)` and does not test deletions.

The optional S3-compatible declaration (`connectors/orders-s3.yaml`) and
deterministic unversioned HTTP fixture (`scripts/fake_s3.py`) are provided for
the substitution profile described in the specification, and the declaration
is validated offline. The default verification exercises the PostgreSQL
profile; the S3 substitution is reported as unverified. S3 has no
result-schema fingerprint or `schema_changed` connector error, so the
connector-level schema-change drill is PostgreSQL-specific.

## Files

```text
README.md                                   this walkthrough
connectors/orders-postgres.yaml             PostgreSQL connector declaration
connectors/orders-s3.yaml                   optional S3-compatible declaration
contracts/orders-curated-v1.json            path-scoped dataset contract
fixtures/orders-state-*.json                deterministic source states
expected/outcomes.json                      expected digests and assertions
scripts/fake_postgres.py                    minimal PostgreSQL protocol 3.0 fixture
scripts/fake_s3.py                          optional minimal S3-compatible HTTP fixture
scripts/curate.py                           raw-shard-to-curated transform
scripts/check_orders.py                     curated-dataset quality check
run_example.py                              local driver and verifier
```

Supporting entry point:
[`scripts/data-engineering-example-test.sh`](../../scripts/data-engineering-example-test.sh)
and the `test-data-engineering-example` Make target.
