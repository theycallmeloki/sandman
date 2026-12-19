# Worker draining

Draining removes an execution host from new placement without interrupting
already-placed work. It is an administrative override applied before cache
locality, scoring, affinity, or any pipeline/job constraint: a drained host
can never be selected for a new job, even when it has the best cache report,
an explicit `host=<name>` pin, or is the only host bearing a required label.

Drain marks are durable and keyed by worker name under
`<state>/health/worker-drains.json` (within the declared `health` state root,
included in backups and wiped by reset). A drained worker stays drained across
daemon and worker restarts and re-registrations until an explicit undrain.

## Semantics

- **Stop new placement:** the scheduler excludes a drained host before
  scoring and hard-constraint evaluation. Existing constraints (`avoidHosts`,
  required labels/affinity, GPU fit, capacity/health checks) are unchanged for
  eligible hosts; a pin to a drained host is unplaceable with
  `rejected: admin_drained` and never silently re-routed.
- **In-flight jobs finish:** leases already held by a host stay valid. The job
  keeps its reserved GPU devices and resources, finishes normally, and
  releases the lease through the existing settlement path. No drain path
  double-releases or forcibly frees a live lease.
- **Queued/unplaced jobs:** jobs waiting for placement are never placed on a
  drained host. They re-evaluate automatically when a host is undrained (or
  another eligible host registers). Drain does not cancel queued work; only
  in-flight leases on the drained host are subject to the cancel policy.
- **Undrain safely:** undrain clears the durable mark and cancels any pending
  drain deadline timer before restoring placement service. In-flight jobs on
  an undrained host continue and release normally.
- **Restart persistence:** persisted drain marks load before placement and
  status; a worker that re-registers after a restart is immediately excluded.
  A host can be pre-drained before it first registers, and the mark survives
  host deregistration until undrain.

## Timeout and cancel policy

`POST /api/v1/hosts/{name}/drain` accepts an optional JSON body:

| Field | Meaning |
|---|---|
| `timeout` | Non-negative Go duration (`30s`, `5m`, `0s`). Empty/0 means no deadline. |
| `cancelPolicy` | `wait` (default with no timeout) or `cancel`. |
| `cancel` | Shorthand for `cancel` policy with immediate cancellation unless `timeout` is also supplied. |
| `reason` | Bounded printable operator text (max 160 runes); recorded with the drain and not echoed into error messages. |

Resolution:

- No `timeout` and no policy/`cancel`: drain waits indefinitely; in-flight jobs
  finish naturally.
- `timeout` > 0 and no explicit policy: resolves to `cancel` at the deadline
  (in-flight leases on that host are cancelled then; leases stay until the
  cancelled jobs settle and release them).
- `cancelPolicy: cancel` with no timeout: cancels in-flight jobs immediately.
- `cancelPolicy: wait` with a timeout: timeout is advisory; status reports
  `timedOut: true` once the deadline passes, but in-flight jobs are not
  cancelled.
- `cancel: true` combined with `cancelPolicy: wait` is rejected with
  `worker_drain_invalid_cancel_policy`.
- Re-draining an already-drained host with an empty body is idempotent and
  preserves its existing policy, timestamps, and cancellation history. Supplying
  options updates the policy; `timeout: "0s"` clears a previous timeout.

## API

Parent wiring: `d.registerWorkerDrainRoutes(mux)` in `apiHandler` (api.go).

| Method and path | Response |
|---|---|
| `GET /api/v1/hosts/drain` | `WorkerDrainStatus` (schemaVersion 1) |
| `POST /api/v1/hosts/{name}/drain` | `WorkerDrainResult` (`action: "drain"`) |
| `POST /api/v1/hosts/{name}/undrain` | `WorkerDrainResult` (`action: "undrain"`) |

Status exposes:

- fleet counts: `registeredHosts`, `drainedHosts`, `drainingHosts`,
  `inFlightJobs`, `leaseCount`;
- per host: `name`, `registered`, `live`, `drained`, `disabled`, `state`
  (`active` / `draining` / `drained`), `drainedAt`, `reason`, `timeout`,
  `deadline`, `cancelPolicy`, `timedOut`, `cancelledAt`, `cancelledJobs`,
  `labels`, `gpuCount`, `inFlight`, `leaseCount`, `leases[]` (`jobId`,
  `pipeline`, `gpus`, `cpuMillis`, `memoryBytes`, `diskBytes`, `acquiredAt`),
  reserved resource totals, `waitingJobs`, and `schedulable`;
- queue: `queued`, `unplaced`, `waitingOnDrained`, optional
  `oldestAgeSeconds`, bounded `jobs[]` with placement label/GPU request and the
  drained `waitingOn` hosts, and `truncated`.

`/api/v1/hosts` also additively carries the host's `drained`, `drainedAt`,
`drainReason`, `drainTimeout`, `drainDeadline`, `drainCancelPolicy`,
`drainCancelledAt`, and `drainCancelledJobs` fields. Status output never
includes worker addresses, host paths, lease internals, or secret values.

Structured errors use `{"error": "...", "code": "...", "host": "..."}`:

| Condition | HTTP | `code` |
|---|---:|---|
| Malformed body / conflicting options | 400 | `worker_drain_invalid_request` / `worker_drain_invalid_cancel_policy` |
| Invalid host name | 400 | `worker_drain_invalid_host` |
| Invalid timeout | 400 | `worker_drain_invalid_timeout` |
| Invalid reason | 400 | `worker_drain_invalid_reason` |
| Undrain of unknown host with no drain state | 404 | `worker_drain_host_not_found` |
| Drain state persistence failure (rolled back) | 500 | `worker_drain_persistence_failed` |

## CLI

Parent wiring: add `newHostCmd()` to `dataPlaneCommands` in
`internal/cli/cli.go`.

```sh
sandman host status [--json]
sandman host drain <name> [--timeout 5m] [--cancel-policy wait|cancel] [--cancel] [--reason TEXT] [--json]
sandman host undrain <name> [--json]
```

Human output renders the same report value as `--json`: fleet summary, host
table (state, in-flight, leases, waiting jobs, policy/timeout, drain time,
deadline, labels), drain policy details, lease details, and queued/unplaced
work with `waitingOn` hosts. `--json` documents carry `schemaVersion: 1`;
errors use the shared CLI JSON error envelope and exit codes (usage errors
exit 2, API/not-found errors exit 1 with HTTP status). Configured credentials
and common secret assignments are redacted from human and JSON output.

## Client

```go
status, err := c.WorkerDrainStatus()
res, err := c.DrainWorker("worker-a", client.WorkerDrainRequest{Timeout: "5m"})
res, err = c.UndrainWorker("worker-a")
```

Structured API failures unwrap to `*client.WorkerDrainError` carrying
`Status`, `Code`, `Message`, and `Host`.

`--wait [--wait-timeout 5m]` polls the drain status until the host reports
zero in-flight jobs/leases (used by rolling upgrades).

Graceful worker shutdown rejects new exec/service work with a structured
`503` while in-flight work drains up to `-shutdown-grace`, then deregisters
the host to release placement leases/state; see
[shutdown.md](shutdown.md). Rolling worker upgrades combine this with host
draining and release-pin checks in [rolling-upgrades.md](rolling-upgrades.md).
