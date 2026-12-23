# Graceful Sandman daemon and worker shutdown

## Daemon shutdown

The Sandman daemon handles `SIGTERM`/`SIGINT` gracefully:

1. Marks shutdown state `draining`, immediately rejects new mutating HTTP
   requests with `503` (`daemon is shutting down: new work is not accepted`),
   and stops spawning new jobs. Read-only endpoints (health, version,
   metrics, `/api/v1/shutdown/status`) remain available.
2. Applies `-shutdown-policy`:
   - `cancel` (default): cancels all in-flight jobs now (containers killed
     through the runner, remote worker calls cancelled through job
     cancellation), waits for terminal records up to `-shutdown-timeout`
     (default `15s`).
   - `drain`: waits up to `-shutdown-timeout` for in-flight jobs to finish
     naturally, then cancels any remainder.
3. Stops the backup scheduler, drains the API server (`5s`), closes the
   listener, marks state `stopped`, and returns only after the shutdown
   sequence completes.

Job settlement releases placement leases/devices, quota reservations, and
per-pipeline gates. Durable job records and indexes are written through
atomic persistence; stale running jobs from a crash are reconciled at next
startup by `markStaleJobsFailed`. A crash skips the shutdown sequence and
cannot guarantee output/notification ordering — graceful shutdown does.

Status is exposed by `GET /api/v1/shutdown/status` and
`sandman shutdown-status [--json]`:

```json
{
  "schemaVersion": 1,
  "state": "draining",
  "policy": "cancel",
  "timeout": "15s",
  "acceptingWork": false,
  "inFlightJobs": 2,
  "startedAt": "...",
  "finishedAt": ""
}
```

Metrics: `sandman_shutdown_state{state=...}`,
`sandman_shutdown_inflight_jobs`, `sandman_shutdown_accepting_work`;
alert `daemon_shutdown` is warning while draining/stopped.

## Sandman worker shutdown

`SIGTERM`/`SIGINT` on a Sandman worker (`sandman worker`) triggers:

1. Stop accepting new `/exec` and service-start requests: `/exec` returns
   `503` JSON `{"error":"worker draining: not accepting new work",
   "code":"worker_draining","draining":true,"inFlight":N}` before decoding
   or starting containers; service starts are rejected similarly.
2. Wait up to `-shutdown-grace` (default `30s`) for in-flight exec requests
   to finish naturally. Tracked containers are killed if grace elapses.
3. Stop tracked service containers, drain the API server (`5s`), close the
   listener, and deregister the host (`DELETE /api/v1/hosts/{name}`) so the
   control plane drops its placement leases/state; main waits for this
   sequence before exiting.
4. A crashed/killed worker skips deregistration; the daemon's heartbeat TTL
   marks it unavailable, in-flight HTTP attempts fail, and job settlement
   releases placement leases. No orphan running state is left after restart
   (stale running records are failed/reconciled).

Tests (`shutdown_test.go`) cover cancel/drain policy behavior and durable
state, mutating-request rejection and status API during drain, quota and
placement-lease release, worker tracker draining/container kill/deregister
headers, and worker-loss lease cleanup with restart showing no orphan
running state.
