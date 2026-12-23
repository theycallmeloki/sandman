# Incident Review: Cache Eviction Storm

## Summary

On 12 March a configuration change lowered the cache eviction threshold on the
primary cluster. The cache began evicting hot entries every few seconds, which
pushed read latency above the service objective and triggered a retry storm
from downstream clients.

## Timeline

- 09:12 — Change deployed to the primary cluster.
- 09:18 — Latency alert fired for the catalog endpoint.
- 09:24 — Responders noticed elevated cache eviction metrics.
- 09:31 — Change reverted and the cache warmed from reads.
- 09:47 — Latency returned to the normal baseline.

## Root cause

The retry policy in the catalog client used a fixed delay without jitter.
When cache hits dropped, every client retried in lockstep, amplifying load on
the primary database. The eviction threshold change itself was valid; the
missing jitter and the absence of a canary step turned a small configuration
change into a broad latency incident.

## Actions

Add randomized jitter to the client retry policy, add cache eviction rate to
the change review checklist, and require a canary rollout for cache tuning.
