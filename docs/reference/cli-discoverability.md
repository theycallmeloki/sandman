# CLI discoverability and help audit

This audit reviews the `sandman` command surface against common operator
workflows and documents high-friction paths and conservative improvements.
Command names, flags, JSON output, and exit codes are compatibility contracts;
changes here avoid breaking existing scripts.

## Command inventory

`sandman --help`, `sandman help`, and `sandman -h` render the same five
user-intention groups from the authoritative command registry
([`internal/cli/command_registry_data.go`](../../internal/cli/command_registry_data.go)),
which is checked against the executable command tree by the CLI registry and
help-surface tests. The tables below list every executable top-level command in
those help groups and map common operator workflows to commands and supporting
docs. See [cli-reference.md](cli-reference.md) for syntax and flags,
[workflows.md](../guides/workflows.md) and [progression-guide.md](../getting-started/progression-guide.md)
for worked examples, [docs/examples/sandman.yaml](../examples/sandman.yaml) for
the project-definition example, and
[examples/document-intelligence/README.md](../../examples/document-intelligence/README.md)
for the larger reference application.

### Help groups

| Help group | Top-level commands | Supporting docs |
| --- | --- | --- |
| Getting started (`getting-started`) | `apply`, `context`, `dev`, `init`, `plan`, `status`, `validate`, `version` | [quickstart.md](../getting-started/quickstart.md), [local-workflows.md](../getting-started/local-workflows.md), [project-definition.md](../guides/project-definition.md), [context-packs.md](../guides/context-packs.md), [progression-guide.md](../getting-started/progression-guide.md) |
| Developing pipelines (`developing-pipelines`) | `artifacts`, `backfill`, `check`, `dag`, `datum`, `doctor`, `explain`, `fetch`, `flush`, `job`, `logs`, `pipeline`, `ps`, `watch` | [workflows.md](../guides/workflows.md), [runbook-operations.md](../operations/runbook-operations.md), [deep-check.md](../operations/deep-check.md), [artifacts-cli.md](../guides/artifacts-cli.md), [watch.md](../guides/watch.md), [backfill.md](../guides/backfill.md) |
| Working with data (`working-with-data`) | `branch`, `cat`, `commit`, `compare`, `connector`, `contract`, `delta`, `diff`, `file`, `get`, `impact`, `lineage`, `ls`, `patch`, `put`, `repo`, `secret`, `tag`, `trace`, `transaction`, `workspace` | [data-plane.md](data-plane.md), [dataset-contracts.md](../guides/dataset-contracts.md), [workspace-model.md](../concepts/workspace-model.md), [dataset-analysis.md](../guides/dataset-analysis.md) |
| Releasing data (`releasing-data`) | `promote`, `replication` | [promotion.md](../guides/promotion.md), [dataset-replication.md](../guides/dataset-replication.md) |
| Operating Sandman (`operating-sandman`) | `access`, `attach`, `backup`, `backup-schedule`, `capabilities`, `capacity`, `completion`, `cost`, `daemon`, `dashboard`, `detach`, `disk-pressure`, `dispositions`, `events`, `federation`, `gc`, `help`, `host`, `invite`, `nodes`, `notifications`, `object-store`, `provider`, `quotas`, `reset`, `retention`, `run`, `service-account`, `session`, `shutdown-status`, `stats`, `storage`, `token`, `update`, `usage`, `user`, `worker` | [runbook-operations.md](../operations/runbook-operations.md), [release-qualification.md](../contributing/release-qualification.md), [storage-retention.md](../operations/storage-retention.md), [backup.md](../operations/backup.md), [events.md](events.md), [security/authentication.md](../operations/authentication.md), [shared-object-storage.md](../operations/shared-object-storage.md), [installation.md](../getting-started/installation.md) |

`federation` and `object-store` are marked experimental in both the registry
and `sandman --help`; the remaining top-level commands are generally
available.

### Workflow map

