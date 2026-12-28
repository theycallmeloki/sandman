# ADR 0005: A typed Python client over the daemon API

- Status: Accepted
- Date: 2026-12-17

Python pipelines and notebooks need structured results, streaming data and
actionable errors. Shelling out to the CLI would tie applications to command
availability and output formatting. Reimplementing policy in Python would
allow two clients to disagree about the same revision.

Expose typed synchronous and asynchronous clients over the daemon HTTP API.
Keep server decisions on the daemon, map errors to Python exceptions and
keep optional tabular integrations out of the base install. Release the SDK
independently so applications can pin it separately from a worker rollout.

Sharing the synchronous transport keeps wire semantics consistent and avoids
a required HTTP dependency. The async interface uses threads for blocking I/O.
Cancelling a local wait cannot establish whether the server applied a write.
Callers need to observe server state before repeating a mutation.

See [project and client boundaries](../architecture/architecture.md#project-and-client-boundaries),
the [SDK guide](../guides/sdk.md) for installation, examples and compatibility,
and the [package metadata](../../sdk/python/pyproject.toml) for dependencies.
