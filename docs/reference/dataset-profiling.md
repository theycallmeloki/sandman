# Dataset profiling

`GET /api/v1/datasets/profile` returns a bounded, deterministic, read-only
profile of one resolved dataset revision. It is a compute-on-read derivation
over the resolved view and bounded tabular samples; it never writes state,
creates jobs, or treats missing/unreadable evidence as complete.

## Query and bounds

| Parameter | Meaning |
| --- | --- |
| `repo`, `ref` | Required revision resolution using the shared dataset-analysis precedence. |
| `maxFiles` | Maximum tabular files profiled (default 50, max 200). |
| `maxRows` | Maximum data rows sampled per tabular file (default 500, max 5000). |
| `maxBytes` | Total byte budget across sampled tabular reads including parent schema comparison (default 1 MiB, max 8 MiB). |

Negative/invalid values return HTTP 400; missing repo/revision returns 404.
Format distribution is computed from view metadata only (no blob reads), so
it remains complete even when tabular sampling hits a budget.

## Response (`schemaVersion: 1`)

- `revision` — resolved revision object.
- `limits` — effective bounds.
- `summary` — `totalFiles`, `totalBytes`, `tabularFiles`, `filesProfiled`,
  `bytesRead`, `schemaChanges`.
- `formats[]` — sorted `{format, files, bytes}` distribution. Formats:
  `csv`, `tsv`, `json`, `jsonl`, `parquet`, `image`, `pdf`, `markdown`,
  `text`, `yaml`, `other`.
- `tables[]` — profiled CSV/TSV files in sorted path order:
  - `path`, `size`, `bytesRead`, `rowsRead`, `truncated`,
    optional `truncation` (`rows`, `bytes`, `parse_error`).
  - `columns[]` — header order with `name`, inferred `type` (`integer`,
    `number`, `boolean`, `date`, `string`, `unknown`), `missingCount`,
    `distinctCount` over the bounded sample, and numeric distribution for
    integer/number columns:
    `numeric.{count,min,max,mean,p50,p95}`.
  - Optional contract semantics: when an active contract binding matches a
    tabular path, the table includes `contract.{name,version,hash}` and each
    column whose declared contract field carries `ai_context` or
    `extended_metadata` includes `semantics.{aiContext,extendedMetadata}`.
    Metadata is untrusted display/agent context (never policy or executable
    instructions), never changes inferred column types, counts, numeric
    summaries, gaps, completeness, or determinism, and is escaped as JSON.
    Absent bindings or metadata omit these fields entirely. Repo/branch
    bindings are read once per profile and each distinct bound contract is
    resolved once regardless of table or column count; the projected metadata
    is identical to per-table projection.
- `schemaChanges[]` — sorted comparison against the parent revision's tabular
  files: `added_file`, `removed_file`, `added_column`, `removed_column`,
  `type_changed` (`path`, `kind`, optional `column`, `from`, `to`).
- `gaps[]` — explicit bounded/evidence gaps (`budget_files`, `budget_bytes`,
  `parent_budget_files`, `parent_budget_bytes`, `file_unreadable`,
  `file_parse_error`, `parent_unavailable`).
- `complete` — true only when no gaps and not truncated; `truncated` is true
  when any budget/row/parse bound was reached.

## Deterministic semantics

- Files are processed in lexicographic path order; formats and schema changes
  are sorted deterministically; arrays are always arrays.
- Missing cells are empty/whitespace and the literal values `null`, `na`,
  `n/a`, and `nan` (case-insensitive). `distinctCount` counts non-missing
  trimmed values in the bounded sample.
- Type inference: all non-missing integer -> `integer`; all integer/number ->
  `number`; all `true`/`false` -> `boolean`; all `YYYY-MM-DD` dates -> `date`;
  otherwise `string`; no non-missing values -> `unknown`.
- Numeric samples are bounded by `maxRows`; quantiles use the deterministic
  lower-rank index `floor(q*(n-1))` (no interpolation). Timings and
  environment values are never included, so repeated requests over unchanged
  state return byte-identical JSON.
- CSV/TSV parsing uses `encoding/csv` with bounded rows and bytes; malformed
  rows produce `file_parse_error` and mark the profile incomplete rather than
  silently dropping data.
- Parent schema comparison reuses the same bounds/budget; it compares tabular
  paths present in the parent view and reports added/removed files/columns
  and column type changes. If the parent is unavailable or budgets are
  exhausted, explicit gaps/truncation are reported.

## Cost and safety

- No full-dataset scan: at most `maxFiles` tabular files and `maxBytes` total
  bytes are read; rows are parsed incrementally up to `maxRows`.
- File hashes/sizes use resolved view metadata; single-part blobs use their
  content-addressed SHA without re-reading the full file just to hash it.
- Content is never executed or rendered as HTML; only bounded strings,
  numbers, and metadata are returned.
- Read-only: no commits, branches, jobs, manifests, events, or profile records
  are persisted. Callers that need durable profile records can store the JSON
  separately under their own retention policy.

Related: [dataset-exploration.md](../guides/dataset-exploration.md),
[dataset-page-api.md](dataset-page-api.md),
[dataset-analysis.md](../guides/dataset-analysis.md), [json-contracts.md](json-contracts.md).
