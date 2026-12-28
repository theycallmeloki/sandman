# ADR 0013: Explicit project workspaces and environments (dev/staging/prod)

- Status: Proposed (design contract). The workspace/environment model and
  opt-in `rbac` identity implementation now exist (see
  [feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access));
  complete RBAC/authorization coverage and physical tenancy remain deferred.
- Date: 2026-12-19
- Scope: Explicit project workspaces and environments (dev/staging/prod).
- Related: [`0003-project-workflow-ux.md`](0003-project-workflow-ux.md),
  [`0004-dataset-promotion.md`](0004-dataset-promotion.md),
  [`0008-source-connectors.md`](0008-source-connectors.md),
  [`0011-dataset-contracts.md`](0011-dataset-contracts.md),
  [`0012-event-bus.md`](0012-event-bus.md),
  [`../project-definition.md`](../guides/project-definition.md),
  [`../quality-gates.md`](../reference/quality-gates.md),
  [`../quotas.md`](../operations/quotas.md),
  [`../storage-retention.md`](../operations/storage-retention.md),
  [`../capacity-planning.md`](../operations/capacity-planning.md),
  [`../state-ownership.md`](../operations/state-ownership.md),
  [`../security/public-private-boundary.md`](../contributing/public-private-boundary.md),
  [`../security/sandman-threat-model.md`](../concepts/sandman-threat-model.md),
  [`../json-contracts.md`](../reference/json-contracts.md),
  [`workspace.schema.json`](../workspace.schema.json)

## Context

Sandman currently has project-level deployment inputs but no explicit,
control-plane-owned workspace/environment model:

- A `sandman.yaml` project definition declares repositories, inputs, images,
  resources, secret references, and pipelines. Applying it creates pipelines,
  repositories, and deployment outcomes keyed idempotently by project name;
  each pipeline record carries `Pipeline.Project`. Quotas are configured per
  fleet/project/pipeline scope (`quotas`), while job scratch/log/delivery
  retention is daemon-wide flags/environment variables, storage attribution is
  derived per repository/pipeline, health is daemon-wide, and quality/
  promotion validation policies are per-pipeline/request.
- `.sandman/contexts.yaml` (`apiVersion: sandman.contexts/v1`) is a
  client-side, secret-free endpoint/auth map (`dev`, `prod`, custom names)
  read by `plan`/`apply`/`status --context`. It validates that `context.project`
  matches the project file name and points clients at a daemon address with
  auth resolved at use time. Deployment contexts are deliberately separate from
  [context packs](../guides/context-packs.md).
- `.sandman/template.json` and the [project templates](../reference/templates.md)
  scaffold a project, seed a local `dev` context, and record template metadata
  in a project-local directory. The templates are offline and have no
  workspace concept on the daemon.
- `sandman dev` starts an isolated local daemon/worker with `.sandman/dev/`
  state, disables host auth inside loopback isolation, and applies the project
  there. There is no way to say "these repositories, pipelines, deployments,
  config, policies, quotas, retention, attribution tags, and health scope
  belong to the dev environment of workspace X", nor a server-side boundary
  to authorize or report per environment.

Groups running dev, staging, and production need explicit ownership and
isolation: clear resource ownership, environment-scoped policy/quota/retention
behavior, attribution for usage/cost, environment health views, and a security
boundary. They also need a migration path that does not break existing
`contexts.yaml`, seeded templates, project apply idempotency, or single-admin
daemon installs.

This ADR defines the workspace/environment model, its JSON Schema, the state
and compatibility model, migration from contexts and templates, and the RBAC
boundary. The workspace/environment core is implemented (see
[workspace-model.md](../concepts/workspace-model.md)); the complete RBAC and
tenant boundary remains deferred, with an opt-in `rbac` implementation and
partial route authorization recorded in
[feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access).

## Decision

### 1. Workspace and environment model

