# ADR 0005: Python SDK package, API surface, auth/config, and typed errors

- Status: Accepted
- Date: 2026-12-17
- Bead: `sandman-9j9.3.20` (M7 developer adoption)
- Follow-ups: `sandman-9j9.3.21` (repository/commit/streaming),
  `sandman-9j9.3.22` (pipelines/jobs/artifacts),
  `sandman-9j9.3.23` (replay/backfill/promotion/quality),
  `sandman-9j9.3.24` (async and extras),
  `sandman-9j9.3.25` (integration/error/docs tests),
  `sandman-9j9.3.26` (packaging and release)

## Context

Sandman's public programmatic interface is currently the Go client package
(`sandman/client`) over the daemon's HTTP JSON API, plus the CLI. The M7
adoption track needs a first-class Python SDK so Python data and ML users
can commit data, manage pipelines, submit and wait for jobs, fetch
artifacts, replay jobs, run backfills, promote revisions, and read quality
reports without shelling out to the CLI or hand-rolling HTTP calls.

The SDK is a **thin, typed client over the public HTTP JSON API**. It must
not reimplement the server's planner, scheduler, promotion policy, or
quality decisions. It must stay aligned with the contracts already locked by
`docs/reference/json-contracts.md`, `docs/guides/reproduce-replay.md`,
`docs/guides/backfill.md`, `docs/guides/artifacts-cli.md`, `docs/guides/project-definition.md`,
`docs/contributing/streaming-transfer.md`, `docs/reference/quality-gates.md`, and the immutable
execution-plan ADR (`docs/adr/0002-immutable-execution-plan.md`), and it
must fail clearly when an older daemon lacks an endpoint or rejects a
reserved option.

This ADR fixes the package layout, public API surface, sync/async model,
configuration and authentication precedence, transport behavior (TLS,
timeouts, retries, idempotency), streaming and pagination interfaces, typed
exception hierarchy, optional extras, compatibility/versioning/release
workflow, and the test strategy for beads `.3.21` through `.3.26`.

## Decision

### 1. Package and module layout

The SDK lives in the repository under `sdk/python/` as an independently
installable Python distribution named **`sandman-pipelines`** whose **import
package is `sandman`**. The distribution name is distinctive because the bare
`sandman` name on PyPI is already claimed by an unrelated project; keeping the
import package `sandman` preserves `from sandman import Sandman`:

```text
sdk/python/
  pyproject.toml
  py.typed
  CHANGELOG.md
  src/sandman/
    __init__.py          # public re-exports: Sandman, AsyncSandman, types, errors
    _version.py          # single source of version truth
    client.py            # Sandman (sync facade + resource namespaces)
    async_client.py      # AsyncSandman (async facade + async namespaces)
    config.py            # Config, Profile, TOML loading, env/argument precedence
    auth.py              # BasicAuth, password/password-file loading, redaction
    transport.py         # shared HTTP request/response engine, retries, TLS
    errors.py            # typed exception hierarchy + envelope mapping
    pagination.py        # Page[T], iter_pages/iter_items helpers
    streaming.py         # upload/download sources, progress, resumable sessions
    models/
      __init__.py
      common.py          # shared primitives, schema-version checks
      repos.py           # Repo, Branch, Commit, FileInfo
      commits.py         # commit/file request & result types
      jobs.py            # Job, JobProgress, DatumInfo/Page, LogQuery/Result
      pipelines.py       # PipelineSpec, Input tree, Transform, Resource*, ...
      resources.py       # HostInfo, PlacementExplanation, resource views
      backfills.py       # BackfillRequest/Plan/Record/Item/Progress
      replay.py          # ReproducibilityManifest, ReproduceExport, ReplayResult
      promotions.py      # thin views of promote Plan/Apply/Rollback contracts
      quality.py         # QualityReport, QualityCheckResult
      artifacts.py       # ArtifactDeclaration, JobArtifact(s), pages
      system.py          # HealthReport, VersionInfo
    api/
      __init__.py
      repos.py
      commits.py
      jobs.py
      pipelines.py
      resources.py
      backfills.py
      promotions.py
      quality.py
    extras/
      __init__.py
      pandas.py
      pyarrow.py
  tests/
    unit/
    contract/
    integration/
    async/
    extras/
    examples/
  examples/
```

Rules:

- `src/` layout prevents accidental imports from a checkout without an
  install, and mirrors wheel contents.
- `sandman/__init__.py` exports the facade classes, configuration types,
  error classes, and response/request model types. `sandman.errors` and
  `sandman.models` are importable submodules; `sandman.api.*` and
  `sandman.transport` stay internal.
- Models are plain `dataclasses` (no Pydantic or marshmallow runtime
  dependency). Each model documents its wire JSON mapping; `to_json()` and
  `_from_json()` are explicit, hand-written codecs because the API uses
  camelCase and Python uses snake_case.
- Response decoding **ignores unknown additive JSON fields** and never
  fails because a newer daemon added one. A document whose `schemaVersion`
  is higher than the SDK supports raises `UnsupportedSchemaVersionError`
  rather than silently misinterpreting a breaking schema change.
- Open-ended string enums from the server (job states, pipeline states,
  backfill item states, quality statuses) are stored as `str` plus
  documented constants (`JobState.SUCCESS`, etc.), so a newer server's state
  does not crash decoding. Request-side enum values are validated against
  the documented set before sending.
- Request models use Python keyword names; wire names are produced by the
  codec (for example `from_` encodes as `from`).
- No module imports `pandas` or `pyarrow` at import time.

### 2. Python support, dependencies, and extras

- Requires Python `>=3.10` (tested on 3.10 through 3.13).
- Base runtime dependency: `httpx>=0.27,<1` (HTTP/1.1 by default; HTTP/2
  only if the user installs `httpx[http2]`). TOML parsing uses stdlib
  `tomllib` on 3.11+, with `tomli>=2.0` as a conditional dependency on 3.10.
- Base install does **not** depend on pandas, pyarrow, numpy, or pydantic.
- Optional extras:

| Extra | Dependencies | API |
| --- | --- | --- |
| `pandas` | `pandas>=2.0` | `sandman.extras.pandas` |
| `pyarrow` | `pyarrow>=14` | `sandman.extras.pyarrow` |
| `data` | `pandas>=2.0`, `pyarrow>=14` | both helpers |
| `dev` | pytest, pytest-asyncio, respx, ruff, mypy, build, twine | contributor tools |

- Importing a helper without its extra raises `MissingOptionalDependencyError`
  (a `ConfigurationError`) whose message names the exact install command,
  for example `pip install 'sandman-pipelines[pandas]'`. The error must not be raised
  at `import sandman` time.
- `py.typed` is shipped and public functions have inline type annotations.

### 3. Client construction and sync/async model

Two facades expose the same resource namespaces and the same model and error
types:

```python
from sandman import Sandman, AsyncSandman, BasicAuth, TLSConfig, Timeouts, RetryPolicy

client = Sandman()                       # resolve addr/auth from env/profile/defaults
client = Sandman(addr="http://127.0.0.1:4242")
client = Sandman(
    addr="https://sandman.example:4242",
    auth=BasicAuth(user="ops", password_file="/etc/sandman/auth.pass"),
    tls=TLSConfig(ca_file="/etc/ssl/sandman-ca.pem"),
    timeouts=Timeouts(connect=5.0, read=60.0, write=60.0, pool=5.0),
    retries=RetryPolicy(max_attempts=3),
)

async_client = AsyncSandman(addr="https://sandman.example:4242")
```

Constructor keyword surface (identical for `Sandman` and `AsyncSandman`,
except the injected transport type):

```python
Sandman(
    addr: str | None = None,
    *,
    profile: str | None = None,
    config_file: str | os.PathLike[str] | None = None,
    auth: BasicAuth | None = None,
    tls: TLSConfig | None = None,
    timeouts: Timeouts | None = None,
    retries: RetryPolicy | None = None,
    headers: Mapping[str, str] | None = None,
    http_transport: httpx.BaseTransport | None = None,   # tests/proxies only
)
AsyncSandman(..., http_transport: httpx.AsyncBaseTransport | None = None)
```

- `addr` accepts `host:port` (normalized to `http://host:port`, matching
  the CLI/Go client default form) or a full `http://`/`https://` origin.
  Trailing `/` is stripped. Built-in default is `http://127.0.0.1:4242`.
- Both facades are context managers (`with Sandman() as client:` /
  `async with AsyncSandman() as client:`), closing their HTTP connection
  pool on exit. A client used without `with` closes on explicit
  `close()` / `await aclose()`; `__del__` must not perform blocking network
  I/O.
- Sync uses `httpx.Client`; async uses `httpx.AsyncClient`. **Async never
  wraps sync methods in worker threads and sync never starts an event loop.**
  Shared code covers config resolution, URL/body encoding, decoding, retry
  classification, redaction, and error construction; only the HTTP send and
  stream read/write are sync/async-specific.
- Method parity is a contract: every public method/property on `Sandman`'s
  namespaces has an async counterpart with the same name and parameters on
  `AsyncSandman`, differing only in `async`/`await` and async iterator/context
  manager types. Tests assert signature parity and behavior parity.
- Resource namespaces are attributes created from the client:
  `client.repos`, `client.commits`, `client.jobs`, `client.pipelines`,
  `client.resources`, `client.backfills`, `client.promotions`,
  `client.quality`, and `client.system`. Namespaces hold no mutable state
  beyond the client reference. A `Sandman` client is safe to use from
  multiple threads; an `AsyncSandman` client is safe for concurrent tasks.
  Individual commit transactions and streaming sessions are stateful handles
  and are not concurrently mutable by the caller.
- `Sandman`/`AsyncSandman` `__repr__` and `__str__` include the normalized
  address and profile name only; they never include credentials, headers,
  or password-file contents.

### 4. Configuration, authentication, and profile precedence

#### 4.1 Config file and profile schema

Configuration is optional TOML. Resolution of the config path, highest first:

1. `config_file=` constructor argument
2. `SANDMAN_CONFIG` environment variable
3. `$XDG_CONFIG_HOME/sandman/config.toml`
4. `~/.config/sandman/config.toml`

A missing file at the default locations is normal (built-in defaults apply).
A missing or unreadable file explicitly named by `config_file=` or
`SANDMAN_CONFIG` is a `ConfigurationError`. Malformed TOML or an unknown
top-level/profile key is a `ConfigurationError` naming the file and key
(never a credential value).

