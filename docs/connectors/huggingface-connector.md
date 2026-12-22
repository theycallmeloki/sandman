# Hugging Face datasets/models connector

Status: Stable — current Hugging Face source connector operator contract;
revision-pinned mirror with verified streaming and documented limits;
qualification evidence is tracked separately in the registry.

Part of the [source connector documentation](README.md).

The `huggingface` source connector mirrors a Hugging Face Hub dataset or model
repository at a pinned revision into immutable Sandman revisions. It is a
compiled-in adapter over the shared ADR 0008 control plane (declarations,
immutable versions, leases, run journals, checkpoints, branch compare-and-swap,
status, CLI, and HTTP API) and speaks the Hub HTTP subset directly with
bounded framing, pagination, retries, and streaming verification. No Hub SDK
or real network access is required by tests. Declaration/checkpoint rules are
defined in [ADR 0008](../adr/0008-source-connectors.md); JSON response contracts
are in [json-contracts.md](../reference/json-contracts.md).

Checked-in fixtures under
[`internal/connectors/testdata/huggingface`](../../internal/connectors/testdata/huggingface)
are exercised by `TestHuggingFaceContract*` and are the canonical examples:

- [`dataset-revision.yaml`](../../internal/connectors/testdata/huggingface/dataset-revision.yaml)
  — dataset repository at release tag `v1.2.0`, custom HTTPS endpoint, data
  subdirectory prefix, include/exclude patterns, per-file size cap, secret
  token reference, interval schedule, and explicit limits.
- [`model-pinned.yaml`](../../internal/connectors/testdata/huggingface/model-pinned.yaml)
  — model repository pinned to a literal commit SHA, default Hub endpoint,
  no token (public repository), custom manifest path, cron schedule.
- [`defaults.yaml`](../../internal/connectors/testdata/huggingface/defaults.yaml)
  — minimal declaration exercising documented schema defaults.
- [`invalid/`](../../internal/connectors/testdata/huggingface/invalid) — rejected
  declarations used by contract tests (inline token, missing/invalid
  repoType/repoId, unsafe revision/prefix, endpoint userinfo/plaintext/
  metadata, cross-source field, bad limits, manifest collision).

## Minimal declaration

```yaml
apiVersion: sandman.connectors/v1
kind: Connector
name: hf-dataset-release
source:
  type: huggingface
  repoType: dataset            # dataset | model
  repoId: acme/sentiment-corpus
  revision: v1.2.0             # branch, tag, or 40-hex commit SHA (default main)
  prefix: data                 # optional repository subdirectory
  include: ["*.parquet", "*.jsonl"]
  exclude: ["*.tmp"]
  maxObjectBytes: 64MiB
  token:
    secretRef: hf-token        # optional; public repositories need no token
target:
  repository: datasets-raw
  branch: main
  pathPrefix: hf
schedule:
  mode: interval
  interval: 10m
  jitter: 15s
policy:
  timeout: 15m
  retry:
    maxAttempts: 3
    initialBackoff: 1s
    maxBackoff: 1m
  pauseAfterConsecutiveFailures: 4
limits:
  maxPages: 500
  maxObjects: 50000
  maxBytes: 8GiB
```

Create the referenced secret out of band, validate with `sandman connector
validate <file> --json`, then create with `sandman connector create <file>`
and run with `sandman connector run <name>`. `connector status`, `connector
runs`, and `connector inspect` expose only redacted state and secret outcomes.

## Configuration

`source` fields are strict; unknown or cross-source fields are rejected with
`unknown_field`.

