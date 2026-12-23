# Sandman Python SDK

Status: Preview — independently versioned typed sync/async client over the current Sandman daemon HTTP JSON API; real-daemon integration tests remain opt-in.

The Sandman Python SDK in `sdk/python/` is a typed sync and async client over the
Sandman HTTP JSON API. It mirrors the server contracts in
[`docs/reference/json-contracts.md`](../reference/json-contracts.md) and does not reimplement server
planning, scheduling, promotion policy, or quality decisions.

## Install

The distribution name is **`sandman-pipelines`**; the import package is
**`sandman`**, so imports such as `from sandman import Sandman` work unchanged.
The bare `sandman` distribution name on public indexes belongs to an unrelated
project and is not this SDK.

The base package has no required third-party dependencies (Python 3.10+).
Install from a repository checkout using the repository-relative path:

```sh
pip install ./sdk/python                 # base client (stdlib only)
pip install "./sdk/python[pandas]"       # to_dataframe helper
pip install "./sdk/python[pyarrow]"      # to_arrow_table helper
pip install "./sdk/python[data]"         # pandas + PyArrow helpers
```

Optional extras declared in `sdk/python/pyproject.toml`: `pandas`
(`pandas>=2.0`), `pyarrow` (`pyarrow>=14`), `data` (both), and `dev`
(contributor tools). Install extras from the same checkout path, for example
`pip install "./sdk/python[pandas]"`.

Public package index availability for `sandman-pipelines` is not confirmed;
install from a checkout or a released artifact until the index listing is
verified. Released wheel and sdist artifacts are attached to GitHub releases
tagged `sdk-v*`; install them by filename, for example:

```sh
sha256sum -c sandman_pipelines-0.1.0-py3-none-any.whl.sha256
pip install ./sandman_pipelines-0.1.0-py3-none-any.whl
pip install "./sandman_pipelines-0.1.0-py3-none-any.whl[pandas]"
```

Packaging builds a wheel and source distribution with `python -m build
sdk/python` (from the repository root). The packaging CI job runs unit tests,
builds both artifacts, verifies their metadata and `.sha256` checksums, installs
the wheel into a clean virtual environment, and imports the package without
pandas or PyArrow installed.

Run the bounded clean-environment verification locally or in CI from the
repository root:

```sh
scripts/verify-sdk-clean-env.sh
```

It builds (or reuses `SANDMAN_SDK_DIST_DIR`) the wheel and sdist, verifies
their checksums and README install instructions, installs the wheel offline and
the sdist into clean virtual environments, and checks the `sandman-pipelines`
distribution identity, version match, `from sandman import Sandman`, base
import without pandas/PyArrow, and extras metadata/behavior.

## Sync client

```python
from sandman import Input, PipelineSpec, Sandman, Transform

with Sandman("127.0.0.1:4242") as client:
    client.pipelines.create(PipelineSpec(
        name="copy",
        transform=Transform(image="alpine", cmd=["sh", "-c", "cp -r /in/* /out/"]),
        input=Input(name="in", repo="demo", branch="master", glob="/*"),
    ))
```

The facade exposes typed namespaces: `repos`, `commits`, `jobs`, `pipelines`,
`backfills`, `promotions`, `quality`, `events`, and `system`.

### Repositories, commits, and streaming

```python
from sandman import Sandman

with Sandman("127.0.0.1:4242") as client:
    repo = client.repos.create("demo")
    with repo.commit(description="import sample") as tx:
        tx.put_text("data/a.txt", "alpha")
        tx.put_file("data/large.bin", "local-large.bin")
    head = repo.head()
    print(head.id)
    files = client.commits.list_files(head.id)
    with client.commits.open_file(head.id, "data/a.txt") as reader:
        print(reader.read())
```

`put_file`, `open_file`, and `download` stream with a bounded buffer; large
files are not loaded wholly into memory.

### Pipelines, jobs, logs, and artifacts