```toml
default_profile = "default"

[profiles.default]
addr = "http://127.0.0.1:4242"

[profiles.prod]
addr = "https://sandman.example:4242"
auth_user = "ops"
auth_password_file = "/etc/sandman/auth.pass"
ca_file = "/etc/ssl/sandman-ca.pem"
connect_timeout = 5.0
read_timeout = 60.0
write_timeout = 60.0
pool_timeout = 5.0
max_attempts = 3
```

Per-profile allowed keys mirror the constructor's non-callable settings:
`addr`, `auth_user`, `auth_password`, `auth_password_file`, `ca_file`,
`client_cert`, `client_key`, `verify_tls`, `connect_timeout`,
`read_timeout`, `write_timeout`, `pool_timeout`, `max_attempts`,
`default_headers` (table; non-secret only), and `allow_insecure_http`.
Credentials in a profile should use `auth_password_file`; a literal
`auth_password` is supported for parity with daemon flags but is discouraged
and never echoed.

Profile selection, highest first:

1. `profile=` constructor argument
2. `SANDMAN_PROFILE` environment variable
3. `default_profile` in the config file
4. `"default"`

A selected profile that does not exist in an explicitly loaded config file is
a `ConfigurationError`; if no config file exists, an explicitly requested
profile is also a `ConfigurationError`.

#### 4.2 Per-field precedence

Except for authentication (which resolves atomically as described above),
each setting is resolved independently from highest precedence to lowest:

1. Explicit constructor keyword / per-call method argument (for example a
   per-call `timeout=` override)
2. Environment variables
3. Selected profile values
4. Built-in defaults

Environment variables recognized by the SDK:

| Variable | Maps to | Notes |
| --- | --- | --- |
| `SANDMAN_ADDR` | `addr` | Same variable as the CLI/daemon clients. |
| `SANDMAN_AUTH_USER` | `auth_user` | Same as CLI/daemon. |
| `SANDMAN_AUTH_PASSWORD` | `auth_password` | Same as CLI/daemon; never logged. |
| `SANDMAN_AUTH_PASSWORD_FILE` | `auth_password_file` | Same as CLI/daemon; trailing CR/LF trimmed, other whitespace kept (matches daemon behavior). |
| `SANDMAN_PROFILE` | profile selector | SDK-specific. |
| `SANDMAN_CONFIG` | config file path | SDK-specific. |

No other environment variable is consulted implicitly. In particular, the
SDK does not read AWS/cloud credentials, worker tokens, or arbitrary
`SANDMAN_*` variables. `SANDMAN_WORKER_TOKEN` is the worker protocol's secret
and is not used by the HTTP SDK.

Authentication rules:

- HTTP Basic Auth is the only auth mechanism, matching the daemon's HTTP
  surface. `auth` is `BasicAuth | None`; `BasicAuth(user, password=...,
  password_file=...)` or the resolved env/profile values.
- Auth settings resolve as an **atomic credential pair**, not per field
  across layers: an explicit `auth=BasicAuth(...)` object wins outright;
  otherwise, if any `SANDMAN_AUTH_*` variable is set, the environment layer
  must form a complete pair; otherwise the selected profile's auth settings
  are used; otherwise auth is disabled. The SDK never mixes a user from one
  layer with a password from another.
- A complete credential pair is required at the chosen layer. A user without
  a password or a password without a user is a `ConfigurationError`, matching
  the daemon's fail-closed startup contract.
- Setting both a literal password and a password file at the same layer (for
  example both `SANDMAN_AUTH_PASSWORD` and `SANDMAN_AUTH_PASSWORD_FILE`) is a
  `ConfigurationError`; the SDK never guesses which one to use.
- Password files are read once when the client is constructed; trailing
  `\r\n` is stripped, interior spaces are preserved. Rotation requires a new
  client (no hidden reload).
- Auth is attached as `Authorization: Basic ...` to every API request,
  including streaming uploads/downloads and log-follow connections.

Security and redaction:

- The configured password (and its base64 Basic token) must never appear in
  `repr`, logs, exception messages, exception envelopes, or debug output.
  The SDK maintains a small redaction set of configured secret values plus
  common `password=`, `token=`, `secret:` patterns and applies it when
  constructing user-visible error messages from server text, mirroring the
  CLI redaction contract in `docs/reference/json-contracts.md`.
- With `auth` configured, a plaintext `http://` address is allowed for
  loopback hosts (`127.0.0.1`, `::1`, `localhost`) because that is the
  default local daemon setup. Non-loopback `http://` with auth raises
  `InsecureTransportError` (a `ConfigurationError`) unless
  `TLSConfig(allow_insecure_http=True)` is passed explicitly.
- A password file's path is not a secret, but its contents and derived
  tokens are. Errors name the file path, never the value.

### 5. Transport: TLS, timeouts, retries, and idempotency

#### 5.1 TLS

`TLSConfig(verify=True, ca_file=None, client_cert=None, client_key=None,
allow_insecure_http=False)`:

- Default `verify=True` uses the system trust store. `https://` URLs are
  required for non-loopback authenticated access unless explicitly opted
  out.
- `ca_file` adds/replaces with an explicit CA bundle; `client_cert` and
  `client_key` configure mutual TLS. Relative paths resolve from the config
  file directory for profile values and from the current process directory
  for constructor values; missing files are a `ConfigurationError`.
- `verify=False` is only permitted when explicitly constructed and emits a
  `SecurityWarning` (`warnings.warn`) on construction. It is never implied
  by `http://`.
- Redirects are not followed by default. The daemon API does not use
  redirects for resource semantics, and following them could leak Basic Auth
  credentials to another origin. A redirect response is a `ProtocolError`.

#### 5.2 Timeouts

`Timeouts(connect=5.0, read=60.0, write=60.0, pool=5.0)`; values are seconds
and may be `None` to disable that phase. Built-in defaults keep ordinary
API requests bounded while allowing long-running streams with a per-read
timeout.

- Every method accepts an optional `timeout: float | None = None` override
  for that call. A float sets the read/write budget for that request while
  retaining the configured connect timeout.
- Long-poll operations (`jobs.wait`, `jobs.flush`) send the requested
  server-side timeout and use an HTTP client timeout of `timeout + 30s`
  margin so the client deadline outlives the server long poll (the same
  margin convention as the Go client).
- Streaming transfers use the configured connect timeout and per-chunk
  read/write timeouts; they never buffer the whole object to apply a
  total-duration timeout.
- A transport timeout raises `TransportTimeoutError` (`daemon_unreachable`,
  exit `1`). A server-reported wait/flush deadline raises
  `OperationTimeoutError` (`operation_failed`, exit `1`).

#### 5.3 Retries and idempotency

`RetryPolicy(max_attempts=3, base_delay=0.2, max_delay=5.0, jitter=True,
retry_statuses=(429, 502, 503, 504), respect_retry_after=True)`
(`max_attempts` includes the first attempt). Retries apply only when the
request is safe to repeat:

| Operation class | Automatic retry on transport failure/5xx | Notes |
| --- | --- | --- |
| `GET`, `HEAD`, `OPTIONS` | Yes | Safe reads; bounded attempts. |
| `PUT` file replace (no `append`) | Yes, if the body is replayable | Same path + same bytes is an idempotent replace. A one-shot generator/file stream is not replayed unless the source can be reopened/seeked (`put_file` knows its path; `put_bytes` knows its bytes). |
| `PUT` file append (`append=1`) | No | Repeating would duplicate content. |
| `POST`/`DELETE`/`PATCH` without server idempotency | No | A lost response is ambiguous; caller decides. |
| Deployments/promotions/other calls with persistent idempotency key | Yes, with the **same** key | The SDK sends the same key on every retry and never regenerates it between attempts. |
| Streaming download/upload after headers/bytes consumed | No transparent whole-request retry | Use explicit resumable sessions (section 10); never duplicate bytes into an already-written destination. |
| `401`, `403`, `404`, `409`, `422` responses | No | Mapped to typed errors; auth is not retried. |

- `Retry-After` on `429`/`503` is honored (capped by `max_delay` unless
  caller supplies a larger cap); exponential backoff applies otherwise.
- For APIs whose contract accepts a persistent idempotency key (deployment
  transactions, promotion apply/rollback once defined), the method accepts
  `idempotency_key: str | None = None`. When omitted the SDK generates a
  UUID4 for the logical call and carries it through in-call retries; the
  result exposes the key used (for example `result.idempotency_key`) so
  callers can reuse it for cross-process recovery only if they supplied it.
  For retry after a lost response across processes, callers must supply an
  explicit key and use the contract's lookup/retry behavior; the SDK does
  not invent a second recovery mechanism.
- `POST /api/v1/jobs/{id}/replay` is server-deduplicated for identical
  in-flight/successful replays, but the SDK still treats an ambiguous
  connection loss as non-retryable by default because the first request may
  have created a job whose state later changed; callers retry explicitly.
- A 409 commit-finish conflict (`ConflictError`) is never retried and never
  auto-rebased. The open commit is left intact for explicit recovery.
- Retry jitter uses `random`/`secrets` locally; backoff sleep is interruptible
  by context cancellation in async and by closing the client in sync.
- Connection pooling defaults are `max_connections=100`,
  `max_keepalive_connections=20`; configurable through `httpx` transport
  injection if a user needs custom limits.

### 6. Response/request dataclasses and shared wire conventions

- All response objects are frozen dataclasses; request/option objects are
  mutable dataclasses or keyword-only method parameters.
- Wire calls use `/api/v1/...` paths, JSON bodies with camelCase fields,
  and the daemon's `{"error": "message"}` error body. Platform-generated
  404/405 bodies and non-JSON bodies fall back to raw status text for the
  message, never an empty error.
- Empty collections from the server are normalized to empty lists/tuples,
  never `None`, matching the JSON contracts (`artifacts`, `items`,
  `warnings`, `inputBindings`, `datumResults`, etc.).
- Optional fields absent from JSON become `None`/empty per the model
  definition; `imageDigest` distinguishes explicit unknown (`None`) from
  a digest string.
- Timestamps (RFC 3339, UTC) decode to timezone-aware `datetime` objects;
  empty/absent timestamps decode to `None`. `to_json()` serializes back to
  RFC 3339.
- Digests remain lowercase hex strings and sizes are Python `int`;
  no conversion to float.
