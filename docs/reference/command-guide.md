# Command guide

Status: Stable — task and workflow guide to the `sandman` command surface; the
command registry is the source of truth.

This guide maps the command surface to common operator and developer tasks.
Command names, flags, groups, JSON output, and exit codes are compatibility
contracts; changes here must preserve existing scripts and follow
[documentation-conventions.md](../documentation-conventions.md) and
[json-contracts.md](json-contracts.md). The exhaustive command metadata lives
in [`internal/cli/command_registry_data.go`](../../internal/cli/command_registry_data.go);
help output and the tables below are derived from that registry. See
[cli-reference.md](cli-reference.md) for syntax and flags,
[workflows.md](../guides/workflows.md) and
[progression-guide.md](../getting-started/progression-guide.md) for worked
examples, [docs/examples/sandman.yaml](../examples/sandman.yaml) for the
project-definition example, and the
[reference examples](../examples/README.md) for larger applications.

## Command model

`sandman --help`, `sandman help`, and `sandman -h` render the same five
user-intention groups from the authoritative command registry, which is
checked against the executable command tree by the CLI registry and help
tests. `federation` and `object-store` are marked experimental in both the
registry and `sandman --help`; the remaining top-level commands are generally
available.

## Commands by help group

| Help group | Top-level commands | Supporting docs |
| --- | --- | --- |
| Getting started (`getting-started`) | `apply`, `context`, `dev`, `init`, `plan`, `status`, `validate`, `version` | [quickstart.md](../getting-started/quickstart.md), [local-workflows.md](../getting-started/local-workflows.md), [project-definition.md](../guides/project-definition.md), [context-packs.md](../guides/context-packs.md), [progression-guide.md](../getting-started/progression-guide.md) |
| Developing pipelines (`developing-pipelines`) | `artifacts`, `backfill`, `check`, `dag`, `datum`, `doctor`, `explain`, `fetch`, `flush`, `job`, `logs`, `pipeline`, `ps`, `watch` | [workflows.md](../guides/workflows.md), [runbook-operations.md](../operations/runbook-operations.md), [deep-check.md](../operations/deep-check.md), [artifacts-cli.md](../guides/artifacts-cli.md), [watch.md](../guides/watch.md), [backfill.md](../guides/backfill.md) |
| Working with data (`working-with-data`) | `branch`, `cat`, `commit`, `compare`, `connector`, `contract`, `delta`, `diff`, `file`, `get`, `impact`, `investigate`, `lineage`, `ls`, `patch`, `put`, `repo`, `secret`, `tag`, `trace`, `transaction`, `workspace` | [data-plane.md](data-plane.md), [dataset-contracts.md](../guides/dataset-contracts.md), [workspace-model.md](../concepts/workspace-model.md), [dataset-analysis.md](../guides/dataset-analysis.md) |
| Releasing data (`releasing-data`) | `promote`, `replication` | [promotion.md](../guides/promotion.md), [dataset-replication.md](../guides/dataset-replication.md) |
| Operating Sandman (`operating-sandman`) | `access`, `attach`, `backup`, `backup-schedule`, `capabilities`, `capacity`, `completion`, `cost`, `daemon`, `dashboard`, `detach`, `disk-pressure`, `dispositions`, `events`, `federation`, `gc`, `help`, `host`, `invite`, `nodes`, `notifications`, `object-store`, `provider`, `quotas`, `reset`, `retention`, `run`, `service-account`, `session`, `shutdown-status`, `stats`, `storage`, `token`, `update`, `usage`, `user`, `worker` | [runbook-operations.md](../operations/runbook-operations.md), [release-qualification.md](../contributing/release-qualification.md), [storage-retention.md](../operations/storage-retention.md), [backup.md](../operations/backup.md), [events.md](events.md), [security/authentication.md](../operations/authentication.md), [shared-object-storage.md](../operations/shared-object-storage.md), [installation.md](../getting-started/installation.md) |

## Task workflows