A **workspace** is an explicit ownership and authorization boundary on one
control plane (daemon). An **environment** is a named operational slice inside
a workspace (conventionally `dev`, `staging`, `prod`, plus custom names) that
owns resources, runtime configuration, policies, quotas, retention,
attribution, and health scope.

A workspace definition is strict JSON/YAML validated by
[`workspace.schema.json`](../workspace.schema.json)
(`apiVersion: sandman.workspaces/v1`, `kind: Workspace`). Representative
document:

```yaml
apiVersion: sandman.workspaces/v1
kind: Workspace
name: ml-platform
displayName: ML Platform
description: Document pipeline dev/staging/prod ownership
defaultEnvironment: dev
environments:
  dev:
    kind: development
    repos: [documents-raw, extract, normalize]
    pipelines: [extract, normalize]
    deployments:
      - name: docs-extract-dev
        project: docs-extract
    config:
      defaultOutputBranch: master
      placementLabels: [cpu]
      variables:
        LOG_LEVEL: debug
    policies:
      promotion:
        validationPolicy: advisory
        allowOverride: true
      contracts:
        enforcement: advisory
    quotas:
      enabled: true
      defaultAdmission: queue
      limits:
        cpuMillis: 8000
        memoryBytes: 17179869184
        concurrency: 8
    retention:
      jobScratch: 24h
      logs: 24h
      events:
        maxAge: 72h
    attribution:
      owner: data-platform
      team: docs
      costCenter: "CC-1042"
      labels:
        env: dev
    health:
      enabled: true
      owner: docs-oncall
      queueAgeWarningSeconds: 300
      checkDiskPressure: false
  staging:
    kind: staging
    repos: [documents-raw, extract, normalize, chunk, embed]
    pipelines: [extract, normalize, chunk, embed]
    deployments:
      - name: docs-pipeline-staging
        project: docs-staging
    policies:
      promotion:
        validationPolicy: require
      contracts:
        enforcement: enforce
    quotas:
      enabled: true
      defaultAdmission: refuse
      limits:
        cpuMillis: 16000
        memoryBytes: 34359738368
        concurrency: 16
        gpus: 1
    attribution:
      owner: data-platform
      team: docs
      costCenter: "CC-1042"
  prod:
    kind: production
    repos: [documents-raw, extract, normalize, chunk, embed, search-index]
    pipelines: [extract, normalize, chunk, embed, search-index, search-api]
    deployments:
      - name: docs-pipeline-prod
        project: docs-prod
    policies:
      promotion:
        validationPolicy: require
        allowOverride: false
        requireContracts: true
      branches:
        protectedBranches: [master, production]
    quotas:
      enabled: true
      defaultAdmission: refuse
      limits:
        cpuMillis: 32000
        memoryBytes: 68719476736
        concurrency: 32
        gpus: 2
    retention:
      logs: 720h
      events:
        maxAge: 720h
    attribution:
      owner: data-platform
      team: docs
      costCenter: "CC-1042"
    health:
      enabled: true
      owner: docs-oncall
      queueAgeWarningSeconds: 600
      queueAgeCriticalSeconds: 1800
```

Model rules:

- **Strict validation.** Unknown fields, duplicate environment/deployment
  names, invalid safe names/branch names/durations, negative quota/limit
  values, invalid label keys, literal credential-looking config variables, and
  `defaultEnvironment` not present in `environments` are validation errors.
  Workspace documents are declarative data; health status is never embedded
  as configured state.
- **Standard names are conventional, kinds are explicit.** `dev`/`staging`/
  `prod` are not magical reserved names; their `kind` (`development`,
  `staging`, `production`, `custom`) determines policy expectations such as
  default alerting. Arbitrary custom environment names are allowed.
