# Federated execution prototype (bounded, opt-in)

Status: Experimental — isolated in-process fake-peer prototype for selected
federated execution scenarios; no live federation, durable state, network
listener, production, or qualification claim.

This document describes the isolated, in-process prototype of selected
scenarios from [the federated execution design](federated-execution-and-remote-trust.md).
It is a bounded implementation prototype, not a production federation
feature and not a change to the design ADR's deferral or qualification
claims.

## Scope

Package `internal/federation` implements deterministic, fake-peer scenarios:

- **Installation/worker identity and enrollment.** Ed25519 installation and
  worker keys (`KeyPair`, `InstallationIDForPublicKey`,
  `WorkerFingerprint`), explicit peer installation pinning, single-use
  short-lived enrollment tokens scoped to one peer installation, worker,
  trust tier, labels, and allowed capabilities, worker proof-of-possession
  signatures, revocation, and structured refusal codes. Test fixtures derive
  deterministic keys from fixed labels (`NewKeyPairFromSeed`);
  `NewKeyPair` uses the OS CSPRNG for non-test usage.
- **Capability negotiation.** Versioned `CapabilityProfile` and
  `Requirement` intersection (`Negotiate`) with protocol range checks, stale
  report rejection, sandbox minimum ranking (`container < vm < isolated-gpu`),
  scratch encryption, no-host-path, streaming input/result thresholds,
  dedicated/MIG GPU isolation, unknown-capability preservation without
  behavior, and explicit missing/incompatible capability diagnostics.
- **Placement and refusal explain.** `EvaluatePlacement` runs
  `federation-placement-v1` hard gates (administrative overrides, grant/offer
  validity, identity/enrollment pinning, trust tier, tenant/workspace/
  environment/project scopes, data class, residency, secret mode, host paths,
  capability profile, resource and transfer bounds, GPU inventory, heartbeat
  freshness, origin quota pre-admission) before deterministic integer scoring
  and tie-breaks (cache, transfer, load, queue delay, history, health,
  affinity, free GPUs, lexicographic identity). Decisions carry chosen
  target/grant/offer references, fingerprints, trust tier, capability
  constraints, per-candidate rejections, quota decisions, and an explicit
  `fallback: "none"`; there is no silent local or weaker-tier fallback.
  Endpoints, key bytes, secret names, and output bodies are excluded from
  explain and audit.
- **Two-sided quota enforcement.** `QuotaLedger` supports origin federated
  pool and independent provider local limits with `refuse`/`queue` admission,
  per-attempt maxima, idempotent reservation keys, bounded TTL/expiry,
  exactly-once release, structured diagnostics, and reservation rollback when
  either side refuses. `Origin.Dispatch` reserves origin quota, sends a
  signed lease intent, and only retains the lease after provider acceptance;
  provider refusal releases the origin reservation.
- **Fenced leases, renewal, and result verification.** `Origin` and
  `Provider` exchange signed lease request/acceptance, renewal, cancellation,
  and status/result envelopes. Leases carry deterministic IDs, monotonic
  per-job/datum fencing tokens, absolute deadlines, bounded TTLs, provider
  resource allocations, and opaque GPU device IDs. Duplicate dispatch with
  the same idempotency key returns the recorded lease without re-execution or
  double reservation; stale/conflicting fences are rejected; a higher fence
  supersedes and kills an older active attempt. Renewal is separate from
  worker heartbeat, stops on revocation/expiry/deadline, and reports drain.
  Results are bounded and digest/size/path verified before acceptance;
  unverified or failed outputs are discarded and never published as success.
- **Failure reconciliation.** `Origin.Reconcile` queries signed provider
  status, settles completed/failed/killed/expired/cancelled/superseded
  outcomes deterministically, releases origin quota, and reports unreachable
  providers as `unreconciled` until lease expiry plus the clock-skew
  allowance, then settles an explicit unknown outcome. It never auto-retries
  or re-executes. `Origin.RetryLease` is an explicit at-least-once opt-in
  that creates a higher fencing token only after the old lease expiry plus
  skew. Terminal lease retention is bounded by the reconciliation window and
  a terminal-count cap; the audit ring is bounded.

## Bounded limits (prototype defaults)

