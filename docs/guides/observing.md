# Observing: logs, jobs, metrics, dashboard

Status: Stable — current logs, inspection, metrics, and Sandman Console
contract.

This page covers logs, job/datum inspection, reproducibility manifests,
artifacts, metrics, stats, and the Sandman Console. For replay and compare
workflows, see [reproduce-replay.md](reproduce-replay.md) and
[job-compare.md](job-compare.md). For the dataset revision page, see
[dataset-exploration.md](dataset-exploration.md).

## Logs

`GET /api/v1/logs` lists a job's log lines: every container's stdout/stderr
is captured timestamped and complete. `?pipeline=` or `?job=` (either a job id
or its output commit) select the stream; `?datumPath=` and `?datum=` (a
file path or its content hash) narrow by input file and require a pipeline
or job; `?since=` is a relative window excluding older lines; `?follow=1`
streams new lines live as they are produced (newline-delimited
`{"line":…}` until the client disconnects). An unconstrained query
searches every job's logs. Log retention and bounds are in
[log-retention.md](../operations/log-retention.md).

## Jobs and datums

`GET /api/v1/jobs[/{id}]` lists jobs; `?pipeline=`, `?outputCommit=`,
`?state=` (repeatable), `?history=` (version depth), `?full=1` (each job's
own version's transform and input spec, so history survives updates).
Listing jobs of a pipeline that does not exist is an error. Job inspection
accepts a job id or its output commit. Each job record distinguishes
queue-entry time (`started`) from the real execution start
(`executionStarted`, stamped when the pipeline gate hands the job its
slot) and carries the resolved immutable image digest (`imageDigest`)
beside the declared image reference (`image`). A job that never executed
has no `executionStarted`; a digest the execution backend could not
observe is JSON `null`, an explicit unknown rather than a zero or a
fabricated value. The `run-observability/v1` projection uses exactly
these fields for queue wait and execution duration.

`POST …/{id}/cancel` and `…/stop` kill the in-flight work and mark the job
killed; `DELETE …/{id}` removes the record after finalizing its output
revision; `GET …/{id}/wait` blocks until the job is terminal. Datums live
under `GET /api/v1/jobs/{id}/datums` (list, inspect, restart; see
[Pipelines: datums and parallelism](pipelines.md#datums-and-parallelism)).

Every terminal job also has an immutable reproducibility manifest
(`GET /api/v1/jobs/{id}/manifest` and
`GET /api/v1/commits/{output-commit}/manifest`, client
`GetJobManifest`/`GetCommitManifest`): the redacted record of input
bindings (repo, branch, commit), pipeline version, image reference and
resolved digest, worker/runtime identity, output commit, attempts, and
timestamps. Environment variables and secret bindings appear by name only;
values are never recorded. The manifest is part of the durable job record,
so retries and restarts preserve it. Export it with `sandman job reproduce
<job-id> --export manifest.json`, replay the recorded execution with
`sandman job replay <job-id> [--failed-only]`, and compare two jobs with
`sandman job compare <job-a> <job-b> [--json]`; see
[reproduce-replay.md](reproduce-replay.md),
[job-compare.md](job-compare.md), and [workflows.md](workflows.md).

Jobs can explicitly declare output artifacts with
`POST /api/v1/jobs/{id}/artifacts` (`{"paths":["report.csv","dir"],
"source":"out"}`, or `{"directory":"dir"}`; `source` defaults to `out`
and may be `artifacts` for the job's scratch artifact directory). Relative
paths are validated; traversal and escaping symlinks are rejected. Once
captured, `GET /api/v1/jobs/{id}/artifacts` returns the durable manifest
(relative path, size, SHA-256 digest, content type, producer) and
`GET /api/v1/jobs/{id}/artifacts/{path…}` fetches the content. Artifacts
are stored under `<state>/artifacts/` (included in backups), independent
of job scratch retention, so they remain fetchable after `in`/`out`/scratch
pruning; deleting a job removes its artifacts. Responses never expose
host paths. List declared artifacts with `sandman artifacts <job-id> [--json]`
and fetch one securely with `sandman fetch <job-id>:/path --output <path>
[--overwrite]`; see [artifacts-cli.md](artifacts-cli.md) and
[workflows.md](workflows.md).

Flushing is a client-side wait: poll jobs until every job for a revision,
including downstream stages, is terminal (the `client.Flush` helper does
exactly that, confirming the graph has stopped growing, and terminating
empty when every consumer is stopped or failed). The CLI's `sandman flush
commit <repo@branch>` wraps it.

## Metrics

`/api/v1/metrics` serves Prometheus-format invocation counters and latency
sum/count aggregates for file reads (split by outcome into two series),
file writes, and job listings (one series each). Prometheus recovery and
delivery gauges are documented in [metrics.md](../operations/metrics.md).

## Stats and TUI dashboard

The `STATS` wire verb answers with every running container on the node plus
live resource usage (cpu %, mem bytes/limit, pids) as JSON lines, and the
host's own figures ride in the header: cpu count, real memory from
/proc/meminfo, and host-wide cpu utilization sampled over the daemon's 5s
tick. The client polls every known node and emits **JSONL to stdout**, one
object per node and pipe-friendly:

```sh
sandman stats | jq -r '[.node, .hostCpuPerc, .hostMemPerc] | @tsv'
```

`sandman dashboard` is a thin renderer over the same data: a tview/tcell
TUI (the Go equivalent of htop's ncurses) with a cell-based table layout
that adapts to any terminal size, colors, and `q`/ctrl-c to quit. Each node
row carries its own cpu/mem gauge; the rows below it break the node down
per container. On short terminals the table scrolls with the mouse wheel,
`j`/`k`, `PgUp`/`PgDn`, `Home`/`End`. Any tool can consume the JSONL; the
dashboard is only one consumer. For a browser, the Sandman daemon also serves
the read-only Sandman Console (see [Web UI](#web-ui)).

## Web UI

The read-only Sandman Console is embedded in the Sandman daemon: point a
browser at the daemon's port (`http://<host>:4242`) and you get an
operator console organized around questions, not resource types:

![Sandman Console Fabric DAG view showing repositories and pipelines connected by solid input edges and dashed output edges](../assets/screenshots/console-dag-topology.png)

![Sandman Console Fleet view listing execution hosts with addresses, placement labels, GPUs, and heartbeat freshness](../assets/screenshots/console-fleet-hosts.png)

- **Flow**: is the DAG moving, and how does data flow? A pulse row
  (jobs running/queued, datums in flight, failures in the last 24h,
  pipelines in trouble), a live chain diagram built from the pipeline
  graph, node state chips, and per-job progress bars that animate only
  while a job is running.
- **DAG**: the whole fabric graph from `GET /api/v1/dag`: every pipeline
  and every repo it consumes or produces, laid out left-to-right. Solid
  edges are repo inputs, dashed edges are output repos; clicking a node
  opens its spec summary. `?format=dot` on the endpoint (or
  `sandman dag --format dot`) renders the same graph for Graphviz.
- **Attention**: is anything wrong? Problem pipelines, failed/killed jobs
  with inline reasons, failed datums (when per-datum stats are enabled),
  and hosts whose heartbeat has gone stale. An ALL-CLEAR empty state when
  nothing is.
- **Jobs**: what happened? Filter by pipeline, state, and version, with
  live progress. Failed and killed jobs render the read-only recovery summary
  (failure category/reason, counts, output state, promotion status, preserved
  work, and copyable suggested inspection/replay commands) on their job page.
  Job and datum pages also render the read-only incremental execution
  explanation (cache policy, execution identity, conserved counts and
  by-reason totals, bounded datum reason codes with evidence links,
  observed-vs-inferred-vs-unknown provenance, recorded observed decisions
  rendered separately from supplementary inferred related history,
  `insufficient_history` for missing, pruned, truncated or ambiguous
  predecessor evidence, history-scan usage/avoidance status and truncation,
  transfer cache availability, and explicit unavailable/truncated/gap
  states) from the same API document as `sandman explain job` and
  `sandman datum inspect`. Before any reconstruction, recorded cache
  decisions are used first; complete recorded decision evidence skips the
  bounded history scan and missing legacy fields are reconstructed with
  explicit gaps. Earlier-job explanations are immutable when later jobs
  appear; see the incremental contract in
  [json-contracts.md](../reference/json-contracts.md).
- **Fleet**: what runs where? Execution hosts with heartbeat freshness,
  service pipelines, and the build.
- **Dataset**: a routed revision workflow page at
  `#/datasets/<repo>/<ref>/<tab>` for Browse, Preview, Compare, Lineage,
  Quality, History, Consumers, Promote, and Rollback. Tabs/deep links keep
  file paths, base/compare refs, and pagination in the hash query; the page
  loads bounded dataset page APIs and links into pipelines/jobs. Profiling is
  available through `GET /api/v1/datasets/profile` and the client SDKs; usage
  and bounds are in [dataset-exploration.md](dataset-exploration.md).
  Compare renders the unified eight-answer revision review with the legacy
  changed-files table and falls back to the legacy view on older daemons.
  Promote and Rollback render the full read-only plan (blocking, warnings,
  diff, validation, provenance, downstream, delivery) and allow a confirmed,
  idempotency-keyed apply through the guarded `POST /api/v1/promotions`
  endpoint, with a copyable CLI fallback and same-origin/CSRF + Basic Auth
  enforcement. Sandman daemon authentication gates the Sandman Console and API
  (Basic Auth or the opt-in `rbac`/session/OIDC slice); the Sandman Console
  login UI and complete per-resource RBAC checks for promotion routes remain deferred.

Drill from pipeline → job → datum with per-job logs and live auto-refresh
while jobs run, and follow pipeline/source links into the dataset page. A
persistent header pulse and an attention badge follow you across views. The
Sandman Console is served on the same port as the API (`GET /` serves the
page, `/ui/*` its assets; the API's `/api/v1/...` routes and the uniform JSON
404 for unknown paths are untouched). All ordinary writes still go through the
CLI (`sandman pipeline start`, `run`, `update`, …); the sole browser mutation
is the guarded, confirmed promotion/rollback apply on the dataset page. No
build step: the Sandman Console is plain Vue 3 vendored into its embedded
assets with its MIT license and resolved through a local ESM import map; its
webfonts are vendored locally with their OFL licenses, so the Sandman Console
makes no external runtime requests.
