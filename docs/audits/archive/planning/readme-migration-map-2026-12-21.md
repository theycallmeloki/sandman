# README migration map

> [!NOTE]
> Archived engineering record (frozen history). This superseded planning
> artifact was originally `docs/readme-migration-map.md`; it is not current
> product or contributor documentation and adds no live contract. See the
> [archive index](../README.md).

Status: planning artifact for the docs restructure (bead `sandman-4c0g.4.2`,
mapping phase). It inventories the current `README.md` (1810 lines at
`b9fa180`), maps every heading to its concise README placement or destination
documentation, records content to preserve, move, update, or remove, and
defines the 150-250-line target README outline. It does not change the
README; the rewrite is a separate task (D3).

Inputs reviewed:

- [README.md](../README.md) (current 1810-line source)
- [product-positioning.md](../../../concepts/product-positioning.md) (canonical first-screen,
  wording, target users, and trust boundary)
- [quickstart.md](../../../getting-started/quickstart.md) (canonical local-first first-run commands
  and distributed walkthrough)
- [local-workflows.md](../../../getting-started/local-workflows.md) and
  [project-definition.md](../../../guides/project-definition.md)
- the `docs/` tree, including existing runbooks, security notes, ADRs, and
  feature references
- [cli-discoverability.md](../../../reference/cli-discoverability.md),
  [test-environment.md](../../../contributing/test-environment.md), and
  [public-private-boundary.md](../../../contributing/public-private-boundary.md)
- [release-qualification.md](../../../contributing/release-qualification.md) (documentation policy
  gate) and `scripts/check-lifecycle-docs-policy.sh`

## Target README requirements

The audit target is a 150-250-line README with this fixed reader order:

1. One-sentence description
2. Compact screenshot or demo
3. Installation
4. Run your first pipeline
5. Why Sandman
6. How it works
7. Common use cases
8. Current capabilities and limitations
9. Documentation
10. Contributing
11. Security
12. License

Wording and first-screen constraints come from
[product-positioning.md](../../../concepts/product-positioning.md):

- Lead with the owned-machine outcome, then the mechanism. Use the canonical
  sentence: "Run versioned data pipelines across machines you own. Start
  locally with Docker, add CPU or GPU workers on your network, and trace
  every output back to its inputs and execution."
- Name `sandman dev --once` and the resulting `transform` commit
  (`clean.csv`, `summary.json`). Do not promise a wall-clock time such as
  "ten minutes".
- State what is required (Linux or macOS, Docker, the template image or
  network to pull it) versus optional (S3/object storage, OIDC, service
  ports).
- Keep trust visible but scoped: one team on a private LAN, daemon owns the
  Docker socket, no daemon TLS by default, keep fabric ports private.
- Use precise role terms: `run` is direct ephemeral execution, `dev` is an
  isolated loopback control plane plus worker, managed pipelines subscribe to
  revisions, `worker` participates in a fleet, `apply` deploys a project, and
  `promote` moves a branch pointer.
- Avoid "replaces Kubernetes", "cluster scheduler", "orchestrator",
  "production-grade multi-tenant", "secure by default", and "serverless".
- Do not link to a destination doc that does not exist yet. The planned pages
  below must be created (or the content kept in an existing page) before D3
  publishes links to them.

## Destination pages

### Existing pages reused

| Destination | Role |
| --- | --- |
| [quickstart.md](../../../getting-started/quickstart.md) | Canonical local-first first run and optional distributed walkthrough |
| [local-workflows.md](../../../getting-started/local-workflows.md) | `init`, `validate`, `dev`, contexts, workspace binding, local-to-distributed reference |
| [project-definition.md](../../../guides/project-definition.md) | `sandman.yaml` schema, `validate`, `plan`, `apply`, `status`, transactions |
| [workflows.md](../../../guides/workflows.md) | End-to-end manifests, replay, compare, artifacts, declarative projects, watch, backfill |
| [product-positioning.md](../../../concepts/product-positioning.md) | Target users, positioning, trust wording, reader journeys |
| [worker-placement.md](../../../operations/worker-placement.md) | Placement scoring, constraints, GPU allocation, `explain` |
| [rolling-upgrades.md](../../../operations/rolling-upgrades.md), [upgrade-recovery.md](../../../operations/upgrade-recovery.md), [worker-draining.md](../../../operations/worker-draining.md) | Fleet rollout and upgrade/recovery |
| [state-ownership.md](../../../operations/state-ownership.md) | Authoritative state-root inventory, backup/restore/retention/reset/GC contract |
| [backup.md](../../../operations/backup.md), [runbook-operations.md](../../../operations/runbook-operations.md), [runbook-alerts.md](../../../operations/runbook-alerts.md) | Backup schedule, operator health/recovery procedures, alert actions |
| [metrics.md](../../../operations/metrics.md), [log-retention.md](../../../operations/log-retention.md), [storage-retention.md](../../../operations/storage-retention.md), [disk-pressure.md](../../../operations/disk-pressure.md), [recovery-indexes.md](../../../operations/recovery-indexes.md), [deep-check.md](../../../operations/deep-check.md) | Observability and operational reference details |
| [events.md](../../../reference/events.md), [notifications.md](../../../reference/notifications.md), [cost-estimates.md](../../../reference/cost-estimates.md), [usage-reports.md](../../../reference/usage-reports.md), [usage-attribution.md](../../../reference/usage-attribution.md) | Adjacent capabilities already documented away from the README |
| [context-packs.md](../../../guides/context-packs.md), [watch.md](../../../guides/watch.md), [backfill.md](../../../guides/backfill.md), [promotion.md](../../../guides/promotion.md) | Feature references for context packs, directory ingestion, backfill, promotion |
| [reproduce-replay.md](../../../guides/reproduce-replay.md), [job-compare.md](../../../guides/job-compare.md), [artifacts-cli.md](../../../guides/artifacts-cli.md), [trace.md](../../../guides/trace.md) | Reproducibility and output inspection references |
| [dataset-exploration.md](../../../guides/dataset-exploration.md), [dataset-analysis.md](../../../guides/dataset-analysis.md), [dataset-contracts.md](../../../guides/dataset-contracts.md), [dataset-replication.md](../../../guides/dataset-replication.md) | Dataset page, analysis, contracts, replication |
| [sdk.md](../../../guides/sdk.md), [capabilities.md](../../../reference/capabilities.md), [cli-discoverability.md](../../../reference/cli-discoverability.md) | Client/SDK, capability negotiation, CLI inventory |
| [security/sandman-threat-model.md](../../../concepts/sandman-threat-model.md), [security/public-private-boundary.md](../../../contributing/public-private-boundary.md) | Threat model and trust boundary, public/private release policy |
| [feature-boundaries.md](../../../architecture/feature-boundaries.md), [adr/0015-project-scoped-identity-and-access.md](../../../adr/0015-project-scoped-identity-and-access.md), [adr/0016-multiuser-sessions-oidc.md](../../../adr/0016-multiuser-sessions-oidc.md), [workspace-model.md](../../../concepts/workspace-model.md) | Bounded identity/RBAC, OIDC/session, and workspace boundary contracts |
| [compatibility.md](../../../reference/compatibility.md), [qualification-matrix.md](../../../contributing/qualification-matrix.md), [release-qualification.md](../../../contributing/release-qualification.md) | Compatibility, qualification, and release gates |
| [document-ingestion-reference.md](../../../guides/document-ingestion-reference.md), [reference-document-intelligence.md](../../../guides/reference-document-intelligence.md), [../examples/document-intelligence/README.md](../../../../examples/document-intelligence/README.md) | Worked use cases and the larger reference application |
| [test-environment.md](../../../contributing/test-environment.md) | Test toolchain, isolation, timing, and cleanup conventions |

