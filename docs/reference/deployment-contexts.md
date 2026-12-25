# Deployment contexts (`--context`)

Status: Stable — current project-local deployment context schema, resolution, output, and migration contract.

Workspace and environment bindings are documented in
[workspace-model.md](../concepts/workspace-model.md); the `sandman.yaml` and
plan/apply/status contracts are in
[project-definition.md](../guides/project-definition.md); shared JSON rules
and error envelopes are in [json-contracts.md](json-contracts.md); the
distributed deployment walkthrough is in
[installation.md](../getting-started/installation.md#deploy-a-project-to-a-distributed-control-plane);
the project-side progression is in
[progression-guide.md](../getting-started/progression-guide.md).

## Connection and auth model

This is the single authoritative description of how CLI commands choose a
control plane endpoint and credentials:

- **Default address.** Without an address flag or selected context, commands
  target `127.0.0.1:4242` (the local daemon default).
- **Explicit address and auth.** `--addr host:port` selects the control plane;
  `--auth-user` with `--auth-password`/`--auth-password-file` enables HTTP
  Basic Auth, and `--auth-token`/`--auth-token-file` selects a Bearer token.
  Explicit flags override the corresponding `SANDMAN_ADDR` and
  `SANDMAN_AUTH_*` environment values per field; environment values override
  the default address. Basic Auth takes precedence if both Basic and Bearer
  credentials are configured. Address values are `host:port` only, with no
  scheme, path, query, fragment, or userinfo.
- **Named contexts.** `--context <name>` (or `--environment <name>` through
  workspace bindings) selects one entry from the project-local contexts file.
  That entry is the single source of address, expected project, and auth;
  ambient `SANDMAN_ADDR`/`SANDMAN_AUTH_*` are ignored, except that the
  context's own `authPasswordEnv` names the password variable to read.
  `plan`, `apply`, `status`, and the helper commands `secret`, `put`, `get`,
  `ls`, `cat`, `logs`, `pipeline extract`, and `explain` all accept
  `--context`; `sandman dev` does not and always uses its isolated local
  environment.
- **Project-relative resolution.** Contexts are never user-global. For
  `plan`/`apply`/`status`, `--contexts-file` defaults to `.sandman/contexts.yaml`
  beside the project file; for helper commands (including `put`), it defaults
  to `./.sandman/contexts.yaml` beside `./sandman.yaml` in the current checkout
  directory, and the project assertion is skipped when no valid `sandman.yaml`
  is present. Relative `authPasswordFile` paths resolve against the contexts
  file's directory.
- **Precedence when both forms are supplied.** Contexts and explicit
  address/auth flags are mutually exclusive: combining `--context` or
  `--environment` with `--addr`, `--auth-user`, `--auth-password`, or
  `--auth-password-file` (in either the leading or after-verb position) fails
  as `usage_error` (exit `2`) before any network request. `--contexts-file`
  without `--context` or `--environment` is also a usage error. Supplying both
  `--context` and `--environment` requires them to resolve to the same bound
  context, otherwise the command fails with
  `conflicting_environment_selection` (`usage_error`, exit `2`). There is no
  silent winner between a context and an explicit address/auth flag.

## Deployment contexts (`--context`)

Deployment contexts are named endpoint/auth descriptions stored in a
project-local, secret-free file. They are independent of `sandman context`
context packs. The commands are:

```sh
sandman plan   <file> [--context <name>] [--environment <name>] [--contexts-file <path>] [--json]
sandman apply  <file> [--context <name>] [--environment <name>] [--contexts-file <path>] [--json]
               [--idempotency-key <key>]
sandman status <project> [--context <name>] [--environment <name>] [--contexts-file <path>] [--json]
```

The portability helper commands also accept `--context <name>`,
`--contexts-file <path>`, and `--environment <name>`: `secret
list|create|inspect|delete`, `put`, `get`, `ls`, `cat`, `logs`, `pipeline
extract`, and `explain pipeline|job|commit|worker`. Without `--context`
they keep the existing `--addr`/`--auth-*` behavior. With a context
selected, the checkout's `./sandman.yaml` (when present and valid) supplies
the project name for the context project assertion, and the default contexts
file is `./.sandman/contexts.yaml` beside it. `--context`, `--contexts-file`,
and `--environment` have the same conflict rules, error mappings, and
credential redaction as on plan/apply/status.

`--contexts-file` defaults to `.sandman/contexts.yaml` beside the project
file and requires `--context` or `--environment`. There is no user-global context file; nothing
is written to `$HOME` or system directories. Context files are read-only to
all commands, including `dev`. The positional argument to `plan`, `apply`, and
`status` here is the project definition file (`sandman.yaml`); `sandman
status` without a project argument remains the fleet summary view.

### File schema

```yaml
apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  dev:
    address: 127.0.0.1:14242
    project: python-etl-demo
  prod:
    address: 10.0.0.5:4242
    project: python-etl-demo
    authUser: sandman
    authPasswordEnv: SANDMAN_PROD_PASSWORD
  staging:
    address: 10.0.0.6:4242
    project: python-etl-demo
    authUser: sandman
    authPasswordFile: /run/secrets/sandman-staging-password
```

Validation is strict: unknown fields anywhere, duplicate keys, wrong YAML
types, and unknown `apiVersion`/`kind` are errors with file and line/path
context. Per context:

- `address` (required): `host:port` only. Full URLs (`http://...`), paths,
  queries, fragments, and userinfo are rejected. The host is an IP or DNS
  name; the port is `1..65535`. This matches the CLI's existing `--addr`
  format.
- `project` (optional): expected project name. If present it must pass the
  project safe-name rules and must equal the `name` in the project file.
- `authUser` (optional): Basic Auth user. If present, exactly one of
  `authPasswordEnv` or `authPasswordFile` is required.
- `authPasswordEnv` (optional): name of an environment variable holding the
  password. Must be a valid shell identifier. The value is read at use time;
  missing or empty is an error before any network request.
- `authPasswordFile` (optional): path to a password file. Relative paths
  resolve against the contexts file's directory. It must be a readable
  regular file at use time; it is read at use time and never copied.
- Literal credential fields (`password`, `authPassword`, `token`, `secret`,
  `value`, `credentials`, and similar) are rejected as invalid config with a
  message pointing to `authPasswordEnv`/`authPasswordFile`. Context files
  never contain secret values.

Unknown context names, malformed files, and missing auth sources fail
locally before contacting a daemon. No partial client is created.

### Resolution and precedence

- Without `--context`, `plan`/`apply`/`status` behave as before: explicit
  flags beat environment (`SANDMAN_ADDR`, `SANDMAN_AUTH_*`), which beats the
  `127.0.0.1:4242` default.
- With `--context <name>`, the selected context is the single source of
  address, expected project, and auth. `SANDMAN_ADDR` and `SANDMAN_AUTH_*` are
  ignored, except that a password variable explicitly named by the context's
  `authPasswordEnv` is read by that name. The resolved password and its Basic
  Auth token are registered for output redaction even when the command fails.
- Non-project helper commands resolve `./sandman.yaml` and
  `./.sandman/contexts.yaml` from the current checkout directory; if no
  `sandman.yaml` is present the context is still selected but the optional
  project assertion is skipped. `--environment` still requires
  `./.sandman/workspace.yaml`.
- With `--environment <name>`, the environment is resolved through
  `.sandman/workspace.yaml` beside the project file. Its bound `context` name
  selects the context (address, expected project, and auth) and the additive
  context summary records `workspace`, `environment`, and
  `environmentSource: "explicit"`. Apply sends the workspace/environment with
  the deployment transaction; the control plane validates the environment,
  refuses a deployment project not bound to the environment
  (`workspace_project_binding_mismatch`), and assigns created repositories and
  applied pipelines to that owner. Without bindings, `--environment` fails with
  `not_found` before any daemon request.
- `--context <name>` still works without bindings. When bindings exist and map
  that context to an environment, the additive context summary records the
  binding with `environmentSource: "binding"`; the context still selects the
  endpoint/auth.
- Supplying both `--context` and `--environment` requires them to resolve to
  the same bound context. A conflict fails with
  `conflicting_environment_selection` (`usage_error`, exit `2`) before any
  daemon request.
- Combining `--context` with any explicit address/auth flag (`--addr`,
  `--auth-user`, `--auth-password`, `--auth-password-file`, leading or after
  the verb) is a `usage_error` (exit `2`), on project and helper commands
  alike. Context and flags must not be mixed. `--contexts-file` without
  `--context` or `--environment` is also a `usage_error`.
- Error ordering is deterministic: (1) flag/usage validation; (2) project
  file parse/validate; (3) contexts file parse and name lookup; (4) context
  project assertion and auth-source resolution; (5) network/API. An invalid
  project therefore fails before a missing context is reported, and both
  fail before any connection attempt.
- `apply --context` preserves every existing apply contract unchanged:
  server-side transaction, missing-secret refusal, concurrent-drift refusal,
  idempotent deployment outcomes, `--idempotency-key`, no-op rerun,
  ambiguous-response reconciliation, and never deleting undeclared
  resources. Contexts only choose which control plane and credentials the
  same client talks to.
- Local/remote switching uses the same `sandman.yaml`; nothing in the
  definition changes. Client commands use `--context dev` while
  `sandman dev` is running and `--context <remote>` for another control
  plane. `sandman dev` always targets its isolated local environment and
  takes no `--context` flag.
- Sample data is never implicitly promoted. Applying to `prod` creates
  declared repositories and pipelines and refuses missing declared secrets;
  publishing sample inputs is an explicit `sandman put` (or equivalent)
  against that endpoint.

### Context JSON and human output

When `--context` is used, `plan --json`, `apply --json`, and `status --json`
add an optional top-level `context` object at their existing schema version
1 (additive, omitted without `--context`):

```json
"context": {
  "name": "prod",
  "address": "10.0.0.5:4242",
  "project": "python-etl-demo",
  "authConfigured": true,
  "authSource": "env"
}
```

`authSource` is `env`, `file`, or `none`. No username, password, token, env
variable value, or file content is ever emitted. Human output adds one line
`context: <name> (<address>)` to the existing plan/apply/status headings;
without `--context` or `--environment`, human output and JSON are unchanged.
When a workspace/environment was selected, the context object additionally
carries additive `workspace`, `environment`, and `environmentSource`
(`explicit` or `binding`) fields, and the human context line appends
`workspace=<name> environment=<name>`. No credentials or endpoint values from
bindings are ever emitted.

### Migrating contexts to workspace bindings

`sandman workspace migrate-contexts [<sandman.yaml>] [--dry-run] [--json]`
reads the contexts file and generates `.sandman/workspace.yaml` without ever
rewriting `.sandman/contexts.yaml`. Standard/context names map to environments
of the same name; `--environment-map old=new` renames a mapping. The workspace
name defaults to the project name or `--workspace <name>`.

- Dry-run is explicit: pass `--dry-run` to print the plan without writing.
  Normal runs write the bindings atomically; rerunning identical content is
  idempotent and reports `action: "unchanged"`.
- Existing bindings for a different workspace or different content are refused
  unless `--force` is passed; conflicting mappings, duplicate target
  environments, or context project mismatches fail with diagnostics and write
  nothing.
- `--apply` additionally validates and applies a workspace definition with the
  mapped environments (empty ownership) to each bound context's control plane
  using the context's resolved address/auth. Without `--apply` no daemon is
  contacted. JSON output is schema version 1 with the bindings, environment
  map, action, and any conflict diagnostics.

Context error mapping:

- Malformed contexts file, invalid entry, literal secret, invalid address,
  missing auth env/file, or project-name mismatch: `validation_failed`,
  exit `1`.
- Missing contexts file when `--context` was requested, or a valid file
  without the requested name: `not_found`, exit `1`.
- Flag conflicts: `usage_error`, exit `2`.
- Daemon connection/auth/API failures keep the existing `daemon_unreachable`,
  `unauthorized`, `not_found`, and `api_error` mappings.

