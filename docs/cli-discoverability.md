# CLI discoverability and help audit

This audit reviews the `sandman` command surface against common operator
workflows and documents high-friction paths and conservative improvements.
Command names, flags, JSON output, and exit codes are compatibility contracts;
changes here avoid breaking existing scripts.

## Command inventory

| Workflow | Primary commands | Supporting docs |
| --- | --- | --- |
| First run | `init`, `validate`, `plan`, `apply`, `dev`, `status` | [quickstart.md](quickstart.md), [local-workflows.md](local-workflows.md), [project-definition.md](project-definition.md) |
| Data and commits | `repo`, `commit`, `branch`, `file`, `put`, `get`, `cat`, `ls` | [README](../README.md), [persistence-classification.md](persistence-classification.md) |
| Pipelines and execution | `pipeline`, `job`, `ps`, `datum`, `logs`, `dag`, `flush`, `explain` | [runbook-operations.md](runbook-operations.md) |
| Historical work | `job replay`, `job reproduce`, `backfill` | [reproduce-replay.md](reproduce-replay.md), [backfill.md](backfill.md) |
| Quality and promotion | `promote plan/apply/rollback/inspect/list`, `check --deep` | [promotion.md](promotion.md), [quality-gates.md](quality-gates.md), [deep-check.md](deep-check.md) |
| Dataset analysis | `diff`, `lineage`, `impact`, `trace`, dataset page APIs | [dataset-analysis.md](dataset-analysis.md), [dataset-page-api.md](dataset-page-api.md) |
| Source connectors | `connector validate/create/update/list/inspect/status/run/runs/pause/resume/reset-checkpoint/delete` | [s3-connector.md](s3-connector.md), [cloud-object-storage-connectors.md](cloud-object-storage-connectors.md), [postgres-connector.md](postgres-connector.md), [dataset-connector.md](dataset-connector.md), [huggingface-connector.md](huggingface-connector.md), [http-connector.md](http-connector.md), [kafka-connector.md](kafka-connector.md), [adr/0008-source-connectors.md](adr/0008-source-connectors.md) |
| Operations | `doctor`, `check`, `storage`, `retention`, `gc`, `backup`, `host`, `quotas`, `notifications`, `disk-pressure`, `capacity`, `shutdown-status`, `capabilities`, `dispositions backfill` | [runbook-operations.md](runbook-operations.md), [release-qualification.md](release-qualification.md), [migrations.md](migrations.md) |
| Replication | `replication status`, `replication peer/grant/link/revision/import/tombstone ...` | [dataset-replication.md](dataset-replication.md), [m13-dataset-replication-design.md](m13-dataset-replication-design.md) |
| Fleet and workers | `nodes`, `stats`, `worker`, `daemon`, `attach`, `detach` | [worker-draining.md](worker-draining.md), [worker-placement.md](worker-placement.md), [rolling-upgrades.md](rolling-upgrades.md) |
| Context and MCP | `context` | [context-packs.md](context-packs.md) |
| SDK | Python SDK (sdk/python) | [sdk.md](sdk.md) |

Project definitions are operated through the top-level `validate`, `plan`,
`apply`, `status`, `init`, and `dev` commands rather than a `project` wrapper.
MCP tools are served by the daemon (`daemon -context-pack <dir>` over
`/mcp/sse` and `/mcp/messages`); `sandman` has no `mcp` CLI verb.

## Findings

1. **The command surface is broad but workflow-oriented.** The audit found no
   dead top-level commands requiring removal; `ps` is a documented alias of
   `job list` and `status` is the one-glance entry point. Removing or renaming
   commands would break operator scripts, so discoverability improvements
   should stay additive.
2. **Project and MCP discovery references are explicit.** There is no
   top-level `project` or `mcp` verb. Project workflows use the top-level
   commands listed above, and the daemon-served MCP surface is documented in
   [context-packs.md](context-packs.md). Help and docs must not advertise
   unavailable verbs.
3. **New features are easy to miss from top-level help.** Deep consistency
   checking (`check --deep`), rollback downstream policies
   (`promote rollback --downstream`), source/connector designs, qualification
   gates, and dataset page APIs are documented in feature docs and command
   help but not all are discoverable from the root command list.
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
- Corrected stale command references: project definitions use the top-level
  `init`, `validate`, `plan`, `apply`, `dev`, and `status` commands (no
  `project` verb), MCP is daemon-served via `daemon -context-pack` (no `mcp`
  verb), and the MCP documentation link now points to
  [context-packs.md](context-packs.md).
- Documented new commands/options in their feature docs and JSON contracts:
  `promote rollback --downstream`, `check --deep`, `backup restore-drill
  --deep`, dataset page APIs, qualification registry/matrix commands, and
  released-binary compatibility targets.
- Kept help text and command names backward-compatible; no flags or output
  shapes were removed. For discoverability improvements that add text only,
  prefer adding cross-links to existing `Short`/`Long` text and docs rather
  than introducing duplicate commands.
- Recommended follow-up for UI/CLI: surface workflow-oriented help sections
  (`data`, `operate`, `qualify`) on the docs site while keeping `sandman
  --help` stable for scripts that parse command lists.

## Verification

- Audited top-level and subcommand help against `docs/json-contracts.md`,
  the executable command registry, and the feature docs above.
- The CLI help tests check this inventory's command names and relative links
  against the executable command list.
- No CLI behavior or output contract changed in this audit; existing JSON
  contract, command, and help tests remain green.