### New pages required before or with the README rewrite

| Planned destination | Content to host | Why a new page |
| --- | --- | --- |
| `docs/installation.md` | daemon/worker build and install, systemd/launchd units, `install.sh`, `-advertise`/labels/GPUs, macOS platform notes, `sandman update`, `make install-release`, port/firewall/state-dir prerequisites | No existing installation page; the README is currently the only home for service installation and macOS/GPU prerequisites |
| `docs/architecture.md` | design principles, roles and discovery, control-plane jobs model, text wire protocol, one-port/two-protocol routing, plain-file state overview | `docs/architecture-runjob.md` covers only the runJob boundary; no general architecture page exists |
| `docs/pipelines.md` | pipeline anatomy, lifecycle/API, datums and parallelism, environment/retries/resources, standby, queueing, DAG behavior, commit deletion, input types (including cron, size, git, spouts), service pipelines, egress, `podSpec`/`podPatch` customization | Existing feature docs cover individual surfaces, not the full pipeline contract currently in README |
| `docs/data-plane.md` | repos, branches, commits, tags, file-level features (delimited uploads, file history, symlinked output), data-plane API endpoints, commit deletion semantics | README is the only consolidated data-plane contract; `persistence-classification.md` is not a user reference |
| `docs/cli-reference.md` | full CLI verb inventory and builder flags, transfer progress, JSON/error pointer, `flush` client behavior, API curl example | `cli-discoverability.md` is an audit, not a command reference; README currently carries the full CLI list |
| `docs/observing.md` | logs API, jobs/datums API, reproducibility manifests, artifacts, flush, Prometheus endpoint, web UI/dashboard views | `metrics.md` is recovery/delivery gauges; `dataset-exploration.md` covers one page; no general observability/dashboard page exists |
| `docs/operations.md` | human-readable state layout overview, backup/restore/reset/GC/check/health narrative, retention and job-scratch retention, explain/recovery summary, links to existing runbooks and generated state ownership | Existing runbooks and generated state ownership are reference-heavy; a narrative operator hub gives the README operations content a clear home without editing generated docs |
| `docs/security/authentication.md` | HTTP Basic Auth, auth modes, bounded RBAC/OIDC/session summary, worker token, secret handling, environment isolation, mutation/security audit trail | Threat model and M13 boundaries are design/limitation records; no user-facing authentication configuration page exists |
| `CONTRIBUTING.md` | development build/vet/test workflow, conformance contract, local test-fabric recipe, `SANDMAN_TEST_TIMEOUT_FACTOR`/`SANDMAN_TEST_TMP`, docs policy checks, release cutting and release gates, public/private review requirement | No `CONTRIBUTING.md` exists; GitHub-standard contributing home for the README Contributing section |
| `docs/assets/readme-demo.*` | one compact, committed screenshot or short demo asset with meaningful alt text (or a terminal demo block if no asset is added) | Current hero image is an external GitHub user-attachment URL with a non-descriptive alt string; the audit asks for a compact local screenshot/demo |

## Section-by-section mapping

Every Markdown heading in the current README is listed below in document
order. Code-fence comment lines that begin with `#` are not headings and are
covered by their enclosing section.

Legend: **KEEP** = concise version stays in README; **MOVE** = full content
relocates and README keeps at most a one-line pointer; **REWRITE** = condensed
and corrected using positioning/quickstart language; **REMOVE** = drop from
README (and from docs unless another destination is named).

### Top matter and positioning (lines 1-82)