- **Resource ownership is exclusive in v1.** Each repository and pipeline
  owned by an environment is listed in that environment's `repos`/
  `pipelines` (or deployment `repos`/`pipelines`) and is owned by exactly one
  environment in the workspace. Repository/pipeline names remain
  daemon-global in v1 (the HTTP routes and store are name-addressed), so
  ownership is recorded in a validated ownership index rather than by
  renaming resources. Conflicts are rejected (`resource_owned_by_other_environment`,
  409), not silently reassigned. A deployment `name` is unique within the
  workspace; its `project` must exist or be created by the applying project;
  omitted deployment `pipelines`/`repos` default to all resources applied by
  that project. A pipeline's implicit output repository belongs to the same
  owner as the pipeline.
- **Workspaces are local to one control plane.** Resources actually live in
  that daemon's store/state. A logical project spanning dev (local daemon),
  staging, and prod (remote daemons) has a corresponding workspace record in
  each control plane (same workspace name may be materialized on each, with
  the environment subset relevant to that plane). Cross-daemon resource
  references and cross-daemon promotion are not added by this ADR; promotion
  remains same-repository/same-control-plane per ADR 0004. The project-side
  binding file (§3) maps environment names to contexts/control planes.
- **Owned resources and derived behavior:** ownership is inherited:
  - pipelines inherit environment policy/config/quotas; jobs inherit their
    pipeline's owner;
  - repositories/commits inherit ownership from repository ownership; commits
    produced by owned pipelines use pipeline owner;
  - deployments inherit environment config/policy/attribution and their
    project's resources must be assigned consistently;
  - quota admission/reservation accounting resolves scopes
    workspace→environment→project→pipeline (precedence pipeline > project >
    environment > workspace > fleet overrides, consistent with existing quota
    override priority rules);
  - retention plans/apply filter categories to resources owned by the
    environment/workspace (see §5);
  - storage/usage attribution groups existing repository/pipeline/storage
    attribution and job/commit usage by workspace/environment plus
    attribution tags; job cost/usage metrics resolve their owner when visible
    so reports can be scoped;
  - health is derived read-only per environment (§5).
- **Runtime config is non-secret and typed.** `config` supports typed fields
  (`defaultOutputBranch`, `placementLabels`, `variables`, `annotations`) with
  the same secret-value rejection used by project/context validation; secret
  values never appear in workspace documents. Secrets remain in the daemon
  secret store; pipelines/connectors reference secret names, and resolver
  enforcement ties references to the owning workspace (§9).

### 2. Environment ownership of config, policies, quotas, retention, attribution, and health

Each environment owns:

| Area | Declared in workspace | Enforcement/read behavior |
| --- | --- | --- |
| `repos`, `pipelines`, `deployments` | Explicit lists/objects | Validated exclusive ownership index; deployed resources created by `sandman apply` are assigned to the target environment; unowned legacy resources resolve to implicit default workspace/environment. |
| `config` | Non-secret runtime defaults (`defaultOutputBranch`, `placementLabels`, `variables`/`annotations`) | Applied only where a pipeline/request does not define an explicit value; precedence explicit pipeline/request > environment > daemon default. |
| `policies` | `promotion` (`validationPolicy`, `allowEmpty`, `allowOverride`, `requireContracts`), `contracts.enforcement`, `quality`, `branches.protectedBranches`/`allowDirectPushes`, `jobs.allowManualRun/Stop` | Enforced server-side before mutations. Request-level promotion policy may be stricter; `allowOverride` gates audited overrides for `require`/`requireContracts`; protected branches reject direct retarget/delete except guarded promotion/rollback (and workspace-owner override if policy allows). |
| `quotas` | `enabled`, `defaultAdmission`, `limits` (cpu/memory/disk/concurrency/GPUs), `overrides` (workspace/environment/project/pipeline) | Merged into the daemon quota manager as environment-scoped scopes. Existing `GET /api/v1/quotas` remains compatible (fleet/project/pipeline views preserved); new environment/workspace scopes and status fields are additive. Admission decisions record scope/owner; usage reconciles active reservations by owner. |
| `retention` | `jobScratch`, `jobViews`, `logs`, `terminalDeliveries`, `events` (`maxAge`/`maxBytes`/`deliveryRetention`), `contractEvaluations` | Effective retention = most specific environment policy bounded by daemon maximums (environment may tighten or extend up to daemon caps; daemon caps/global flags remain the safety ceiling). Retention plan/apply categories filter to resources owned by the scope; protecting repositories/commit evidence/publication deliveries remains unchanged. Events retention follows ADR 0012. |
| `attribution` | `owner`, `team`, `costCenter`, `budget`, `labels` | Inherited by jobs/commits/storage/event scope where no more specific attribution exists. Reported in scoped attribution/usage/cost views (storage attribution remains additive; usage/cost uses job/manifest resource and process-time evidence; unknown is explicit). |
| `health` | `enabled`, `owner`, `runbook`, alert thresholds, `checkDiskPressure` | Health status `GET /api/v1/workspaces/{workspace}/environments/{env}/health` is a read-only derived view over the existing health components filtered by ownership: pipeline states, job queue/failures, deliveries, quota waiters/refusals, disk/state pressure, event log/delivery backlog, and environment/policy warnings. Missing/unknown capacity stays unknown, never zero; no thresholds means daemon defaults plus informational status. |

