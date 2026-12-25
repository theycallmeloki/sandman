# Declarative project definitions (`sandman.yaml`)

A project definition is a single declarative YAML file (JSON is valid YAML
and is accepted too) describing the repositories, reusable inputs, container
images, resource profiles, named secret references, and pipelines of one
project. Validate one locally with:

```sh
sandman validate sandman.yaml
sandman validate sandman.yaml --json
```

`sandman validate` is completely offline: it never contacts a daemon. A
valid file exits 0; any diagnostic exits 1 with deterministic, bounded
output. `--json` emits a stable report regardless of validity (and an error
envelope on stderr when invalid; see [json-contracts.md](../reference/json-contracts.md)):

```json
{
  "schemaVersion": 1,
  "file": "sandman.yaml",
  "apiVersion": "sandman/v1",
  "project": "ml-demo",
  "valid": false,
  "summary": {
    "repos": 2,
    "inputs": 1,
    "images": 1,
    "resources": 1,
    "secrets": 1,
    "pipelines": 1
  },
  "diagnostics": [
    {
      "code": "missing_reference",
      "path": "pipelines[0].input",
      "line": 42,
      "message": "pipeline \"train\" references unknown input \"missing\"; declare it under inputs"
    }
  ]
}
```

Diagnostic codes include `syntax`, `invalid_type`, `unknown_field`,
`duplicate_field`, `missing_required`, `duplicate_name`, `missing_reference`,
`invalid_value`, `invalid_input`, `invalid_resource`, `invalid_secret`,
`secret_value`, `invalid_env`, `invalid_pipeline`, `invalid_requires`,
`invalid_quality`, `io`, `file_too_large`, and `truncated`. Diagnostics are
capped at 50 entries.

## Top-level shape

```yaml
apiVersion: sandman/v1   # required, exact version
kind: Project            # required, exact kind
name: my-project         # required, safe state-directory name
description: ...         # optional
repos: []                # repositories consumed by inputs
inputs: []               # named, reusable input declarations
images: []               # named container image references
resources: []            # named CPU/memory/disk/GPU resource profiles
secrets: []              # named secret references (names only)
pipelines: []            # required, at least one pipeline
```

Validation is strict: any unknown field at any nesting level is an error, a
duplicate YAML key is an error, and fields must have the declared YAML types
(strings are not coerced from numbers and vice versa). A complete valid
example lives at [`docs/examples/sandman.yaml`](../examples/sandman.yaml).

## `repos`

```yaml
repos:
  - name: raw-data          # required, unique, safe name
    description: optional
```

Every repository a file input consumes must be declared here. A pipeline's
own output repository is created implicitly and is named after the pipeline,
so pipeline names may not collide with declared repository names.

## `inputs`

Inputs are named declarations referenced by pipelines via `input: <name>`.
The recursive fields mirror the control-plane pipeline input contract
(`client.Input` / `pipeline.go`):

```yaml
inputs:
  - name: training_files    # required, unique, shell identifier, not "out"
    repo: raw-data          # required unless cron/git/union; must be declared in repos
    glob: "/*.csv"          # required for repository inputs
    branch: master          # optional, defaults to master
```

Supported input forms and fields:

- repository input: `name`, `repo`, `glob`, optional `branch`, `lazy`
- cross/join/group: `name`, plus a list of inline members under `cross`,
  `join`, or `group`; `joinOn`/`groupBy` capture selectors where supported;
  `outer` for join members
- union: `name` plus inline members under `union` (a union requires a name)
- cron: `name`, `cron` (`@every <duration>`), optional `overwrite`
- git: `name` (optional), `git: {url, branch}` — `url` must be a plain
  `https://…/…git` clone URL with no port or userinfo
- size trigger: `trigger: {sizeBytes: <positive integer>, branch}`