- Model identity: equality/hash on immutable scalar fields; request objects
  are not reused as mutable shared state across threads.
- `schemaVersion` is exposed on every versioned document model. Supported
  versions: `1` for manifests/reproduce/artifacts/error envelopes and
  health; `2` for backfill records and backfill plans (plan is schema 2 in
  `docs/guides/backfill.md`). Unknown higher versions raise
  `UnsupportedSchemaVersionError`; known older versions decode with the
  documented legacy defaults (for example a v1 backfill record without
  frozen plans).

Core model groups:

| Module | Types (non-exhaustive) |
| --- | --- |
| `models.common` | `SchemaVersion` constants, `Page[T]`, `JobState` constants, `PipelineState` constants, `Timestamp`, `Digest` |
| `models.repos` | `Repo`, `Branch`, `Commit`, `FileInfo`, `RepoChange` |
| `models.commits` | `PutOptions`, `FileWriteResult`, `FileFetch`, `CommitDiff`, `RebaseRequest/Result`, `RecoverRequest/Result` |
| `models.jobs` | `Job`, `JobProgress`, `WorkerStatus`, `JobFilter`, `JobPage`, `JobQuery`, `LogQuery`, `LogResult`, `LogEntry`, `DatumInfo`, `DatumPage`, `JobCompareReport` |
| `models.pipelines` | `PipelineSpec`, `PipelineInfo`, `Transform`, `Input` (recursive `cross`/`join`/`group`/`union`/`cron`/`git`/`trigger`), `SecretMount`, `Service`, `Spout`, `Egress`, `ContextRequires`, `Parallelism`, `ChunkSpec`, `ResourceRequests`, `ResourceLimits` |
| `models.resources` | `HostInfo`, `GpuInfo`, `PlacementExplanation`, `PlacementCandidate` |
| `models.backfills` | `BackfillRequest`, `BackfillPlan`, `BackfillRecord`, `BackfillItem`, `BackfillProgress`, `BackfillPipelineSnapshot`, `BackfillInputBinding`, `BackfillPlanRequest` |
| `models.replay` | `ReproducibilityManifest`, `ManifestInput`, `ManifestTransform`, `ManifestWorker`, `ManifestRuntime`, `ManifestDatumResult`, `ManifestAttempt`, `ManifestTimestamps`, `ReproduceExport`, `ReplayResult`, `ReplayCarriedOutput`, `ExecutionPlanSummary`, `PlanComparison`, `PlanMismatch`, `ExecutionIdentity`, `SideEffectPolicy` |
| `models.promotions` | `PromotionRequest`, `PromotionPlan`, `PromotionApplyResult`, `PromotionRollbackRequest`, `PromotionRollbackResult`, `PromotionAudit` — thin mappings of the schema-versioned promotion contract from `sandman-9j9.3.8`/`.3.12`; this SDK defines no separate promotion schema |
| `models.quality` | `QualityReport`, `QualityCheckResult`, `QualityGate`, `QualityPolicy` — thin mappings of the quality contract from `sandman-9j9.3.14`-`.3.19` |
| `models.artifacts` | `ArtifactDeclaration`, `JobArtifact`, `JobArtifacts`, `JobArtifactsPage`, `ArtifactFetch` |
| `models.system` | `VersionInfo`, `HealthReport`, `StorageReport`, `RetentionPlan`, `RetentionApplyResult` (read helpers only where exposed) |

### 7. Public API surface

Every namespace below exists on both facades. Async examples are the
obvious `await`/`async with`/`async for` forms.

#### 7.1 System / identity (`client.system`)

| Method | HTTP contract | Returns |
| --- | --- | --- |
| `version()` | `GET /api/v1/version` | `VersionInfo(version)` |
| `health()` | `GET /api/v1/health` | `HealthReport` |
| `metrics()` | `GET /api/v1/metrics` | `str` (Prometheus text) |
| `dag()` | `GET /api/v1/dag` | decoded JSON document |

These are read-only conveniences used for connectivity/version checks; the
SDK does not block requests on a version equality check. Per-call feature
gaps are reported as `UnsupportedFeatureError` (section 8).

#### 7.2 Repositories, commits, and files (`client.repos`, `client.commits`)

`client.repos`:

| Method | HTTP contract | Returns |
| --- | --- | --- |
| `create(name)` | `POST /api/v1/repos` | `RepoHandle` |
| `open(name)` | `GET /api/v1/repos/{name}` | `RepoHandle` |
| `open_or_create(name)` | `GET`, then `POST` on 404 | `RepoHandle` |
| `list()` | `GET /api/v1/repos` | `list[Repo]` |
| `inspect(name)` | `GET /api/v1/repos/{name}` | `Repo` |
| `delete(name, *, force=False)` | `DELETE /api/v1/repos/{name}` | `None` |

`RepoHandle` binds a repository name to the client and exposes:
`name`, `inspect()`, `delete(force=False)`, `branches()`, `branch(name)`,
`create_branch(name, head)`, `delete_branch(name)`, `head(branch="master")`,
`history(branch="master")`, `commit(description="", branch="master", *,
empty=False)` (context manager returning a `CommitTransaction`), and
`head_commit_id(branch="master")`.

`CommitTransaction` is also bound to the originating repo/branch and exposes
`id` as its commit identity; `client.commits.open(...)` returns the same type
without requiring a `RepoHandle`.

`client.commits`:

| Method | HTTP contract | Returns |
| --- | --- | --- |
| `open(repo, branch="master", description="")` | `POST /api/v1/repos/{repo}/commits` | `CommitTransaction` |
| `inspect(commit_id, *, brief=False)` | `GET /api/v1/commits/{id}` | `Commit` |
| `finish(commit_id, *, description=None, empty=False)` | `POST /api/v1/commits/{id}/finish` | `Commit` |
| `delete(commit_id)` | `DELETE /api/v1/commits/{id}` | `None` |
| `list_files(commit_id, *, glob=None)` | `GET /api/v1/commits/{id}/files` | `list[FileInfo]` |
| `get_bytes(commit_id, path)` | `GET /api/v1/commits/{id}/files/{path}` | `bytes` |
| `open_file(commit_id, path, *, chunk_size=1 MiB)` | same, streamed | `FileReader` |
| `download(commit_id, path, destination, *, overwrite=False, progress=None)` | same, streamed | `FileFetch` |
| `copy(dst_commit, dst_path, src_commit, src_path, *, overwrite=False)` | `POST /api/v1/commits/{id}/files/{path}` | `None` |
| `delete_file(commit_id, path)` | `DELETE /api/v1/commits/{id}/files/{path}` | `None` |
| `diff(commit_id, against="")` | `GET /api/v1/commits/{id}/diff` | `CommitDiff` |
| `rebase(commit_id, request)` | `POST /api/v1/commits/{id}/rebase` | `RebaseResult` |
| `recover(commit_id, request)` | `POST /api/v1/commits/{id}/recover` | `RecoverResult` |
| `file_history(commit_id, path, *, limit=-1)` | `GET .../files/{path}?history=1` | `list[FileInfo]` |

`CommitTransaction` (returned by `open` / `repo.commit`):

- Properties: `id`, `repo`, `branch`, `description`, `parent_id`,
  `is_open`, `is_finished` (`id` is the commit id used by `client.commits`
  and is preserved on the handle after finish or conflict).
- Writes: `put_bytes(path, data)`,
  `put_text(path, text, *, encoding="utf-8")`,
  `put_file(local_path, remote_path=None, *, progress=None,
  max_bytes_per_second=None)`, `put_stream(path, source, *, size=None,
  append=False, progress=None, max_bytes_per_second=None,
  content_type=None)`, `append_stream(...)`,
  `copy_from(remote_path, src_commit, src_path, *, overwrite=False)`,
  `delete_file(path)`.
- Listing/reading the open commit view: `list_files(glob=None)`,
  `get_bytes(path)`, `open_file(path)`. The server remains authoritative for
  view semantics (open commit replaces/aborts atomically).
- Lifecycle: `finish(*, description=None, empty=False) -> Commit`;
  `abandon() -> None` deletes the open commit (best effort, idempotent for
  an already finished commit? no — for a finished commit it raises
  `CommitStateError`); context manager exit calls `finish()` after a clean
  body and `abandon()` after a body exception.
- **Conflict behavior:** if the body succeeds but `finish()` returns 409
  (stale branch head), the SDK raises `ConflictError` carrying
  `repo`, `branch`, `expected_head`, `actual_head`, and leaves the commit
  open and addressable by `tx.id`; it does not delete or auto-rebase it.
  Cleanup deletion happens only for a body exception before finish, and a
  failure to delete the abandoned commit never masks the original body
  exception.
- **No implicit retry of finish:** caller may inspect the conflict and retry
  via `commits.rebase`/`recover` or open a new commit.

File paths are validated client-side as strict relative paths: no empty
path, NUL, backslash, leading/trailing slash, or `.`/`..` segments; each
segment is percent-encoded on the wire while `/` separators are preserved.
The server remains authoritative for content-level rules (for example
writing the same path twice in one commit is rejected).

#### 7.3 Pipelines (`client.pipelines`)

| Method | HTTP contract | Returns |
| --- | --- | --- |
| `create(spec: PipelineSpec, *, transaction=None)` | `POST /api/v1/pipelines` | `None` |
| `list(*, history=None, name=None, allow_incomplete=False)` | `GET /api/v1/pipelines` | `list[PipelineInfo]` |
| `inspect(name, *, ancestry=0)` | `GET /api/v1/pipelines/{name}` | `PipelineInfo` |
| `delete(name, *, force=False, keep_repo=False)` | `DELETE /api/v1/pipelines/{name}` | `None` |
| `start(name)` / `stop(name)` | `POST .../start`, `POST .../stop` | `None` |
| `run(name, *, provenance=None, job_id=None)` | `POST /api/v1/pipelines/{name}/run` | `Job` |
| `trigger(name)` | `POST /api/v1/pipelines/{name}/trigger` | `None` |

`PipelineSpec` is a typed mirror of the wire `Pipeline` document: `name`,
`description`, `transform` (`Transform` with image, cmd, stdin, err_cmd,
err_stdin, env names/values as declared, user, workdir, accept_return_code,
datum_tries, datum_timeout, job_timeout, pod_spec, pod_patch, secrets,
resource_requests, resource_limits), `input` (recursive `Input` with
`repo`, `glob`, `branch`, `cross`, `join`, `join_on`, `outer`, `group`,
`group_by`, `union`, `cron`, `overwrite`, `git`, `trigger`, `lazy`),
`parallelism`, `chunk_spec`, `max_queue_size`, `autoscaling`, `standby`,
`output_branch`, `update`, `reprocess`, `enable_stats`, `placement`, `spout`,
`service`, `egress`, `requires`, and `secrets`.