Effective ownership lookup for legacy/unowned resources resolves to the implicit
workspace `default` and environment `default` (§4) so existing behavior is
unchanged until a resource is explicitly adopted.

### 3. Project-side environment bindings and migration from contexts/templates

`.sandman/contexts.yaml` remains a client-side endpoint/auth map and is not
replaced in place. Add an additive project-local binding file
`.sandman/workspace.yaml` (seeded by updated templates, created by migration)
that maps each logical environment to a context name and workspace/environment
names:

```yaml
apiVersion: sandman.workspace-bindings/v1
kind: WorkspaceBindings
workspace: ml-platform
environments:
  dev:
    context: dev
  staging:
    context: staging
  prod:
    context: prod
```

Rules:

- `context` references an entry in `.sandman/contexts.yaml` (or the explicit
  `--contexts-file`); it never copies credentials or values into the binding
  file. The binding's `workspace`/environment names select the target
  workspace and environment on that context's control plane.
- Contexts not referenced by bindings stay usable for legacy `--context`
  flows. Environment selection on the CLI is `--environment <name>` (or
  `--context <name>` for legacy). If both `--context` and `--environment` are
  supplied, they must resolve to the same bound context/environment or the
  command fails with `conflicting_environment_selection` (usage error).
  Precedence is explicit `--environment` > explicit `--context` (resolved
  through bindings when present) > workspace default environment binding >
  legacy context/daemon default.
- When a context's `project` is present it must still match the project file
  name (existing rule); workspace binding selects a workspace whose name may
  differ from the project name, but the deployment/project name remains the
  `project` field on applied resources and the environment's deployment
  binding must reference that project or creation is refused with
  `workspace_project_binding_mismatch`.
- Endpoint addresses and auth sources stay in contexts/CLI flags/env; the
  daemon workspace document never stores addresses or credentials. `sandman
  dev` binds its local loopback session to workspace `<project>` environment
  `dev` when initializing dev state, or the implicit default workspace for
  legacy projects; it never uploads sample data to non-dev environments.

**Migration from existing contexts and templates** is additive, explicit,
idempotent, and non-destructive:

1. **Daemon state migration (`workspaces-v1`, versioned framework).** On
   upgrade/startup, a versioned migration creates implicit workspace `default`
   (env `default`, kind `custom`) and the ownership index; all existing
   repositories, pipelines, deployments, quota config, retention settings,
   attribution defaults, and health scope remain owned by
   `default/default`. No existing records are rewritten except additive
   workspace/environment ownership metadata where needed by readers; legacy
   readers that omit fields continue to resolve to `default/default`. Pipeline
   `Project` fields, deployment outcome keys, and quota project scopes keep
   working unchanged. Migration is idempotent, recorded in the metadata
   registry, refuses newer unknown state, and is covered by backup/restore
   and reset semantics (new authoritative state root `workspaces/`, backup
   included, reset wipes, GC protected; declared via `internal/stateinventory`
   and generated docs when implemented).
