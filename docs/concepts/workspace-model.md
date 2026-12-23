# Workspaces, environments, ownership, and the identity/RBAC boundary

Status: Stable — current implementation contract for the workspace/environment
ownership model merged from [ADR 0013](../adr/0013-workspace-environments.md); a
bounded, opt-in `rbac` identity/session/OIDC slice and partial route
authorization are implemented (see [feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access) and
[ADR 0016](../adr/0016-multiuser-sessions-oidc.md)); complete route
authorization, physical multi-tenancy, daemon TLS, and full qualification
remain deferred. See
[Identity, RBAC, and multi-tenancy boundary](#identity-rbac-and-multi-tenancy-boundary).

This document is the single entry point for:

- what a workspace and its environments declare and own;
- how resource ownership is assigned, resolved, moved, and protected;
- how project files bind logical environments to contexts;
- which environment declarations are enforced by runtime features today;
- what the workspace model does **not** provide in the way of authentication,
  authorization, or tenant isolation.

Related contracts:
[project-definition.md](../guides/project-definition.md),
[deployment-contexts.md](../reference/deployment-contexts.md),
[local-workflows.md](../getting-started/local-workflows.md),
[quickstart.md](../getting-started/quickstart.md),
[quotas.md](../operations/quotas.md),
[storage-retention.md](../operations/storage-retention.md),
[promotion.md](../guides/promotion.md),
[runbook-operations.md](../operations/runbook-operations.md),
[state-ownership.md](../operations/state-ownership.md),
[migrations.md](../operations/migrations.md),
[workspace.schema.json](../workspace.schema.json), and
[threat model](sandman-threat-model.md).

## Status at a glance

| Area | Status | Contract |
| --- | --- | --- |
| Workspace/environment definition schema (`sandman.workspaces/v1`) | **Implemented** — strict offline/online validation, canonical hash, versioned records | This document, [workspace.schema.json](../workspace.schema.json) |
| Exclusive repository/pipeline/deployment ownership index | **Implemented** — explicit owners, implicit `default/default`, adoption, delete protection | This document, [state-ownership.md](../operations/state-ownership.md) |
| Project `.sandman/workspace.yaml` bindings and `--environment` selection | **Implemented** — contexts keep endpoints/auth; bindings are secret-free | [deployment-contexts.md](../reference/deployment-contexts.md), [quickstart.md](../getting-started/quickstart.md) |
| Environment-scoped promotion policies, branch protection, quotas, retention, health | **Implemented** within the listed feature boundaries | [promotion.md](../guides/promotion.md), [quotas.md](../operations/quotas.md), [storage-retention.md](../operations/storage-retention.md), this document |
| Declarative environment config, attribution/budget, contracts/quality/jobs policies | **Declared and validated only** — no runtime consumption yet | This document |
| Per-principal identity, roles, role bindings, scoped service tokens, local/OIDC sessions, invitations/lifecycle, security audit | **Implemented as a bounded, opt-in `rbac` slice** — local operator principals, token-only service accounts, hashed service tokens, scoped role bindings, in-memory sessions, OIDC authorization-code+PKCE providers, invites/lifecycle/identity links, value-free security audit; **not** full coverage or production qualification | [authentication](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional), [ADR 0015](../adr/0015-project-scoped-identity-and-access.md), [ADR 0016](../adr/0016-multiuser-sessions-oidc.md), [feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access) |
| Workspace/environment authorization enforcement (403/404 boundary, cross-workspace denial, `workspaces/access.json`, `/access` endpoint) | **Partially implemented** — role bindings, access API, and 401/403/404 checks exist on wired routes; complete route inventory and REST/MCP/dashboard/SSE parity remain deferred | [feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access), [authentication](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional) |
| Multi-tenant isolation (data, secrets, jobs, workers, network, storage) | **Deferred design** — not implemented | This document, [threat model](sandman-threat-model.md) |

## Workspace and environment model

A workspace is a named, versioned declaration of one or more environments on
a single control plane. A workspace definition is strict JSON or YAML with
`apiVersion: sandman.workspaces/v1` and `kind: Workspace`; the full field
reference and bounds are mirrored in
[workspace.schema.json](../workspace.schema.json).

```yaml
apiVersion: sandman.workspaces/v1
kind: Workspace
name: ml-platform
defaultEnvironment: dev
environments:
  dev:
    kind: development
    repos: [raw]
    pipelines: [transform]
    deployments:
      - name: ml-platform-dev
        project: ml-platform
  prod:
    kind: production
    repos: [raw]
    pipelines: [transform]
    policies:
      promotion:
        validationPolicy: require
        allowOverride: false
    health:
      owner: platform-on-call
```

Environments:

- are named safe names (`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`) with an explicit
  `kind` of `development`, `staging`, `production`, or `custom`;
- declare owned `repos`, `pipelines`, and `deployments`;
- may declare non-secret `config` (`defaultOutputBranch`, `placementLabels`,
  `variables`, `annotations`), `policies` (promotion, contracts, quality,
  branches, jobs), `quotas`, `retention`, `attribution` (including an optional
  budget), and `health` scope/thresholds;
- declare `deployments` that bind a named deployment to a project definition
  name, optionally narrowing `pipelines`/`repos`.

Validation is strict and bounded:

- definitions are capped at 4 MiB; environments at 64; repo/pipeline/deployment
  lists at 1000; labels/annotations at 64 entries; durations must be
  non-negative Go durations; names, branches, quota limits, and admission
  modes are range checked;
- unknown fields, duplicate YAML keys, unsupported `apiVersion`/`kind`, and
  secret-like `config.variables` names or values (`password`, `token`,
  `secret`, `credential`, API-key shapes, `-----BEGIN`, `Bearer `, etc.) are
  rejected; workspace documents have no endpoint/auth fields and must not
  carry addresses or credentials (contexts/connectors own those);
- a resource may be owned by at most one environment in the workspace, and
  deployment `name`s are unique across the workspace;
- `defaultEnvironment`, when set, must name a declared environment. It is
  recorded and displayed metadata; project CLI selection uses explicit
  `--environment`/binding resolution rather than the workspace default.

Persisted state lives under `<state>/workspaces/`:

- `workspaces/<name>.json` — versioned workspace record with `contentHash`,
  `version` timestamps, and the normalized definition; identical content is
  idempotent, changed content advances the version;
- `workspaces/ownership.json` — the exclusive ownership index for
  repositories, pipelines, and deployments;
- `workspaces/access.json` — scoped role bindings used in opt-in `rbac` mode
  (principals, tokens, providers, invites, and OIDC links live under
  `<state>/identity/`; see [feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access)).

The `workspaces-v1` migration creates the implicit `default` workspace and
ownership index so upgraded daemons resolve legacy resources unchanged
([migrations.md](../operations/migrations.md)). Both files are included in backups, wiped on
reset, protected from GC, and otherwise retained as operator-managed state
([state-ownership.md](../operations/state-ownership.md)). State written by a newer schema
version is refused.

## Ownership model

Ownership answers one question: **which workspace/environment owns this
repository, pipeline, or deployment?** It is metadata and operational scope,
not an access-control principal.

### Exclusive ownership and the implicit default

- Explicit owners are workspace/environment pairs. A repository, pipeline, or
  deployment has at most one owner across explicit environments; attempting to
  claim a resource already owned by another explicit environment fails with
  `resource_owned_by_other_environment` (HTTP 409).
- Resources with no explicit ownership, including resources created before
  the workspace migration, resolve to the implicit workspace `default` and
  environment `default` (`default/default`). Reads also treat unknown legacy
  names as `default/default`; `sandman workspace owner <kind> <name>` reports
  whether an owner is explicit or implicit.
- The implicit `default` workspace cannot be deleted
  (`default_workspace_protected`, 409).
- An explicit workspace may reclaim resources currently mapped to
  `default/default`; this is how project applies and workspace declarations
  adopt existing legacy resources without breaking backward compatibility.

Applying a workspace definition derives ownership from its environment lists
(including deployment `repos`/`pipelines`), removes the workspace's previous
ownership entries, and writes the definition and index under the workspace
state lock. A resource dropped from the declaration is released back to the
implicit `default/default` scope unless it is claimed elsewhere.

### Project deployment assignment

- `sandman apply <project> --environment <name>` resolution goes through the
  project's `.sandman/workspace.yaml` binding. Applying with a selected
  environment sends the workspace/environment on the deployment request.
- The control plane verifies that the workspace and environment exist. If the
  target environment declares deployment bindings and none references the
  project, the apply is refused with `workspace_project_binding_mismatch`
  (409) before mutation.
- A finished deployment assigns its declared/created repositories and applied
  pipelines to the target environment in the workspace definition and
  ownership index. A repository or pipeline already owned by another explicit
  environment is refused with `resource_owned_by_other_environment` (409).
  Ownership assignment never moves repository data or retargets branches.
- Legacy projects and deployments that omit workspace/environment continue to
  operate in `default/default` with unchanged behavior.

### Adoption and deletion

- `sandman workspace adopt <workspace> --environment <env> [--repo ...]
  [--pipeline ...] [--deployment ...]` moves existing resources' ownership to
  an explicit environment. It is idempotent, requires at least one resource,
  accepts optional `--from-workspace`/`--from-environment` preconditions
  (`ownership_precondition_failed`, 409), detaches the resources from their
  previous workspace definition, and never moves repository data, commits, or
  branches. Conflicting claims are refused with 409.
- `sandman workspace delete <name>` deletes an empty explicit workspace only.
  A non-empty workspace is refused with `workspace_not_empty` (409) unless
  `--detach` (`?detach=1`) is passed, which releases its ownership entries
  back to the implicit default without deleting repositories, pipelines, or
  their data.

## Project bindings, contexts, and environment selection

`.sandman/workspace.yaml` (`apiVersion: sandman.workspace-bindings/v1`,
`kind: WorkspaceBindings`) is an additive, secret-free project file mapping
logical environments to deployment contexts:

```yaml
apiVersion: sandman.workspace-bindings/v1
kind: WorkspaceBindings
workspace: python-etl-demo
environments:
  dev:
    context: dev
  prod:
    context: prod
```

- Bindings never contain addresses, credentials, or endpoint configuration.
  `.sandman/contexts.yaml` remains the single source of endpoint and auth
  configuration, and context files never carry literal secret values.
- `sandman init` seeds a `dev` binding to the `dev` context. Existing v1
  projects without the file remain valid.
- `--environment <name>` on `plan`, `apply`, and `status` resolves through the
  bindings to the bound context. Supplying both `--context` and
  `--environment` requires them to resolve to the same environment/context or
  fails with `conflicting_environment_selection` (usage error, exit 2) before
  any daemon request.
- Context summaries gain additive `workspace`, `environment`, and
  `environmentSource` (`explicit` or `binding`) fields. No credential or
  endpoint value from a binding is emitted.
- `sandman workspace migrate-contexts [<sandman.yaml>] [--dry-run] [--json]`
  generates or updates bindings from an existing contexts file without
  rewriting contexts; `--dry-run` is explicit, reruns are idempotent,
  conflicts are deterministic diagnostics that write nothing, and `--apply`
  optionally applies empty environment definitions to bound control planes
  using each context's resolved address/auth.

The complete precedence, schema, conflict, and migration rules are in
[deployment-contexts.md](../reference/deployment-contexts.md#migrating-contexts-to-workspace-bindings)
and [project-definition.md](../guides/project-definition.md#workspace-and-environment-bindings).

## Environment-scoped feature integration

The current runtime consumes environment declarations in these places:

| Feature | Enforcement |
| --- | --- |
| **Promotion policies** | Destination repository's owning environment supplies `policies.promotion` defaults and a floor (`require` cannot weaken to `advisory`); `allowEmpty` may permit empty revisions; audited overrides are refused with `promotion_override_not_allowed` (403) unless allowed; `requireContracts` participates in refusals of audited overrides and is returned in the environment declaration; optional `approvalStages`/`riskGates` evaluate fail-closed risk gates and durable approvals in the opt-in approvals implementation. `policies.branches.protectedBranches` rejects direct branch retarget/delete with `protected_branch` (409) unless `allowDirectPushes` is true; guarded promotion apply/rollback remain allowed. See [promotion.md](../guides/promotion.md#workspace-environment-promotion-policy) and [feature-boundaries.md](../architecture/feature-boundaries.md#approvals-and-risk-gates). |
| **Quotas** | Declared environment `quotas` merge into admission and accounting for pipelines owned by that environment; quota config also supports additive `workspace` and `workspace/environment` scopes and override scopes. Admission evaluates fleet → workspace → environment → project → pipeline, and reservations record resolved workspace/environment ownership. Unowned resources use `default/default`. See [quotas.md](../operations/quotas.md#workspace-and-environment-scopes). |
| **Retention** | A declared environment `retention` bound tightens (never extends past) the daemon's effective retention for jobs owned through their pipeline and deliveries owned through their repository, covering `jobScratch`, `jobViews`, `logs`, `terminalDeliveries`, and `events.deliveryRetention`. Broad evidence protections and event floors are unchanged. See [storage-retention.md](../operations/storage-retention.md). |
| **Health** | `GET /api/v1/workspaces/{name}/environments/{environment}/health` and `sandman workspace health <workspace> <environment>` derive a read-only environment view: owned pipelines, queue, pending deliveries, quota active/waiting jobs, storage/disk-pressure flags, policy warnings, and environment alerts filtered by the environment's `health` owner/runbook/thresholds. It reports unknown/unavailable inputs explicitly and excludes other environments' resources, secrets, and host paths. See [runbook-operations.md](../operations/runbook-operations.md#health-check-and-doctor). |

Declarations that are **validated and persisted but not consumed by runtime
enforcement yet**: environment `config` defaults (`defaultOutputBranch`,
`placementLabels`, `variables`, `annotations`), `attribution`/budget tags,
`policies.contracts`, `policies.quality`, `policies.jobs`, and retention
`events.maxAge`/`events.maxBytes`/`contractEvaluations`. They round-trip
through workspace documents and validation; do not rely on them as enforced
controls until a feature integration lands.

## APIs and CLI

Control-plane endpoints (strict JSON bodies, uniform error envelope):

| Endpoint | Purpose |
| --- | --- |
| `GET /api/v1/workspaces` | List workspaces with versions, environments, and ownership counts. |
| `GET /api/v1/workspaces/{name}` | Inspect one workspace definition, version metadata, and ownership. |
| `PUT /api/v1/workspaces/{name}` | Validate and apply a workspace definition (idempotent by canonical hash; versioned; exclusive ownership checks). |
| `DELETE /api/v1/workspaces/{name}` | Delete an empty explicit workspace; `?detach=1` releases ownership without deleting data; `default` is protected. |
| `POST /api/v1/workspaces/{name}/adopt` | Move repository/pipeline/deployment ownership with optional prior-owner preconditions. |
| `GET /api/v1/workspaces/{name}/environments/{environment}` | Environment detail: declaration plus its owned resources. |
| `GET /api/v1/workspaces/{name}/environments/{environment}/health` | Derived read-only environment health report. |
| `GET /api/v1/ownership/{kind}/{name}` | Resolve the explicit or implicit owner of one repository, pipeline, or deployment. |
| `GET /api/v1/workspaces/{name}/access` | Read scoped role bindings for a workspace (opt-in `rbac`; metadata only). |
| `PUT /api/v1/workspaces/{name}/access` | Replace bounded scoped role bindings for a workspace (opt-in `rbac`; validated; no plaintext credentials). |

The access endpoints and identity lifecycle APIs are part of the bounded
`rbac` slice; see [feature-boundaries.md](../architecture/feature-boundaries.md#identity-and-access)
and the [authentication](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional)
for the identity/session/OIDC surface and its explicit coverage gaps.

CLI counterparts (`sandman workspace ...`):

| Command | Purpose |
| --- | --- |
| `validate [<file>]` | Offline strict validation (`--file`, `--json`). |
| `plan [<file>]` | Read-only comparison of a workspace definition with live state. |
| `apply [<file>]` | Validate and apply a workspace definition idempotently. |
| `list`, `show <name>`, `status [<name>]` | Inspect workspaces, ownership, and environment scope. |
| `delete <name>` | Delete an empty explicit workspace (`--detach` releases ownership without deleting data). |
| `adopt <workspace> --environment <env>` | Move resource ownership (`--repo`, `--pipeline`, `--deployment`, `--from-workspace`, `--from-environment`). |
| `owner <kind> <name>` | Resolve a resource's owning workspace/environment. |
| `health <workspace> <environment>` | Derived read-only environment health. |
| `migrate-contexts [<sandman.yaml>]` | Generate/update `.sandman/workspace.yaml` bindings without rewriting contexts (`--dry-run`, `--force`, `--workspace`, `--environment-map`, `--contexts-file`, `--bindings-file`, `--apply`). |

Unrecognized fields, invalid names, unknown workspaces/environments/resources,
ownership conflicts, and protected-delete attempts use the normal JSON error
envelope with stable codes such as `invalid_workspace`,
`workspace_not_found`, `environment_not_found`, `resource_not_found`,
`resource_owned_by_other_environment`,
`workspace_project_binding_mismatch`, `workspace_not_empty`,
`default_workspace_protected`, and `invalid_adopt_request`.

## Identity, RBAC, and multi-tenancy boundary

**The workspace/environment model remains an ownership and configuration
scope; in opt-in `rbac` mode it also supplies authorization scope on routes
with coverage, but it is not physical tenant isolation.** The consolidated
identity, approval, storage, replication, federation, and capacity boundary
record is [feature-boundaries.md](../architecture/feature-boundaries.md) (see its
[identity and access](../architecture/feature-boundaries.md#identity-and-access) section). In the
current tree:

- **Auth modes are explicit and bounded.** `disabled` remains the trusted-LAN
  default with no authorization; `legacy-basic` keeps one global HTTP Basic
  credential mapped to the built-in compatibility operator principal
  (`instance-admin` plus owner on every workspace); opt-in `rbac` enables
  durable local operator principals (salted PBKDF2 hashes), token-only service
  accounts, hashed `smn_...` service tokens, scoped roles (`owner`, `admin`,
  `editor`, `operator`, `viewer`; `instance-admin`, `instance-auditor`),
  bindings in `workspaces/access.json`, and `identity/` state. Missing/invalid
  credentials return `401`, visible scopes without permission return `403`,
  and resources in a workspace the caller cannot view return `404`.
  Local Bearer sessions and OIDC browser cookie sessions are in-memory (lost
  on daemon restart); OIDC providers, invites, lifecycle/links, CSRF/origin
  checks, and value-free `audit/security.jsonl` are implemented as a bounded
  slice. See the
  [authentication](../operations/authentication.md#authentication-modes-and-project-scoped-roles-optional)
  and [ADR 0016](../adr/0016-multiuser-sessions-oidc.md).
- **Route authorization coverage is partial.** The shared permission
  chokepoint is wired into identity, workspace, backup, health, and some other
  handlers, but many route families still authenticate without resource
  authorization, and REST/MCP/dashboard/SSE parity is incomplete. Partial
  coverage is a defect that must fail the production activation gate, not a
  basis for an isolation claim.
- **The worker token is a shared fleet secret.** Optional
  `SANDMAN_WORKER_TOKEN` gates worker join/heartbeat, worker cache reports,
  object downloads, and direct `/exec` with one shared bearer value; it is
  not per-worker identity, mTLS, or RBAC, and worker `/service` has no token
  check. Worker routes never accept operator service/session tokens as a
  workspace principal, and worker execution remains a fleet trust boundary.
  The non-HTTP text protocol is outside all HTTP auth modes.
- **No physical multi-tenancy.** Workspace ownership labels resources for
  scoping, policy selection, quota accounting, retention tightening, health
  filtering, and conflict prevention. Authorization, even when wired, is a
  server-side role check within one daemon; it does not isolate repository
  data, secrets, jobs, workers, networks, or storage between teams from an
  authorized operator or privileged transform/worker. Quotas, promotion
  policies, branch protection, and environment health are operational
  controls, not physical boundaries.
- **Audit attribution is bounded.** Mutation audit records actor/scope/
  decision fields in `audit/mutations.jsonl`, and `audit/security.jsonl`
  records authentication/authorization denials and credential/lifecycle
  events without secrets. Audit is append-only and best-effort; it has no
  bodies, headers, query strings, or credential material, and host-root
  tampering is outside its guarantee.
- **No daemon TLS.** The fabric is assumed to be on a private network or
  controlled L2 segment with peer firewalls; external TLS termination is the
  operator's concern. Non-loopback plain-HTTP cookie issuance is refused;
  credentials, cookies, and payloads are otherwise readable on-path.

The full production design and remaining gaps (complete route inventory and
REST/MCP/UI/SSE parity, live IdP tests, CLI OIDC login, daemon TLS/trusted
proxy/HSTS, dashboard login UI, durable sessions, back-channel logout,
periodic group sync, per-worker identity/mTLS, and physical tenancy) remain in
[ADR 0013 §6](../adr/0013-workspace-environments.md#6-rbac-boundary),
[ADR 0015](../adr/0015-project-scoped-identity-and-access.md), and
[ADR 0016](../adr/0016-multiuser-sessions-oidc.md). Do not present or operate
workspaces as tenant isolations or as protection against untrusted network
callers.

The deferral remains governed by the seven conditions and triggers in
[the threat model](sandman-threat-model.md). Full
identity/RBAC/tenancy becomes required when any trigger holds — for example a
second team or external party writes pipelines/secrets, differentiated access
is needed, the daemon or a worker is exposed beyond the private LAN, untrusted
workers are attached, regulated or cross-team confidential data is processed,
principal-level audit attribution is required, or the deployment becomes
multi-cluster/multi-tenant. If any deferral condition fails, complete that
deferred work before relying on the LAN boundary.

## Operator checklist

- Use `sandman workspace validate <file> --json` before applying a workspace
  definition; apply with idempotency expectations and review the returned
  version/ownership.
- Keep credentials in contexts/auth sources or the secret store, never in
  workspace definitions, workspace bindings, or project files.
- Resolve ownership before moving or deleting resources:
  `sandman workspace owner <kind> <name>` and `sandman workspace show <name>`.
- Prefer `adopt` with `--from-workspace`/`--from-environment` preconditions
  over bare re-declaration when moving existing resources between explicit
  owners.
- Treat `workspace delete --detach` as ownership release only: it never
  deletes data, commits, branches, or records, so clean up data through the
  normal retention/delete workflows separately.
- Do not delete the implicit `default` workspace or hand-edit
  `workspaces/ownership.json`; use the supported API/CLI and restore from
  backup if state is damaged.
- Verify the threat-model deferral conditions (peer firewalls, ingress
  scope, secret hygiene, audit file, single-team assumption) before exposing
  data on the trusted LAN; keep identity/RBAC/multi-tenancy deferral visible
  in operational reviews.