- Unknown fields in a decoded `PipelineInfo` are ignored; unknown fields in
  a request are rejected by dataclass construction (Python `TypeError`) or
  by an explicit `ValidationError` for constructed nested values, so typos
  do not silently drop policy (matching the server's strict spec decode).
- `run()` is a manual/current-pipeline rerun, not a replay. Replay uses
  `client.jobs.replay()` (section 7.5).
- Server-side spec validation errors are `BadRequestError` (`api_error`,
  exit `1`, status `400`) with the redacted server message; the SDK does
  not duplicate server validation.

#### 7.4 Resources and placement (`client.resources`)

Resource requirements are carried on `PipelineSpec.transform`
(`resource_requests: ResourceRequests(cpu=..., memory=..., disk=..., gpu=...)`,
`resource_limits: ResourceLimits(cpu=..., memory=...)`, `placement="label"`).
There is no separate server resource-profile object in the current HTTP
contract; the SDK does not invent one. The `resources` namespace exposes the
existing capacity and placement surfaces:

| Method | HTTP contract | Returns |
| --- | --- | --- |
| `hosts()` | `GET /api/v1/hosts` | `list[HostInfo]` (address, labels, GPUs, last seen) |
| `explain_placement(job_id)` | `GET /api/v1/explain/placement/{job_id}` (landing with `sandman-9j9.3.42`) | `PlacementExplanation` |

`explain_placement` is a target endpoint from the data-aware placement work.
Against a daemon without it, the SDK raises `UnsupportedFeatureError` with
`feature="explain_placement"` and the endpoint path; it never recomputes
placement scoring client-side. Host/resource quota management (for example
M8 quotas) is outside this SDK version (section 13).

#### 7.5 Jobs, logs, artifacts, replay, and reproduce (`client.jobs`)

| Method | HTTP contract | Returns |
| --- | --- | --- |
| `list(query: JobQuery | None = None)` | `GET /api/v1/jobs/query` (page format) | `JobPage` |
| `iter(query=None, *, page_size=100)` | paginated page calls | `Iterator[Job]` / `AsyncIterator[Job]` |
| `get(job_id)` (also accepts output commit id) | `GET /api/v1/jobs/{id}` | `Job` |
| `wait(job_id, *, timeout=None)` | `GET /api/v1/jobs/{id}/wait` | `Job` |
| `cancel(job_id)` / `stop(job_id)` | `POST /api/v1/jobs/{id}/cancel` | `None` |
| `delete(job_id)` | `DELETE /api/v1/jobs/{id}` | `None` |
| `flush(commit_ids, *, timeout=60.0)` | `POST /api/v1/flush` | `FlushResult` |
| `logs(query: LogQuery | None = None)` | `GET /api/v1/logs` | `LogResult` |
| `follow_logs(query: LogQuery | None = None)` | `GET /api/v1/logs?follow=1` | `LogStream` |
| `datums(job_id, *, limit=0, page=0)` | `GET /api/v1/jobs/{id}/datums` | `DatumPage` |
| `datum(job_id, datum_id)` | `GET /api/v1/jobs/{id}/datums/{datumID}` | `DatumInfo` |
| `restart_datum(job_id, datum_id)` | `POST .../restart` | `None` |
| `reproduce(job_id)` | `GET /api/v1/jobs/{id}/reproduce` | `ReproduceExport` |
| `manifest(job_id)` | `GET /api/v1/jobs/{id}/manifest` | `ReproducibilityManifest` |
| `compare(job_a, job_b)` | `GET` both manifests/compare contract | `JobCompareReport` |
| `replay(job_id, *, failed_only=False, wait=False, timeout=300.0)` | `POST /api/v1/jobs/{id}/replay` | `ReplayResult` |

Job semantics:

- `wait()` returns the terminal `Job` record for any terminal state
  (`success`, `failure`, `killed`, `skipped`); failure state is data, not a
  client exception. A wait deadline raises `OperationTimeoutError`
  (`operation_failed`, exit `1`). `timeout=None` uses the SDK default wait
  budget of 300 s; `timeout` must be a positive finite number (zero or
  negative raises `InvalidArgumentError`), so a caller wanting a longer wait
  passes an explicit larger timeout.
- `flush()` returns `FlushResult(jobs, timed_out)`; a server-side timeout
  raises `OperationTimeoutError` with `jobs` populated from the partial
  result, matching the CLI's nonzero flush-timeout behavior. `commit_ids`
  accepts one id or an iterable.
- `logs()` returns `LogResult(lines, truncated, reason)` from the bounded
  query; `follow_logs()` returns a `LogStream` that parses the server's
  NDJSON `{"line": ...}` stream lazily and yields `str` lines. The follow
  stream opens with no overall client timeout (only connect/idle read
  timeouts), ends on server EOF, and is closed explicitly with
  `close()`/`aclose()` or a context manager. It is live-only, matching the
  server contract.
- `reproduce()` returns the export document; `manifest()` returns the raw
  manifest. Both preserve `schemaVersion`, `missingFields`, and `datumResults`
  exactly, including explicit `imageDigest: null` as `None`. `compare()` is
  read-only and builds the same schema-versioned report as `job compare
  --json`.
- `replay()` posts `{"failedOnly": failed_only}` and returns `ReplayResult`.
  With `wait=False` (default) it returns the server's immediate result (new
  `job_id` or unreplayable summary). With `wait=True`, it waits for
  `result.job_id` to settle (default 300 s, matching the CLI), merges
  `state`/`reason`/`output_commit` into the result, and **still returns the
  result** for a failed/killed job or `unreplayable > 0`; callers inspect
  `result.state`, `result.unreplayable`, or call `result.require_success()`
  (which raises `OperationFailedError` with `.result`). No domain result is
  hidden behind an exception unless the caller asks. `ReplayResult` exposes
  all additive provenance fields from `client.ReplayResult` (`pipeline_version`,
  `spec_commit`, `cache_policy`, `cache_reason`, `executed`, `carried`,
  `identity`, `carried_outputs`, `side_effects`, `execution_plan_hash`,
  `execution_plan`, `plan_comparison`) with absent fields as `None`.

Artifacts API (methods exposed on `client.jobs` and aliased on
`client.artifacts`? No duplicate namespace: artifacts are job-scoped, so
they live on `client.jobs`):

| Method | HTTP contract | Returns |
| --- | --- | --- |
| `declare_artifacts(job_id, declaration)` | `POST /api/v1/jobs/{id}/artifacts` | `JobArtifacts` |
| `artifacts(job_id)` | `GET /api/v1/jobs/{id}/artifacts` | `JobArtifacts` |
| `artifacts_page(job_id, *, limit=100, offset=0)` | `GET .../artifacts?limit=&offset=` | `JobArtifactsPage` |
| `iter_artifacts(job_id, *, page_size=100)` | paginated | `Iterator[JobArtifact]` / `AsyncIterator` |
| `artifact_bytes(job_id, path)` | `GET /api/v1/jobs/{id}/artifacts/{path}` | `bytes` |
| `open_artifact(job_id, path)` | same, streamed | `FileReader` |
| `download_artifact(job_id, path, destination, *, overwrite=False, progress=None)` | same, streamed | `ArtifactFetch` |

`download_artifact` streams to a temporary file in the destination directory,
verifies the `X-Sandman-Artifact-Digest` header (and size when present) while
writing, fsyncs, and atomically renames only after verification; a mismatch
or failure raises `IntegrityError`/API error and leaves no partial target
file, matching `fetch`'s contract. Paths pass the same strict
relative-path validation as the Go client; unavailable content maps to
`NotFoundError` or the classified API error with the server's reason.

#### 7.6 Backfills (`client.backfills`)

`BackfillRequest` mirrors `client.BackfillRequest` (`repo`, `branches`,
`from_`/wire `from`, `to`, `failed_only`, `max_concurrency`,
`downstream_policy`, `destination_branch`, `failure_policy`, `input_policy`,
`input_bindings`). `BackfillPlanRequest` is the dry-run planning request.

| Method | HTTP contract | Returns |
| --- | --- | --- |
| `plan(request)` | read-only planning endpoint (see below) | `BackfillPlan` (schemaVersion 2) |
| `execute(request, *, wait=False, timeout=None)` | `POST /api/v1/backfills` | `BackfillRecord` |
| `create(request)` (alias of `execute(wait=False)`) | `POST /api/v1/backfills` | `BackfillRecord` |
| `list()` | `GET /api/v1/backfills` | `list[BackfillRecord]` |
| `status(backfill_id)` | `GET /api/v1/backfills/{id}` | `BackfillRecord` |
| `cancel(backfill_id)` | `POST /api/v1/backfills/{id}/cancel` | `BackfillRecord` |
| `wait(backfill_id, *, timeout=None, poll_interval=1.0)` | polling `status` | `BackfillRecord` |
| `job_bindings(pipeline, commit)` | `GET /api/v1/backfills/job-bindings` | `list[BackfillHistoricalJob]` |
| `pipeline_snapshot(name, *, destination_branch="backfill")` | `GET /api/v1/backfills/pipeline-snapshots/{name}` | `BackfillPipelineSnapshot` |

- **Planning is server-authoritative.** The CLI currently computes
  `backfill plan` from read endpoints, but the SDK must not reimplement the
  planner in Python (it would drift from frozen-plan/historical-pairing
  rules). `backfills.plan()` targets a read-only HTTP planning endpoint
  returning the same schema-version-2 `backfill.Plan` document as
  `sandman backfill plan --json`; bead `.3.23` coordinates adding/exposing
  that endpoint (`POST /api/v1/backfills/plan` is the proposed route). If
  the daemon lacks it, the SDK raises `UnsupportedFeatureError` with the
  guidance to use the CLI or upgrade the daemon; it never fabricates a plan
  locally.
- `input_policy` values `current` and `as-of` are reserved and unimplemented
  in the server contract. The SDK rejects them before sending with
  `UnsupportedFeatureError` (`feature="backfill_input_policy"`), rather than
  sending a request the server will refuse as a generic 400.
