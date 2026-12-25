# Dataset exploration: operator guide

Status: Stable — current browser exploration and promotion/rollback page
contract; daemon authentication applies, while complete per-resource RBAC
route checks remain partial.

The Sandman Console opens on the dataset investigation journey (`#/investigate`),
the primary browser workflow for exploring one immutable dataset revision across
the fixed nine journey stages with evidence targets and links to dataset, job,
pipeline, and console pages. The dataset page is the focused revision workflow
for browsing, comparing, and, when authorized, promoting or rolling it back.
It is read-only except for the guarded `POST /api/v1/promotions` apply action.
This guide covers how to use the page and its underlying APIs, the bounds that
keep every view cheap, and the safety and accessibility behavior operators can
rely on. The exact wire contracts are in
[dataset-page-api.md](../reference/dataset-page-api.md),
[dataset-analysis-contracts.md](../reference/dataset-analysis-contracts.md), and
[dataset-profiling.md](../reference/dataset-profiling.md).

## Opening the page

The primary landing `#/investigate` lists available repositories/branches when no
revision is selected and otherwise renders the journey for
`#/investigate/<repo>/<ref>` (optional `base`, `destination`, `job`, and
`pipeline` query inputs). Missing revisions show a graceful 404 notice with the
revision form still usable, and gaps/truncation are always visible. Every
dataset page also carries an **Investigation** tab and an `investigate journey`
link back to the primary view.

Serve the Sandman Console from the Sandman daemon (`GET /` serves the Sandman
Console, `/ui/*` its assets) and open a revision deep link:

```text
http://<daemon-host>:<port>/#/datasets/<repo>/<ref>/<tab>
```

- `repo` and `ref` are URL-encoded. `ref` follows the shared deterministic
  resolution order: 16-hex commit id, branch head, scoped `<repo>@<rev>` tag,
  then global `<rev>` tag. A commit-id-shaped ref never falls back to a branch.
- `tab` is one of `investigation`, `browse`, `preview`, `compare`, `lineage`,
  `quality`, `history`, `consumers`, `promote`, `rollback`. Unknown tabs open
  `browse`.
- Query state is preserved in the hash for reloads and sharing:
  `prefix`, `sort`, `offset`, `limit`, `path`, `rev`, `from`, `to`,
  `destination`, `coffset`, and `hoffset`. Clicking a file in Browse opens the
  Preview tab with its path and revision; selecting a changed file in Compare
  opens Preview at that revision.
- The revision toolbar accepts a replacement `repo@ref`; the header shows the
  resolved kind, short commit, branch/tag, lifecycle, file counts, quality,
  consumers, and latest promotion observation.