| Workflow | Primary commands | Supporting docs |
| --- | --- | --- |
| First run | `init`, `validate`, `plan`, `apply`, `dev`, `status` | [quickstart.md](../getting-started/quickstart.md), [local-workflows.md](../getting-started/local-workflows.md), [project-definition.md](../guides/project-definition.md) |
| Data and commits | `repo`, `commit`, `branch`, `file`, `put`, `get`, `cat`, `ls`, `patch`, `delta`, `secret`, `tag`, `transaction` | [README](../../README.md), [persistence-classification.md](../architecture/persistence-classification.md), [data-plane.md](data-plane.md) |
| Contracts and workspaces | `contract`, `workspace` | [dataset-contracts.md](../guides/dataset-contracts.md), [workspace-model.md](../concepts/workspace-model.md) |
| Pipelines and execution | `pipeline`, `job`, `ps`, `datum`, `logs`, `dag`, `flush`, `explain`, `artifacts`, `fetch`, `watch` | [runbook-operations.md](../operations/runbook-operations.md), [artifacts-cli.md](../guides/artifacts-cli.md), [watch.md](../guides/watch.md) |
| Historical work | `job replay`, `job reproduce`, `backfill` | [reproduce-replay.md](../guides/reproduce-replay.md), [backfill.md](../guides/backfill.md) |
| Quality and promotion | `promote plan/apply/rollback/inspect/list`, `promote approval`, `check --deep`, `backup restore-drill --deep` | [promotion.md](../guides/promotion.md), [quality-gates.md](quality-gates.md), [deep-check.md](../operations/deep-check.md), [backup.md](../operations/backup.md) |
| Dataset analysis | `compare`, `explain revision`, `diff`, `lineage`, `impact`, `trace`, dataset page APIs | [dataset-analysis.md](../guides/dataset-analysis.md), [dataset-page-api.md](dataset-page-api.md) |
| Source connectors | `connector validate/create/update/list/inspect/status/run/runs/pause/resume/reset-checkpoint/delete` | [s3-connector.md](../connectors/s3-connector.md), [cloud-object-storage-connectors.md](../connectors/cloud-object-storage-connectors.md), [postgres-connector.md](../connectors/postgres-connector.md), [dataset-connector.md](../connectors/dataset-connector.md), [huggingface-connector.md](../connectors/huggingface-connector.md), [http-connector.md](../connectors/http-connector.md), [kafka-connector.md](../connectors/kafka-connector.md), [adr/0008-source-connectors.md](../adr/0008-source-connectors.md) |
| Operations | `doctor`, `check`, `storage`, `retention`, `gc`, `backup`, `backup-schedule`, `host`, `quotas`, `notifications`, `events`, `disk-pressure`, `capacity`, `shutdown-status`, `capabilities`, `object-store`, `usage`, `cost`, `reset`, `access`, `service-account`, `token`, `user`, `session`, `invite`, `provider`, `federation`, `dispositions backfill` | [runbook-operations.md](../operations/runbook-operations.md), [release-qualification.md](../contributing/release-qualification.md), [events.md](events.md), [security/authentication.md](../operations/authentication.md), [shared-object-storage.md](../operations/shared-object-storage.md), [migrations.md](../operations/migrations.md) |
| Replication | `replication status`, `replication peer/grant/link/revision/import/tombstone ...` | [dataset-replication.md](../guides/dataset-replication.md), [dataset-replication-and-trust.md](../architecture/dataset-replication-and-trust.md) |
| Fleet and workers | `nodes`, `stats`, `worker`, `daemon`, `attach`, `detach`, `run`, `dashboard`, `update`, `completion`, `version` | [worker-draining.md](../operations/worker-draining.md), [worker-placement.md](../operations/worker-placement.md), [rolling-upgrades.md](../operations/rolling-upgrades.md), [installation.md](../getting-started/installation.md) |
| Context and MCP | `context` | [context-packs.md](../guides/context-packs.md) |
| SDK | Sandman Python SDK (sdk/python) | [sdk.md](../guides/sdk.md) |