- `execute()` returns the accepted durable `BackfillRecord` immediately;
  `wait=True` polls `status()` until a terminal backfill state
  (`succeeded`, `failed`, `cancelled`) or timeout and returns the record.
  Domain failure (`state == "failed"`) remains in the record; callers use
  `record.require_success()` or inspect `progress`/`items`. A server
  acceptance error (invalid plan, conflicting destination branch, stale
  pairing) is a typed `APIError`/`ValidationError` as appropriate.
- `cancel()` returns the updated `cancelling`/`cancelled` record; callers
  may `wait()` for convergence.

#### 7.7 Promotions (`client.promotions`)

Promotion is the M7 safe dataset promotion/rollback workflow
(`sandman-9j9.3.8`-`.3.13`). The SDK exposes only thin typed calls over the
promotion HTTP/JSON contract; it never classifies files, evaluates impact,
or decides whether a promotion is safe.

| Method | Purpose | Returns |
| --- | --- | --- |
| `plan(request: PromotionRequest)` | Read-only dry-run: revisions, added/modified/deleted files, sizes, provenance, validation/quality evidence, affected downstream, expected head, rollback revision. | `PromotionPlan` |
| `apply(plan_or_request, *, idempotency_key=None)` | Apply a validated plan atomically with stale-precondition refusal and audit manifest. | `PromotionApplyResult` |
| `rollback(request: PromotionRollbackRequest, *, idempotency_key=None)` | Roll back to the recorded rollback revision once, with validation/impact preview and audit trail. | `PromotionRollbackResult` |
| `get(idempotency_key)` | Discover a durable promotion/deployment outcome by idempotency key. | `PromotionApplyResult` when supported; `UnsupportedFeatureError` if the daemon has no lookup |

- Request/result/plan field names mirror the contract locked by
  `sandman-9j9.3.8`/`.3.12` (for example source/destination revisions,
  expected destination head, validation evidence, audit manifest, rollback
  target). This ADR fixes method boundaries, types, idempotency, and error
  mapping, not a second schema: `models/promotions.py` is updated in lockstep
  with those JSON contracts and contract-tested against their fixtures.
- `apply`/`rollback` accept an optional explicit `idempotency_key`. When
  supplied, the same key is used for all retries of that call and for
  caller-driven discovery after a lost response. When omitted, the SDK
  generates one UUID4 per logical call and returns it on the result. A
  reused key with a different request is a server rejection mapped to
  `ConflictError` (or `BadRequestError` per the contract), never silently
  applied.
- Stale preconditions (destination head moved) map to `ConflictError` with
  structured expected/actual values when the server supplies them.
  Promotion refusal due to failed/unavailable quality validation maps to
  `QualityGateError` carrying the plan/quality evidence when the contract
  provides it (also an `OperationFailedError` envelope: `operation_failed`,
  exit `1`); an invalid request maps to `ValidationError`/`BadRequestError`.
- Against a daemon without the promotion endpoints, every method raises
  `UnsupportedFeatureError` naming the feature and endpoint; no fallback to
  raw branch retargeting is implemented by the SDK.

#### 7.8 Quality (`client.quality`)

Quality gate declarations are defined by the project schema in
`docs/reference/quality-gates.md` (`sandman-9j9.3.14`), and runtime checks/quarantine
by `sandman-9j9.3.15`-`.3.19`. The SDK reads and enforces typed quality
results without re-running checks locally:

| Method | Purpose | Returns |
| --- | --- | --- |
| `report(job_id)` | Fetch the job's structured quality report (built-in/custom checks, evidence, quarantine state). | `QualityReport` |
| `report_for_commit(commit_id)` | Fetch the quality report for the job that produced a commit. | `QualityReport` |
| `require_passed(job_id)` | Fetch `report(job_id)`; raise `QualityGateError` if not passed/quarantined. | `QualityReport` |
| `check(job_id, *, checks=None)` | Request/run checks when the server exposes a check trigger; otherwise `UnsupportedFeatureError`. | `QualityReport` |

- `QualityReport` exposes `schema_version`, `job_id`, `pipeline`,
  `output_commit`, `passed`, `quarantined`, `checks` (name, kind, status,
  expected/observed evidence, reason, severity), and policy fields as locked
  by `.3.15`-`.3.19`; check names/kinds match the declared quality schema
  (`nonempty`, `minFiles`, `minDatums`, `maxFailureRatio`, `requiredPaths`,
  `expectedExtensions`, `schema`, `maxSizeReduction`, `previousOutput`, and
  custom command checks) without SDK-side renames. Unknown additive fields
  are ignored.
- A failed check is a **result**, not an HTTP error: `report()` returns the
  report with `passed=False`. `require_passed()` raises `QualityGateError`
  (`operation_failed`, exit `1`) with `.report`.
- Quarantine states are preserved exactly as reported; the SDK never treats
  a quarantined output as promotable or retries a quarantine automatically.
- Endpoint paths and exact report field names are finalized with the
  quality contract; the SDK method signatures and error mapping are fixed
  here. Missing endpoint/feature raises `UnsupportedFeatureError`.

### 8. Typed exception hierarchy and error-envelope mapping

All exceptions derive from `SandmanError(Exception)`:

```python
class SandmanError(Exception):
    code: str                 # stable JSON error-envelope code
    message: str              # redacted, human-readable
    status: int | None        # HTTP status for API failures, else None
    exit_code: int            # CLI-compatible exit code
    details: Mapping[str, Any] | None
    def to_error_envelope(self) -> dict[str, Any]:
        """{"schemaVersion": 1, "error": {"code": ..., "message": ...,
            "exitCode": ..., optional "status": ...}}"""
```

`to_error_envelope()` emits exactly the envelope documented in
`docs/reference/json-contracts.md` (schemaVersion `1`, `code`, `message`, `exitCode`,
and `status` only when present), so SDK failures and CLI JSON failures use
the same machine-readable vocabulary.

| Exception | Parent | Raised when | `code` | Exit | HTTP `status` |
| --- | --- | --- | --- | --- | --- |
| `UsageError` | `SandmanError` | Invalid SDK arguments/options (for example negative limit, invalid path, invalid enum value) | `usage_error` | `2` | absent |
| `InvalidArgumentError` | `UsageError` | Invalid method argument value (for example non-positive wait timeout) | `usage_error` | `2` | absent |
| `CommitStateError` | `UsageError` | Invalid local commit-handle lifecycle transition (for example finishing/abandoning an already closed handle) | `usage_error` | `2` | absent |
| `ConfigurationError` | `UsageError` | Invalid/missing explicit config file, unknown profile, incomplete/ambiguous auth, bad TLS file, invalid config value | `usage_error` | `2` | absent |
| `InsecureTransportError` | `ConfigurationError` | Auth configured over non-loopback plaintext HTTP without explicit opt-in | `usage_error` | `2` | absent |
| `MissingOptionalDependencyError` | `ConfigurationError` | Pandas/PyArrow helper used without its extra | `usage_error` | `2` | absent |
| `ValidationError` | `SandmanError` | Local/domain validation failed (promotion/plan validation reporting `valid: false` where the contract maps to `validation_failed`) | `validation_failed` | `1` | optional |
| `AuthenticationError` | `SandmanError` | HTTP 401 or 403 | `unauthorized` | `1` | `401`/`403` |
| `NotFoundError` | `SandmanError` | HTTP 404 for a missing resource | `not_found` | `1` | `404` |
| `UnsupportedFeatureError` | `SandmanError` | Endpoint absent on older daemon (`404` + `no such endpoint`), reserved/unsupported server option, or feature not exposed by the daemon | `not_found` for absent route; `api_error` for server rejection; `usage_error` for locally rejected unsupported option | `1` (or `2` for local option) | `404`/status when available |
| `APIError` | `SandmanError` | Other non-2xx API response | `api_error` | `1` | response status |
| `BadRequestError` | `APIError` | HTTP 400/422 request rejection | `api_error` | `1` | `400`/`422` |
| `ConflictError` | `APIError` | HTTP 409 (stale head, promotion precondition, key/request mismatch) | `api_error` | `1` | `409` |
| `RateLimitError` | `APIError` | HTTP 429 after retries exhausted | `api_error` | `1` | `429` |
| `ServerError` | `APIError` | HTTP 5xx after retries exhausted | `api_error` | `1` | `5xx` |
| `DaemonUnreachableError` | `SandmanError` | Connection refused/reset/DNS/EOF before response | `daemon_unreachable` | `1` | absent |
| `TransportTimeoutError` | `DaemonUnreachableError` | HTTP connect/read/write timeout | `daemon_unreachable` | `1` | absent |
| `OperationFailedError` | `SandmanError` | Command-level/domain operation failure (unreplayable replay when requested, artifact/object verification failure, quality gate refusal, failed promotion apply outcome, protocol/version decode failure) | `operation_failed` | `1` | optional |
| `IntegrityError` | `OperationFailedError` | Digest/size mismatch, truncated gzip/backup, artifact verification failure | `operation_failed` | `1` | absent |
| `QualityGateError` | `OperationFailedError` | `quality.require_passed()` or promotion quality refusal | `operation_failed` | `1` | optional |
| `OperationTimeoutError` | `OperationFailedError` | Server-reported wait/flush/operation deadline | `operation_failed` | `1` | optional |
| `ProtocolError` | `OperationFailedError` | Non-JSON/malformed success response, unexpected redirect, invalid wire shape | `operation_failed` | `1` | optional |
| `UnsupportedSchemaVersionError` | `ProtocolError` | A versioned document's `schemaVersion` is newer than this SDK understands | `operation_failed` | `1` | optional |
| `CriticalError` | `SandmanError` | A helper's `--fail-on-critical`-equivalent health check found a critical report | `critical` | `2` | absent |

Additional structured details:

- `ConflictError` carries `repo`, `branch`, `expected_head`, `actual_head`
  when the server supplies the stale-head fields, and `idempotency_key`
  when relevant. It combines the API error body fields with the HTTP
  status. Commit recovery/rebase conflicts can use
  `CommitConflictError(ConflictError)` with the same typed fields where the
  recovery contract provides them.
- `AuthenticationError` carries `www_authenticate` when present; it never
  includes the attempted credential.
- `RateLimitError` carries `retry_after`.
- `UnsupportedFeatureError` carries `feature`, `endpoint`, `server_version`
  (when obtained), and `reason`. Detection of an absent route distinguishes
  the daemon's uniform `{"error":"no such endpoint"}` 404 from a resource
  `NotFoundError`; the original status/code are still preserved for envelope
  mapping.