If the daemon has Basic Auth configured (`-auth-user` plus
`-auth-password`/`$SANDMAN_AUTH_PASSWORD`), the browser prompts for it and
every page read, embedded asset, and promotion call requires the same
credentials. In opt-in `rbac` mode, authentication covers the API and cookie
sessions require CSRF and same-origin checks; the Sandman Console login UI is not
yet implemented, and per-resource permission checks for dataset-page and
promotion routes are not yet wired (see
[feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access)
and [authentication.md](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional)).
With auth disabled, the daemon runs in trusted-LAN mode; browser promotion
applies still require a same-origin request (see
[Promote and rollback](#promote-and-rollback)).

### Concise summary and shareable investigation links

The investigation view renders the daemon-owned concise `summary` card at the
top, before the detailed nine stage panels: three separate answers for
**execution** (succeeded/failed/in progress/unknown/not applicable, from the
producing-job stage), **promotion eligibility** under the destination policy
(eligible/blocked/unknown), and **evidence completeness**
(complete/incomplete with explicit missing-evidence items such as quality
policy not configured, cost estimate unavailable, gaps, and truncation);
plus headline outcome, what happened, why (blocking/advisory reasons and
gaps), data changed (changed files versus the resolved comparison base, files,
bytes), trust/quality (completeness, truncation, gap count, quality
status/outcome), and evidence-backed next steps such as inspecting a failed
quality check, comparing changed files, reviewing a blocked promotion,
reviewing quarantined output, or following a moved live branch. A successful
producer execution with missing optional evidence therefore stays clearly
successful while evidence completeness is honestly incomplete; a failed
quality finding is shown separately from the successful execution outcome.
Next steps appear only when supported by existing stage evidence, and the
detailed stages, gaps, evidence targets, and JSON document remain available
unchanged. The CLI prints the same summary block with the reproducible identity and one
compact line per stage by default (`sandman investigate <repo@rev>`);
`--detail` prints the full detailed stages, navigation/focus identity, and
copyable incident summary, `--incident` prints only the incident summary, and
`--json` carries the summary as an additive `summary` key with `execution`,
`promotion`, and `evidence`.

Each investigation also exposes a reproducible identity pinned to immutable
commits: subject commit, comparison base commit, focus job/pipeline,
destination and its captured destination head, effective bounds, and a
`findingsSnapshot` digest over the pinned dataset/revision/job/inputs/pipeline/
quality/comparison findings. The dashboard's **Copy investigation link**
action copies the current origin plus the server-owned hash route:

```text
http://<daemon-host>:<port>/#/investigate/<repo>/<subjectCommit>?base=<baseCommit>&destination=<repo@branch>&destinationCommit=<destHead>&job=<jobId>&pipeline=<pipeline>&snapshot=<findingsSnapshot>
```

Opening that link restores the pinned subject commit, comparison base,
job/pipeline focus, destination selection, and historical findings; the page
reports whether the current pinned findings still match the shared
`findingsSnapshot`. The promotion destination remains a live observation,
shown separately from the snapshot: if the destination branch head moved after
the shared link was captured, the dashboard and CLI show the live destination
change explicitly without mutating the historical findings snapshot. If the
destination branch was deleted, the shared link still opens the historical
findings snapshot (HTTP 200) and reports explicit promotion unavailability
(`promotion_plan_unavailable`) and the recovery-target limitation
(`recovery_target_unavailable`) instead of failing the investigation; actual
promotion plan/apply mutations remain strict and reject the missing
destination. The same reproducible identity provides a deterministic CLI
command carrying the pinned subject/base, resolved job/pipeline focus,
destination, non-default limits, and the findings snapshot verification:

```sh
sandman investigate data@<subjectCommit> --base <baseCommit> --destination data@staging --destination-commit <destHead> --job <jobId> --pipeline <pipeline> --snapshot <findingsSnapshot> --addr <daemon-host>:<port>
```

The server owns the canonical investigation arguments; the CLI and browser
supplement the known effective control-plane address (`--addr`, including a
dev daemon port) without credentials. Generated CLI and browser links request
equivalent `--snapshot` verification. `--snapshot` verifies the pinned
findings snapshot and reports `snapshot_match: true|false` (a mismatch is
reported, not rejected). `--destination-commit` reports live destination
movement against the captured head. Job focus derives its pipeline from the
actual producing job; a contradictory `--job`/`--pipeline` pair fails with
`400 focus_mismatch` and a standalone unrelated pipeline fails with
`400 pipeline_not_related`; focus rejections include a revision-only
`recoveryLink`. A verified deleted producer remains a historical job focus
with explicit unavailable-focus status rather than a 400. Requested focus is preserved in `requested`
separately from resolved `focus`. Repeated requests over unchanged state remain byte-identical.

### Copyable incident investigation summary

The summary card plus the reproducible pinned investigation link can be copied
as a plain-text incident summary using the accessible **Copy incident
summary** action in the dashboard or `sandman investigate <repo@rev> --incident`
in the CLI (human output also includes it after the reproducible block). The
text is generated by the daemon in the additive `incidentSummary` field of the
existing journey response; it reuses the concise summary, immutable identity,
evidence classification, and pinned link without a new endpoint or external
service. `--json` carries the same `incidentSummary` object. For example:

```text
Sandman incident investigation summary
Dataset: data@master at commit <subjectCommit>
Execution: succeeded — producer job execution succeeded (1 producer job(s): success=1 failed/killed=0)
Cause: no execution failure identified
Limitations: Quality policy not configured; Cost estimate unavailable
Output: data@<subjectCommit>: 4 file(s), 2048 bytes; 2 changed file(s) vs parent revision <baseCommit>
Promotion: eligible for data@staging — eligible under destination policy: destination data@staging: applyable=true blocking=0 warnings=0; live destination data@staging unchanged (kept separate from the pinned findings snapshot)
Parent revision: data at commit <baseCommit>
Evidence: incomplete — Quality policy not configured; Cost estimate unavailable
Investigation link: http://<daemon-host>:<port>/#/investigate/data/<subjectCommit>?base=<baseCommit>&destination=data%40staging&destinationCommit=<destHead>&snapshot=<findingsSnapshot>
Snapshot: available (findings snapshot <findingsSnapshot>)
Note: read-only summary copied from authoritative investigation stages; no actions were inferred.
```

Cause semantics keep demonstrated failure (execution, quality, or promotion
block) separate from evidence limitations: a manual/no-producer or successful
execution reports `no execution failure identified`, missing optional
evidence (such as an inapplicable quality policy or unavailable cost estimate)
is listed under `Limitations:`, and the `Evidence:` line never repeats the
`evidence incomplete` phrase. The revision relationship line is
`Parent revision` only for a verified immediate parent and `Comparison base`
for any other explicit base (newer, older, or other branch); chronology is
never inferred from argument order. With a safe dashboard origin the
investigation link is absolute; without one the relative route is kept and an
`Investigation command:` line carries the reproducible credential-free CLI
command.

Unknown or unavailable evidence, execution, promotion, link, or snapshot state
is always named explicitly (for example `Quality evidence unavailable`,
`Cost estimate unavailable`, `quality_unavailable`, `promotion_plan_unavailable`,
`Investigation link: unavailable`, or `Snapshot: unavailable`), and no
remediation actions are fabricated. The pinned investigation link and
`findingsSnapshot` remain stable when the live destination advances; live
destination movement is called out separately in the `Promotion:` line, and
a verified shared snapshot reports whether it matches or differs. A deleted
producing job with durable producer disposition/provenance evidence keeps the
shared focused link at HTTP 200 with an explicit unavailable-focus indicator
(`focus.available: false`, `historical: true`) and an honest snapshot
mismatch; an unprovable/unrelated focus is rejected with a revision-only
recovery link, and a deleted source revision stays unavailable (404).

## Read-only exploration flows

All page GET routes are compute-on-read and never create commits, branches,
jobs, manifests, events, evaluations, profiles, or promotion records.
Navigation, polling, and `POST /api/v1/promotions/plan` (a read-only plan
preview) do not mutate state.

### Browse and Preview

- **Browse** lists the resolved view through `GET /api/v1/datasets/files`,
  paginated and sorted server-side (`sort=path|size`), with a literal `prefix`
  filter. It never fetches the whole view into the browser.
- **Preview** reads one file through `GET /api/v1/datasets/file` by path and
  resolved revision. It classifies content as `text`, `table` (CSV/TSV),
  `json`/JSONL, `image` metadata, or `binary`/metadata-only. Text/Markdown is
  returned as text, JSON as data, tables as columns/rows, and unsupported
  formats (PDF, Parquet, unknown binary) as metadata with
  `previewAvailable: false` and a reason such as `format_preview_unsupported`,
  `binary`, `encoding_unsupported`, or `unreadable`.
- File content is never inserted as HTML or executed. SVG is not rendered as an
  active image, and images over 2 MiB display metadata only. The raw download
  link uses the existing authenticated
  `GET /api/v1/commits/{commit}/files/{path}?download=true` route.
- Preview bounds per request: `maxBytes` default `262144` (256 KiB), maximum
  `1048576` (1 MiB); `maxRows` default `200`, maximum `1000`. Truncation is
  explicit (`truncated`, `truncation: "bytes"|"rows"`); malformed data shows
  an explicit reason instead of fabricated content. Paths are normalized and
  reject empty segments, `.`/`..`, backslash, and NUL; missing paths return
  `404`.

![Sandman Console Browse tab for a dataset revision showing the resolved commit, lifecycle, files, and the result.txt output file](../assets/screenshots/console-dataset-browse.png)

![Sandman Console Preview tab showing the result.txt output file metadata and its text content](../assets/screenshots/console-dataset-preview.png)

### Profiling

`GET /api/v1/datasets/profile` (also `client.DatasetProfile`) returns a
bounded, deterministic profile of one resolved revision. The Sandman Console view
does not add a separate Profile tab in schema version 1; call the endpoint
directly or through the Go/Python clients.

```sh
curl -fsS "${SANDMAN_ADDR:-http://127.0.0.1:8080}/api/v1/datasets/profile?repo=data&ref=master&maxFiles=50&maxRows=200&maxBytes=1048576"
```

(Configured daemon authentication — Basic Auth, or a Bearer/session token
under opt-in `rbac` — is required as for any other API call.)

The response contains the resolved `revision`, effective `limits`, a
`summary`, sorted `formats[]`, tabular `tables[]` (column names, inferred
types, missing/distinct counts, and numeric summaries for numeric columns),
`schemaChanges[]` against the parent revision, explicit `gaps[]`, `complete`,
and `truncated`. Missing cells are empty/whitespace or case-insensitive
`null`, `na`, `n/a`, `nan`. Format distribution comes from view metadata only.
No cell values are returned, no file content is executed or persisted, and
repeated requests over unchanged state return byte-identical JSON.

Profile bounds per request:

| Parameter | Default | Maximum | Notes |
| --- | --- | --- | --- |
| `maxFiles` | `50` | `200` | Tabular files profiled (and parent schema comparison work). |
| `maxRows` | `500` | `5000` | Data rows sampled per tabular file. |
| `maxBytes` | `1048576` (1 MiB) | `8388608` (8 MiB) | Total bytes read across current and parent samples. |

`0` selects the default, values above the maximum are clamped, and
negative/non-integer values are HTTP `400`. When a bound is reached the
response sets `truncated: true`, `complete: false`, and adds an explicit gap
(`budget_files`, `budget_bytes`, `parent_budget_files`,
`parent_budget_bytes`, `file_unreadable`, `file_parse_error`,
`parent_unavailable`). Missing repo/revision returns `404`.

### Compare, Lineage, Quality, Consumers, History

- **Compare** requests the unified `GET /api/v1/datasets/compare` review
  (optionally with `base` and `destination`) and the legacy
  `/datasets/changed-files` or `/datasets/diff` table in parallel. The unified
  document renders the fixed-order revision-review header and eight answer
  cards (changes, inputs, pipeline, schema, quality, cost, promotion,
  downstream) with statuses, reasons, gaps, and evidence; the changed-files
  table remains below for path-level browsing. When an older daemon does not
  serve `/datasets/compare`, the page warns and falls back to the legacy
  changed-files/diff view. Rename detection is `"none"`: a rename is a delete
  plus an add. See
  [revision-comparison-and-promotion.md](revision-comparison-and-promotion.md).
- **Lineage** reuses `GET /api/v1/datasets/lineage`; incomplete or truncated
  evidence is shown as alerts/gaps, never hidden.
- **Quality** reuses `GET /api/v1/datasets/quality` and existing job quality
  reports. Missing, corrupt, or mismatched evidence is `unavailable`, never
  synthesized as `passed`; full reports are fetched by reference.
- **Consumers** reuses the shared impact derivation through
  `GET /api/v1/datasets/consumers` (direct/downstream roles, stopped/blocked
  state, bounded job lists).
- **History** calls `GET /api/v1/datasets/history`, walking the commit parent
  chain newest-first with cycle detection and a hard cap of `10000` ancestors.
  It merges promotion records from
  `GET /api/v1/promotions?destination=<repo>@<branch>`. `total` is explicit
  `null` if the full chain was not counted within the cap; `truncated`/`gaps`
  are displayed.

### Bounds summary

All page bounds use the same convention: `0` selects the default, values
above the maximum are clamped, and negative/non-integer values are HTTP `400`.
Offsets are non-negative; `offset=-1` is `400`.

| Endpoint | Bounds (default / max) | Notes |
| --- | --- | --- |
| `/api/v1/datasets/overview` | `jobsLimit` 100 / 1000; `evaluationsLimit` 20 / 100 | `base` must be in the same repo; summaries only, no file paths. |
| `/api/v1/datasets/files` | `limit` 200 / 1000; `offset` ≥ 0 | `prefix` is literal relative text; `sort=path|size`. |
| `/api/v1/datasets/file` | `maxBytes` 262144 / 1048576; `maxRows` 200 / 1000 | Path normalized; `previewAvailable:false` reasons; gaps on unreadable blobs. |
| `/api/v1/datasets/profile` | `maxFiles` 50 / 200; `maxRows` 500 / 5000; `maxBytes` 1048576 / 8388608 | Deterministic compute-on-read; no persistence. |
| `/api/v1/datasets/changed-files` | `limit` 200 / 1000; `offset` ≥ 0 | Default base is the commit parent; `base` must stay in-repo. |
| `/api/v1/datasets/compare` | `jobsLimit` 100 / 1000; `maxFiles` 50 / 200; `maxRows` 500 / 5000; `maxBytes` 1048576 / 8388608 | Unified eight-answer review; optional same-repo `base` and `destination`; explicit gaps/truncation, never fabricated passes. |
| `/api/v1/datasets/quality` | `jobsLimit` 50 / 200; `evaluationsLimit` 20 / 100 | Missing evidence is explicit; never treated as pass. |
| `/api/v1/datasets/consumers` | `jobsLimit` 100 / 1000 | Shared impact semantics; jobs bounded with counts. |
| `/api/v1/datasets/history` | `limit` 50 / 200; `offset` ≥ 0; ancestor cap 10000 | Cycle-guarded; `truncated`/gaps; `total` may be `null`. |
| `GET /api/v1/promotions` | `limit` 50 / 200 | Newest-first promotion records for a destination. |
| `POST /api/v1/promotions/plan` / `POST /api/v1/promotions` | `maxDiffFiles` default 1000, accepted `1..10000` | Existing promotion contracts; apply pins reviewed plan fields. |

## Promote and rollback

The Promote and Rollback tabs are the only browser mutations, and both use the
existing guarded promotion endpoints ([promotion.md](promotion.md)).

1. **Preview plan** (`POST /api/v1/promotions/plan`; read-only). Promote sends
   the resolved `repo@commit` source, destination `repo@branch`, optional
   policy/`allowEmpty`/`maxDiffFiles`, and optional audited override
   (`{actor, reason}` — never prefilled). Rollback sends the destination and
   optional `promotionId`/downstream policy. The page renders the full plan:
   blocking entries, warnings, diff summary/files, validation checks,
   provenance eligibility, downstream impact, delivery preview, rollback
   revision, and plan hash. A non-applyable plan is still shown in full.
2. **Confirm apply** (`POST /api/v1/promotions`). Apply is enabled only when
   the plan is applyable, the session can write, and the user has explicitly
   opened and confirmed the review panel showing source, destination, heads,
   and change summary. The client generates one 32-hex idempotency key per
   reviewed confirmation and sends pinned fields: `expectedDestinationHead`,
   `expectedSourceCommit` (promote), `expectedPlanHash`, reviewed policy and
   options, and the key. Retries and lost-response recovery reuse the same key;
   `GET /api/v1/promotions/by-key/{key}` retrieves the stored result. A
   `409` stale-head/conflict response requires re-running Preview plan before
   applying again. A no-op returns `status: "noop"` without moving the branch.
3. **Rollback safety.** Rollback restores the destination branch; it never
   notifies or replays downstream pipelines. The page states this explicitly
   and renders downstream `inconsistent` warnings; `downstreamTriggered` is
   `false` on the record.
4. **Read-only fallback.** If the Sandman Console session cannot write (for example
   auth failure or read-only mode), the plan remains
   visible while apply is disabled and the equivalent copyable
   `sandman promote apply ...` / `sandman promote rollback ...` command is
   shown.
5. **Browser request boundary.** Only `POST /api/v1/promotions/plan` and
   `POST /api/v1/promotions` are issued by the page. Browser applies with a
   foreign `Origin` or cross-site `Sec-Fetch-Site` are refused with
   `403 forbidden`; CLI/SDK callers without browser origin headers are
   unaffected. Daemon authentication gates both plan and apply; under
   `rbac`, cookie sessions also require CSRF/same-origin checks. Complete
   route-level permission checks for promotion are not yet wired
   ([feature-boundaries.md](../architecture/feature-boundaries.md#approvals-and-risk-gates)).

## Accessibility and interaction checks

The dataset page and reusable Eva components provide the following
accessibility behavior, checked by the web tests:

- Tabs use `role="tablist"`/`role="tab"`/`role="tabpanel"`, `aria-selected`,
  `aria-controls`, and `aria-labelledby`. Only the active tab is in the tab
  order (`tabindex=0`, others `-1`); disabled tabs are skipped. Arrow keys
  move selection and focus, and `Home`/`End` jump to the first/last enabled
  tab.
- Every form has an accessible name and every input, select, textarea, and
  button has an accessible name (visible label, `aria-label`, or button text).
  The revision, browse, preview, compare, promote, and rollback forms are
  named.
- Rendered tables expose column headers with `scope="col"`; the Preview table
  has an accessible name derived from the file path. Images carry alt text
  from the previewed path, and links opened in a new tab include
  `rel="noopener"`.
- `EvaAlert` uses `role="alert"` with `aria-live="assertive"` for critical
  errors and `role="status"` with `aria-live="polite"` for other notices, so
  errors, gaps, truncation, and action results are announced. `EvaStatus`
  exposes live status with `role="status"` where appropriate.
- File preview content is rendered as text/JSON/table data (never `v-html`),
  so file content cannot inject active markup or controls. The image preview
  excludes SVG and caps rendered images at 2 MiB.

## Troubleshooting

| Symptom | Likely cause and next step |
| --- | --- |
| `400` on a dataset read | Missing `repo`/`ref`/`path`, invalid bound or offset, invalid prefix/sort, or cross-repo `base`; correct the query. |
| `401 unauthorized` | Daemon authentication is enabled (Basic Auth or opt-in `rbac` session/Bearer) and the browser/API call did not authenticate. |
| `403 forbidden` on apply | Cross-origin browser request, CSRF/origin denial on a cookie session, or read-only Sandman Console mode. Route-level permission checks for promotion are not yet wired; use the CLI fallback or a same-origin authenticated session. |
| `404` | Repository, revision, or file path does not exist at the resolved revision. |
| `409` on promotion apply | Destination head moved, plan is stale, or the idempotency key was reused for a different request. Preview a fresh plan; for an existing key inspect `GET /api/v1/promotions/by-key/{key}`. |
| `422` on promotion apply | Validation/evidence policy refused the promotion; inspect the returned validation/blocking details before retrying. |
| Empty or partial tables | Check displayed `gaps[]`, `truncated`, and `complete` fields; increase bounded `max*` query parameters where documented or profile the parent revision separately. |
| Preview says unavailable | Binary/unsupported/unreadable/oversized content; use the raw download link with the same auth or raise `maxBytes`/`maxRows` up to the caps. |

## Related documentation

- [dataset-page-api.md](../reference/dataset-page-api.md) — page API and view contract.
- [dataset-profiling.md](../reference/dataset-profiling.md) — profile response details and
  deterministic semantics.
- [dataset-analysis.md](dataset-analysis.md) and
  [dataset-analysis-contracts.md](../reference/dataset-analysis-contracts.md) — diff,
  lineage, impact, trace, and JSON field contracts.
- [promotion.md](promotion.md) — promotion/rollback plan/apply contracts,
  idempotency, and error codes.
- [web/eva/README.md](../../web/eva/README.md) — Eva component accessibility and
  usage.