2. **Adopting legacy resources.** `sandman workspace plan/adopt` can move
   ownership of existing resources from `default/default` to an explicit
   workspace/environment in an idempotent transaction (with preconditions and
   audit). Moving ownership never moves repository data or retargets branches;
   it updates the ownership/access index atomically and verifies no conflicting
   owner exists. Destructive delete of the implicit `default` workspace is
   refused; explicit workspaces can be deleted only when empty or with an
   explicit owner-confirmed detach policy that never deletes data implicitly.
3. **Contexts → workspace bindings.** `sandman workspace migrate-contexts
   [sandman.yaml] [--dry-run] [--json]` reads `.sandman/contexts.yaml` (and
   optional existing `.sandman/workspace.yaml`) and produces a plan mapping
   context names to environments: standard names `dev`/`staging`/`prod` map
   to those environment names/kinds; custom context names map to custom
   environments with the same name unless `--environment-map old=new` is
   supplied. The workspace name defaults to the project name or `--workspace`.
   Applying creates/updates `.sandman/workspace.yaml` atomically (only if
   absent unless `--force`; contexts file itself is never rewritten), and can
   apply the workspace to each bound control plane only when explicitly
   requested (`--apply` with idempotency key; dry-run default). Conflicts
   (duplicate mapped environments, context project mismatch, existing binding
   for a different workspace) are deterministic diagnostics and write nothing.
   On daemons where target workspace doesn't exist, `--apply` creates it with
   empty environment ownership; project `apply` then assigns deployed
   pipelines/repos to that environment (rejecting ownership conflicts). Reruns
   are idempotent and report unchanged.
4. **Templates.** Template manifest schema remains compatible (additive fields
   in `template.json` if needed); updated `sandman init` templates seed
   `.sandman/workspace.yaml` alongside `.sandman/contexts.yaml` with a single
   `dev` environment binding and workspace = project name. Template
   `sampleData` and `primaryPipeline` continue to belong to the project/dev
   binding; they are never applied to staging/prod. Existing v1 template
   projects do not need regeneration: `migrate-contexts` creates the binding
   from the seeded dev context, and `.sandman/template.json` stays valid and
   byte-stable. `sandman dev` remains isolated and offline; it never requires
   a pre-existing server workspace (it creates the implicit dev workspace
   locally) and never writes remote workspace state.
5. **Compatibility/deprecation.** `apiVersion: sandman.contexts/v1` continues
   to validate and work; new clients may emit a warning when a project has no
   workspace binding, never an error. Contexts are not removed in this
   design. JSON CLI outputs remain schema version 1 with additive
   `workspace`/`environment` fields (name, kind, source: explicit|binding|
   default) and existing fields preserved; `context` remains present for
   legacy clients.

### 4. Durable state and APIs

Workspace definitions, ownership index, and RBAC bindings live under a new
authoritative state root `workspaces/` (`workspaces/<name>.json`,
`workspaces/ownership.json`, `workspaces/access.json`) and use the existing
versioned metadata migration framework. Definitions are immutable-versioned
like contracts: applying identical content is idempotent; changed content
creates a new workspace version/record with audit; ownership changes are
validated against conflicts. Per-environment runtime derived status is not
persisted.

Representative endpoints (schema version 1, strict JSON bodies, common error
envelope, all reads GET-only; errors include 409 ownership/version conflicts
and 403/404 per §6):