The same structural validation as pipeline creation is applied (for example
combining a union with another input kind, duplicate namespaces in a cross,
reserved names, self-referencing a pipeline's own output, invalid capture
selectors, or size triggers inside unions all fail).

## `images`

```yaml
images:
  - name: trainer           # required, unique, safe name
    image: python:3.12-slim # required, non-empty container image reference
```

Pipeline `image` fields reference declared image names; the container image
reference is resolved when the project is turned into pipeline specs.

## `resources`

Pipeline transforms may also declare positive Go-duration timeout controls:
`datumTimeout`, `jobTimeout` (execution deadline), `queueTimeout`,
`placementTimeout`, `preparationTimeout`, `evaluationTimeout`,
`publicationTimeout`, and `totalTimeout`. Configured phase/`jobTimeout`
durations must not exceed `totalTimeout`; unset phases default to
`totalTimeout` then `jobTimeout`; unset `totalTimeout` defaults to
`jobTimeout`. See [deadlines.md](../reference/deadlines.md).

Resource profiles declare execution-environment requests and hard limits.
At least one request or limit field is required.

```yaml
resources:
  - name: gpu-train         # required, unique, safe name
    requests:
      cpu: 2                # positive finite number of cores (fractional allowed)
      memory: 4G            # positive size string: optional unit b/k/m/g/t
      disk: 10G             # positive size string
      gpu: 1                # non-negative integer device count
    limits:
      cpu: 4
      memory: 8G
```

Malformed quantities (non-numeric or string-valued GPU counts, non-positive
or non-finite CPU, zero/negative/unparseable sizes, negative GPU counts, or
a request exceeding its limit) fail validation with an actionable message.
`gpu` is only valid under `requests`; `disk` and `gpu` are not limit fields.

## `secrets`

```yaml
secrets:
  - name: registry-token    # required, unique, safe name
    description: optional
```

Secret declarations are **references only**. A project file must never carry
a secret value: value-like fields (`value`, `values`, `data`, `password`,
`token`, `plaintext`, `content`, `raw`, `literal`, `secretValue`,
`credentials`), an inline `secrets: {name: value}` mapping, or an unknown
field on a secret declaration or pipeline binding is rejected with a
`secret_value`/`unknown_field` diagnostic explaining that values belong in
the control plane's secret store. Create secret values out of band.

## `pipelines`

```yaml
pipelines:
  - name: train             # required, unique, safe name
    description: optional
    image: trainer          # required, must name an entry in images
    input: training_files   # required unless spout; must name an entry in inputs
    resources: gpu-train    # optional, must name an entry in resources
    cmd: ["sh", "-c", "python train.py"]
    env:
      LOG_LEVEL: info
    secrets:
      - name: registry-token # required, must name an entry in secrets
        key: token           # required when envVar is set
        envVar: REGISTRY_TOKEN # valid shell identifier, not OUT/JOB_ID/OUTPUT_COMMIT
        mountPath: /sandman/secrets # must live under /sandman/
```

Pipeline fields cover the transform and pipeline spec:

- transform: `image`, `cmd`, `stdin`, `errCmd`, `errStdin`, `env`, `user`,
  `workdir`, `acceptReturnCode`, `datumTries`, `datumTimeout`, `jobTimeout`,
  `podSpec` (JSON string), `podPatch` (JSON array string), `secrets`
- pipeline: `name`, `description`, `input`, `resources`, `parallelism`
  (`constant` or `coefficient`, never both), `chunkSpec` (`number` or
  `sizeBytes`), `maxQueueSize`, `autoscaling`, `standby`, `outputBranch`,
  `reprocess`, `enableStats`, `placement`
- quality expectations: `quality` (optional; see
  [quality-gates.md](../reference/quality-gates.md) for `minFiles`, `minDatums`,
  `maxFailureRatio`, `requiredPaths`, built-in/custom `checks`, and
  `quarantine`)