| Limit | Value |
| --- | --- |
| Lease TTL / renewal interval | `60s` / `15s` (`DefaultLeaseTTL`, `DefaultRenewInterval`) |
| Maximum clock skew | `5s` (`MaxClockSkew`) |
| Cancel grace | `30s` (`CancelGrace`) |
| Host/worker heartbeat TTL | `30s` (`HeartbeatTTL`) |
| Capability report max age | `60s` (`CapabilityReportMaxAge`) |
| Reconciliation window / terminal lease cap | `5m` / `256` (`ReconciliationWindow`, `MaxTerminalLeases`) |
| Quota reservations cap / max TTL | `1024` / `24h` (`MaxReservations`, `MaxReservationTTL`) |
| Inline transfer threshold | `1 MiB` (`DefaultInlineTransferBound`) |
| Shipped log cap | `16 MiB` (`MaxShippedLogBytes`) |
| Audit ring | `1024` records (`MaxAuditRecords`) |
| Enrollment token TTL cap | `15m` (`MaxEnrollmentTTL`) |

Offer and worker profiles must both declare a positive `maxLeaseDuration`;
undeclared transfer or lease bounds fail closed rather than being treated as
unbounded. Requested lease TTLs are clamped to the declared offer/profile
maximum, the absolute deadline, and the reservation maximum. Provider result
outputs, file counts, and log tails are bounded by the offer, profile, and
lease request.

## Security boundaries and non-goals

- **No live federation.** There is no network listener, HTTP/gRPC federation
  endpoint, TLS/mTLS transport, discovery, or remote peer execution. Peers are
  deterministic in-process fake objects; `Provider.SetReachable(false)`
  simulates partitions.
- **No durable state.** The prototype keeps enrollments, grants, offers,
  leases, fences, quotas, and audit strictly in memory. It adds no daemon
  state root, migration, backup entry, or reset/retention integration.
  Restart/durability and provider durable lease tracking remain prerequisites
  in [state-ownership.md](../operations/state-ownership.md) and the design ADR.
- **No identity/RBAC rewrite.** Pinned Ed25519 keys and enrollment tokens are
  prototype federation primitives; existing auth, worker token, workspace
  ownership, and any sibling identity/RBAC work are unchanged. The shared
  `SANDMAN_WORKER_TOKEN` is not a federation trust basis and is not used.
- **No secret payload delivery.** Secret delivery defaults to `none`.
  The prototype negotiates only secret-delivery mode policy; it never accepts
  or transmits secret values or mounts. Untrusted targets are always denied
  secret delivery; managed `env` mode requires explicit grant/offer/profile
  allowance and carries no values in this prototype. Secret names are never
  copied to decisions, leases, results, or audit.
- **No host-path, shared storage, replication, or worker-to-worker transfer.**
  Origin-supplied host paths are always rejected (`host_path_denied`) and the
  provider must enforce `federation.noHostPath`. The prototype has no content
  transfer path; inputs/results are digest/size metadata plus bounded result
  bytes in memory.
- **No event-bus or API mutation integration.** No federation events are
  appended to the durable event log and no dispatch/enrollment/grant mutation
  route is exposed. Only the read-only status endpoint is added.
- **No approval/connector or unrelated workflow changes.**
- **No `local` tier federation.** Local workers remain on the existing local
  contracts; legacy protocol 0 and the `local` trust tier are refused by
  federation negotiation.

## Operations

The prototype is default-off and isolated. Daemons expose only:

- `GET /api/v1/federation/status` and `sandman federation status [--json]`:
  reports `enabled`, `mode`, `liveFederation: false`, limits, non-goals, and
  security boundaries. `SANDMAN_FEDERATION_PROTOTYPE=1` (or `true`/`enabled`)
  switches the reported mode to `prototype-in-process` for visibility; it
  starts no listener, peers, or durable state. The endpoint has no mutation or
  dispatch route.

Run the deterministic prototype tests directly:

```sh
CGO_ENABLED=0 go test -count=1 ./internal/federation
CGO_ENABLED=0 go test -count=1 -run '^TestFederationStatus' . ./internal/cli
```

The tests are deterministic, in-process, and cover enrollment/token
fail-closed behavior, capability negotiation, placement/refusal explain and
scoring, two-sided quota enforcement and bounds, lease fencing/renewal/drain/
revocation, result verification/discard, failure reconciliation, explicit
retry fencing, redaction, and untrusted-tier security boundaries.

## Residual risks

- All state is in memory and single-process; crash/restart visibility,
  clock-skewed multi-host clocks, and real network partitions are not
  qualified.
- Capability/profile and provider claims are declarations, not attestation.
- Result log text is bounded and never stored in audit, but the prototype
  does not implement semantic redaction of transform-produced log content;
  no secret values are delivered by the prototype.
- This prototype does not satisfy the federation activation triggers, threat-model
  update, live multi-host/live-cluster qualification, or independent security
  review required before production federation.
