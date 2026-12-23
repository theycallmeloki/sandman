# PostgreSQL Docker workflow example

An opt-in end-to-end workflow that runs a real PostgreSQL server
(`postgres:17-alpine` by default) in a disposable Docker container and drives
it through Sandman: schema and least-privilege role assertions, incremental
cursor ingestion, transformation, a pipeline job with a quality gate,
quarantine of a rejected revision, recovery, promotion, and audit checks.

Unlike the deterministic fake-protocol
[data-engineering example](../data-engineering/README.md), this example uses
a real PostgreSQL release and the real PostgreSQL wire protocol (SCRAM
authentication, `information_schema`, `ALTER TABLE`, and role permissions).
The transform, quality-check, contract, and expected-outcome assets are
copied from the data-engineering example and remain byte-for-byte compatible.

## Requirements and skip behavior

- Docker CLI and a reachable Docker daemon.
- The PostgreSQL image (`--docker-image`, default `postgres:17-alpine`). If it
  is not present locally the driver pulls it once; that is the only permitted
  network access.
- A built `sandman` CLI, Python 3 (standard library only), POSIX utilities,
  and free loopback ports.
- No Makefile, daemon state, or pre-existing database is required.

Docker is strictly opt-in. When the Docker CLI, daemon, or PostgreSQL image is
unavailable, the driver reports `"skipped": true` with a `skipReason` and
exits `0` (the shell wrapper prints `SKIP`). Pass `--require-docker` (or set
`POSTGRES_DOCKER_EXAMPLE_REQUIRE=1`) to make unavailable prerequisites fail
instead. No other check is ever skipped.

## Run

From the repository root, the opt-in Make target builds a fresh temporary
`sandman` binary (so an installed binary cannot mask the checkout) and runs the
driver. By default it preserves the skip behavior above; set
`POSTGRES_DOCKER_EXAMPLE_REQUIRE=1` to require Docker and fail closed:

```sh
make test-postgres-docker-example
POSTGRES_DOCKER_EXAMPLE_REQUIRE=1 make test-postgres-docker-example
```

The target is not part of `make test` or the deterministic
release-qualification gate. CI runs it in `.github/workflows/examples.yml` with
`POSTGRES_DOCKER_EXAMPLE_REQUIRE=1` on a Docker-capable runner, so a missing
daemon or image pull failure fails the job instead of skipping.

The wrapper and driver are also usable directly with an existing binary:

```sh
SANDMAN_BIN=./sandman scripts/postgres-docker-example-test.sh
# or directly:
python3 examples/postgres-docker-workflow/run_example.py \
  --sandman ./sandman --json
# require Docker (CI opt-in):
python3 examples/postgres-docker-workflow/run_example.py \
  --sandman ./sandman --require-docker --json
```

`--keep-work` retains the temporary work directory, daemon log, and container
log location for inspection; `--outcomes <path>` overrides the expected
outcomes manifest. The container, daemon, temporary state, and generated
`__pycache__` directories are removed on exit. Credentials are random per
run, never written to checked-in files, never emitted in command output or the
JSON summary, and passed to the container through a mode-0600 environment
file and to Sandman as an out-of-band secret.

## What the driver verifies

1. **Docker prerequisites:** `docker version`, image presence (pull only if
   missing), and a labeled disposable container named
   `sandman-pg-docker-<pid>-<random>` published on `127.0.0.1` only.
2. **Real schema and permissions:** loads `fixtures/001-schema-v1.sql` and
   asserts `information_schema.columns` matches `id integer, updated_at
   timestamptz, customer_id text, status text, amount_cents integer`; creates
   a non-superuser `reporter` role with `SELECT`-only grants and asserts
   `rolsuper/rolcreatedb/rolcreaterole` are false, `SELECT` succeeds, and
   `INSERT` is denied.
3. **Offline validation and setup:** connector validation, contract
   validation (canonical hash
   `8c06739dea2ee4ca17868a8e339e9b7c1e7d6871d8ad33223e912b8a988f883d`),
   contract apply/bind, ephemeral `pg-password` secret creation, connector
   creation with resolved secret, and project validation/apply.
4. **Initial dataset (v1):** live cursor ingestion produces raw tree digest
   `74b2c678cf96809a25a5585aaafd85e3dd5af2ebaa3d59e5bf3b990af76c13ed`,
   manifest schema fingerprint `808c8f54...`, and three shards/four rows; the
   `curate` job transforms three datums with a passing `orders-quality` gate
   to curated tree digest
   `30bd66a4b9f2a123cc9b75fd99befdb9e856448cf167ec04c32b8f62db6d7095`
   (4 records); the path-scoped contract passes; `curate@master` is
   bootstrapped. A repeated unchanged run publishes no commit, moves no
   branch, and triggers no downstream job.
5. **Real schema change and reset:** `ALTER TABLE orders ALTER COLUMN
   amount_cents TYPE bigint` (fixture `002-schema-change.sql`) is asserted in
   `information_schema`; the connector run fails with `schema_changed`
   (`retryable: false`), leaves checkpoint and branch heads unchanged, and
   triggers no downstream job. Explicit `connector reset-checkpoint --confirm`
   records reset history; the next run succeeds as a fresh baseline (raw tree
   digest `0b08cd7e...`, int8 schema fingerprint) while the curated candidate
   tree digest stays at v1.
6. **Quality failure, quarantine, and recovery:** fixture
   `003-quality-failure.sql` updates row 1002 and inserts row 1005 with
   `amount_cents: 0`; ingestion produces raw tree digest
   `358d535d...`, and the `curate` job settles `failure` with
   `quality.state: "quarantined"`, `failedChecks: ["orders-quality"]`, and
   deterministic `check_orders` log evidence. Quarantine evidence is written
   to `quarantine@quarantine-out` under `.quarantine` (payload digest
   `619f1d46...`), the quarantine contract check fails on `amountCents`, and
   candidate/master stay unchanged. Fixture `004-recovered.sql` repairs row
   1005; the connector produces raw digest `966a2c79...`, and `curate`
   succeeds to curated digest
   `64d7938ac605a41b0af240523ecc21dc9555bbdf1e07d985242333c553c90cf5`
   (5 records) with a passing contract.
7. **Promotion:** `promote plan` is applyable with the v1 destination head
   and passed validation; `promote apply` with reviewed plan/head pins and
   idempotency key `data-engineering-orders-v2` moves `curate@master` to the
   v2 commit; `promote inspect` and `promote list` expose the completed audit
   record, and the promoted master tree matches the v2 digest.

The driver emits one schema-versioned JSON summary with Docker metadata,
schema assertions, digests, commits, promotion records, and skip status. It
exits non-zero naming the failing check and expected/actual value on any
assertion failure.

## Files

```text
README.md                              this walkthrough
connectors/orders-postgres.yaml        PostgreSQL connector declaration
contracts/orders-curated-v1.json       path-scoped dataset contract
expected/outcomes.json                 expected digests and schema fingerprints
fixtures/001-schema-v1.sql             real initial table and rows (int4)
fixtures/002-schema-change.sql         real INT4 -> INT8 column alteration
fixtures/003-quality-failure.sql       real incremental bad-row update/insert
fixtures/004-recovered.sql             real repaired-row update
scripts/curate.py                      raw-shard-to-curated transform
scripts/check_orders.py                curated-dataset quality check
run_example.py                         Docker/daemon driver and verifier
```

Supporting entry point:
[`scripts/postgres-docker-example-test.sh`](../../scripts/postgres-docker-example-test.sh).

Make target: `test-postgres-docker-example` (documented above and listed in
[`docs/examples/README.md`](../../docs/examples/README.md)).
