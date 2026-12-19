# Execution deadlines

Pipelines may declare a whole-job execution deadline through
`transform.jobTimeout` (a positive Go duration, for example `"30m"`).
Deadlines are enforced by the coordinator and the worker:

- The coordinator arms a timer when the job's execution context is built
  (before dispatch), records the absolute `deadlineAt`, and passes it to each
  remote datum attempt (`execRequest.deadlineAt`).
- At expiration the coordinator marks the job timed out, closes the job's
  cancellation channel (cancelling remote HTTP/stream requests and waits),
  and kills every registered local container through the execution runner.
- Workers independently arm the propagated deadline and kill their attempt
  containers on expiration or request-context cancellation, returning a
  distinct `jobDeadlineExpired` flag when the worker observed the deadline.

## Deterministic settlement

A job whose deadline expired settles deterministically as `state: "killed"`
with an all-or-nothing empty output (no downstream wave). Timeout evidence
is recorded on the job and copied into its immutable reproducibility manifest:

- `timedOut: true`
- `timeout`: `{schemaVersion: 1, configured: "<duration>", deadlineAt,
  expiredAt, reason, cancelledBy: "coordinator"|"worker"}`
- `reason`: `job_timeout: execution deadline exceeded after <duration>
  (expired <timestamp>)`

Timeout settlement takes precedence over a late datum success/failure once
the deadline fires. All exit paths release resources through orchestrator
defers: placement leases/devices, quota reservations, the per-pipeline gate,
and the live running handle; the timer is stopped when execution returns.

## Restart behavior

The timeout evidence and manifest are persisted on the terminal job record
(`jobs/<id>/job.json`) before output publication and are loaded unchanged
after restart. A job that was still running when the daemon stopped is
handled by the stale-job recovery path; its timeout fields (if already
recorded) are preserved. Tests in `deadlines_test.go` cover deterministic
killed transition, structured errors, quota/lease/handle release, remote
worker timeout, worker expired-deadline flag, and restart persistence:
`TestJobDeadlineTimeoutSettlesKilledWithStructuredEvidenceAndReleasesResources`,
`TestJobDeadlineReleasedPlacementLeaseAfterRemoteWorkerTimeout`,
`TestWorkerExpiredJobDeadlineRequestReportsStructuredTimeoutFlag`.