- execution modes: `spout` (`overwrite`, `marker`), `service`
  (`internalPort`, `externalPort`, `annotations`), `egress` (`url`, only
  `file://<dir>`), `requires` (`pack` as `repo@branch`, optional safe
  relative `path`, `subject`)

Validation mirrors the control plane's rules: a spout has no input and a
marker without glob metacharacters; a service has positive ports, is not
standby and not a spout, and runs with parallelism 1; service/spout cannot
declare `requires`; durations must parse as positive Go durations; environment
variable names must be valid shell identifiers and not system-reserved;
secret bindings must name a declared secret, set a mount path or env var, and
follow the `/sandman/` mount and reserved-env rules.

### Pipeline quality expectations

A pipeline may declare an optional `quality` block for output quality gates:

```yaml
quality:
  minFiles: 1
  minDatums: 10
  maxFailureRatio: 0.05
  requiredPaths: ["model.bin", "metrics/*.json"]
  checks:
    - name: metrics-schema
      builtin: schema
      schemaPath: "schema/metrics.json"
      pattern: "metrics/*.json"
    - name: validate
      command: ["python", "validate.py"]
      timeout: 2m
  quarantine:
    onFailure: quarantine
    repository: quarantine   # must be declared under repos
```

The block is optional and additive (projects without it validate unchanged).
Validation is strict: unknown or misplaced fields, duplicate/conflicting
check names, invalid built-in parameters, invalid relative paths/globs/URL
schemes, out-of-range ratios, and undeclared quarantine repositories fail
with field-path diagnostics (`invalid_quality`, `duplicate_name`,
`missing_required`, or `missing_reference`). The complete field reference,
defaults, limits, and JSON Schema mirror are in
[quality-gates.md](../reference/quality-gates.md).

## Turning a project into pipeline specs

The Go API in `sandman/internal/project` exposes the schema types, `Parse`,
`ValidateBytes`, `ValidateFile`, and `(*Project).ClientPipelines()`, which
resolves all declared references into concrete `client.Pipeline` values for
plan/apply consumers.

## Planning (`sandman plan`)

`sandman plan sandman.yaml` compares the validated project definition with
live control-plane state without mutating it:

```sh
sandman plan sandman.yaml
sandman plan sandman.yaml --json
```

Planning uses the same validation and reference-resolution model as apply,
so the two cannot disagree about the desired pipelines. The plan reports:

- **new repos** — declared repositories that do not exist yet;
- **pipeline changes and versions** — each declared pipeline as `create`
  (resulting version 1), `update` (current version to next version, with the
  changed top-level fields), or `noop` (current version unchanged);
- **missing secrets** — declared secret names absent from the control-plane
  secret store;
- **resource requirements** — each declared resource profile with its
  requests/limits and the pipelines that reference it;
- **affected downstream pipelines** — existing live pipelines that consume a
  new declared repository or a changed pipeline's output repository;
- **likely reprocessing** — pipelines whose current input head will process
  or re-run as a result of the planned changes, including requested
  `reprocess` updates and affected downstream pipelines.

Rerunning `sandman plan` against unchanged state reports `no changes`; the
JSON output carries `"noChanges": true` with empty `newRepos` and noop
pipeline entries. Planning only issues read requests, so server state is
unchanged.

## Applying (`sandman apply`)

`sandman apply sandman.yaml` validates the definition, computes the same
plan, and applies it:

```sh
sandman apply sandman.yaml
sandman apply sandman.yaml --json
```

Apply refuses to run when declared secrets are missing, naming every missing
secret and the out-of-band `sandman secret create` step before any mutation.
It also refuses concurrent drift: if a declared repository appeared or
disappeared, or a declared pipeline's version or definition changed after
planning (including between staging and transaction finish), apply fails
with a concurrent-drift error and leaves existing state untouched.

