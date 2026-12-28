# ADR 0003: Separate scaffolding, local execution and deployment

- Status: Accepted
- Date: 2026-12-17

A project must be usable before a developer has access to a shared daemon.
Using the active remote profile for the first run risks writing sample data
to a shared environment. A separate local project format would make the
deployment step hard to reproduce.

Use one declarative project definition across three operations.

- `init` writes a starter project offline and protects existing files.
- `dev` runs the project against an isolated local control plane and worker.
  The local state can be discarded independently of a deployed project.
- `plan` and `apply` use the selected deployment target. Developers can
  inspect the proposed changes before applying them.

This separation costs an extra deployment step. It keeps first-run credentials
and data separate from remote publication. Local success cannot establish
remote worker capacity, image availability or permissions.

See [project and client boundaries](../architecture/architecture.md#project-and-client-boundaries),
[templates](../reference/templates.md), [local dev](../reference/local-dev.md)
and [deployment](../getting-started/installation.md#deploy-a-project-to-a-distributed-control-plane).