| Lines | Current heading | Action | README target placement | Destination / notes |
| --- | --- | --- | --- | --- |
| 1-26 | `# sandman` | REWRITE | Title + one-sentence description + compact screenshot/demo | Replace intro with canonical positioning sentence and minimal requirements/trust note; remove Metallica quote, external GitHub attachment image with unusable alt text, "thesis" paragraph, and `xargs sandman run` shell-as-scheduler claim. Keep the idea that data is versioned and provenance is traceable, but move mechanism detail to `architecture.md` (planned) and [`product-positioning.md`](../../../concepts/product-positioning.md). Fix "no coordinator. The daemon is the only moving part" to "no Kubernetes, external database, or broker required for the core workflow" with one daemon per LAN as the normal shape. |
| 27-66 | `## If you've used other MLOps tools` | REWRITE | `Why Sandman` (trim to 4-5 comparison rows) | Preserve the useful mapping to `ssh` + `docker run`, git/DVC, Airflow/Kubeflow, cloud pipelines, and notebooks; remove the misleading "instead of a job queue" / "scheduler daemon with retries" wording because Sandman has per-pipeline queueing and datum retries. Move the full mental-model explanation and "three deliberate omissions" to `architecture.md` (planned); keep omission caveats aligned with the Limitations section and [`product-positioning.md`](../../../concepts/product-positioning.md#why-sandman-is-useful). |
| 67-82 | `## Design principles` | MOVE | Not a standalone README section | Move to `architecture.md` (planned) as design principles. Preserve composition/representation/transparency/silence/repair/separation/parsimony, corrected so "fleet is a text file" and "no scheduler" do not contradict managed placement and queueing. |

### Quickstart and fleet walkthrough (lines 83-203)

| Lines | Current heading | Action | README target placement | Destination / notes |
| --- | --- | --- | --- | --- |
| 83-106 | `## Quickstart: ten minutes to a dream` | REWRITE | `Run your first pipeline` | Replace with the exact four-command block from [`quickstart.md`](../../../getting-started/quickstart.md): `sandman init python-etl python-etl-demo`, `cd python-etl-demo`, `sandman validate sandman.yaml`, `sandman dev --once`. Remove "ten minutes" promise and the old `demo` project-name mismatch. State the expected result (`clean.csv`, `summary.json`, `.sandman/dev/` state/logs) and link quickstart + local workflows. |
| 107-127 | `### 1. Install the daemon` | MOVE | `Installation` (one-line build/install command only) | Move full systemd/Linux and launchd/macOS commands to `installation.md` (planned). README Installation keeps `make build` / `make install` plus a macOS pointer. Retarget link to `Updating the binary` to `installation.md`. |
| 128-145 | `### 2. Run a job on a remote node` | MOVE | Remove from first-run path | Move to `installation.md` (planned) as a "verify remote execution" step, or keep in the distributed walkthrough in [`quickstart.md`](../../../getting-started/quickstart.md). Preserve the ssh-like stdin/stdout/signal/exit-code contract; README How it works may mention it in one bullet. |
| 146-163 | `### 3. Version some data` | MOVE | Remove; one capability bullet in README | Move the `repo create`/`put`/`ls`/`get` tutorial to `data-plane.md` (planned). Preserve cp-like `put`, `-` stdin, `-o` directory/glob behavior, one transfer = one commit. |
| 164-181 | `### 4. Point a pipeline at it` | MOVE | Remove; covered by local quickstart + How it works | Move builder flags, `--sh` vs `--cmd`, and environment variables (`$in`, `OUT`, `JOB_ID`, `OUTPUT_COMMIT`, `<input>_COMMIT`) to `pipelines.md` (planned) and `cli-reference.md` (planned). |
| 182-203 | `### 5. Chain a second stage` | MOVE | Remove; one sentence in How it works | Move DAG chaining example to `pipelines.md` (planned) and [`workflows.md`](../../../guides/workflows.md). Keep the "one commit, one job per stage per wave" statement in How it works/limitations as appropriate. |

### Core concepts and control plane (lines 204-341)

| Lines | Current heading | Action | README target placement | Destination / notes |
| --- | --- | --- | --- | --- |
| 204-221 | `## Core concepts` / `### The fleet` | REWRITE | `How it works` (role bullets) | README keeps the daemon/worker/local-dev role distinctions from [`product-positioning.md`](../../../concepts/product-positioning.md#execution-model-make-these-roles-explicit). Move mDNS, registry merge, and cross-L2 `attach` detail to `architecture.md` (planned) and `installation.md` (planned). |
| 222-234 | `### Repos, commits, branches, tags` | REWRITE | `How it works` (one paragraph) | README keeps repository = immutable commits, branch pointer, content-addressed dedup, and tag. Full branch view/accumulation and content-store details move to `data-plane.md` (planned). |
| 235-248 | `### Pipelines, transforms, jobs, datums` | REWRITE | `How it works` (one paragraph) | README keeps pipeline input + transform + output, job per input revision, datum unit of work. Move parallelism, retries, and transform field details to `pipelines.md` (planned). |
| 249-270 | `### The DAG and provenance` | REWRITE | `How it works` (one paragraph) | README keeps "output commit records input commits and spec version; downstream pipelines consume output repos". Move the four DAG laws to `pipelines.md` (planned) and cross-link [`workflows.md`](../../../guides/workflows.md). |
| 271-280 | `## The control plane (Master of Puppets)` | MOVE | Not in README | Move to `architecture.md` (planned) under a plain "Control plane" title. Remove the Metallica quote and puppets framing from the README; preserve the provenance-is-the-graph explanation without repeating DAG laws. |
| 281-295 | `### Discovery` | MOVE | Remove; one line in How it works if needed | Move mDNS `_sandman._tcp`, registry file, 90s expiry, goodbye, gossip/NODES merge, and eventual-consistency detail to `architecture.md` (planned). Cross-link `sandman attach` in installation/architecture. |
| 296-306 | `### Jobs` | MOVE | Remove | Move ephemeral `docker run`, fd relay, exit-code/signal behavior, orphan cleanup, and container naming/labels to `architecture.md` (planned). |
| 307-332 | `### Wire protocol` | MOVE | Remove | Preserve the line-oriented wire-protocol example in `architecture.md` (planned); it is implementer reference and does not belong in the first-screen README. |
| 333-341 | `### One port, two protocols` | MOVE | One clause in How it works only if useful | Move routing-by-first-bytes detail to `architecture.md` (planned). Clarify daemon 4242 (HTTP API/dashboard + text job protocol) versus worker exec endpoint 9595 rather than implying all worker protocols share one port. |

### The fleet: commands, workers, macOS, GPUs, dashboard (lines 342-595)

| Lines | Current heading | Action | README target placement | Destination / notes |
| --- | --- | --- | --- | --- |
| 342-410 | `## The fleet` / `### Commands` | MOVE | Capability bullets + Documentation links | Move the full command list and prose to `cli-reference.md` (planned), cross-linked from [`cli-discoverability.md`](../../../reference/cli-discoverability.md). Preserve `run --worker`, node ADDR versus run target, attach/detach, and exit-code notes. Remove or generalize the version-specific streaming note that references daemon v0.2.53; link [`compatibility.md`](../../../reference/compatibility.md). Split update/daemon/worker commands to installation, data/job/backfill/promotion commands to their feature docs. |
| 411-444 | `### Adding an execution worker` | MOVE | Installation (two-sentence worker summary) | Move `install.sh`, `CONTROL=...`, systemd/launchd edit/restart instructions, manual flags, `-port 0`, `-advertise`, repeatable `-label`/`-gpu`, and worker-token guidance to `installation.md` (planned). Fix the contradictory "only set it when the control plane is on another host" sentence: recommend setting `SANDMAN_WORKER_TOKEN` on both ends whenever `-advertise` makes `/exec` reachable off-host. |
| 445-539 | `### macOS (Apple Silicon)` | MOVE | Installation (one macOS line) | Move full Apple Silicon install, Docker Desktop PATH/File Sharing, launchd per-user/login, firewall/Local Network permission, state path rationale, no-GPU/no-host-CPU, arm64 manifest, advisory memory, case-insensitive APFS, and mDNS 5353 notes to `installation.md` (planned). Preserve all caveats; note Intel vs Apple Silicon wording. |
| 540-571 | `### GPUs` | MOVE | Capability line (bounded claim) | Move the GPU spec example, device-index allocation, `--gpus device=N`, parallelism ceiling, `-gpu` filtering, local/unplaced failure, and fleet allocation view to `installation.md` (planned) and [`worker-placement.md`](../../../operations/worker-placement.md). README states GPU placement is label/request based and links the full contract. |
| 572-595 | `### Stats and dashboard` | MOVE | Capability line + Documentation link | Move `STATS` JSONL contract, host CPU/memory sampling, tview dashboard keys, and JSONL consumer example to `observing.md` (planned). Keep web dashboard pointer to Observing/Web UI destination. |

### Data plane (lines 596-789)

| Lines | Current heading | Action | README target placement | Destination / notes |
| --- | --- | --- | --- | --- |
| 596-671 | `## The data plane: repos, commits, files` / `### The CLI` | MOVE | Capability bullets + Documentation link | Move the full CLI example block and prose to `cli-reference.md` (planned) and data-plane semantics to `data-plane.md` (planned). Preserve `put`/`get`/`ls`/`cat`/`watch`/`validate`/`contract`/`plan`/`apply`/`job`/`artifacts`/`fetch`/`storage`/`retention`/`gc`/`compare`/`status`/`backfill`/`ps`/`dag` examples, auth flag precedence, transfer progress, `--json`, completion, builder flags, and `pipeline run --wait`. Keep links to the feature docs; remove duplication with `cli-discoverability.md` inventory and feature docs. |
| 672-714 | `### Context packs` | MOVE | One capability bullet + link | Full contract already lives in [`context-packs.md`](../../../guides/context-packs.md); remove the duplicated README narrative and keep only a one-line pointer, with the existing `requires` pipeline gate and read-only MCP mention if useful. |
| 715-721 | `### Repositories` | MOVE | Not in README | Move repo create/list/inspect/delete, `?force=1`, output-repo protection, and non-deletable internal `spec` repo to `data-plane.md` (planned) as API reference. |
| 722-730 | `### Branches` | MOVE | Not in README | Move branch list/head/inspect/create/delete, retargeting semantics, and 409 unfinished-commit refusal to `data-plane.md` (planned). |
| 731-749 | `### Commits` | MOVE | Not in README | Move commit start/write/delete/copy/finish/read/delete API behavior, `?download=true`, `empty: true`, and tombstone semantics to `data-plane.md` (planned). |
| 750-754 | `### Tags` | MOVE | Not in README | Move tag PUT/GET/DELETE/list and durable content-binding semantics to `data-plane.md` (planned). |
| 755-774 | `### File-level features` | MOVE | Not in README | Move delimited uploads, file revision history, and symlinked output resolution/`/sandman/in`/`/sandman/view`/`/tmp` behavior to `data-plane.md` (planned). |
| 775-789 | `### Secrets` | MOVE | Security/capability bullet | Move secret store modes (`0700`/`0600`), mount as file/env, backup exclusion, and trusted-LAN caveat to `security/authentication.md` (planned) and [`state-ownership.md`](../../../operations/state-ownership.md). README Security keeps one sentence and links the new page. |

### Pipelines in depth (lines 790-1134)

| Lines | Current heading | Action | README target placement | Destination / notes |
| --- | --- | --- | --- | --- |
| 790-834 | `## Pipelines in depth` / `### Anatomy of a pipeline` | MOVE | `How it works` (one paragraph) | Move the JSON example, env variables, `/sandman/view`, and executable-contract bullet list to `pipelines.md` (planned). Remove the duplicate "mirrored in client and enforced by conformance" statement here; keep one canonical conformance statement in `CONTRIBUTING.md`. Cross-link [`project-definition.md`](../../../guides/project-definition.md) for declarative YAML. |
| 835-871 | `### Lifecycle` | MOVE | Not in README | Move pipeline create/list/inspect/delete, `update`, `reprocess`, `?force=1`, `?keepRepo=1`, history/ancestry, stop/start, manual runs/provenance validation, provisioning failures, and config extraction to `pipelines.md` (planned). |
| 872-906 | `### Datums and parallelism` | MOVE | One clause in How it works | Move per-datum work, merge order, skip/carry-forward, `datumTries`, `acceptReturnCode`, per-datum stats branch, `chunkSpec`, `maxQueueSize`, autoscaling/standby pool sizing, worker status, and datum restart API to `pipelines.md` (planned). |
| 907-924 | `### Environment, retries, and resources` | MOVE | Not in README | Move env/stdin/errCmd/errStdin, user/workdir, return code, datum/job timeouts, resource requests/limits, `podSpec`/`podPatch`, and secret binding behavior to `pipelines.md` (planned). |
| 925-934 | `### Standby: sleep with one eye open` | MOVE | Capability bullet | Move standby state machine, activation, pause semantics, and crashed degradation to `pipelines.md` (planned). |
| 935-945 | `### Job queueing` | MOVE | Limitation line (one job at a time per pipeline) | Move per-pipeline FIFO gate, queueing/cancellation semantics, and convergence under bursts to `pipelines.md` (planned). |
| 946-978 | `### DAG behavior` | MOVE | One sentence in How it works | Move propagation, failure propagation, provenance pairing/diamond DAG guarantees, output branches/deferred processing, and transactions provenance to `pipelines.md` (planned). Cross-link [`workflows.md`](../../../guides/workflows.md) and [`project-definition.md`](../../../guides/project-definition.md). |
| 979-990 | `### Commit deletion` | MOVE | Not in README | Move downstream deletion, surviving-commit parenting, branch head movement, and in-flight job cancellation/superseding to `data-plane.md` (planned) (or a `pipelines.md` subsection, one canonical home). |
| 991-1083 | `### Input types` | MOVE | Capability bullets (cross/union/join/cron/size/watch/git) | Move cross, union, join, group, lazy inputs, cron, size triggers, git inputs/delta/`sandman patch`, and spouts to `pipelines.md` (planned). Preserve every operational rule and edge case (namespace collisions, overwrite tombstones, durable trigger ledger, base-mismatch recovery, spout marker semantics). Cross-link [`watch.md`](../../../guides/watch.md) and connector docs for ingestion sources. |
| 1084-1098 | `### Service pipelines` | MOVE | Capability bullet | Move internal/external port contract, proxying, re-materialization, annotations, and `/api/v1/services` inspection to `pipelines.md` (planned) and `observing.md` (planned). |
| 1099-1109 | `### Egress` | MOVE | Not in README | Move `transform.egress`, `file://` materialization, scheme refusal, and failed-egress job state to `pipelines.md` (planned). |
| 1110-1134 | `### Customization` | MOVE | Not in README | Move `podSpec`/`podPatch` validation, vocabulary, `/sandman/volumes/<name>` mount path, and per-participant provisioning to `pipelines.md` (planned). |

### Observing (lines 1135-1264)

| Lines | Current heading | Action | README target placement | Destination / notes |
| --- | --- | --- | --- | --- |
| 1135-1147 | `## Observing` / `### Logs` | MOVE | Capability bullet | Move `/api/v1/logs` filters (`pipeline`, `job`, `datumPath`, `datum`, `since`, `follow`) and stream behavior to `observing.md` (planned); cross-link [`log-retention.md`](../../../operations/log-retention.md). |
| 1148-1207 | `### Jobs and datums` | MOVE | Capability bullet | Move job listing/inspection fields, cancel/delete/wait, datum endpoints, reproducibility manifest fields/redaction, artifact capture/fetch/storage, and `Flush` helper to `observing.md` (planned). Cross-link [`reproduce-replay.md`](../../../guides/reproduce-replay.md), [`job-compare.md`](../../../guides/job-compare.md), [`artifacts-cli.md`](../../../guides/artifacts-cli.md), [`json-contracts.md`](../../../reference/json-contracts.md). |
| 1208-1213 | `### Metrics` | MOVE | Capability bullet | Move `/api/v1/metrics` Prometheus counters/aggregates to `observing.md` (planned); link [`metrics.md`](../../../operations/metrics.md) for recovery/delivery gauges. |
| 1214-1264 | `### Web UI` | MOVE | Capability bullet | Move Flow/DAG/Attention/Jobs/Fleet/Dataset tab descriptions, hash deep links, read-only browser rule and guarded promotion/rollback exception, CDN/no-build embedding note to `observing.md` (planned); link [`dataset-exploration.md`](../../../guides/dataset-exploration.md). Keep one README sentence that a read-only embedded dashboard exists and link the page. |

### Operations (lines 1265-1436)

| Lines | Current heading | Action | README target placement | Destination / notes |
| --- | --- | --- | --- | --- |
| 1265-1292 | `## Operations` / `### State is plain files` | MOVE | `How it works` (one sentence: plain files, no external database) | Move the state-directory layout block and local/remote address notes to `operations.md` (planned). Do not hand-edit [`state-ownership.md`](../../../operations/state-ownership.md); it remains the generated authority for ownership/backup/retention/GC. Preserve macOS path, `-state`/`$SANDMAN_STATE`, and `-addr` notes. |
| 1293-1387 | `### Backup and restore` | MOVE | Capability line + Security note (secrets excluded) | Move full backup inventory, secret exclusion, store lock consistency, restore steps, reset/GC, check, health snapshot fields/thresholds, runbook index, explain/recovery commands, and job scratch retention to `operations.md` (planned), with authoritative detail linked from [`state-ownership.md`](../../../operations/state-ownership.md), [`backup.md`](../../../operations/backup.md), [`runbook-operations.md`](../../../operations/runbook-operations.md), [`recovery-indexes.md`](../../../operations/recovery-indexes.md), [`deep-check.md`](../../../operations/deep-check.md), [`disk-pressure.md`](../../../operations/disk-pressure.md), [`storage-retention.md`](../../../operations/storage-retention.md). Preserve secret-exclusion and health JSON caveats; avoid duplicating full root inventory. |
| 1388-1406 | `### Updating the binary` | MOVE | Installation (brief install/update pointer) | Move self-update, `--check`, `$SANDMAN_UPDATE_PATH`, `make install-release VERSION=...`, checksum verification, `make install` units, and `GO=` note to `installation.md` (planned). Do not pin an outdated release version in README; link to release/version instructions. |
| 1407-1422 | `### Cutting a release` | MOVE | Not in README (`Contributing` links) | Move tag/push release procedure and asset matrix to `CONTRIBUTING.md` (planned). Update the description: the release workflow runs hygiene/secret-scan, M10/M11 qualification gates, then builds/publishes; README currently omits the gates. Link [`release-qualification.md`](../../../contributing/release-qualification.md) and [`public-private-boundary.md`](../../../contributing/public-private-boundary.md). |
| 1423-1436 | `### Rolling the fleet` | MOVE | Not in README | Move update order (workers first, daemon last), restart commands, running-build behavior, and fleet wrapper note to [`rolling-upgrades.md`](../../../operations/rolling-upgrades.md). Verify the external `sandman-pipelines` checkout/`roll-update.sh` reference is public/reproducible before retaining it; otherwise remove or describe as an optional companion. |

### Security (lines 1437-1728)

| Lines | Current heading | Action | README target placement | Destination / notes |
| --- | --- | --- | --- | --- |
| 1437-1451 | `## Security posture` | REWRITE | `Security` (compact trust block) | Replace with the positioning trust language: single team/private LAN, daemon owns Docker socket, no TLS by default, optional Basic Auth and bounded opt-in RBAC, optional worker token, keep fabric ports private, workspaces are not tenant isolation. Link [`security/sandman-threat-model.md`](../../../concepts/sandman-threat-model.md), `security/authentication.md` (planned), [`feature-boundaries.md`](../../../architecture/feature-boundaries.md), [`workspace-model.md`](../../../concepts/workspace-model.md). |
| 1452-1461 | `### Public/private boundary` | REMOVE duplicate | Security link only | Content already lives in [`security/public-private-boundary.md`](../../../contributing/public-private-boundary.md). Keep at most a one-sentence repo-hygiene pointer in README Security/Contributing; do not duplicate the rule, review requirement, or leak procedure. |
| 1462-1518 | `### HTTP Basic Auth (optional, default off)` | MOVE | One clause in Security | Move flags/env/file configuration, constant-time comparison, all-or-nothing validation, 401/WWW-Authenticate behavior, client/CLI/curl usage, text-protocol caveat, worker registration credentials, and Kubernetes secret note to `security/authentication.md` (planned). Replace literal example passwords and the personal-looking example username with placeholders or env/file-only examples; avoid credential-shaped doc values. Verify Kubernetes hook/ServiceMonitor references match public `deploy/` templates. |
| 1519-1627 | `### Authentication modes and project-scoped roles (optional)` | MOVE | One clause in Security | Move the full auth-mode/RBAC/OIDC/session/audit summary to `security/authentication.md` (planned), linking [`adr/0015-project-scoped-identity-and-access.md`](../../../adr/0015-project-scoped-identity-and-access.md), [`adr/0016-multiuser-sessions-oidc.md`](../../../adr/0016-multiuser-sessions-oidc.md), [`workspace-model.md`](../../../concepts/workspace-model.md), and [`feature-boundaries.md`](../../../architecture/feature-boundaries.md). Preserve the bounded-slice gaps (partial route authorization, no TLS, no live IdP tests, deferred items) verbatim in meaning. Do not leave endpoint-level detail in README. |
| 1628-1700 | `### Worker token (optional, default off)` | MOVE | One clause in Security | Move `SANDMAN_WORKER_TOKEN` behavior, header format, 401 prerequisites, rollout order, cleartext caveat, deploy-secret example, and CLI direct-dial requirement to `security/authentication.md` (planned), cross-linking [`worker-draining.md`](../../../operations/worker-draining.md) and deployment docs if applicable. Keep placeholders generic and verify current Kubernetes manifest names. |
| 1701-1728 | `### Secret handling, environment isolation, and the mutation audit trail` | MOVE | One Security bullet (secrets excluded from backups) | Move `0700`/`0600` secret modes, backup exclusion, process-runner env allowlist, daemon-only env isolation, and value-free mutation audit log to `security/authentication.md` (planned) and [`state-ownership.md`](../../../operations/state-ownership.md). Avoid repeating backup/secret statements in both README and docs; README points to the contract. |

### Closing sections (lines 1729-1810)

| Lines | Current heading | Action | README target placement | Destination / notes |
| --- | --- | --- | --- | --- |
| 1729-1754 | `## Limitations` | REWRITE | `Current capabilities and limitations` | Keep a concise bullet list: mDNS link-local/`attach`; trusted-LAN defaults and partial auth/no TLS; no automatic cluster scheduler/preemption/autoscaling; per-pipeline one-job-at-a-time queueing and explicit backfill; run artifacts scratch versus declared durable artifacts; file-scoped inputs with watch/cron/size bridges; workspaces are not tenancy; optional integrations. Add positioning "not a fit" boundaries (hostile/multi-tenant networks, full cluster scheduler, managed cloud hosts, DL training/serving runtime). Link [`feature-boundaries.md`](../../../architecture/feature-boundaries.md), [`compatibility.md`](../../../reference/compatibility.md), [`product-positioning.md`](../../../concepts/product-positioning.md#workloads-and-deployments-that-do-not-fit). |
| 1755-1777 | `## The contract: client library and conformance suite` | MOVE | `Contributing` link + `Documentation` link | Move conformance contract, `go test ./conformance/`, and curl API example to `CONTRIBUTING.md` (planned) and `cli-reference.md` (planned) / `architecture.md` (planned). Keep one canonical statement that the Go `client` package and conformance suite define the behavior contract; link [`sdk.md`](../../../guides/sdk.md) for Python. Remove duplicate contract text from pipeline anatomy. |
| 1778-1809 | `## Development` | MOVE | `Contributing` (short link) | Move build/vet/test commands, local two-daemon test-fabric recipe, `SANDMAN_TEST_TIMEOUT_FACTOR`, and `SANDMAN_TEST_TMP` details to `CONTRIBUTING.md` (planned), with environment/timing conventions linked to [`test-environment.md`](../../../contributing/test-environment.md). Add docs policy/secret-scan/public-private review expectations. Remove the closing Metallica lyric or move it to an archive; it adds length without reader value. |

## Duplicate and overlapping content

Consolidate each topic to one canonical page; README keeps at most a short
summary and link.

| Topic | Current duplication | Canonical home after migration |
| --- | --- | --- |
| First-run local workflow | README top block, README fleet steps, [`quickstart.md`](../../../getting-started/quickstart.md), [`local-workflows.md`](../../../getting-started/local-workflows.md) | [`quickstart.md`](../../../getting-started/quickstart.md) for the short path; [`local-workflows.md`](../../../getting-started/local-workflows.md) for full lifecycle |
| Pipeline executable contract and DAG laws | README Core concepts, Pipelines in depth (Anatomy bullets), README Limitations | `pipelines.md` (planned) with links to [`workflows.md`](../../../guides/workflows.md) and [`project-definition.md`](../../../guides/project-definition.md) |
| CLI surface | README Commands, README The CLI, [`cli-discoverability.md`](../../../reference/cli-discoverability.md), individual feature docs | `cli-reference.md` (planned); `cli-discoverability.md` stays an audit |
| Context packs and MCP | README Context packs, [`context-packs.md`](../../../guides/context-packs.md) | [`context-packs.md`](../../../guides/context-packs.md) |
| Public/private boundary | README Security subsection, [`security/public-private-boundary.md`](../../../contributing/public-private-boundary.md) | [`security/public-private-boundary.md`](../../../contributing/public-private-boundary.md) |
| Auth modes/RBAC/OIDC/session gaps | README HTTP Basic Auth + Authentication modes + Worker token + Secret handling; [`feature-boundaries.md`](../../../architecture/feature-boundaries.md), ADRs 0015/0016, [`workspace-model.md`](../../../concepts/workspace-model.md), threat model | `security/authentication.md` (planned) for configuration/usage; boundary and gap records stay in their existing design/boundary docs |
| State layout, backup, restore, health, retention, GC, recovery | README Operations, [`state-ownership.md`](../../../operations/state-ownership.md), [`backup.md`](../../../operations/backup.md), [`runbook-operations.md`](../../../operations/runbook-operations.md), [`recovery-indexes.md`](../../../operations/recovery-indexes.md), [`log-retention.md`](../../../operations/log-retention.md), [`storage-retention.md`](../../../operations/storage-retention.md), [`disk-pressure.md`](../../../operations/disk-pressure.md) | `operations.md` (planned) as narrative hub; generated/contract pages remain authoritative |
| Fleet update and recovery | README Updating the binary / Rolling the fleet, [`rolling-upgrades.md`](../../../operations/rolling-upgrades.md), [`upgrade-recovery.md`](../../../operations/upgrade-recovery.md), [`worker-draining.md`](../../../operations/worker-draining.md) | `installation.md` (planned) for install/update; existing upgrade/rollout docs for procedures |
| Limitations and non-claims | README Limitations, [`feature-boundaries.md`](../../../architecture/feature-boundaries.md), [`product-positioning.md`](../../../concepts/product-positioning.md), [`compatibility.md`](../../../reference/compatibility.md), [`qualification-matrix.md`](../../../contributing/qualification-matrix.md) | README concise bullets; detailed boundaries in `feature-boundaries.md`/compatibility docs |
| Development/test conventions | README Development, [`test-environment.md`](../../../contributing/test-environment.md), conformance harness comments | `CONTRIBUTING.md` (planned) with link to `test-environment.md` |
| Conformance/client contract | README The contract, README pipeline Anatomy, ADR 0005/`sdk.md` | `CONTRIBUTING.md` (planned) for the behavior contract; `sdk.md` for Python usage |

## Stale, contradictory, or risky README claims to fix during migration

1. **"There is no coordinator" / "the daemon is the only moving part"**
   (intro): conflicts with the documented daemon plus worker fleet and
   bounded multi-user features. Replace with "no Kubernetes, external
   database, or broker is required for the core workflow; one daemon per LAN
   is the normal shape."
2. **"Placement is a shell decision, so nothing needs a scheduler or a job
   queue" / "The shell is the scheduler"** (intro): conflicts with managed
   pipeline placement labels/scoring, per-pipeline job queueing, and
   scheduler behavior. Distinguish direct `sandman run` placement by the
   shell from managed pipeline execution placed by the daemon.
3. **Comparison table "instead of a job queue ... a scheduler daemon with
   retries"** (lines 27-66): Sandman has per-pipeline queueing and datum
   retries. Reword the Airflow/Kubeflow row so it compares orchestration
   stack footprint, not the claim that queues/retries do not exist.
4. **"Quickstart: ten minutes to a dream" and old `demo` project name**
   (lines 83-106): conflicts with the positioning rule never to promise a
   wall-clock time and with [`quickstart.md`](../../../getting-started/quickstart.md)'s
   `python-etl-demo` command. Use the canonical four commands and link the
   quickstart's phase targets/caveats if timing is mentioned at all.
5. **"No automatic cluster scheduler" vs placement scoring**: the limitation
   is real for preemption/autoscaling/node provisioning, but avoid implying
   placement is only shell based; mention label/resource/GPU placement and
   deterministic worker scoring with a link to
   [`worker-placement.md`](../../../operations/worker-placement.md).
6. **Worker-token sentence in "Adding an execution worker"**: "only set it
   when the control plane is on another host" is ambiguous and contradicts
   the Worker token section. State that the token is shared by daemon and
   workers and should be set whenever the worker `/exec` endpoint is
   reachable off-host (for example with `-advertise`), on both ends.
7. **Version-specific streaming note** (lines ~398-404): references daemon
   v0.2.53 and "older than this build". Remove from first-screen material
   or generalize into [`compatibility.md`](../../../reference/compatibility.md).
8. **Pinned release version examples** (`VERSION=0.2.22`, tag examples):
   avoid stale version numbers in README/install docs; use placeholders or
   "latest published release" and keep version examples in
   `installation.md`/`CONTRIBUTING.md` only if current.
9. **Basic Auth examples contain literal password strings and a personal
   username** (lines 1466-1518, plus Kubernetes secret examples): replace
   with placeholders or env/file forms and confirm the Kubernetes examples
   stay generic per
   [`security/public-private-boundary.md`](../../../contributing/public-private-boundary.md).
   Do not copy credential-shaped values into docs.
10. **Cutting a release description is incomplete**: the release workflow
    also runs hygiene, secret scan, and M10/M11 qualification gates before
    publish. Document the real gates in `CONTRIBUTING.md` and link
    [`release-qualification.md`](../../../contributing/release-qualification.md).
11. **Hero image**: external GitHub user-attachment URL with alt text
    "ChatGPT Image ..." is not reproducible from the repo, has no useful alt
    text, and sits above the tagline. Replace with a compact local asset in
    `docs/assets/` with meaningful alt text, or use a short terminal demo
    block instead.
12. **Tone and length**: Metallica quotes, "Master of Puppets" framing,
    closing lyric, and the `xargs` thesis add length and obscure the role
    distinctions required by positioning. Move any architecture narrative to
    `docs/architecture.md` and keep README reader-focused.
13. **Preferred project support and scope**: README omits several documented
    capabilities (source connectors, events/subscriptions, notifications,
    cost/usage, dataset analysis/contracts/replication, deep check,
    worker draining/caching). Add compact capability bullets with links, and
    point to [`qualification-matrix.md`](../../../contributing/qualification-matrix.md) rather
    than implying every bounded slice is fully qualified.
14. **MCP documentation**: MCP is a daemon-served read-only surface, not a
    CLI verb. [`cli-discoverability.md`](../../../reference/cli-discoverability.md) and the
    README should point MCP mentions to
    [`context-packs.md`](../../../guides/context-packs.md) rather than a separate MCP page.

## Exact target README outline (150-250 lines)

Line counts are targets to keep the rewrite inside the audit window.

1. **Title and one-sentence description** (about 10-15 lines)
   - `# Sandman` (or `# sandman`; pick one and keep consistent with docs)
   - Canonical one-sentence description from
     [`product-positioning.md`](../../../concepts/product-positioning.md#one-sentence-description).
   - One-line local/trust framing and next links (quickstart, local
     workflows, workflows).
2. **Compact screenshot or demo** (about 20-35 lines)
   - Repository-local screenshot/demo asset with meaningful alt text, or a
     short shell block if no asset is added.
   - Canonical four-command local quickstart block:
     `sandman init python-etl python-etl-demo`, `cd python-etl-demo`,
     `sandman validate sandman.yaml`, `sandman dev --once`.
   - One or two sentences on the observable result (`transform` output
     commit with `clean.csv` and `summary.json`; state/logs under
     `.sandman/dev/`), plus required versus optional prerequisites.
3. **Installation** (about 20-25 lines)
   - OS/binary/Docker prerequisites and template image/network note.
   - `make build` and `make install` (Linux systemd/macOS launchd one-liners
     or pointer), optional worker install summary, state/port note.
   - Links to `installation.md` (planned), [`quickstart.md`](../../../getting-started/quickstart.md),
     [`local-workflows.md`](../../../getting-started/local-workflows.md).
4. **Run your first pipeline** (about 25-35 lines)
   - Repeat or cross-reference the canonical command path (without duplicating
     a full walkthrough), expected `validate` and `dev --once` result, and
     `sandman dev`/`--clean` behavior.
   - One-line rerun/edit/watch and inspect-output pointer.
   - Links to [`quickstart.md`](../../../getting-started/quickstart.md),
     [`local-workflows.md`](../../../getting-started/local-workflows.md),
     [`project-definition.md`](../../../guides/project-definition.md).
5. **Why Sandman** (about 20-30 lines)
   - Owned-machine outcome/differentiators, compact comparison (shell/ssh,
     git/DVC, Airflow/Kubeflow/Kubernetes, cloud pipelines, notebooks) from
     positioning.
   - Clear core-versus-optional boundary: no Kubernetes, external database,
     or broker required; S3/object storage, OIDC, and published service ports
     are optional.
   - Link to [`product-positioning.md`](../../../concepts/product-positioning.md) and
     [`workflows.md`](../../../guides/workflows.md).
6. **How it works** (about 25-35 lines)
   - Four ideas in order: immutable repos/commits; pipeline as container
     transform triggered by a revision; daemon coordinates and workers
     execute; everything is files and provenance.
   - Explicit short role list/table distinguishing local `dev`, managed
     pipelines, direct `run`/`run --worker`, `worker`, `apply`, `promote`,
     and `put`.
   - One line each on one-port API/dashboard + protocol, plain-file state,
     and mDNS/`attach`; links to `architecture.md`, `pipelines.md`, and
     `data-plane.md` (all planned).
7. **Common use cases** (about 15-20 lines)
   - 5-7 concrete bullets from positioning: containerized ETL/batch
     transforms; document ingestion/OCR with CPU/GPU stages; embeddings,
     evaluation, image processing, snapshot analysis; chained pipelines with
     provenance; scheduled/size-triggered/watch/backfill ingestion; dataset
     exploration, promotion, rollback; long-lived service pipelines; ad-hoc
     debugging in the pipeline image.
   - 2-3 "not a fit" bullets: hostile/multi-tenant networks; full cluster
     scheduler/preemption/autoscaling; managed cloud hosts; DL training or
     serving frameworks themselves.
   - Links to [`document-ingestion-reference.md`](../../../guides/document-ingestion-reference.md),
     [`reference-document-intelligence.md`](../../../guides/reference-document-intelligence.md),
     [`workflows.md`](../../../guides/workflows.md).
8. **Current capabilities and limitations** (about 30-40 lines)
   - Compact capability groups, each with a link: versioned data plane and
     content dedup; pipelines/DAG/input types/service/egress; declarative
     projects/contexts; workers/placement/GPU/macOS; observability/logs/
     metrics/dashboard/dataset page; reproducibility/replay/compare/
     artifacts/backfill/promotion; operations/backup/health/retention/GC;
     optional connectors/events/notifications/usage/cost; bounded auth/RBAC/
     worker token; Go/Python clients.
   - Limitations bullets from the corrected Limitations section, with links
     to [`feature-boundaries.md`](../../../architecture/feature-boundaries.md),
     [`compatibility.md`](../../../reference/compatibility.md),
     [`qualification-matrix.md`](../../../contributing/qualification-matrix.md), and
     [`product-positioning.md`](../../../concepts/product-positioning.md#workloads-and-deployments-that-do-not-fit).
9. **Documentation** (about 15-20 lines)
   - Reader-intent navigation order:
     1. Start locally: [`quickstart.md`](../../../getting-started/quickstart.md),
        [`local-workflows.md`](../../../getting-started/local-workflows.md).
     2. Run and inspect pipelines: [`workflows.md`](../../../guides/workflows.md),
        [`project-definition.md`](../../../guides/project-definition.md),
        `pipelines.md`, `observing.md`, `reproduce-replay.md`,
        [`job-compare.md`](../../../guides/job-compare.md), [`artifacts-cli.md`](../../../guides/artifacts-cli.md).
     3. Add machines: `installation.md`,
        [`worker-placement.md`](../../../operations/worker-placement.md),
        [`rolling-upgrades.md`](../../../operations/rolling-upgrades.md).
     4. Operate and promote: [`operations.md`], [`state-ownership.md`](../../../operations/state-ownership.md),
        [`backup.md`](../../../operations/backup.md), [`runbook-operations.md`](../../../operations/runbook-operations.md),
        [`promotion.md`](../../../guides/promotion.md), [`backfill.md`](../../../guides/backfill.md),
        [`watch.md`](../../../guides/watch.md).
     5. Data and reference: `data-plane.md`, `cli-reference.md`,
        `architecture.md`, [`context-packs.md`](../../../guides/context-packs.md),
        [`sdk.md`](../../../guides/sdk.md), connector docs, `docs/adr/`.
     6. Security: [`security/sandman-threat-model.md`](../../../concepts/sandman-threat-model.md),
        `security/authentication.md`,
        [`security/public-private-boundary.md`](../../../contributing/public-private-boundary.md),
        [`feature-boundaries.md`](../../../architecture/feature-boundaries.md).
   - Link to the docs tree (`docs/`) and examples; only link planned pages
     after they exist.
10. **Contributing** (about 8-12 lines)
    - Link `CONTRIBUTING.md` (planned) for build/vet/test, conformance
      contract, local test fabric, test env knobs, and release cutting.
    - Note docs policy (`make check-lifecycle-docs-policy`), secret scan,
      release hygiene, and public/private review requirement from
      [`security/public-private-boundary.md`](../../../contributing/public-private-boundary.md);
      link [`test-environment.md`](../../../contributing/test-environment.md).
11. **Security** (about 10-15 lines)
    - Canonical trust block from positioning: single team/private LAN,
      daemon owns Docker socket, no daemon TLS by default, optional Basic
      Auth and bounded RBAC, optional worker token, keep 4242/9595 private,
      secrets omitted from backups, workspaces are not tenant isolation.
    - Links to [`security/sandman-threat-model.md`](../../../concepts/sandman-threat-model.md),
      `security/authentication.md`,
      [`security/public-private-boundary.md`](../../../contributing/public-private-boundary.md),
      [`feature-boundaries.md`](../../../architecture/feature-boundaries.md).
12. **License** (about 3-5 lines)
    - MIT license, link [`../LICENSE`](../../../../LICENSE), and a brief
      no-warranty pointer. The current README has no License section; add it.

Target total: about 190-235 lines including blank lines and code fences.
If the draft exceeds 250 lines, reduce the capability bullets and the Why
Sandman table first; do not move operational safety/trust content out of
its designated docs pages.

## Relative links, anchors, and docs policy

### Cross-document links into README anchors

Other tracked docs currently link to README headings that will move or be
removed. D3 (or the docs migration change) must update these links to the
new canonical destinations. Existing references found at `b9fa180`:

- [`feature-boundaries.md`](../../../architecture/feature-boundaries.md) (lines 35, 85, 165, 176):
  `../README.md#authentication-modes-and-project-scoped-roles-optional`.
- [`adr/0015-project-scoped-identity-and-access.md`](../../../adr/0015-project-scoped-identity-and-access.md)
  (line 148): `../README.md#security-posture`.
- [`adr/0016-multiuser-sessions-oidc.md`](../../../adr/0016-multiuser-sessions-oidc.md)
  (lines 23, 126, 128, 145, 176):
  `../README.md#authentication-modes-and-project-scoped-roles-optional`.
- [`security/sandman-threat-model.md`](../../../concepts/sandman-threat-model.md)
  (line 22): `../../README.md#authentication-modes-and-project-scoped-roles-optional`.
- [`workspace-model.md`](../../../concepts/workspace-model.md) (lines 43, 44, 267, 316):
  `../README.md#authentication-modes-and-project-scoped-roles-optional`.

Recommended migration: point these links at
`docs/security/authentication.md` anchors (planned) and/or
[`security/sandman-threat-model.md`](../../../concepts/sandman-threat-model.md),
[`feature-boundaries.md`](../../../architecture/feature-boundaries.md), and
[`workspace-model.md`](../../../concepts/workspace-model.md). If a compatibility anchor is
kept in README during a transition, it must not recreate a long duplicate
section; update the source links in the same change that removes the README
sections.

### README internal anchors and relative links

The current README contains 44 relative `docs/*.md` links, all resolving at
the mapping commit, plus internal `#...` links to sections that are moving
(`#macos-apple-silicon`, `#updating-the-binary`, `#the-control-plane-master-of-puppets`,
`#adding-an-execution-worker`, `#pipelines-in-depth`, `#web-ui`,
`#backup-and-restore`, `#customization`, `#secrets`,
`#datums-and-parallelism`, `#commit-deletion`, `#security-posture`,
`#authentication-modes-and-project-scoped-roles-optional`,
`#pipeline-preflight-requires`, and others). The rewrite must revalidate
every retained link: internal links point only at sections that still exist
in the shortened README; moved-section links point at the new docs anchors.
Do not keep dead `#anchor` targets.

### Relative-link and docs-policy checks

- All links in this mapping document are relative and target existing
  repository files. Planned destinations are written as inline code, not
  links, until they are created.
- The repository's deterministic documentation policy gate is
  `scripts/check-lifecycle-docs-policy.sh` / `make check-lifecycle-docs-policy`.
  It checks the fixed lifecycle/state document set
  ([`lifecycle-models.md`](../../../architecture/lifecycle-models.md),
  [`state-ownership.md`](../../../operations/state-ownership.md),
  [`recovery-indexes.md`](../../../operations/recovery-indexes.md),
  [`correctness-invariants.md`](../../../architecture/correctness-invariants.md)) for existence,
  required anchors, resolving relative links, and bounded Go sync guards. It
  does not scan `README.md` or every docs page, so D3 must also run a
  repository-relative Markdown link check over README and every new page.
- Run `scripts/check-lifecycle-docs-policy.sh --static-only` for the static
  policy check when a full Go/toolchain check is not needed; CI runs the full
  gate in `.github/workflows/go.yml`.
- Release hygiene and secret scan remain required for tracked docs:
  `scripts/release-hygiene.sh` and `scripts/secret-scan.sh --tree`. New docs
  must not add credentials, private endpoints, personal data, or
  credential-shaped examples; follow
  [`security/public-private-boundary.md`](../../../contributing/public-private-boundary.md).
- `docs/product-positioning.md` notes in ADR 0003 context that README
  should contain no em dashes and that docs commands/flags must match the
  implemented CLI. Keep examples illustrative where runtime IDs vary and
  mark them as illustrative rather than hardcoding IDs.

## Migration checklist for D3

- [ ] Create the planned destination pages (or confirm equivalent existing
      pages) before linking them from README: `installation.md`,
      `architecture.md`, `pipelines.md`, `data-plane.md`, `cli-reference.md`,
      `observing.md`, `operations.md`, `security/authentication.md`,
      `CONTRIBUTING.md`, and the compact README demo asset if used.
- [ ] Transfer every MOVE row above, preserving all operational caveats
      called out in the notes (macOS platform behavior, GPU allocation,
      input-type edge cases, auth/security gaps, backup/secret exclusions,
      recovery/retention details, release gates, test env knobs).
- [ ] Rewrite README using the exact target outline, canonical positioning
      sentence, canonical quickstart commands, and bounded trust language.
- [ ] Fix all stale/contradictory items listed above, including the
      no-coordinator/no-scheduler claims, ten-minute promise, worker-token
      wording, version-pinned examples, external hero image, and literal
      credential examples.
- [ ] Update cross-doc links to removed README anchors and all internal
      README anchor links.
- [ ] Run the relative-link check over README and new docs, run
      `scripts/check-lifecycle-docs-policy.sh --static-only` (or the full
      gate in CI), run `scripts/release-hygiene.sh` and
      `scripts/secret-scan.sh --tree`, and verify README line count is within
      150-250 lines.