| Field | Required | Default | Contract |
|---|---|---|---|
| `repoType` | yes | — | `dataset` or `model`. Selects Hub API and resolve path prefixes. |
| `repoId` | yes | — | `<name>` or `<namespace>/<name>` of alphanumeric/`._-` components (no `.`/`..`, URL schemes, whitespace, or path traversal), at most 256 characters. |
| `revision` | no | `main` | Non-empty branch, tag, or 40-hex commit SHA; validated before use and resolved through the Hub revision API to an immutable commit SHA. |
| `endpoint` | no | `https://huggingface.co` | `https://` URL (optional path prefix for a mirror), or `http://` only for loopback/`localhost` with `allowInsecureHttp: true`. URL userinfo/query/fragment are rejected (`secret_value` for userinfo), link-local/unspecified/cloud-metadata hosts are refused. |
| `prefix` | no | — | Optional safe relative POSIX repository subdirectory (same path rules as S3 prefixes; trailing `/` accepted and normalized). Only files under `prefix/` are selected and target paths are relative to it. |
| `include` | no | — | At most 64 single-component path globs (at most 512 characters each, no `/`, `\`, or `..`), matched against each relative path component after `prefix`. If present, at least one component must match. |
| `exclude` | no | — | Same pattern rules as `include`; any matching component skips the file. Exclude wins over include. |
| `maxObjectBytes` | no | `256MiB` | Positive per-file size cap up to the hard cap (`100GiB`). Checked against tree metadata, response `Content-Length`, and streamed bytes (`bounds_exceeded`). |
| `allowInsecureHttp` | no | `false` | Permits plaintext `http://` only for loopback/`localhost` endpoints; status records a warning. Remote endpoints always require HTTPS. |
| `token` | no | — | Optional secret reference `{"secretRef": "<secret-name>"}`. Inline token values are rejected with `secret_value`. Resolved from secret keys `token`, `hf_token`, `hfToken`, `accessToken`, `access_token`, `value`, or `secret`; a sole unlisted key is accepted, ambiguous keys fail `credentials_unavailable`. |

### Policy, schedule, and limits

- `policy.timeout` defaults to `30m` (positive, at most `24h`) and bounds the
  run context, including resolution, tree listing, staging, retries, cache, and
  publication. A manual run request may supply a shorter bounded `timeout`.
- `policy.retry.maxAttempts` is `1..10` (default `1`) with positive
  `initialBackoff` (default `1s`, max `24h`) and `maxBackoff` (default `1m`);
  `initialBackoff <= maxBackoff`. Retryable Hub/client failures retry with
  bounded exponential backoff; file staging mismatches also retry per file up
  to the same attempt count.
- `limits.maxPages`, `limits.maxObjects` (selected files), and
  `limits.maxBytes` (sum of selected file sizes, plus staged changed bytes)
  bound one sync. Declaration defaults are `10000` pages, `100000` files, and
  `10GiB`; values must be positive and at most the hard daemon caps
  (`1,000,000` pages/objects, `100GiB`). Exceeding a limit fails with
  `bounds_exceeded` before publishing and discards listing scratch.
  `maxObjectBytes` is checked against tree metadata, response
  `Content-Length`, and streamed bytes for each file.
- Tune limits by narrowing `prefix`/`include`/`exclude` first, then raising the
  bounded limit within the hard caps. `maxPages` counts tree listing pages,
  `maxObjects` counts selected files, and `maxBytes` covers both selected file
  sizes and staged changed bytes, so choose `maxBytes` at least as large as
  the changed working set you expect to sync. Because `limits.maxBytes` also
  bounds the retained staging cache, a very small value causes healthy files
  to be evicted and re-downloaded on later runs.
- A limit failure is all-or-nothing for the sync: no commit is published, the
  committed checkpoint is unchanged, listing scratch is discarded, and only
  previously verified cache blobs remain for reuse.
- `schedule` supports `manual` (default), `interval` (`1m..30d`), and `cron` in
  UTC (`@every <duration>` at least `1m`, or five UTC cron fields) with
  optional `jitter` bounded by `min(interval, 60s)`. Runs serialize per
  connector; concurrent admission returns `connector_busy`.

## Secret references and redaction

Only secret names appear in declarations, definitions, status, run records,
checkpoint metadata, manifests, logs, and errors.

- `source.token` resolves from a secret key named `token` (also `hf_token`,
  `hfToken`, `accessToken`, `access_token`, `value`, or `secret`). A single
  unlisted key is used only when it is the sole usable value; multiple
  unrelated keys are ambiguous and fail as `credentials_unavailable`.
- Whitespace-only values, missing secrets, and token values containing CR, LF,
  or NUL control characters fail closed as `credentials_unavailable` (or
  `secret_missing`) during secret resolution, before any source request.
- A public repository needs no token; omit `source.token`. Private or gated
  repositories can use a read-capable token where the Hub allows direct
  repository access; interactive gated/SSO approval flows are outside v1 (see
  Limitations).

Create the referenced token out of band, for example:

```sh
sandman secret create hf-token - <<'EOF'
{"token": "<your-hugging-face-token>"}
EOF
```

A token is sent only as an `Authorization: Bearer <token>` header on API and
file requests; it never appears in URLs, manifests, checkpoints, status, run
records, or errors. Cross-origin resolve redirects (for example Hub LFS/CDN
redirects) drop the authorization header, and cross-origin API metadata
redirects are refused. Resolved token values plus URL userinfo and common
credential-assignment shapes are redacted from transport errors and stored
errors; Hub error response bodies are discarded and never surfaced.

`connector status` reports the token reference by name, field, and outcome
(`resolved`, `secret_missing`, or `credentials_unavailable`) and marks the
connector blocked while a secret cannot resolve. The token value is never
returned. Rotating a value under the same secret name takes effect on the next
attempt (an in-flight attempt uses the value resolved for that attempt) without
changing `specHash` or `sourceIdentityHash`; changing the referenced secret
*name* changes both hashes and requires
`sandman connector reset-checkpoint <name> --confirm` while a checkpoint
exists. Secrets remain excluded from backup/restore and must be recreated or
verified after a restore; runs fail closed until then.

### Authentication troubleshooting

- `auth_failed` (`401`/`403`, non-retryable): verify the referenced secret
  resolves to one unambiguous token, that the token is not expired or revoked,
  and that it has read access to the repository. A token-less request to a
  private repository also returns `auth_failed`. The connector does not burn
  retry attempts on authentication failures.
- `secret_missing` / `credentials_unavailable`: verify the secret name in
  `source.token.secretRef`, replace empty/ambiguous/control-character values,
  then check `sandman connector status <name> --json` for the per-secret
  outcome. No Hub request is made while resolution fails.
- Token rollover under the same secret name does not require resetting the
  checkpoint; a new secret name does, because it changes source identity.

## Revision pinning, listing, and materialization

Every sync resolves `source.revision` through the Hub revision API
(`GET /api/{datasets|models}/{repoId}/revision/{revision}`) to a 40-hex commit
SHA before listing. All tree and file reads are pinned to that resolved SHA;
a response identity mismatch or malformed/missing commit SHA fails with
`source_inconsistent`. A literal commit SHA revision resolves to itself. If a
mutable branch/tag advances, the connector incrementally diffs the new commit
against the committed manifest; if it is unchanged, the run is a no-op.

- Tree listing uses the recursive, revision-pinned tree API
  (`GET /api/{datasets|models}/{repoId}/tree/{resolvedSha}?recursive=true&expand=false`)
  with same-origin `Link: rel="next"` cursor pagination. Directory entries are
  skipped; page count, entries, and total bytes are bounded by `limits` and
  `maxObjectBytes`.
- `prefix` selects a repository subdirectory; `include`/`exclude` filter
  relative path components after prefix. Paths must be normalized safe relative
  POSIX paths; absolute paths, NUL, backslashes, `.`/`..` components, duplicate
  paths/normalization collisions, and case-insensitive target collisions are
  rejected. Target files map to `target.pathPrefix/<relative-path>` and must
  not collide with `target.manifestPath` (default
  `.sandman/connector-manifest.json`).
- Each selected file is fetched from the revision-pinned resolve URL
  (`/datasets/<repoId>/resolve/<sha>/<path>` for datasets,
  `/<repoId>/resolve/<sha>/<path>` for models). Streaming GETs enforce
  `maxObjectBytes`, planned size, response `Content-Length`, and, when exposed
  by the Hub, the LFS SHA-256 object id. A mismatch is retryable
  `source_changed`; unverified bytes are never committed. Cross-origin
  redirects (for example Hub LFS/CDN redirects) are allowed only for resolve
  GETs and never forward the bearer token; API redirects crossing origins are
  refused.
- Unchanged files (matching path, repository path, size, and immutable
  git/LFS identity) reuse the committed content digest without downloading.
  Changed/new files are staged through the content-addressed store and
  committed once; files absent from the new revision are deleted from the
  target tree (the produced revision is an exact snapshot of the selected
  pinned revision).
- `HuggingFaceManifest` (`schemaVersion: 1`, provider `huggingface`) records
  repo type/id, prefix, requested revision, resolved commit SHA, sorted items
  (`path`, `repoPath`, optional `oid`/`lfsSha256`, `size`, staged `sha256`),
  and `totalBytes`. It has no timestamps or secrets, so an unchanged revision
  has a stable canonical digest.

## Staging cache, checkpoints, reset, and recovery

Verified downloads are cached as a transient, bounded best-effort cache under
`connectors/<name>/staging/hf-cache` (omitted from backups and cleared by
checkpoint reset): content-addressed `blobs/<sha256>` plus key entries mapping
the resolved revision + repository path to a digest. LFS content is also
addressable by its advertised SHA-256, so a retry after a failed run or a new
revision reusing identical LFS content avoids re-downloading. Every cache hit
is re-hashed through a fresh staged blob before use; corrupt or size-mismatched
entries are discarded and treated as misses, and oldest blobs are pruned to
the configured `limits.maxBytes` cache bound.

### Cache operation and sizing

- **Location and lifecycle:** `connectors/<name>/staging/hf-cache/blobs/<sha256>`
  holds verified bytes and `.../keys/<hash>` maps a resolved revision plus
  repository path to a digest. The cache is transient: it is ignored by
  backup/restore, pruned after each sync attempt, and removed by
  `sandman connector reset-checkpoint <name> --confirm` along with listing
  scratch and the checkpoint. Produced commits are never removed.
- **Reuse:** unchanged files are reused from the committed manifest without a
  download. New or changed files reuse verified cached bytes through the
  revision/path key or, for LFS files, the advertised LFS SHA-256 even at a new
  path or revision.
- **Bounds:** after each sync (success or failure) the oldest blobs by mtime
  are evicted until the blob total is at most `limits.maxBytes`, and key entries
  pointing at evicted digests are removed. There is no separate cache-size
  setting; this bound shares `limits.maxBytes` with the sync byte limit.
- **Verification:** unverified bytes are never cached or committed. A download
  whose size or advertised LFS SHA-256 differs from the pinned tree metadata
  fails retryable `source_changed`; every cache read is re-hashed into a fresh
  staged blob, and corrupt, malformed-key, or size-mismatched entries are
  deleted and treated as cache misses.
- **Manual recovery:** if cache disk usage is suspect while the connector is
  idle, deleting `connectors/<name>/staging/hf-cache` is safe because the next
  run re-downloads and re-verifies content. Prefer
  `sandman connector reset-checkpoint <name> --confirm` when a checkpoint
  reset is also intended, since it records reset history.

The shared control plane stores the durable connector checkpoint; the
provider-specific payload in `sourceCheckpoint` is a flat string map:

| Key | Meaning |
|---|---|
| `provider` | Always `huggingface`; a checkpoint from another provider is refused. |
| `schemaVersion` | Codec version `1`; newer/unsupported versions fail closed. |
| `repoType`, `repoId` | Repository identity the checkpoint belongs to. |
| `revision` | Requested revision from the declaration (branch/tag/SHA). |
| `resolvedRevision` | Immutable commit SHA last committed; a moving branch advances only after a finished commit. |
| `scanComplete` | Always `true` for a committed checkpoint; incomplete scans are refused. |
| `committedManifestDigest` | SHA-256 of the committed canonical manifest. |
| `itemCount`, `totalBytes` | Committed file count and total source bytes. |

- **Compatibility and reset:** changing repo type/id, revision, provider,
  checkpoint schema version, or the `sourceIdentityHash` (for example target
  or token secret reference name) returns `checkpoint_incompatible`, marks the
  connector `needs_reset`, and requires an explicit `sandman connector
  reset-checkpoint <name> --confirm` before running again. A missing, corrupt,
  or digest-mismatched committed manifest is also `checkpoint_incompatible`.
- **Reset behavior:** reset refuses while a run is active, records previous
  checkpoint/manifest/head in reset history, clears only the checkpoint,
  committed-manifest cache, and staging scratch (including the download
  cache), and leaves produced commits and branches untouched. The next run is a
  fresh baseline on the current branch head.
- **Resumable listing:** pagination progress is persisted as rebuildable
  scratch under `connectors/<name>/staging/huggingface-scan-progress.json`
  keyed by source identity, repository, requested revision, and resolved
  commit SHA. A failed listing resumes from the last completed page; scratch
  from a different resolved revision, corrupt scratch, or over-bounds scratch
  is discarded. It never advances the committed checkpoint and is cleared
  after a complete scan.
- **Commit/checkpoint ordering:** after staging/verification the manifest is
  saved under `connectors/<name>/manifests/<digest>.json`, a commit starts
  against the expected branch head, deletions/files/manifest are staged, a
  durable pending hand-off journal is written, and the commit finishes with
  connector provenance. The control plane then persists the checkpoint and
  marks the run `succeeded`. A checkpoint is never advanced ahead of committed
  data; restart recovery adopts a finished pending commit exactly once and
  settles stale active runs `failed`/`interrupted` without moving the
  checkpoint.
- **Target conflict:** if another writer moves the target branch since the
  checkpoint or while opening the commit, the run fails
  `target_head_changed`, publishes nothing further, and leaves the prior
  checkpoint unchanged.

## Failure modes

Runs settle with a structured error code, `retryable` flag, redacted message,
unchanged checkpoint on failure, and an incremented failure counter. Repeated
failures can auto-pause the connector per
`policy.pauseAfterConsecutiveFailures` (0 disables; resume explicitly).

| Code | Retryable | Typical cause and operator action |
|---|---|---|
| `invalid_connector`, `unsupported_source_type`, `secret_value`, `unknown_field`, `invalid_value`, `invalid_type`, `duplicate_field`, `syntax` | no | Declaration failed strict validation (inline token, unsafe endpoint/revision/repoId/prefix, bad schedule/limits, manifest collision). Fix the declaration; diagnostics name the field and line without echoing rejected secret values. |
| `secret_missing`, `credentials_unavailable` | no until fixed | Referenced token secret absent/empty/ambiguous or contains control characters. Create/verify the secret; status reports names/outcomes and blocks the connector before any request. |
| `auth_failed` | no | `401`/`403` from the Hub (invalid/expired/insufficient token or private repository without a token). Verify the token and repository access; auth failures are not retried. |
| `rate_limited` | yes | `429`; retries with bounded exponential backoff within `policy.retry` and the run timeout. `Retry-After` headers do not raise the configured backoff or timeout bounds. |
| `source_timeout`, `source_unreachable` | yes (redirect refusal non-retryable) | Transport failure, `408`, `5xx`, timeout, dropped stream, or refused cross-origin API redirect. Check network/TLS/endpoint/mirror and retry. |
| `source_changed` | yes (bounded retry) | File disappeared or `Content-Length`/size/LFS digest differed from the pinned tree metadata. Retry; persistent mismatch means the Hub served inconsistent content. |
| `source_inconsistent` | yes | Malformed JSON, missing/invalid commit SHA or size, unsupported tree entry type, duplicate paths, non-advancing/cross-origin pagination link, or invalid manifest/listing metadata. Retry; inspect mirror/provider behavior if persistent. |
| `bounds_exceeded` | no | Exceeded `maxPages`, `maxObjects`, `maxBytes`, or `maxObjectBytes`. Narrow prefix/include/exclude or raise limits within hard caps; failed scans publish nothing and discard scratch. |
| `checkpoint_incompatible` | no | Corrupt/newer/wrong-provider checkpoint or manifest, repository/revision mismatch, or source-identity change. Inspect status; use `sandman connector reset-checkpoint <name> --confirm` only for an intentional fresh baseline. |
| `target_head_changed` | no | Another writer moved the target branch. Reconcile externally; no force overwrite. |
| `cancelled` | no | Run cancellation or daemon shutdown. Retry from the unchanged checkpoint (resumable listing scratch/cache may be reused). |
| `persistence_failed`, `commit_failed` | yes / recover via journal | Store/manifest/checkpoint write failure or unexpected adapter failure. Resolve disk/state issues and retry; the pending journal prevents duplicate publication. |
| `interrupted` | yes | Stale active run settled after daemon restart. Checkpoint is unchanged; run again. |
| `connector_busy`, `connector_paused`, `idempotency_conflict` | no | Concurrent run, paused/auto-paused connector, or reused idempotency key with a different request. Wait/resume/use a new key. |

## Verification and limitations

Deterministic tests use an in-process fake Hugging Face Hub HTTP server (no
real Hub, DNS, credentials, or network access):

- Fixture/config/revision-pinning/secret/checkpoint/listing/resume/limits
  contracts, auth token resolution/headers/rotation/redaction, cache
  verification/eviction/reset reuse, rate/error classification and backoff,
  pending-journal/restart recovery, and invalid fixture diagnostics:
  `CGO_ENABLED=0 go test -count=1 -run '^TestHuggingFaceContract' ./internal/connectors`
  (`TestHuggingFaceContractFixturesConfigurationSecretsAndRevisionPinning`,
  `TestHuggingFaceContractFixtureFailureDiagnostics`,
  `TestHuggingFaceContractRevisionPinningListingResumeCheckpointsAndLimits`,
  `TestHuggingFaceContractCacheResumeAndIncrementalRestart`,
  `TestHuggingFaceContractFailurePathsRedactionAndReset`,
  `TestHuggingFaceContractAuthSecretResolutionAndRedaction`,
  `TestHuggingFaceContractAuthTokenHeadersRotationAndServiceRedaction`,
  `TestHuggingFaceContractCacheVerificationReuseAndReset`,
  `TestHuggingFaceContractRateAndErrorBehavior`,
  `TestHuggingFaceContractCheckpointRecoveryAndPendingJournal`).
- Client protocol (revision resolution, tree pagination, resolve streaming,
  retry/error classification, redaction, redirects, configuration safety):
  `CGO_ENABLED=0 go test -count=1 -run '^TestHuggingFaceClient' ./internal/connectors`.

Limitations: the fake server exercises the Hub HTTP subset the connector
uses, not a specific Hugging Face production deployment or CDN release. Raw
Git/ref-listing endpoints, repository gating/access requests, dataset
viewer/parquet conversion APIs, gated/private repo SSO flows, Xet/sharded
storage protocols, and provider-specific rate-limit headers are outside v1;
the connector mirrors exact files exposed by the tree/resolve subset. Cache is
transient best-effort staging state (never backed up; safe to discard while
idle), tokens are only static secret-reference bearer values (no ambient/OAuth
flows), and this connector is qualified at the deterministic/integration
boundary with no recorded clean-environment operator baseline or release
signoff (L5/L6).