When apply proceeds, it opens an idempotent server-side deployment
transaction through `/api/v1/transactions` and stages every declared
pipeline create/update through `/api/v1/pipelines?transaction=<id>`. The
transaction request names the missing declared repositories, so the server
creates those repositories and applies the pipeline operations inside one
journaled transaction. Finish is authoritative and atomic: the control
plane's validation, planning, baseline conflict detection, and durable
rollback semantics apply unchanged.

Persistent deployment identity and recovery:

- Every mutating apply uses an idempotency key. Pass `--idempotency-key
  <key>` to choose one explicitly; otherwise the CLI generates one for the
  attempt and reports it in `idempotencyKey`. Retry the exact same command
  with the same key after an ambiguous response.
- The server records the request identity (`project`, declared repositories,
  request fingerprint) and persists a terminal deployment outcome
  (`finished`, `rejected`, or `aborted`) keyed by both transaction id and
  idempotency key. The outcome remains readable after the transaction leaves
  the open transaction list via `GET /api/v1/transactions/{id}/outcome` and
  `GET /api/v1/deployments/{key}`. Duplicate start/finish requests return the
  same outcome and original transaction identity; reusing a key for a
  different request is refused.
- A definite rejection (a 4xx response from the server, such as validation
  or baseline drift) rolls back the server-side transaction, including the
  repositories it created; the client aborts the retained open transaction
  and reports the failure. No partial deployment remains.
- An unknown completion (connection loss, EOF, timeout, or 5xx — including a
  lost response after the server committed FinishTransaction) is reconciled
  by transaction id and idempotency key before any compensating action. If
  the outcome is `finished`, apply reports the original result and
  transaction identity; if it is still unresolved, apply never deletes
  repositories, names the retry key, and exits nonzero so the same command
  with the same key can discover the completed outcome. A client never
  deletes server-created deployment repositories on an ambiguous response.
- A rejected/aborted outcome is terminal for that key: replaying the key
  reports the same refusal without opening a new transaction or creating
  resources.
- only declared repositories and pipelines are created/updated (extra live
  resources are never deleted);
- a missing secret or concurrent drift blocks actionably before mutation;
- rerunning apply against unchanged state is a no-op that opens no
  transaction and leaves versions/revisions stable.

The `--json` apply result is a stable object with `schemaVersion: 1`,
`project`, `noChanges`,
`createdRepos`, `createdPipelines`, `updatedPipelines`, `transactionId`
(omitted for no-op changes; repository-only changes use the same deployment
transaction), optional `file`, optional `idempotencyKey`, and optional
`replayed` (`true` when the result was discovered from an existing deployment
outcome). Human retries report the same original transaction identity and
note that the existing deployment outcome was replayed.

## Project status (`sandman status`)

`sandman status <project>` shows a project-scoped deployment and health view:

```sh
sandman status sandman.yaml
sandman status sandman.yaml --json
```

`<project>` is the path to the project definition file, the same contract
`validate`, `plan`, and `apply` use; the project name is read from the
file's required `name` field (it is not a control-plane lookup by name). A
missing or unreadable local file, or an invalid definition, fails before any
control-plane request. Status is strictly read-only: it issues GET/bounded
query calls and never mutates server state.

The top-level `status` distinguishes four states:

- `failed` — a declared deployed pipeline is in the `failure` or `crashed`
  state, bounded failed-job queries found failed jobs for a declared
  pipeline, or an interrupted transaction touches a declared pipeline
  (takes precedence over drift);
- `not-deployed` — no declared repository or pipeline exists live yet
  (fresh project; drift still reports what apply would create);
- `drifted` — at least one declared repository or pipeline exists live, and
  the local definition differs from live state (a new repository, a
  pipeline create/update, or a missing declared secret), with no failures;
- `in-sync` — every declared repository/pipeline is deployed with no
  planned changes, missing secrets, or detected failures.

Status reports:

- `repos`: each declared repository and whether it is `deployed`;
- `pipelines`: each declared pipeline's deployed version, desired next
  version, `change` (`create`, `update`, or `noop`), `changedFields`, and
  live health from the bounded explain-pipeline view (state, reason,
  readiness, stopped flag, last success, queued/running/failed counts,
  waiting reasons, and an `hint` to `sandman explain pipeline <name>` when
  action is needed);
- `drift`: `changed`, `newRepos`, `changedPipelines`, and `missingSecrets`;
- `jobs`: queued/running/failed counts for declared deployed pipelines,
  a bounded list of queued jobs with blockers, and bounded recent failures
  enriched by explain-job (outcome, reason, blockers, failed datums, and an
  `hint` to `sandman explain job <id>`). Job reads use bounded indexed
  `/api/v1/jobs/query` calls and bounded explain calls, never a full history
  scan; `truncated` marks omitted entries;
- `transactions`: `open` transactions touching declared pipelines with
  their project-scoped staged `create`/`update` operations and `state`
  (`open` or `interrupted`), plus daemon `interrupted` transaction ids from
  health. Completed transactions are removed from the open transaction list,
  while their durable deployment outcomes remain queryable by transaction id
  or idempotency key (`GET /api/v1/transactions/{id}/outcome`,
  `GET /api/v1/deployments/{key}`, or `sandman apply --idempotency-key`); the
  deployed pipeline versions in `pipelines` remain the live authoritative
  state.
- `operational`: the concise, additive project operational view separating
  configuration deployment from data outcomes (described below).

The `--json` report is stable, carries `schemaVersion: 1`, and always
carries arrays for `repos`,
`pipelines`, `operational.pipelines`, `operational.pipelines[].definitionSync.changedFields`,
`operational.pipelines[].eligibleWorkers`, `operational.pipelines[].availableWorkers`,
`operational.pipelines[].inputs.items`, `drift.newRepos`,
`drift.changedPipelines`, `drift.missingSecrets`, `jobs.queuedJobs`,
`jobs.recentFailures`, `transactions.open`, and `transactions.interrupted`.
Human output is rendered from the same report object, naming the same
status, operational configuration/data summary, versions, drift, health,
failure hints, and transaction state.

### Operational status (`operational`)

`operational` is composed from the same evidence the status report already
reads; it does not add a second assessment or drift model. Configuration
deployment and data success are deliberately separate:

| Field | Meaning |
| --- | --- |
| `configuration.state` | `in-sync`, `drifted`, or `not-deployed` from the existing plan/drift evidence. `definitionInSync` is true only for `in-sync`. `deployedPipelines`/`totalPipelines` are counts. |
| `data.state` | Data/run outcome over deployed pipelines: `no-pipelines` or `not-deployed` when no pipelines are declared/deployed, otherwise precedence `failing`, `success`, `partial`, `unknown`, then `no-data` (matching `internal/project/operational.go`). An in-sync definition with no successful run reports `no-data`, never `success`. |
| `data.pipelinesWithOutput` / `pipelinesFailing` | Counts backing `data.state`; observed output commits and failing newest runs/health. |
| `pipelines[].definitionSync` | Per-pipeline `{state, deployed, change, changedFields}` projected from the existing plan decision (`create`, `update`, `noop`). |
| `pipelines[].workersKnown`, `eligibleWorkers`, `availableWorkers` | Bounded explain-pipeline worker evaluation. `workersKnown: false` means worker evidence was not evaluated or unavailable; empty arrays with `workersKnown: true` mean evaluated and none eligible/available. |
| `pipelines[].inputs` | `{known, ready, total, readyCount, items[]}` from explain-pipeline inputs (`name`, `key`, `repo`, `branch`, `status`, `ready`). `known: false` means input evidence was unavailable. |
| `pipelines[].lastRunKnown`, `lastRun` | Newest terminal job from one bounded query: `{jobId, state, outcome, reason, started, finished}`. `lastRunKnown: true` with absent `lastRun` means no terminal run exists; `lastRunKnown: false` means the query was unavailable. |
| `pipelines[].output` | `{known, available, commit, lastSuccessAt}` from the newest successful job. Availability means a successful job recorded an output commit; it is not a data-quality verdict. |
| `pipelines[].quality` | The same latest live quality-gate outcome shown on the pipeline health view (absent when the pipeline declares no quality gate). |
| `pipelines[].promotion` | Projection of the existing explain-job head assessment for the newest successful output: `{known, eligible, classification, assessmentId, assessmentHash, reasons, note}`. It does not re-evaluate promotion rules and is not a destination-specific promotion plan; use `sandman promote plan` for that. |