- `IntegrityError` carries `expected_digest`, `actual_digest`, `expected_size`,
  `actual_size` where available.
- `QualityGateError` carries `.report: QualityReport`.
- `OperationFailedError` may carry the associated domain result
  (`.result`) when `result.require_success()` raised.
- `SandmanError` chains the underlying `httpx`/`OSError` exception via
  `__cause__`; exception messages are redacted with the same redaction set
  as errors, and `to_error_envelope()` never includes raw headers, URLs
  with userinfo, passwords, or tokens.

Mapping rules are intentionally aligned with the CLI's `classifyProductError`
(`internal/cli/json_contracts.go`): 401/403 → `unauthorized`, 404 →
`not_found` (unless recognized as a missing route → typed
`UnsupportedFeatureError` retaining the 404 envelope code), other non-2xx →
`api_error`, connection-shaped failures → `daemon_unreachable`, and
domain/verification failures → `operation_failed`.

### 9. Pagination and streaming interfaces

#### 9.1 Pagination

Two pagination shapes exist in the API and SDK; both are exposed as typed
pages plus iterators:

- `jobs.list(query)` / `jobs.iter(query)`: uses `GET
  /api/v1/jobs/query?format=page` (`JobPage` with `jobs`, `total`, `limit`,
  `offset`, `has_more`, `next_cursor`). `iter_jobs` prefers `next_cursor`
  when present, otherwise advances `offset` by the number of returned items
  while `has_more` is true; it stops if the server returns `has_more=false`,
  an empty page, or a repeated cursor (guarding against server bugs).
- `jobs.artifacts_page(job_id, limit, offset)` / `iter_artifacts`: uses
  `total`/`offset`/`limit`/`has_more`/`next_offset`; `limit=0` requests all
  entries. `iter_artifacts(page_size=100)` walks pages and yields each
  artifact in manifest order, deduplicating by offset.
- `jobs.datums(job_id, limit, page)` uses page-number pagination
  (`total_pages`, zero-based `page`); `iter_datums` increments pages until
  `page + 1 >= total_pages`.
- Pagination helpers are lazy: they issue one request per page and never
  pre-fetch all pages. The caller may pass explicit `limit`/`offset` (or
  `page`) to fetch a single page. Invalid negative limits/offsets raise
  `UsageError` before any request (exit `2`).
- Async iterators (`async for`) request pages with `await`; no background
  prefetch threads/tasks are created.

#### 9.2 Streaming and transfer interfaces

All streaming APIs are chunked and memory-bounded by design:

```python
class FileReader:
    path: str
    size: int | None
    digest: str | None
    def iter_chunks(self, chunk_size: int = 1 << 20) -> Iterator[bytes]: ...
    def read(self) -> bytes: ...            # convenience only; documented as buffering
    def close(self) -> None: ...
    # sync context manager; async variant implements __aiter__/aclose/__aenter__
```

- **Upload:** `CommitTransaction.put_stream(path, source, *, size=None,
  append=False, progress=None, max_bytes_per_second=None,
  content_type=None)` accepts a byte source: `bytes`/`bytearray` (small
  in-memory convenience), a binary file-like object (`read(n)`), or a sync
  iterable of bytes; async accepts an async iterable or async file-like.
  `put_file(local_path, remote_path=None, ...)` opens the local file and
  streams it without loading it. The request body is sent chunked (or with
  `Content-Length` when `size` is known); the SDK never buffers the whole
  source. A file-like/iterable is consumed once: retries are permitted only
  when the source is replayable (path/bytes), as in section 5.3.
- **Download:** `commits.open_file` and `jobs.open_artifact` expose a
  `FileReader` yielding chunks; `download`/`download_artifact` stream into a
  temporary file in the destination directory, verify digest/size when the
  server supplies them, fsync, and atomically rename (never leave a partial
  target). `overwrite=False` (default) refuses to replace an existing
  destination with Python's built-in `FileExistsError` naming the target;
  `overwrite=True` replaces atomically. Local filesystem errors are standard
  Python/OS exceptions, not `SandmanError` envelopes.
- **Progress and throttling:** `Progress` dataclass (`transferred`,
  `total`, `started_at`, `elapsed`, `bytes_per_second`) is passed to an
  optional callback at bounded intervals (not per small chunk, to avoid
  blocking the stream); callback exceptions abort the transfer and are
  propagated after cleanup. `max_bytes_per_second` applies token-bucket
  pacing; `concurrency` is reserved for chunked/resumable transfers when the
  server advertises chunk support (bead `.3.32`). No progress output is
  printed by the SDK; CLI behavior is unchanged.
- **Resumable/chunked sessions (beads `.3.28`/`.3.31` target):**
  `client.commits.create_upload_session(...)` / `open_download_session(...)`
  are added when the server exposes chunk-level addressing and resume
  contracts. The server-side bounded-memory target and chunk/transfer
  conventions are defined by `docs/contributing/streaming-transfer.md`; the SDK uses a
  separate configurable `chunk_size` (default 1 MiB) and must stay bounded
  regardless of the server's benchmark chunk size. They return
  `UploadSession`/`DownloadSession` handles with `chunk_size`, `sent_bytes`,
  `resume()`, `cancel()`, and cleanup of
  server-side partial state; digest verification is mandatory at session
  completion. Until that contract exists in the daemon, requesting
  `resumable=True` raises `UnsupportedFeatureError` rather than pretending
  to resume. A non-resumable streamed transfer still works against the
  current chunked-upload endpoint and is bounded client-side; server-side
  bounded-memory handling is `.3.28`/`.3.29` work.
- **Logs follow:** `LogStream` yields decoded `str` lines from the NDJSON
  stream and is an iterator/context manager; closing it cancels the HTTP
  connection. It never buffers the entire stream.
- **Backup/restore** is not part of this SDK version (non-goal); any future
  streaming backup helper must use the same chunked `FileWriter` pattern and
  gzip integrity verification.

No streaming method is allowed to call `response.read()`/`await
response.aread()` on a large body except the explicitly documented
`get_bytes`/`artifact_bytes` conveniences. Those buffering conveniences
refuse a response whose declared size exceeds the SDK's fixed
`MAX_BUFFERED_BYTES` constant (64 MiB) with `UsageError` pointing the caller
at the streaming API, so accidental whole-file buffering is visible; for an
unknown-size response the buffering helper stops at the same cap and fails
rather than growing without bound.

### 10. Optional pandas / PyArrow extras

Extras are imported lazily and never change base-install behavior.

`sandman.extras.pandas`:

- `read_commit_csv(client, commit_id, path, **pandas_read_csv_kwargs) ->
  pandas.DataFrame` (also `read_artifact_csv(client, job_id, path, ...)`)
  streams the object through a bounded reader into `pandas.read_csv` without
  first materializing all bytes.
- `write_commit_table(transaction, path, frame, *, format="csv" |
  "parquet", ...)` streams a DataFrame/Parquet writer into a commit upload
  (`put_stream`) rather than converting the whole object to bytes.
- `read_quality_table(client, job_id) -> pandas.DataFrame` is a convenience
  over the quality report checks (`name`, `kind`, `status`, `reason`,
  `observed`, `expected`); it does not change quality semantics.

`sandman.extras.pyarrow`:

- `iter_arrow_batches(client, ref, path, *, columns=None, batch_size=None)
  -> Iterator[pyarrow.RecordBatch]` / async variant reads a Parquet file
  stream from a commit/artifact into Arrow batches.
- `read_commit_parquet(client, commit_id, path) -> pyarrow.Table`.
- `write_commit_parquet(transaction, path, table_or_batches)` streams Arrow
  batches into a commit upload.

Rules:

- Each helper checks for its dependency at call time and raises
  `MissingOptionalDependencyError` with the install hint; tests run in a
  venv with neither extra installed to prove base import and usage do not
  touch them, and in extra-specific venvs to prove the helpers work.
- Arrow/pandas types never appear in base model annotations or runtime
  imports; `typing.TYPE_CHECKING` is allowed only inside extras modules.
- Dataframe helpers do not auto-infer or execute transforms, and do not
  silently convert non-tabular/unsupported files; format and errors come
  from the underlying library and are wrapped as `OperationFailedError` with
  the original exception as `__cause__` (no data is left partially
  committed because the transaction finish/abandon rules still apply).

### 11. Compatibility, versioning, and release workflow

#### 11.1 SDK versioning

- The distribution `sandman` uses PEP 440 `MAJOR.MINOR.PATCH` and SemVer
  intent. Initial releases are `0.y.z`: minor releases may include breaking
  Python API changes with a changelog entry and deprecation where practical;
  patch releases are bug/decoding fixes only. After `1.0.0`, breaking
  changes require a major bump and at least one minor release of
  deprecation (`DeprecationWarning`) where technically possible.
- `sandman.__version__` is the single source, defined in `_version.py` and
  used by `pyproject.toml` dynamic version, the package metadata, and the
  `User-Agent: sandman-python/<version>` header. `Sandman` also exposes
  `client.sdk_version` and `client.server_version()` (lazy `/api/v1/version`
  read), never assumed equal.
- The SDK is not version-locked to the daemon. It supports the daemon HTTP
  JSON API by feature and schema version:
  - Every documented JSON `schemaVersion` the SDK decodes is declared in
    `models/common.py` (`SUPPORTED_SCHEMA_VERSIONS`); additive fields are
    ignored, and a higher unsupported version raises
    `UnsupportedSchemaVersionError`.
  - For each SDK release, the compatibility baseline is the current
    Sandman release at cut time plus the previous two released minor daemon
    lines for endpoints that already existed (mirroring the
    contract-tested policy in `docs/reference/compatibility.md`). Integration tests
    cover the current daemon against the SDK; contract tests cover
    representative older response fixtures and absent-endpoint 404s.
  - New daemon features are exposed as SDK methods/fields only when their
    JSON contract exists; calls against daemons lacking them raise
    `UnsupportedFeatureError` and never silently degrade to a different
    workflow (for example, no client-side promotion fallback or local
    backfill planner).
- Deprecation rules: deprecated Python names remain importable for at least
  one minor release (pre-1.0) or two minor releases (1.0+) and emit
  `DeprecationWarning` naming the replacement; removals are listed in
  `CHANGELOG.md`. Wire model fields follow the server contract: no SDK-only
  renaming of wire fields; Python attribute renames require the same
  deprecation window and compatibility property aliases where needed.
