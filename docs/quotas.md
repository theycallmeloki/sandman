# Resource quotas

Sandman enforces configurable CPU, memory, disk, concurrency, and GPU limits
at fleet, project, and pipeline scopes. Quota configuration and active
reservation accounting are durable under the `quotas/` state root
(`config.json` and `state.json`) and included in backups.

## Configuration

Quota config is managed through:

- `GET /api/v1/quotas` and `GET /api/v1/quotas/status` (identical status).
- `PUT /api/v1/quotas` (strict JSON schema; validation errors are HTTP 400).
- `sandman quotas status [--json]`.
- `sandman quotas set --file config.json [--json]` (`-` reads stdin).

Example config:

```json
{
  "schemaVersion": 1,
  "enabled": true,
  "defaultAdmission": "refuse",
  "fleet": {"concurrency": 20, "cpuMillis": 16000, "memoryBytes": 34359738368},
  "projects": {
    "demo": {"concurrency": 8, "memoryBytes": 17179869184}
  },
  "pipelines": {
    "train-model": {"concurrency": 2, "gpus": 2, "admission": "queue"}
  },
  "overrides": [
    {
      "scope": "pipeline",
      "name": "train-model",
      "priority": 10,
      "limits": {"concurrency": 4, "gpus": 2, "admission": "queue"},
      "reason": "release window"
    }
  ]
}
```

Zero means unlimited for a dimension. `admission` (or `defaultAdmission`) is
`refuse` or `queue`. Project scope applies to a pipeline's optional `project`
field; pipeline scope always applies by pipeline name. An override replaces
the limits for its matching scope (fleet overrides use an empty name). When
multiple overrides match, the highest `priority` wins; ties prefer the more
specific scope (pipeline > project > fleet). Unknown fields, negative
limits, invalid admission modes, unsafe scope names, invalid override scopes,
and unsupported schema versions are rejected.

A job's resource request uses pipeline `resourceRequests` (falling back to
`resourceLimits` for CPU/memory; disk from `resourceRequests`; GPUs are
`resourceRequests.gpu` times parallelism constant, default 1) and always
counts as one concurrency unit.

## Admission and accounting

Admission runs centrally after the queued job record is durable and before
the per-pipeline execution gate; propagated-failure stages are not admitted.

- If every enabled scope has capacity, the job is reserved and runs; the
  reservation releases on every terminal path through the orchestrator's
  deferred cleanup.
- If a limit is exceeded, any offending scope with `admission: "refuse"` (or
  default `refuse`) refuses the job. The job settles as `failure` with a
  `quota_exceeded: ...` reason and a structured `quota` decision on the job
  record containing scope, name, dimension, limit, usage, requested amount,
  and admission mode.
- Otherwise (`queue`), the job waits in queued state until capacity is
  released or config changes; it wakes on release/config update and admits
  when capacity is available. Cancelling a quota-queued job settles it
  `killed` and removes it from waiting accounting.

Active reservations are persisted to `quotas/state.json`. On daemon restart
the manager reloads them and drops any reservation whose job record is
missing or terminal; reservations for queued/running jobs continue to count.
`GET /api/v1/quotas/status` reports config, fleet/project/pipeline active
usage, active jobs, waiting jobs, and JSON diagnostics for any over-limit
active usage. Admission and accounting tests are in `quotas_test.go`
(`TestQuotaConfigValidationAPIAndPersistence`,
`TestQuotaAdmissionRefusalQueueOverridesAndRestartAccounting`,
`TestQuotaConcurrentAdmissionsWithoutLeaks`,
`TestQuotaOrchestratorRefusalSettlesStructuredJobFailure`).