| Endpoint | Purpose |
| --- | --- |
| `GET /api/v1/workspaces`, `GET /api/v1/workspaces/{name}` | List/inspect workspace definitions, environments, ownership, and effective policy summary. |
| `PUT /api/v1/workspaces/{name}` | Validate and apply a workspace definition (idempotent by canonical hash; optional idempotency key; ownership conflict checks). |
| `DELETE /api/v1/workspaces/{name}` | Delete empty explicit workspace only (implicit default refused); audited. |
| `POST /api/v1/workspaces/{name}/adopt` | Transactional ownership assignment with expected prior owner/preconditions. |
| `GET /api/v1/workspaces/{name}/environments/{env}` | Environment detail: owned resources, effective config/policies/quotas/retention/attribution/health summary. |
| `GET /api/v1/workspaces/{name}/environments/{env}/health` | Derived read-only environment health report (existing health fields plus scope/ownership and event backlog). |
| `GET /api/v1/workspaces/{name}/environments/{env}/attribution` | Usage/storage attribution grouped for the environment with explicit unknown/unattributed buckets. |
| `GET/PUT /api/v1/workspaces/{name}/access` | RBAC role bindings (owner/admin only; secrets/credentials never returned). |

CLI counterparts: `sandman workspace validate|plan|apply|status|show|adopt`,
`sandman workspace migrate-contexts`, `sandman workspace access ...`;
project commands `plan`/`apply`/`status` gain optional `--environment` and
report additive `workspace`/`environment` context summaries (redacted, like
the existing context summary). Existing commands/endpoints and JSON fields
remain valid. Workspace/environment config and ownership changes emit events
per ADR 0012 where applicable (`workspace.*`/`environment.*` may be additive
registry entries; v1 catalog additions are explicit).

### 5. Quotas, retention, attribution, and health integration details

- **Quotas:** effective limits resolve from existing fleet/project/pipeline
  config plus environment/workspace scopes. Precedence follows existing
  override rules (priority, then more specific scope pipeline > project >
  environment > workspace > fleet), with environment policies bounded by
  daemon/fleet maximums. Admission decisions persist scope, owner, and
  requested limits; queue-mode waiters resolve ownership the same way.
  Existing quota config/status documents remain readable; additions are
  additive maps/entries keyed by workspace/environment.
- **Retention:** environment overrides apply only to resources owned by that
  environment; a global planner can still show all categories. Environment
  values are validated against daemon maximums/disabled-policy rules; broad
  evidence protections (job records/manifests, commit records, branches,
  pending deliveries, contract definitions/bindings, promotion audit, event
  log floor semantics) never weaken. `events` retention validates with ADR
  0012 bounds and protection-floor interactions.
- **Attribution:** storage attribution (`byRepository`, `byPipeline`,
  unattributed totals) remains exact and reconciles; new scoped views add
  workspace/environment grouping and inheritance from `attribution` tags.
  Job/usage/cost attribution uses durable job/manifest resource and duration
  evidence with missing data reported explicitly (unknown/unattributed), never
  estimated as zero. Budget values are declarative metadata; budget alerts,
  if added later, are health/notification policy, not silently enforced
  billing.
- **Health:** derived environment health reuses `client.HealthReport`
  components where possible and adds owner/scope metadata, filtered counts,
  and de-duplicated alert entries with stable IDs (`<environment>/<alert>`).
  It never includes secret values, host paths, or other environments'
  resources. Unknown capacity/health inputs remain explicitly unknown.

### 6. RBAC boundary

At design time the daemon had one global HTTP Basic Auth credential
(all-or-nothing on the API, MCP, and dashboard), an optional worker token for
worker endpoints, and trusted-LAN default-off behavior. The opt-in `rbac`
implementation adds explicit auth modes, local/service principals, scoped
role bindings, hashed tokens, in-memory sessions/OIDC, and 401/403/404
semantics on wired routes while preserving `disabled`/`legacy-basic`
compatibility; complete route authorization and tenancy remain deferred
([authentication.md](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional),
[feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access)).