```python
from sandman import Input, PipelineSpec, Sandman, Transform

with Sandman("127.0.0.1:4242") as client:
    client.pipelines.create(PipelineSpec(
        name="copy",
        transform=Transform(image="alpine", cmd=["sh", "-c", "cp -r /in/* /out/"]),
        input=Input(name="in", repo="demo", branch="master", glob="/*"),
    ))
    job = client.pipelines.run("copy")
    settled = client.jobs.wait(job.id, timeout=120)
    print(settled.state, settled.output_commit)
    print(client.jobs.logs().lines)
    artifacts = client.jobs.artifacts(settled.id)
```

### Replay, reproduce, and manifests

```python
result = client.jobs.replay(settled.id, failed_only=True, wait=True, timeout=120)
print(result.mode, result.state, result.output_commit)
export = client.jobs.reproduce(settled.id)
manifest = client.jobs.manifest(settled.id)
```

Failed or killed replay results remain data; call `result.require_success()` to
raise `OperationFailedError` when you want exception-based handling.

### Backfills

```python
from sandman import BackfillRequest, Sandman

with Sandman("127.0.0.1:4242") as client:
    plan = client.backfills.plan(BackfillRequest(repo="demo", max_concurrency=1))
    record = client.backfills.execute(BackfillRequest(repo="demo"), wait=True, timeout=300)
    print(plan.estimated_job_count, record.state)
```

`plan()` calls `POST /api/v1/backfills/plan`; older daemons without that route
produce `UnsupportedFeatureError` with `feature="backfill_plan"`. Reserved input
policies (`current`, `as-of`) are rejected locally with
`UnsupportedFeatureError` before any request is sent.

### Promotion and quality

```python
from sandman import PromotionPlanRequest, PromotionRollbackRequest, Sandman

with Sandman("127.0.0.1:4242") as client:
    plan = client.promotions.plan(PromotionPlanRequest(
        source="staging@master",
        destination="production@master",
    ))
    record = client.promotions.apply(plan, idempotency_key="deploy-2026-12-18")
    print(record.status)
    client.promotions.rollback(PromotionRollbackRequest(
        destination=record.destination.ref,
        expected_destination_head=record.result_revision,
        promotion_id=record.id,
    ))
    report = client.quality.report(record.source.commit)
    client.quality.require_passed(record.source.commit)
```

`apply()` and `rollback()` send an idempotency key on every retry and return the
persisted audit record on success or refusal. Stale preconditions map to
`ConflictError`; failed/unavailable quality validation maps to
`QualityGateError` when the server reports validation rejection; absent
promotion endpoints map to `UnsupportedFeatureError`.

### Durable events, cursors, and subscriptions

```python
from sandman import EventDeliveryConfig, EventFilter, EventSubscription, Sandman

with Sandman("127.0.0.1:4242") as client:
    page = client.events.list(from_="beginning", types=["job.*"], limit=100)
    for event in page.events:
        print(event.seq, event.type, event.id)

    # Resume from an opaque cursor; on_checkpoint lets the app persist it.
    for event in client.events.subscribe(
        from_="beginning",
        types=["job.*"],
        on_checkpoint=save_cursor,
    ):
        handle(event)

    # Live tail over SSE with Last-Event-ID reconnection.
    for event in client.events.stream(
        from_="beginning", types=["job.*"], reconnect=True
    ):
        handle(event)

    sub = client.events.create_subscription(
        EventSubscription(
            name="jobs-watch",
            filter=EventFilter(types=("job.failure",)),
            delivery=EventDeliveryConfig(mode="pull"),
            from_="beginning",
        ),
        idempotency_key="jobs-watch-v1",
    )
    client.events.ack_subscription(sub.id, page.next_cursor)
```

`list`/`iter`/`subscribe` wrap the durable cursor API; `stream` consumes
`/api/v1/events/stream` SSE frames. Subscription CRUD, ack, audited replay
reset, delivery history, and manual dead-letter retry are exposed on
`client.events` (and through `AsyncSandman.events`). See
[`events.md`](../reference/events.md) for the full wire contract.

## Async client

`AsyncSandman` uses the same constructor/configuration/auth resolution and
exposes awaitable namespace methods by dispatching the synchronous transport
calls through `asyncio.to_thread`:

