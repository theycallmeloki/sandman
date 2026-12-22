# Job artifacts CLI and secure fetch

Jobs declare captured outputs explicitly (for example through
`POST /api/v1/jobs/{id}/artifacts` with relative `paths` or a `directory`;
see the job artifacts/manifest endpoints). Captured artifacts are stored
content-addressed under the daemon's artifact store, with a durable manifest
recording each relative path, byte size, SHA-256 digest, content type, and
producer. Host paths and secret values never appear in manifests, listings,
or fetch errors.

Two CLI verbs expose the manifest and retrieval:

```sh
sandman artifacts <job-id> [--json] [--limit N] [--offset N | --page N]
sandman fetch <job-id>:/path --output <path> [--overwrite] [--json]
```

## `sandman artifacts <job-id>`

`artifacts` lists the job's captured artifacts. The job reference may be a
job ID or the output commit ID it produced. Each row shows the artifact's
relative path, size, SHA-256 digest, content type, and live availability.

Availability is derived from the blob store at request time:

- `available` — the stored content exists and matches the manifest size.
- `unavailable` — the manifest entry is retained, but the captured content
  is missing (expired or removed), its stored size no longer matches, or the
  digest is invalid. The row carries an `availabilityReason`.

Unavailable artifacts are never silently dropped from the listing; the
manifest remains the source of truth.

Listing is bounded by default to 100 artifacts. `--limit 0` lists every
entry, `--offset N` skips N entries, and `--page N` (zero-based, combined
with a positive `--limit`) selects a page. The JSON object keeps every
manifest field (`schemaVersion`, `jobId`, `pipeline`, `outputCommit`,
`declarations`, `artifacts`, `capturedAt`) and adds `total`, `offset`,
`limit`, `hasMore`, and (when another page exists) `nextOffset`. Each
artifact carries `availability` and, when unavailable,
`availabilityReason`.

The HTTP endpoint `GET /api/v1/jobs/{id}/artifacts` keeps its existing
manifest response when no pagination query is present. Repeating the request
with `limit`/`offset` (or `limit`/`page`) returns the same manifest fields
plus the page metadata and bounded `artifacts` array. Invalid pagination
values (negative numbers, non-numeric values, or `page` with `offset`) are
rejected with a 400-style error.

Invalid job IDs are rejected before a request when they are not safe job
component names; unknown IDs return the daemon's `job ... not found` error.

## `sandman fetch <job-id>:/path --output <path>`

`fetch` streams one captured artifact to a local file:

```sh
sandman fetch job-123:/reports/summary.csv --output summary.csv
sandman fetch 0123456789abcdef:/reports/summary.csv --output summary.csv
```

The reference is `<job-id>:<path>` (a job ID or output commit ID also works).
One leading `/` after the colon is the reference separator; the remainder is
validated as a strict relative path:

- empty paths, `.`/`..` segments, repeated or trailing slashes, backslashes,
  NUL bytes, and a second leading slash (`job-id://...`) are rejected before
  any HTTP request or filesystem write;
- the server independently applies the same relative-path rule and never
  resolves paths outside the job's artifact store.

### Streaming, verification, and atomic publication

The fetch reads the manifest first to obtain the expected relative path,
size, and SHA-256 digest, refuses artifacts marked unavailable, then streams
the artifact body to a temporary file in the target's directory while
hashing it. Memory use is bounded by the streaming copy buffer (the client
caps a single response at 1 GiB).

Before the target path is created:

1. the byte count must equal the manifest size (an oversized response is
   stopped early);
2. the SHA-256 of the exact bytes must equal the manifest digest;
3. any server-supplied digest header must agree with the manifest.

Only after all checks pass is the temporary file published with an atomic
operation. A digest/size mismatch, connection error, or expired artifact
removes the temporary file and never creates or truncates the target. On a
failed `--overwrite` fetch, the previous target file remains intact.

### Overwrite behavior

- By default an existing target file is refused:
  `output file "..." already exists (use --overwrite to replace it)`.
- With `--overwrite` (alias `--force`), the verified temporary file
  atomically replaces the target. Without `--overwrite`, publication uses a
  no-clobber hard-link (with a re-checked rename fallback) so an existing
  file is still refused.

Parent directories of `--output` are created as needed.

### JSON fetch metadata

With `--json`, `fetch` writes the same verified file and emits one indented
JSON document (`schemaVersion: 1`) on stdout instead of the human `wrote`
line: `requestedRef`, `ref`, `path`, `output`, `size`, `digest`,
`contentType`, `verified`, `jobId`, `pipeline`, `outputCommit`, and
`manifestSchemaVersion`. Failures emit the shared JSON error envelope on
stderr with a nonzero exit code and never leave a partial target file. See
[json-contracts.md](../reference/json-contracts.md) for the envelope, exit codes, and
redaction contract.

### Pipeline output shortcuts

A pipeline's latest successful job produces the pipeline's current output
commit. `fetch` resolves these shorthand references without a separate job
lookup:

```sh
sandman fetch my-pipeline:/reports/summary.csv --output summary.csv
sandman fetch pipeline:my-pipeline:/reports/summary.csv --output summary.csv
sandman fetch my-pipeline@latest:/reports/summary.csv --output summary.csv
sandman fetch my-pipeline@<job-id>:/reports/summary.csv --output summary.csv
```

- `<pipeline>:/path`, `pipeline:<pipeline>:/path`, and
  `<pipeline>@latest:/path` choose the newest successful job for that
  pipeline (by started time, then finished time) and fetch from the output
  commit that job produced.
- `<pipeline>@<job-id>:/path` verifies the job belongs to that pipeline and
  fetches from its output commit.
- A job ID or output commit is always tried first for a plain `<ref>:/path`,
  so an explicit job reference is unambiguous. Pipelines with no successful
  job carrying an output commit produce a clear error.

Successful fetches report `wrote <path> (<size>)`; failures exit nonzero and
print the daemon's message without exposing internal host paths.