| Workflow | Primary commands | Supporting docs |
| --- | --- | --- |
| First run | `init`, `validate`, `plan`, `apply`, `dev`, `status` | [quickstart.md](../getting-started/quickstart.md), [local-workflows.md](../getting-started/local-workflows.md), [project-definition.md](../guides/project-definition.md) |
| Data and commits | `repo`, `commit`, `branch`, `file`, `put`, `get`, `cat`, `ls`, `patch`, `delta`, `secret`, `tag`, `transaction` | [README](../../README.md), [persistence-classification.md](../architecture/persistence-classification.md), [data-plane.md](data-plane.md) |
| Contracts and workspaces | `contract`, `workspace` | [dataset-contracts.md](../guides/dataset-contracts.md), [workspace-model.md](../concepts/workspace-model.md) |
| Pipelines and execution | `pipeline`, `job`, `ps`, `datum`, `logs`, `dag`, `flush`, `explain`, `artifacts`, `fetch`, `watch` | [runbook-operations.md](../operations/runbook-operations.md), [artifacts-cli.md](../guides/artifacts-cli.md), [watch.md](../guides/watch.md) |
| Historical work | `job replay`, `job reproduce`, `backfill` | [reproduce-replay.md](../guides/reproduce-replay.md), [backfill.md](../guides/backfill.md) |
| Quality and promotion | `promote plan/apply/rollback/inspect/list`, `promote approval`, `check --deep`, `backup restore-drill --deep` | [promotion.md](../guides/promotion.md), [quality-gates.md](quality-gates.md), [deep-check.md](../operations/deep-check.md), [backup.md](../operations/backup.md) |
| Dataset analysis | `compare`, `explain revision`, `diff`, `investigate`, `lineage`, `impact`, `trace`, dataset page APIs | [dataset-analysis.md](../guides/dataset-analysis.md), [dataset-page-api.md](dataset-page-api.md) |
| Source connectors | `connector validate/create/update/list/inspect/status/run/runs/pause/resume/reset-checkpoint/delete` | [s3-connector.md](../connectors/s3-connector.md), [cloud-object-storage-connectors.md](../connectors/cloud-object-storage-connectors.md), [postgres-connector.md](../connectors/postgres-connector.md), [dataset-connector.md](../connectors/dataset-connector.md), [huggingface-connector.md](../connectors/huggingface-connector.md), [http-connector.md](../connectors/http-connector.md), [kafka-connector.md](../connectors/kafka-connector.md), [adr/0008-source-connectors.md](../adr/0008-source-connectors.md) |
| Operations | `doctor`, `check`, `storage`, `retention`, `gc`, `backup`, `backup-schedule`, `host`, `quotas`, `notifications`, `events`, `disk-pressure`, `capacity`, `shutdown-status`, `capabilities`, `object-store`, `usage`, `cost`, `reset`, `access`, `service-account`, `token`, `user`, `session`, `invite`, `provider`, `federation`, `dispositions backfill` | [runbook-operations.md](../operations/runbook-operations.md), [release-qualification.md](../contributing/release-qualification.md), [events.md](events.md), [security/authentication.md](../operations/authentication.md), [shared-object-storage.md](../operations/shared-object-storage.md), [migrations.md](../operations/migrations.md) |
| Replication | `replication status`, `replication peer/grant/link/revision/import/tombstone ...` | [dataset-replication.md](../guides/dataset-replication.md), [dataset-replication-and-trust.md](../architecture/dataset-replication-and-trust.md) |
| Fleet and workers | `nodes`, `stats`, `worker`, `daemon`, `attach`, `detach`, `run`, `dashboard`, `update`, `completion`, `version` | [worker-draining.md](../operations/worker-draining.md), [worker-placement.md](../operations/worker-placement.md), [rolling-upgrades.md](../operations/rolling-upgrades.md), [installation.md](../getting-started/installation.md) |
| Context and MCP | `context` | [context-packs.md](../guides/context-packs.md) |
| SDK | Sandman Python SDK (sdk/python) | [sdk.md](../guides/sdk.md) |

## Behavior and boundaries

- Project definitions are operated through the top-level `validate`, `plan`,
  `apply`, `status`, `init`, and `dev` commands rather than a `project`
  wrapper. MCP tools are served by the Sandman daemon (`daemon -context-pack
  <dir>` over `/mcp/sse` and `/mcp/messages`); `sandman` has no `mcp` CLI verb.
- `ps` is a documented alias of `job list`; `status` is the one-glance entry
  point.
- `doctor` gives the aggregate health report with an automation exit status;
  `check` reports persistence/recovery findings and supports `--deep` logical
  verification.
- Commands with `--json` emit the documented schema and structured error
  envelope; `job reproduce` emits JSON directly on both success and error.
- Deep checks, rollback downstream policies, promote approvals, restore-drill
  deep checks, connectors, qualification gates, and dataset page APIs live in
  their owning feature docs; [cli-reference.md](cli-reference.md) covers syntax
  and flags.

Command names, flags, help groups, and JSON shapes remain backward-compatible;
see [json-contracts.md](json-contracts.md) for output contracts.

## Related documents

- [CLI reference](cli-reference.md)
- [JSON output and scripting contracts](json-contracts.md)
- [End-to-end workflows](../guides/workflows.md)
- [Progression guide](../getting-started/progression-guide.md)
- [Documentation conventions](../documentation-conventions.md)