**Principals and roles.**

- Principals: `operator` (interactive user), `service` (token/account for
  SDK/CI/integration), `worker` (worker-token principal; infrastructure, not a
  workspace member), `system` (daemon reconcilers). The opt-in `rbac`
  implementation provides local/service principals, hashed scoped service and
  session tokens, in-memory local/OIDC sessions, and OIDC provider
  configuration as recorded in
  [ADR 0016](0016-multiuser-sessions-oidc.md) and
  [feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access).
  Forward-proxy identity remains an additive future authentication method;
  this ADR fixes the authorization boundary, not a specific IdP.
- Roles: `owner` (workspace config, environments, ownership, RBAC, delete),
  `admin` (manage resources/policies/quotas/retention/contracts/events
  subscriptions and promotions), `editor` (create/update pipelines, commits,
  contracts, bindings, run jobs, promote), `operator` (start/stop/cancel jobs,
  run jobs, retry deliveries/dead letters; no definition changes), `viewer`
  (read-only). Role bindings attach a principal to a workspace and optionally
  narrow to environments; an environment-scoped grant cannot grant
  workspace-level actions.
- Permission matrix (enforced server-side, deny by default when auth is
  configured):
  - read APIs (GET datasets, jobs, logs, events, workspace/environment views)
    require `viewer` (or higher) on the owning workspace/environment;
  - mutating mutations (PUT/POST/DELETE repos/commits/branches/tags/pipelines/
    projects/contracts/connectors/backfills, job run/stop/cancel, promotion
    plan/apply/rollback, subscription management, quota/retention updates)
    require the corresponding `editor`/`operator`/`admin` permission;
  - workspace/environment/ownership/policy/RBAC changes require `owner` (or
    `admin` for non-RBAC policy changes if explicitly granted);
  - secret **name** listing/creation/deletion is workspace-admin scoped; secret
    values remain write-only/never returned, and a pipeline/connector in
    workspace A may reference only secrets owned by workspace A (resolved at
    execution/delivery time; cross-workspace reference refused).
  - Worker principals are not subject to workspace RBAC on exec/register
    endpoints (they authenticate with the worker token); worker execution is
    a fleet trust boundary, not a tenant isolation boundary—operators must not
    attach untrusted workers that would host sensitive workspaces without
    host-level isolation. This limitation is explicit, not implied by
    workspace RBAC.
- **Boundary enforcement:**
  - Workspace is the authorization boundary; environment narrows permissions.
    Routes resolve resource ownership from the durable ownership index before
    authorization and check the required role/permission.
  - Requests without configured authentication preserve today's trusted-LAN
    behavior (all operations allowed, actor recorded as `anonymous`/configured
    default) for backward compatibility; **when auth is configured**, missing
    or invalid credentials return 401 `unauthorized`, authenticated requests
    lacking the required permission in the workspace return 403 `forbidden`
    (new additive error code), and resources in another workspace the
    principal cannot view return 404 `not_found` to avoid existence
    enumeration. Existing `unauthorized` 401 behavior is unchanged.
  - Cross-workspace operations (reads, promotion, event replay, secret
    resolution, subscription filters/targets, workspace config references) are
    denied unless the principal has explicit grants on both workspaces and the
    operation itself is workspace-scoped; v1 promotion/contracts/events do not
    cross workspace boundaries. A workspace-scoped service token cannot read
    or replay another workspace's events or cursors; cursors also encode log
    identity and are not an authorization bypass.
  - Audit records add actor/principal, workspace, environment, and action
    outcome (redacted, no bodies/secrets); denied requests are audited without
    echoing credentials. Event bus events carry actor identity only (never
    credentials) and are filtered by workspace permissions.
  - Existing single-credential Basic Auth installs continue to work: the
    configured credential maps to a built-in principal with `owner` role on
    all workspaces (and admin on implicit default), so upgrading does not lock
    operators out. Operators can create narrower service tokens/principals and
    then rotate the global credential. Auth-disabled mode remains explicit and
    documented as trusted-LAN/full-access.
  - RBAC does not weaken existing invariants: promotion preconditions,
    idempotency, secret redaction, worker token separation, and audit remain
    enforced regardless of role; owner override paths are audited and bounded
    by environment policy (`allowOverride`), not a blanket bypass.