```python
import asyncio
from sandman import AsyncSandman

async def main() -> None:
    async with AsyncSandman("127.0.0.1:4242") as client:
        repo = await client.repos.create("demo")
        async with await repo.commit(description="async import") as tx:
            await tx.put_text("data/a.txt", "alpha")
        print((await repo.head()).id)
        jobs = await client.jobs.list()
        print(len(jobs.jobs))

asyncio.run(main())
```

Repository and commit handles are wrapped as async proxies, including async
context-manager cleanup for commit transactions.

## Optional DataFrame helpers

```python
from sandman import Sandman
from sandman.extras import to_arrow_table, to_dataframe

with Sandman("127.0.0.1:4242") as client:
    jobs = client.jobs.list().jobs
    df = to_dataframe(jobs)       # requires sandman-pipelines[pandas]
    table = to_arrow_table(jobs)  # requires sandman-pipelines[pyarrow]
```

Base imports never import pandas or PyArrow. Missing optional packages raise
`MissingOptionalDependencyError` with `details.extra` naming the install extra.

## Typed errors and redaction

Every SDK failure derives from `SandmanError` and carries `code`, `message`,
`status`, `exit_code`, `details`, and an envelope via `to_error_envelope()`
matching [`docs/reference/json-contracts.md`](../reference/json-contracts.md). Common classes include
`BadRequestError`, `ConflictError`, `CommitConflictError`, `NotFoundError`,
`QualityGateError`, `UnsupportedFeatureError`, `OperationTimeoutError`,
`OperationFailedError`, `UnsupportedSchemaVersionError`, and
`DaemonUnreachableError`.

Configured auth passwords and common credential assignment patterns are redacted
from error messages, envelopes, and representational strings. Secret values are
never included in model JSON output.

## Tests and examples

 From the repository root:

 ```sh
 cd sdk/python
 PYTHONPATH=src:. python3 -m unittest discover -s tests -t . -p 'test_*.py'
 ```

The base SDK has no runtime dependencies; the tests are stdlib `unittest` and
also run under `pytest` (installed in the SDK CI job via `pip install
pytest`, or locally with `python3 -m pip install pytest`). Run both forms in a
qualification environment:

```sh
cd sdk/python
python3 -m pytest -q
python3 -m unittest discover -s tests -t . -p 'test_*.py'
```

Opt-in real-daemon integration tests:

```sh
SANDMAN_TEST_INTEGRATION=1 SANDMAN_TEST_DAEMON=../../sandman \
  PYTHONPATH=src:. python3 -m unittest discover -s tests/integration -t . -p 'test_*.py' -v
```

Runnable examples live in `sdk/python/examples/` (`pipelines_jobs_artifacts.py`).

## Versioning and compatibility

The Sandman Python SDK is versioned independently from the Sandman daemon (`sdk/python/src/sandman/_version.py`,
currently `0.1.0`) using semantic versioning. It supports the server API
contracts documented at the current schema versions and tolerates additive
fields; unknown higher schema versions raise `UnsupportedSchemaVersionError`.
Remove/rename/type changes require a new schema version on the server and a
corresponding SDK release. Features absent on an older daemon raise
`UnsupportedFeatureError` rather than falling back to raw API calls.

The `SDK` GitHub Actions workflow runs tests, builds wheel and sdist artifacts,
verifies wheel/sdist metadata and their `.sha256` checksums, and installs the
wheel for an import smoke test on every `sdk/python/**` change. Pushing a tag
matching `sdk-v*` (for example `sdk-v0.1.0`) verifies that the tag matches
`src/sandman/_version.py` and publishes the artifacts plus per-file `.sha256`
checksums as a GitHub release. `sdk-v*` tags are a separate tag family from
core `vX.Y.Z` releases: core release workflows, version discovery, and
`sandman update` ignore SDK tags and SDK releases. Verify a downloaded artifact
before installing:

```sh
sha256sum -c sandman_pipelines-0.1.0-py3-none-any.whl.sha256
pip install ./sandman_pipelines-0.1.0-py3-none-any.whl
```

Release artifacts keep the `sandman_pipelines-<version>` filename prefix
(normalized distribution name); the installed import package is still
`sandman`, and `importlib.metadata.version("sandman-pipelines")` reports the
same version as `sandman.__version__`.