- `CHANGELOG.md` is the user-facing history; entries name user-visible API,
  behavior, compatibility, and removal changes, never implementation
  details or session narratives.

#### 11.2 Release workflow (bead `sandman-9j9.3.26`)

1. Update `_version.py`, `CHANGELOG.md`, and the SDK compatibility table in
   this ADR/docs as needed; run the full SDK test matrix.
2. Build sdist and wheel with `python -m build` (hatchling backend, `src/`
   layout), run `twine check dist/*`, and inspect wheel contents (`py.typed`,
   `sandman` package, no tests/examples required in wheel).
3. In CI, build artifacts from a clean checkout, create clean venvs for
   Python 3.10-3.13, install the built wheel (and sdist in a separate job),
   run `python -c "import sandman; print(sandman.__version__)"`, and run
   an import/connect smoke test. Also run the optional-extra matrix
   (`pandas`, `pyarrow`) and a base-install check that neither is imported.
4. Publish only from the repository's release automation using PyPI Trusted
   Publishing (OIDC) on a tag; no PyPI token or credential is stored in the
   repository or CI variables. Use a dedicated tag prefix such as
   `sdk-python-vX.Y.Z` so SDK releases do not collide with daemon tags.
   Dry-run publish (`--dry-run`/TestPyPI workflow) is part of release
   validation where the registry supports it.
5. Verify the published version installs in a clean environment, then record
   the release in `CHANGELOG.md` and the compatibility matrix. Rollback of a
   bad release is a published yank plus a patch release, never overwriting a
   published version.
6. CI checks for the SDK directory run independently of the Go daemon
   release lane when practical, while the integration lane builds the Go
   daemon from the same commit so SDK/daemon compatibility is tested
   together.

### 12. Concrete usage examples

The examples below are illustrative API usage, not measured results or
guaranteed server timings. They assume a daemon at the configured address and
that the named repositories/pipelines exist or are created as shown.

#### 12.1 Create a repo and commit files (sync, streaming)

```python
from pathlib import Path
from sandman import Sandman, BasicAuth, UsageError, ConflictError

client = Sandman(
    addr="http://127.0.0.1:4242",
    auth=BasicAuth(user="ops", password_file=Path("/etc/sandman/auth.pass")),
)

repo = client.repos.open_or_create("raw-data")

def progress(p):
    print(f"{p.transferred}/{p.total or '?'} bytes ({p.bytes_per_second or 0:.0f} B/s)")

try:
    with repo.commit(description="ingest daily batch", branch="master") as tx:
        tx.put_text("manifest.json", '{"source":"daily"}')
        tx.put_file("local/train.csv", "daily/train.csv", progress=progress)
        # generator source streams without buffering the whole payload
        def chunks():
            for chunk in [b"a,b\n", b"1,2\n", b"3,4\n"]:
                yield chunk
        tx.put_stream("daily/small.csv", chunks(), size=12)
    print("committed", tx.id)
except ConflictError as exc:
    print("branch moved:", exc.expected_head, "->", exc.actual_head)
    print("open commit left for recovery:", tx.id)
except UsageError as exc:
    print("invalid request:", exc.message, exc.to_error_envelope())
```

Clean-body exit finishes the commit; a body exception abandons the open commit
and re-raises. A stale-head finish leaves the commit open and raises
`ConflictError` (no auto-retry).

#### 12.2 Download a large file and an artifact with verification

```python
from sandman import Sandman, IntegrityError, NotFoundError

with Sandman() as client:
    fetch = client.commits.download(
        "c-output-123", "daily/train.csv", "downloads/train.csv",
        overwrite=True,
    )
    print(fetch.size, fetch.digest)

    # artifact download verifies the server digest before atomic publish
    try:
        art = client.jobs.download_artifact(
            "job-7f3a9c", "report.csv", "downloads/report.csv", overwrite=True,
        )
    except IntegrityError as exc:
        print("verification failed:", exc.expected_digest, exc.actual_digest)
    except NotFoundError:
        print("artifact content unavailable")
```

#### 12.3 Pipeline create, manual run, wait, logs, and cancellation

```python
from sandman import Sandman, PipelineSpec, Transform, Input, ResourceRequests, LogQuery

client = Sandman()

spec = PipelineSpec(
    name="train",
    description="train on raw-data",
    input=Input(name="training_files", repo="raw-data", glob="/*.csv"),
    transform=Transform(
        image="python:3.12-slim",
        cmd=["sh", "-c", "python train.py"],
        resource_requests=ResourceRequests(cpu=2, memory="4G", disk="10G", gpu=1),
    ),
    output_branch="master",
)
client.pipelines.create(spec)

job = client.pipelines.run("train")
job = client.jobs.wait(job.id, timeout=300.0)
print(job.state, job.output_commit)

result = client.jobs.logs(LogQuery(job_id=job.id, limit=100))
for line in result.lines:
    print(line)

# live follow (context-managed, lazy NDJSON decode)
with client.jobs.follow_logs(LogQuery(job_id=job.id)) as stream:
    for line in stream:
        print(line)

# cancel is idempotent from the caller's perspective and returns no body
client.jobs.cancel(job.id)
```

#### 12.4 Pagination

```python
from sandman import JobQuery

for job in client.jobs.iter(JobQuery(pipeline="train", limit=100), page_size=100):
    print(job.id, job.state)

for artifact in client.jobs.iter_artifacts(job.id, page_size=50):
    print(artifact.path, artifact.availability, artifact.digest)
```

`iter`/`iter_artifacts` fetch one page at a time; no hidden full-list
buffering.

#### 12.5 Replay, failed-only replay, and comparison

```python
from sandman import Sandman, OperationFailedError

client = Sandman()

original = "job-7f3a9c"
full = client.jobs.replay(original, failed_only=False, wait=True, timeout=300.0)
print(full.mode, full.state, full.job_id, full.replayed, full.skipped)
if full.unreplayable:
    print(full.unreplayable_reasons)
full.require_success()  # raises OperationFailedError if failed/killed/unreplayable

failed = client.jobs.replay(original, failed_only=True, wait=True)
failed.require_success()

report = client.jobs.compare(original, full.job_id)
print(report.identical, report.differences)
```

#### 12.6 Backfill (server-planned)

```python
from sandman import Sandman, BackfillRequest, UnsupportedFeatureError

client = Sandman()
request = BackfillRequest(
    repo="raw-data",
    branches=["master"],
    from_=None,
    to=None,
    failed_only=True,
    max_concurrency=2,
    downstream_policy="direct",
    destination_branch="backfill",
    failure_policy="continue",
    input_policy="original",
)

try:
    plan = client.backfills.plan(request)
    print(plan.repo, len(plan.planned_jobs), plan.estimated_job_count)

    record = client.backfills.execute(request, wait=True, timeout=1800.0)
    print(record.state, record.progress.success, record.progress.failure)
    record.require_success()
except UnsupportedFeatureError as exc:
    print("daemon does not expose backfill planning:", exc.feature, exc.endpoint)
```

Against the current daemon without the planning endpoint, `plan()` raises
`UnsupportedFeatureError`; reserved `input_policy="current"`/`"as-of"` raises
the same typed error before any request.

#### 12.7 Promotion and quality

```python
from sandman import (
    Sandman, PromotionRequest, PromotionRollbackRequest,
    QualityGateError, ConflictError,
)

client = Sandman()

# Read the job's quality report; failed checks are data, not HTTP errors.
report = client.quality.report("job-7f3a9c")
if not report.passed:
    for check in report.checks:
        if check.status != "passed":
            print(check.name, check.status, check.reason)

# Read-only promotion preview; exact request/plan fields follow the
# promote JSON contract from sandman-9j9.3.8/.3.12.
request = PromotionRequest(
    source="repo@main",
    destination="prod/repo@main",
    expected_destination_head="c-expected",
)
plan = client.promotions.plan(request)
print(plan.summary, plan.affected_downstream)

try:
    applied = client.promotions.apply(plan, idempotency_key="promote-2026-12-17-01")
    print("promoted", applied.audit_manifest_id, applied.replayed)
except ConflictError as exc:
    print("destination moved or key conflict:", exc.details)
except QualityGateError as exc:
    print("quality refused promotion:", exc.report)

# Roll back to the recorded rollback revision once.
rollback = client.promotions.rollback(
    PromotionRollbackRequest(
        source="repo@main",
        destination="prod/repo@main",
        expected_destination_head=applied.destination_commit,
    ),
    idempotency_key="promote-2026-12-17-01-rollback",
)
print(rollback.audit_manifest_id)
```

The exact field names of `PromotionRequest`/`PromotionPlan` are locked by the
promotion contract bead; the SDK maps them directly and rejects a daemon
feature that is absent with `UnsupportedFeatureError`. Quality evidence shown
in the promotion plan is the same structured report shape.

#### 12.8 Async client and simultaneous waits

```python
import asyncio
from sandman import AsyncSandman

async def main():
    async with AsyncSandman(addr="https://sandman.example:4242") as client:
        repo = await client.repos.open_or_create("raw-data")
        async with repo.commit(description="async ingest", branch="master") as tx:
            await tx.put_text("manifest.json", '{"source":"async"}')
            await tx.put_stream("daily/big.bin", agen_chunks())

        job = await client.pipelines.run("train")
        terminal = await client.jobs.wait(job.id, timeout=300.0)
        async with client.jobs.open_artifact(terminal.id, "report.csv") as reader:
            async for chunk in reader.iter_chunks(1 << 20):
                handle_chunk(chunk)

asyncio.run(main())
```

`AsyncSandman` uses `httpx.AsyncClient` directly; there are no thread-pool
wrappers. Async streaming sources use async iterables/async file reads, and
closing/cancelling the task closes the underlying response body.

#### 12.9 Optional pandas / PyArrow helpers

```python
from sandman import Sandman
from sandman.extras.pandas import read_commit_csv, write_commit_table
from sandman.extras.pyarrow import read_commit_parquet, write_commit_parquet

client = Sandman()
df = read_commit_csv(client, "c-input-1", "daily/train.csv")
table = read_commit_parquet(client, "c-output-123", "model/features.parquet")

with client.repos.open("features").commit(description="publish frame") as tx:
    write_commit_table(tx, "daily/features.parquet", df, format="parquet")
    write_commit_parquet(tx, "daily/features.arrow.parquet", table)
```

