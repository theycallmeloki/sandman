# Local project workflows

Status: Stable — overview of local scaffolding, isolated dev, deployment
contexts, and the authoritative pages for each.

For the first-success walkthrough, start with
[quickstart.md](quickstart.md). This page explains how the local and
distributed paths relate and points to the owning reference or guide for each
topic; it does not restate those contracts.

## Same definition, local and distributed

A template project is a single `sandman.yaml`. Every template declares
`placement: cpu` on its pipeline. That makes the local and distributed paths
use the same execution mechanism:

- `sandman dev` discovers the required placement labels in the project and
  starts a local worker that advertises them (`-label cpu`). The placed
  pipeline runs on that worker's container backend.
- A distributed control plane executes the same unmodified definition as
  soon as a worker registers with `-label cpu`.

Deployment contexts only choose which control plane the project commands
talk to. `plan`, `apply`, and `status` read the same file, use the same
transaction code, and keep every existing safety guarantee when `--context`
is added. Local and remote switching never edits `sandman.yaml`.

Sample data is bootstrap input for local `dev` only. `plan` and `apply`
never upload sample data to any control plane, including `dev` and `prod`.
Publishing inputs to another control plane is an explicit data transfer such
as `sandman put`. Each control plane owns its own repositories and commit
history: local `dev` commits are not valid on a second control plane, and
`put` transfers file contents as new commits rather than importing local
history. The [progression guide](progression-guide.md#local-vs-distributed-ownership)
contrasts local promotion in the existing dev repository with remote
publication, promotion, and rollback.

## Templates and `sandman init`

The six offline templates, their sample inputs and outputs, the generated
project layout, `init` conflicts, naming, and the `InitReport` JSON contract
are owned by
[Project templates and `sandman init`](../reference/templates.md).

## `sandman dev`: isolated local environment

Flags, preflight checks and prerequisite failure classes, `.sandman/dev/`
state and isolation, startup, sample bootstrap, the watch/reload loop, ports,
logs, `--once` exit codes, `DevSummary` and streaming events, and lifecycle
and crash recovery are owned by
[Local dev environment](../reference/local-dev.md).

To run the local template, see [quickstart.md](quickstart.md#1-generate-and-run).

## Deployment contexts (`--context`)

Context file schema, address/auth resolution and precedence, additive context
JSON and human output, error mapping, and `workspace migrate-contexts` are
owned by
[Deployment contexts](../reference/deployment-contexts.md). Project
`.sandman/workspace.yaml` bindings and environment ownership are described by
the [workspace model](../concepts/workspace-model.md).

`sandman promote` is dataset promotion within one repository; it is distinct
from deploying a project to another control plane with
`sandman apply --context <name>` and from publishing input data with
`sandman put`. See [promotion.md](../guides/promotion.md) and the
[progression guide](progression-guide.md#local-vs-distributed-ownership).

## `plan`, `apply`, and `status`

The `sandman.yaml` schema and the `validate`, `plan`, `apply`, and `status`
contracts (transactions, missing-secret refusal, drift, idempotency keys,
and status precedence) are owned by
[project-definition.md](../guides/project-definition.md). Shared JSON output
and error envelopes are in [json-contracts.md](../reference/json-contracts.md).
End-to-end workflow examples are in [workflows.md](../guides/workflows.md).

## Deploy to a distributed control plane

Adding a production context, starting a control plane and worker, keeping
remote endpoints private, `plan`/`apply` to a context, explicitly publishing
sample data with `sandman put`, verifying remote execution, and clean
shutdown are owned by
[installation.md](installation.md#deploy-a-project-to-a-distributed-control-plane).
The [progression guide](progression-guide.md#2-distributed-progression-deploy-to-a-fresh-control-plane-and-publish-inputs)
walks that project-side flow from the recovered quickstart state to two
remote revisions, remote promotion, and remote rollback.
Moving an existing project to a second checkout and remote control plane,
including secret requirements, image/placement checks, data paths, conflicts,
and output verification, is documented in
[project-definition.md](../guides/project-definition.md#local-to-remote-project-portability).
Context selection (`--context`, `--contexts-file`, or `--environment`) also
works on the portability helper commands — `secret`, `put`, `get`, `ls`,
`cat`, `logs`, `pipeline extract`, and `explain` — using `./sandman.yaml` and
`./.sandman/contexts.yaml` from the checkout directory; without a context they
keep their `--addr`/`--auth-*` forms.

### Portability operator checklist

- [ ] Copy only portable project files and declared data; exclude
  `.sandman/dev/`, temporary files, and any secret value.
- [ ] Keep the project `name` unchanged and configure the remote context with
  `authPasswordEnv` or `authPasswordFile`, never a literal credential.
- [ ] Validate locally, then create required secrets out of band on the remote
  plane with `sandman secret create ... --context <remote>`.
- [ ] Confirm the remote host image/labels/placement and that a matching worker
  is registered.
- [ ] Preview with `plan --context <remote>`, apply with
  `apply --context <remote>`, and confirm a rerun is `noChanges: true`.
- [ ] Publish declared data paths explicitly, then verify `status` is
  `in-sync`, outputs match local dev, and no command output or project/context
  file contains credentials or secret values.

The full checklist, error ordering, and automated journey reference live in
[project-definition.md](../guides/project-definition.md#local-to-remote-project-portability).

Service-managed units, remote workers, discovery, and GPUs are earlier sections
of [installation.md](installation.md).

## Troubleshooting

Symptom-to-cause fixes for `init`, `dev`, contexts, deployment, remote jobs,
and authentication are owned by
[Troubleshooting and diagnostics](../operations/troubleshooting.md).

## Command reference

The CLI verb, flag, address, and output inventory is owned by
[cli-reference.md](../reference/cli-reference.md).

## Related references

- [quickstart.md](quickstart.md): local-first first commands and expected
  output.
- [progression-guide.md](progression-guide.md): continuation after the
  quickstart through adding a worker, deploying, promoting, and rolling back a
  revision.
- [templates.md](../reference/templates.md) and
  [local-dev.md](../reference/local-dev.md): template catalogue and local dev
  reference.
- [deployment-contexts.md](../reference/deployment-contexts.md): contexts and
  workspace bindings.
- [project-definition.md](../guides/project-definition.md): `sandman.yaml` and
  project commands.
- [json-contracts.md](../reference/json-contracts.md): shared JSON rules,
  schema versions, error envelopes, exit codes, and redaction.
- [workflows.md](../guides/workflows.md): end-to-end examples for manifests,
  replay, artifacts, declarative projects, watch, and backfill.
- [promotion.md](../guides/promotion.md): dataset promotion (`sandman promote`).