Project definitions are operated through the top-level `validate`, `plan`,
`apply`, `status`, `init`, and `dev` commands rather than a `project` wrapper.
MCP tools are served by the Sandman daemon (`daemon -context-pack <dir>` over
`/mcp/sse` and `/mcp/messages`); `sandman` has no `mcp` CLI verb.

## Findings

1. **The command surface is broad but grouped by user intention.** The audit
   found no dead top-level commands requiring removal; `ps` is a documented
   alias of `job list` and `status` is the one-glance entry point. Top-level
   help groups commands into the five help groups above. Removing or renaming
   commands would break operator scripts, so discoverability improvements
   should stay additive.
2. **Project and MCP discovery references are explicit.** There is no
   top-level `project` or `mcp` verb. Project workflows use the top-level
   commands listed above, and the daemon-served MCP surface is documented in
   [context-packs.md](../guides/context-packs.md). Help and docs must not advertise
   unavailable verbs.
3. **New features are easy to miss from top-level help.** Deep consistency
   checking (`check --deep`), rollback downstream policies
   (`promote rollback --downstream`), restore-drill deep checks
   (`backup restore-drill --deep`), source/connector designs, promotion
   approvals, qualification gates, and dataset page APIs are documented in
   feature docs and command help but not all are discoverable from the root
   command list.
4. **Diagnosis flow requires knowing `doctor` vs `check`.** `doctor` gives the
   aggregate health report with automation exit status; `check` reports
   persistence/recovery findings and supports `--deep` logical verification.
   Operators can confuse the two without a pointer in help/docs.
5. **JSON envelope behavior is consistent.** Commands with `--json` emit the
   documented schema and structured error envelope; `job reproduce`
   intentionally differs because its stdout is already a JSON document and
   its error envelope is JSON even without `--json`. Keep documenting that
   exception near the command.
6. **Long command names are grouped well enough.** `backup restore-drill`,
   `disk-pressure`, and `shutdown-status` are verbose but unambiguous;
   aliases would add surface area without clear benefit.

## Actions taken

- Added this inventory and workflow-to-doc map so operators can navigate from
  workflow need to command and reference.
- Reconciled the inventory with the executable command registry: the help
  group table lists every registered top-level command under its `sandman
  --help` group, and the workflow map lists only available commands and
  verbs, with links to the command reference, examples, and feature docs.
- Corrected stale command references: project definitions use the top-level
  `init`, `validate`, `plan`, `apply`, `dev`, and `status` commands (no
  `project` verb), MCP is daemon-served via `daemon -context-pack` (no `mcp`
  verb), and the MCP documentation link now points to
  [context-packs.md](../guides/context-packs.md).
- Documented new commands/options in their feature docs and JSON contracts:
  `promote rollback --downstream`, `promote approval`, `check --deep`,
  `backup restore-drill --deep`, dataset page APIs, qualification
  registry/matrix checks, and released-binary compatibility targets.
- Kept help text and command names backward-compatible; no flags or output
  shapes were removed. For discoverability improvements that add text only,
  prefer adding cross-links to existing `Short`/`Long` text and docs rather
  than introducing duplicate commands.
- Recommended follow-up for the docs site: mirror the five grouped help
  sections (`getting-started`, `developing-pipelines`, `working-with-data`,
  `releasing-data`, `operating-sandman`) and link each to
  [cli-reference.md](cli-reference.md) and the worked examples, while keeping
  command names stable for scripts that parse help output.

## Verification

- Audited top-level and subcommand help against `docs/reference/json-contracts.md`,
  the executable command registry, and the feature docs above.
- The CLI help tests check this inventory's command names and relative links
  against the executable command list.
- No CLI behavior or output contract changed in this audit; existing JSON
  contract, command, and help tests remain green.