Unknown/unavailable semantics are explicit: when a bounded explain or job
query is unavailable, the corresponding `known`/`*Known` flag is false, the
human view prints `unknown`, and no pass/eligible value is fabricated. The
operational view adds at most two bounded job queries and one explain-job
request per deployed pipeline to the existing status reads; it never mutates
control-plane state.

## Local-to-remote project portability

The same project directory and `sandman.yaml` move from a local `dev`
environment to a remote control plane without rewriting the definition. The
portable project files are `sandman.yaml`, any source files referenced by the
project, `data/` inputs or sample files, and the secret-free `.sandman/`
configuration (`.sandman/contexts.yaml`, optional `.sandman/workspace.yaml`
and `.sandman/template.json`). Do not copy `.sandman/dev/` (the isolated local
dev state and logs), temporary files, or any file holding secret values.

1. Run the project locally as documented above (`sandman validate sandman.yaml`
   and `sandman dev` or `sandman dev --once`). Local dev proves the definition,
   templates, sample data, and placed pipeline execution before you copy it.
2. Create a second checkout elsewhere from the portable files only; keep its
   `sandman.yaml` name (project identity) unchanged. A checkout that renames
   the `name` field is a different project and needs its own contexts and
   remote repositories.
3. Configure the remote deployment context in the checkout's
   `.sandman/contexts.yaml` (schema in
   [deployment-contexts.md](../reference/deployment-contexts.md)):

   ```yaml
   apiVersion: sandman.contexts/v1
   kind: Contexts
   contexts:
     dev:
       address: 127.0.0.1:14242
       project: my-project
     prod:
       address: 10.0.0.5:4242
       project: my-project
       authUser: sandman
       authPasswordEnv: SANDMAN_PROD_PASSWORD
   ```

   The context `project`, when present, must equal `name` in `sandman.yaml`;
   a mismatch is refused locally before any network request. Contexts are
   secret-free endpoint/auth descriptions: use `authPasswordEnv` or
   `authPasswordFile` (relative paths resolve beside the contexts file), never
   a literal password or token. With `--context`, ambient `SANDMAN_ADDR` and
   `SANDMAN_AUTH_*` values are ignored. If the remote daemon requires HTTP
   Basic Auth, configure the same `authUser` and password source on the
   daemon/worker and keep the password out of arguments where possible (the
   password-file and environment forms keep it out of the process list).

4. Declare required secret **names** in `sandman.yaml` (`secrets:` plus any
   pipeline `secrets:` binding) and create their values out of band on each
   control plane; the project file must never contain values. `plan` reports
   missing secret names under `missingSecrets`, and `apply` refuses missing
   secrets before mutating remote state. For the remote plane, supply the
   value from a protected local file or stdin to `sandman secret create`:

   ```sh
   sandman secret create transform-token /run/secrets/transform-token.json \
     --context prod
   ```

   `sandman secret create` and the data-transfer verbs below accept the same
   `--context <name>` / `--contexts-file <path>` / `--environment <name>`
   selection as project commands, resolving the project definition and
   `.sandman/contexts.yaml` from the checkout directory (default
   `./sandman.yaml` and `./.sandman/contexts.yaml`). Without `--context`,
   they keep the existing `--addr` plus `--auth-*`/`SANDMAN_AUTH_*` forms.
   The context's address, project assertion, and auth sources apply without
   exposing the password in the process list. The secret JSON keys must
   match the `key` named by each pipeline binding.