### 7. Security, bounds, and compatibility

- Workspace definitions are untrusted input: strict parse, size bounds
  (document size, component/array counts, label/value lengths), safe names,
  no secret values/literal credentials, no path traversal, no endpoint/URL
  fields in server workspace documents (contexts/connectors own endpoints and
  secret refs).
- Health/attribution/quota/retention responses redact secrets and never leak
  cross-workspace data or host paths; unknown/unattributed values are explicit.
- Compatibility: legacy single-namespace resources/readers map to implicit
  `default/default`; existing `contexts.yaml` v1, template manifests,
  project apply/idempotency, promotion/quality/contract/event contracts remain
  valid. Additive JSON fields at schema version 1 are allowed; removing or
  renaming fields or making auth mandatory by default requires a new schema
  version and release note.
- New state root `workspaces/` and any access/token material must be declared
  in `internal/stateinventory` (tokens hashed, never backed up in plaintext if
  separate secret material; backup/reset/retention/GC behavior documented via
  the generator) and registered in `internal/migrations`. Credential values
  are excluded from backups/events/audit, consistent with `secrets/`.

### 8. Migration procedure (operator view)

1. Upgrade daemon; `workspaces-v1` migration creates implicit `default` and
   ownership mapping. Existing projects/contexts continue to apply unchanged.
2. Run `sandman workspace migrate-contexts --dry-run --json`; review the
   planned workspace/environments and conflicts.
3. Apply the binding file (and optionally create/adopt the workspace on each
   target daemon with `--apply` + idempotency key).
4. Apply project definitions with `--environment <name>` (or continue using
   `--context`; bindings resolve it). Verify `workspace status`, environment
   health, quotas, retention plan, and attribution.
5. Rotate service credentials/principals if enabling scoped RBAC; existing
   Basic Auth remains full-access owner for compatibility.

Rollback: before adopting resources, deleting the explicit workspace/binding
returns to legacy behavior; ownership adoption can be reversed with the same
guarded transaction while no conflicting owner exists. Data, commits, and
refs are never moved or deleted by workspace metadata rollback.

### 9. Implementation test matrix (acceptance sketch)

- Schema/validator: strict fields, kinds/names/branch/duration/quota ranges,
  deployment/project consistency, default environment exists, secret-like
  config variable rejection, bounded diagnostics.
- Ownership: exclusive owner conflicts, implicit default mapping, adoption
  transaction preconditions/idempotency/rollback, pipeline→job/repo inheritance,
  deployment assignment, legacy reader compatibility.
- Context/template migration: contexts v1 parse/reject unchanged; dry-run/apply
  idempotency, no context rewrite, conflict diagnostics, template v1 projects
  migrate without file rewrites, `sandman dev` isolation unchanged, `--context`
  + `--environment` conflict/precedence, no secrets in binding/workspace JSON.
- Policy/quota/retention/attribution/health: environment-scoped precedence and
  bounds, quota admission/usage ownership, retention plan/apply filtering with
  protected evidence/events, storage attribution reconciliation and explicit
  unattributed/unknown, environment health filtering and alert ownership.
- RBAC: auth-disabled compatibility, Basic Auth owner mapping, 401/403/404
  boundary rules, cross-workspace read/replay/secret/promotion denial, service
  token scoping/revocation, audit actor/scope redaction, worker-token boundary
  unchanged.
- Backup/restore/reset/migration: `workspaces/` included, reset wipes, newer
  version refused, backup restore preserves ownership/RBAC, event cursor epoch
  behavior on reset.
