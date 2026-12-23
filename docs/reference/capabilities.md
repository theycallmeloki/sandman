# Worker and daemon capabilities

Status: Stable — current worker/daemon registration protocol, version
negotiation, and capability advertisement contract.

Sandman negotiates protocol version, build version, and feature capabilities
at worker registration (`POST /api/v1/hosts`). The daemon advertises its own
contract at `GET /api/v1/capabilities`, exposed by `sandman capabilities
[--json]`.

Protocol capability strings are not a support claim by themselves; per-capability
maturity, supported environments, restrictions, recovery, compatibility, evidence,
and trusted-network assumptions are recorded in the
[capability support matrix](capability-support-matrix.md).

## Registration fields

Workers include `version`, `protocol`, and `capabilities` alongside the
existing `name`, `addr`, `labels`, `gpus`, and `streamInputs` fields. Fields
are additive: older workers that omit them register as legacy protocol `0`
with `legacyProtocol: true` and a `compatibilityWarning`, and their existing
`streamInputs` boolean still controls streaming input delivery.

Capabilities currently advertised by workers: `streamInputs`, `inputCache`,
`execStream`, `serviceStream`, `hostCacheReport`, `workerToken`. Daemon
capabilities additionally include `hostDrain`, `workerDrain`,
`backupSchedules`, and `backfillChunking`; unknown strings are preserved for
diagnostics and do not by themselves enable behavior.

## Compatibility rules

| Peer declaration | Result |
| --- | --- |
| Omitted protocol/version/capabilities | Accepted as legacy protocol 0 with warning. |
| Matching protocol and identical version | Accepted, no warning. |
| Matching protocol, same major, different minor or patch version | Accepted with version-skew warning. |
| Matching protocol, unparseable/missing version | Accepted with warning. |
| Protocol newer/older than supported range, negative protocol, or different major version | Refused with HTTP 426 and `incompatible worker protocol` before any registry mutation. |

`/api/v1/hosts` exposes `version`, `protocol`, `capabilities`,
`legacyProtocol`, `compatibilityWarning`, and `compatible` on each host so
mixed-fleet skew is visible to operators. `/api/v1/capabilities` returns
`schemaVersion`, `daemonVersion`, `protocol`, `minWorkerProtocol`,
`maxWorkerProtocol`, `supportedProtocolVersions`, `capabilities`, and
`knownWorkerCapabilities`.