5. Check that the execution host has the image and placement the project
   requires before publishing data. A pipeline's `image` reference
   (`python:3.12-slim` in the templates) must already exist locally on the
   remote execution host or be pullable there; Sandman does not upload
   images. A pipeline with `placement: cpu` runs only on a worker registered
   with `-label cpu` (see
   [installation.md](../getting-started/installation.md#deploy-a-project-to-a-distributed-control-plane)).
   Verify the worker labels with `sandman nodes --addr <prod-address>` and the
   evaluated placement with `sandman explain pipeline <name> --context prod`;
   without a compatible host the pipeline is not eligible to run. `dev --once`
   preflights the same Docker/image/placement prerequisites for the local
   host.

6. Preview the deployment read-only, then apply it:

   ```sh
   sandman validate sandman.yaml
   sandman plan sandman.yaml --context prod --json
   sandman apply sandman.yaml --context prod --json
   ```

   The plan reports new repositories, pipeline creates/updates, resource
   requirements, and missing secrets without mutating anything or uploading
   data. Apply creates declared repositories and pipelines atomically; a
   second apply against unchanged state is a no-op (`noChanges: true`), and
   concurrent drift, context project mismatches, or missing secrets are
   refused without partial remote state. Existing remote state is not
   deleted.

7. Publish input data explicitly, with the same repository/branch/path shape
   the project's input expects (for the templates, `data/orders.csv` maps to
   `raw@master:orders.csv`; the input glob is `/*.csv`):

   ```sh
   sandman put data/orders.csv raw@master:orders.csv --context prod
   ```

   Use `--context prod` (or `--addr` with `--auth-user` and
   `--auth-password-file`/`SANDMAN_AUTH_*`) for an authenticated remote. `put`
   replaces the destination path in a new immutable commit on the branch;
   history is never rewritten, so reruns and later transfers append commits
   rather than overwriting prior revisions. Do not point `put` at a whole
   project directory or `.sandman/`; upload only declared input/data paths so
   project configuration and local dev files never enter a data repository.
   If an open commit conflicts with a moved branch head, inspect it with
   `sandman commit diff`, then finish/recover it with the commit commands
   rather than forcing history.

8. Verify the remote plane executed on the expected host and produced the
   expected output:

   ```sh
   sandman status sandman.yaml --context prod
   sandman ls raw@master --context prod
   sandman get transform@master:summary.json --context prod
   sandman get transform@master:clean.csv --context prod
   sandman logs <job-id> --context prod
   ```

   A remote `status` should report `status: in-sync` with no failed jobs;
   `ls` should show only the expected data/output paths; and `get`/`logs`
   should match the local dev output. The job manifest records the worker
   identity/labels, resolved image digest, and secret names/environment
   names, never secret values. Contexts, project files, data repositories,
   JSON output, and logs should never contain the password or secret values;
   rotate or revoke a credential if any does.

 ### Operator checklist

- [ ] Copy only portable files to the second checkout: `sandman.yaml`,
  referenced sources, declared `data/` inputs, and secret-free `.sandman/`
  configuration. Leave `.sandman/dev/`, temporary files, and any secret value
  behind.
- [ ] Keep the `sandman.yaml` `name` unchanged; it is the project identity.
- [ ] Confirm `sandman validate sandman.yaml` passes locally.
- [ ] Configure the remote context in `.sandman/contexts.yaml` with a
  `host:port` address, matching `project`, and `authPasswordEnv` or
  `authPasswordFile` (never a literal credential).
- [ ] Create required secret values out of band on the remote plane with
  `sandman secret create <name> <json-file> --context <remote>`; project and
  context files must contain secret names only.
- [ ] Confirm the remote host has the required image and worker placement
  (`sandman nodes --addr <remote>` and `sandman explain pipeline <name>
  --context <remote>`), and that the worker registered with the required
  labels.
- [ ] Preview read-only with `sandman plan sandman.yaml --context <remote>
  --json`; expect no missing secrets and the intended new repos/pipelines.
- [ ] Apply with `sandman apply sandman.yaml --context <remote> --json`; rerun
  and expect `noChanges: true`.
- [ ] Publish only declared data paths with `sandman put ... --context
  <remote>`; verify `ls` shows no `sandman.yaml`, `.sandman/`, or dev state.
- [ ] Verify `sandman status sandman.yaml --context <remote>` is `in-sync`,
  outputs match local dev byte-for-byte, and `get`/`logs`/context/project files
  contain no passwords or secret values.

The bounded automated journey for this workflow is
`TestProjectPortabilityLocalToRemoteJourney` in
`internal/cli/project_portability_test.go`. It covers init/validate/local dev,
a second checkout without `.sandman/dev`, context/auth resolution and local
refusals, secret requirement refusal and out-of-band creation, image/placement
evaluation, deployment preview, explicit data transfer, remote execution and
byte-identical output verification, idempotent reapply, and secret-leakage
checks.

## Workspace and environment bindings

Project commands integrate with the control-plane workspace model (ADR 0013).
The workspace/environment declaration schema, ownership model, implicit
`default/default` scope, adoption/deletion rules, and the identity/RBAC and
multi-tenancy boundary are documented in
[workspace-model.md](../concepts/workspace-model.md); project bindings integrate with
that model through an additive, secret-free project file
`.sandman/workspace.yaml` (`apiVersion: sandman.workspace-bindings/v1`,
`kind: WorkspaceBindings`).

`init` seeds it alongside `.sandman/contexts.yaml` with the project's `dev`
environment bound to the `dev` context. Existing v1 projects without the file
remain valid; `sandman workspace migrate-contexts` generates it from an
existing contexts file.

- `--environment <name>` on `plan`, `apply`, and `status` resolves the
  environment through `.sandman/workspace.yaml` to its bound context. The
  context still owns the address/endpoint and auth; bindings never contain
  credentials. `--context` continues to work and gains additive
  workspace/environment summary metadata when a binding maps that context.
- Supplying both `--context` and `--environment` requires them to resolve to
  the same bound environment/context; otherwise the command fails with
  `conflicting_environment_selection` (`usage_error`, exit `2`) before any
  daemon request.
- The additive context summary (`context` in plan/apply/status JSON) gains
  `workspace`, `environment`, and `environmentSource` (`explicit` or
  `binding`) fields when applicable.
- Applying with a selected environment sends the workspace/environment with
  the deployment request. The control plane verifies the environment exists,
  rejects an environment with deployment bindings that do not reference the
  project (`workspace_project_binding_mismatch`, 409), and assigns created
  repositories and applied pipelines to that environment's exclusive
  ownership. Repositories or pipelines owned by another explicit environment
  conflict (`resource_owned_by_other_environment`, 409).
- Environment declarations then participate in feature behavior: promotion
  policies gate promotion planning/apply, environment quotas join quota
  admission and accounting, environment retention declarations tighten the
  matching jobs/logs/deliveries, and environment health is readable through
  `GET /api/v1/workspaces/{name}/environments/{environment}/health` and
  `sandman workspace health <workspace> <environment>`. Unowned legacy
  resources continue to resolve to the implicit `default/default`
  workspace/environment.
See [workspace-model.md](../concepts/workspace-model.md) for the workspace ownership and
identity/RBAC boundary, [deployment-contexts.md](../reference/deployment-contexts.md) for the
binding file schema and migration commands, and
[quotas.md](../operations/quotas.md), [storage-retention.md](../operations/storage-retention.md),
[promotion.md](promotion.md) for the environment-scoped feature rules.