Installing only `sandman` leaves pandas/pyarrow unimported; calling these
helpers without the extra raises `MissingOptionalDependencyError` naming the
extra.

#### 12.10 Error-envelope interoperability

```python
from sandman import Sandman, SandmanError

try:
    with Sandman() as client:
        client.repos.open("does-not-exist")
except SandmanError as exc:
    import json
    print(exc.code, exc.exit_code, exc.status)
    print(json.dumps(exc.to_error_envelope()))
```

For a missing repo this emits the same schema-version-1 error envelope shape
as `sandman ... --json` (`code: "not_found"`, `exitCode: 1`, `status: 404`).

### 13. Explicit non-goals

The initial Python SDK (and this design) does **not**:

- Reimplement daemon scheduling, datum execution, input binding/planning,
  backfill planning, promotion impact/validation, or quality gate evaluation
  in Python; those remain server-authoritative and are reached through the
  HTTP API.
- Shell out to the `sandman` CLI or parse human output; there is no
  subprocess dependency.
- Implement the text protocol, worker exec protocol, MCP client, or direct
  Docker socket access.
- Include project YAML parsing/`init`/`dev`/`plan`/`apply`/`status` in the
  first surface; project deployment and CLI workflows stay in the Go
  tooling. (The deployment idempotency HTTP helpers may be added later when
  a Python project workflow is designed.)
- Include dataset diff/lineage/impact/trace APIs (`sandman-9j9.3.34`-`.3.39`)
  or placement scoring explain beyond the `resources.explain_placement` call
  when the server exposes it.
- Include resource quota management (M8 `sandman-9j9.4.8`), fleet node
  administration, daemon/worker installation, backup/restore streaming,
  storage/retention/GC or pruning admin operations in the initial surface
  beyond the read helpers listed above.
- Read cloud credentials, OS keyrings, or arbitrary `SANDMAN_*` variables;
  configuration is explicit arguments, the documented TOML profiles, and the
  documented `SANDMAN_*` auth/address variables only.
- Support non-Basic auth schemes (bearer tokens, OAuth, mTLS-only identity
  assertion) in this version; mTLS client certificates are supported as
  transport TLS, not as an auth protocol.
- Provide background sync/async bridging, implicit event loops, hidden
  threads, or automatic retry of unsafe/non-idempotent mutations.
- Support Python < 3.10, or make pandas/pyarrow/pydantic mandatory
  dependencies.
- Silently emulate missing server endpoints or downgrade unsupported schema
  versions; those cases raise `UnsupportedFeatureError` or
  `UnsupportedSchemaVersionError`.
- Redact or hide domain outcomes: failed jobs, failed quality reports,
  failed backfill records, and unreplayable replay results are returned as
  typed data; callers choose explicit `require_success()`-style checks.

### 14. Test strategy for `sandman-9j9.3.21` through `.3.26`

All test code lives under `sdk/python/tests/`; CI runs it with the Go daemon
built from the same tree for integration tests. Unit tests use
`httpx.MockTransport` (sync and async) for deterministic transport/error/
config cases. Integration tests use a real daemon process with a temporary
state directory and real HTTP API; they do not mock API responses. Tests use
`SANDMAN_TEST_TMP` and `SANDMAN_TEST_TIMEOUT_FACTOR` conventions where
applicable, and never assert wall-clock-only speeds.

| Bead | Test focus | Key cases |
| --- | --- | --- |
| `.3.21` repo & streaming commits | Real daemon HTTP integration + unit | Repo create/open/inspect/list/delete; commit context manager success/finish and body-exception abandon; stale-head 409 leaves commit open and raises structured `ConflictError`; `put_bytes`/`put_text`/`put_file`/`put_stream`/append/copy/delete; `list_files`/`get_bytes`/`open_file`/`download`; large synthetic file (for example 64 MiB or configured by `SANDMAN_TEST_LARGE_MB`) uploads and downloads with bounded Python memory audited via `tracemalloc`/RSS and chunk sizes; exact byte round-trip and digest; unreplayable generator retry behavior; no full-file buffering in `put_file`/`download`; file path validation. |
| `.3.22` pipelines, jobs, artifacts | Real daemon HTTP integration + unit | Pipeline create/list/inspect/delete/start/stop/run/trigger; invalid spec returns typed API error; manual run vs replay distinction; job query pagination (limit/offset/cursor), `iter` stopping/guard behavior; `wait` long-poll success/failure/timeout (`OperationTimeoutError`), cancel/delete; logs bounded query + follow NDJSON lazy decode + close; artifact declaration/list/pagination/availability/streamed download; digest mismatch removes temp file and raises `IntegrityError`; 404 unavailable artifact; cancel/artifacts error paths. |
| `.3.23` replay, backfill, promotion, quality | Contract fixtures + real daemon where endpoints exist | `reproduce`/`manifest` schema v1 decode incl. `imageDigest: null`, `missingFields`, `datumResults`; replay full/failed-only, deduplicated, unreplayable, `wait=True` merge and `require_success`; compare report JSON parity with CLI `job compare --json`; backfill create/status/cancel/wait, schema v2 record/item/progress decode, corrupt/newer schema rejection, `plan()` and reserved input policies → `UnsupportedFeatureError` when endpoint/feature absent; promotion plan/apply/rollback against contract fixtures/daemon when landed, idempotency key reuse, stale precondition `ConflictError`, failed quality `QualityGateError`, audit/rollback fields; quality report pass/fail/quarantine and `require_passed`; every unsupported daemon endpoint 404→`UnsupportedFeatureError` vs missing resource 404→`NotFoundError`; CLI/HTTP JSON shape parity fixture tests. |
| `.3.24` async & extras | Async integration + separate venvs | Signature and behavior parity between `Sandman` and `AsyncSandman` (introspection + mirrored cases); async repo/commit/job/wait/download/streaming concurrency; async cancellation closes streams and does not leak tasks/connections; async iterators/context managers; base venv without pandas/pyarrow imports `sandman` and core APIs (assert `pandas`/`pyarrow` not in `sys.modules`); pandas helper tests in pandas venv (read/write CSV, DataFrame round-trip, streaming), PyArrow helper tests in pyarrow venv (Parquet batch read/write); missing extra raises `MissingOptionalDependencyError` with install hint. |
| `.3.25` integration, error, docs/example tests | Cross-cutting suite | End-to-end against real daemon/CLI: sentinel credential redaction across `repr`, exceptions, envelopes, logs and error text (no sentinel appears); every error type mapping asserted against the table in section 8 and CLI `classifyProductError` behavior (status/code/exit); `to_error_envelope()` exact key/shape tests incl. optional status omission; malformed/non-JSON error bodies; TLS HTTPS test with self-signed CA in temp dir (verified success, verify failure typed, non-loopback HTTP+auth refusal); timeouts/retries with attempt counting and `Retry-After`; all examples in this ADR/docs extracted and executed against the daemon or fixtures so docs examples are verified; async/error/streaming regression runs in CI matrix. |
| `.3.26` packaging/release | CI packaging workflow | `python -m build` produces sdist and wheel; `twine check`; wheel contains `sandman` + `py.typed`; clean-venv installs of wheel and sdist succeed; `import sandman` version matches metadata; base install smoke test has no pandas/pyarrow; extras install matrix; install from built artifact with no network? (offline wheel install) succeeds; `User-Agent` includes version; version policy compatibility tests assert `UnsupportedSchemaVersionError` on a synthetic v99 document and additive-field tolerance on a document with extra fields; release workflow dry-run verifies tag/publish steps without publishing credentials. |

Cross-cutting test rules:

- **Contract parity:** shared JSON fixture files under
  `sdk/python/tests/contract/fixtures/` mirror the Go structs documented in
  `docs/reference/json-contracts.md`, `docs/guides/reproduce-replay.md`,
  `docs/guides/backfill.md`, and `docs/guides/artifacts-cli.md`. Tests assert decoded
  Python dataclasses against those fixtures and round-trip request/response
  JSON field names (camelCase). Where a real CLI `--json` output or real HTTP
  response exists, the test compares the SDK result to that output rather
  than maintaining a second schema.
- **Redaction:** every test that supplies credentials uses a unique sentinel
  password and asserts it never appears in `repr`, `str`, exception text,
  `to_error_envelope()`, progress callbacks, or captured client logs.
- **No false confidence:** integration tests assert real daemon behavior
  (commit/conflict/replay/artifact bytes), not mock echo tests; unit tests
  target pure logic (URL/path/query encoding, retry classification, config
  precedence, redaction, envelope mapping, schema decode/version checks).
- **Determinism and isolation:** each integration test gets its own temp
  state/prefix and repo/pipeline/job names; timeouts use scaled test
  factors; no test depends on a shared daemon's mutable history. Optional
  Docker-dependent job execution tests skip with a clear reason only when
  Docker is unavailable; API/contract tests remain runnable without Docker.
- **Documentation verification:** examples in this ADR and user
  documentation are backed by executable example tests or explicitly marked
  as illustrative when server features are pending.
- **Optional extras:** separate CI jobs install each extra into clean venvs
  and prove the base environment has no pandas/pyarrow dependency; base
  tests must not import extras.

### 15. Consequences and follow-ups

- `.3.21` implements `sandman` package skeleton, config/auth/transport,
  errors, repos/commits/files, and streaming upload/download against the
  existing HTTP API. It must not add whole-file buffering on streaming
  paths and must preserve commit-conflict cleanup semantics.
- `.3.22` implements job/pipeline/log/artifact methods and pagination; it
  decodes the existing schema-versioned JSON contracts and exposes artifact
  verification atomically.
- `.3.23` implements replay/reproduce/compare, backfill execute/status/
  cancel/wait, promotion plan/apply/rollback, and quality reporting. It
  coordinates the read-only server planning endpoint for `backfills.plan`
  (or raises `UnsupportedFeatureError` against daemons without it) and
  aligns `models/promotions.py`/`models/quality.py` with the promotion and
  quality contracts as they land.
- `.3.24` adds `AsyncSandman` parity and the optional pandas/PyArrow extras
  without adding base-install dependencies.
- `.3.25` locks the error/redaction/contract/docs-example test suite.
- `.3.26` adds `pyproject.toml` packaging, wheel/sdist CI jobs, the version
  compatibility policy implementation (`SUPPORTED_SCHEMA_VERSIONS`), and
  trusted-publishing release documentation.
