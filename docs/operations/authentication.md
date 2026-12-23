# Authentication and trust boundary

Status: Stable — current authentication and trust-boundary contract; the opt-in
`rbac`, session, and OIDC layer is a bounded implementation slice with partial
route authorization and the explicit gaps documented below.

Sandman is built for a single team on a private network. The Sandman daemon
owns the Docker socket, so reaching the Sandman daemon or a Sandman worker is
effectively equivalent to running containers as a privileged user on that
host. There is no daemon TLS and no per-worker identity/mTLS; keep ports 4242 and worker exec ports
private to the fabric. Do not expose them to the internet or an untrusted
LAN.

Optional layers:

- **HTTP Basic Auth** gates the Sandman daemon's HTTP surface: the JSON API,
  MCP transport, and Sandman Console.
- **Authentication modes** allow an opt-in bounded `rbac` slice with local
  principals, service accounts, tokens, scoped role bindings, in-memory
  sessions, OIDC providers, invitations, and audit.
- **`SANDMAN_WORKER_TOKEN`** is a shared secret for worker registration
  (`POST /api/v1/hosts`), cache reports (`POST /api/v1/hosts/cache`),
  object downloads (`GET /api/v1/objects/{sha}`), and a worker's direct
  `POST /exec`. Worker `/service` endpoints have no token check.
- **Secrets** are stored separately from `sandman.yaml` and excluded from
  backups.

These are boundary improvements, not a complete zero-trust system. See the
[threat model](../concepts/sandman-threat-model.md),
[public/private boundary](../contributing/public-private-boundary.md),
[feature-boundaries.md](../architecture/feature-boundaries.md), and
[workspace-model.md](../concepts/workspace-model.md) for the full boundary and
deferred scope. Workspaces and environments remain an ownership and
configuration model, not physical tenant isolation.

## HTTP Basic Auth (optional, default off)

Set both a user and a password to gate the Sandman daemon's HTTP surface: the
JSON API, the MCP transport, and the Sandman Console. With neither set
(the default), the port behaves as before.

```sh
# flags (password visible in the process list)
sandman daemon -auth-user "$SANDMAN_AUTH_USER" -auth-password "$SANDMAN_AUTH_PASSWORD"

# environment (preferred)
SANDMAN_AUTH_USER=ops SANDMAN_AUTH_PASSWORD_FILE=/etc/sandman/auth.pass sandman daemon

# secret file (preferred; trailing newline trimmed)
install -m 600 /dev/null /etc/sandman/auth.pass
read -rs SANDMAN_AUTH_PASSWORD
printf '%s\n' "$SANDMAN_AUTH_PASSWORD" > /etc/sandman/auth.pass
SANDMAN_AUTH_USER=ops SANDMAN_AUTH_PASSWORD_FILE=/etc/sandman/auth.pass sandman daemon
```

The flag forms are `-auth-user`, `-auth-password`, and
`-auth-password-file`; the env forms are `SANDMAN_AUTH_USER`,
`SANDMAN_AUTH_PASSWORD`, and `SANDMAN_AUTH_PASSWORD_FILE`. Credentials
are compared in constant time. Basic credential configuration is
all-or-nothing: a partial pair (a user with no password, or the reverse),
or a literal password plus a password file, is rejected at startup.
Credentials never appear in daemon logs or startup error messages. See
[Authentication modes and project-scoped roles](#authentication-modes-and-project-scoped-roles-optional)
for the opt-in `rbac` slice, sessions/OIDC, and their explicit gaps.

Unauthenticated requests to the HTTP surface get `401` with
`WWW-Authenticate: Basic realm="sandman"` and the API's usual JSON error
body; every other error keeps its existing shape. Clients opt in with
`client.New(addr, client.WithBasicAuth(user, pass))`; the CLI uses
`-auth-user` plus the password/env/file forms above. `curl` uses `-u
user:pass`.

The fabric's text protocol (the same port's non-HTTP verbs) is a separate
protocol and is **not** covered by HTTP Basic Auth. The worker's host
*registration* goes through `POST /api/v1/hosts`, which is part of the
authenticated HTTP API; a worker can send the same credentials through
`SANDMAN_AUTH_USER`/`SANDMAN_AUTH_PASSWORD` (or the matching worker flags).
The in-cluster worker hook injects those values from the `sandman/sandman-auth`
Secret, and the Prometheus ServiceMonitor reads the monitoring-namespace
copy.

```sh
# Kubernetes worker and scrape credential (same values as the daemon)
kubectl -n sandman create secret generic sandman-auth \
  --from-literal=username="$SANDMAN_AUTH_USER" \
  --from-literal=password="$SANDMAN_AUTH_PASSWORD"
kubectl -n monitoring create secret generic sandman-auth \
  --from-literal=username="$SANDMAN_AUTH_USER" \
  --from-literal=password="$SANDMAN_AUTH_PASSWORD"
```

The worker image must be new enough to send those credentials; the hook
pins a versioned image tag, not `latest`. A worker that does not send them
is rejected by an auth-enabled daemon and simply fails to join the fleet.

## Authentication modes and project-scoped roles (optional)

`-auth-mode` / `SANDMAN_AUTH_MODE` selects `disabled`, `legacy-basic`, or
`rbac`. Empty mode keeps the historical behavior (Basic credentials present
means `legacy-basic`, otherwise `disabled`). `legacy-basic` preserves the
single global Basic credential, which maps to the built-in `basic-operator`
compatibility principal (instance-admin plus owner on every workspace);
`disabled` remains the trusted-LAN default and has no authorization.

`rbac` enables deny-by-default authorization over durable users (`operator`
principals with salted PBKDF2 password hashes), service accounts, and
hashed service/session tokens. Built-in roles are `owner`, `admin`,
`editor`, `operator`, and `viewer` for workspace/environment/project scopes,
plus `instance-admin` and `instance-auditor` for instance scope. Role
bindings live in `workspaces/access.json`; principals and token metadata
live under `identity/`. Plaintext passwords and tokens are never stored:
token plaintext is returned once on creation/rotation, and list/inspect
responses are metadata only. Disabling a principal or revoking/rotating a
token takes effect immediately; password rotation revokes local sessions.

Missing or invalid credentials return `401`; a visible scope without the
required permission returns `403`; resources in a workspace the caller
cannot view return `404`. State-changing and security audit records are
value-free and gain actor/scope/decision attribution in
`audit/mutations.jsonl` and `audit/security.jsonl`.

```sh
# start in rbac mode; legacy Basic remains the compatibility administrator
SANDMAN_AUTH_MODE=rbac SANDMAN_AUTH_USER=ops \
  SANDMAN_AUTH_PASSWORD_FILE=/etc/sandman/auth.pass sandman daemon

# inspect and administer principals, tokens, and scoped grants
sandman access whoami
sandman user create alice --password-env ALICE_INITIAL_PASSWORD
sandman service-account create ci-svc
sandman token create <service-account-id> --label ci
sandman access grant --principal <principal-id> --role editor \
  --workspace ml-platform --environment dev --project docs-extract
sandman access list --workspace ml-platform
```

Clients opt into service/session credentials with
`client.WithBearerToken(token)` and `-auth-token` / `-auth-token-file` (or
`SANDMAN_AUTH_TOKEN` / `SANDMAN_AUTH_TOKEN_FILE`). Tokens are `smn_...`
(service) or `ssn_...` (ephemeral local session) and are not accepted on
worker join/registration routes; the worker token remains separate. Local
sessions are in-memory only and vanish on daemon restart.

In `rbac` mode, the bounded multi-user operational slice from
[ADR 0016](../adr/0016-multiuser-sessions-oidc.md) adds:

- **Session lifecycle:** opaque Bearer sessions (`POST /api/v1/auth/sessions`,
  rotate/list/logout-all/logout/revoke) and OIDC browser cookie sessions
  (`HttpOnly`, `SameSite=Lax`, `Path=/`, `Secure` + `__Host-` prefix over
  HTTPS), bounded absolute/idle expiry (12h/30m defaults), throttled
  last-seen updates, bounded per-principal/global maps, and immediate
  revocation on logout, password rotation, suspension, deletion, identity
  unlink, and provider disable/delete. Cookie sessions require a
  per-session CSRF token (`GET /api/v1/auth/csrf` + `X-Sandman-CSRF`) and
  same-origin `Origin`/`Sec-Fetch-Site` checks on every unsafe method;
  Bearer clients are exempt, and conflicting credential schemes are
  rejected rather than retried in fallback order. Plain-HTTP non-loopback
  cookie issuance is refused (`session_cookie_requires_tls`); loopback
  HTTP is allowed for local development. Passwords and OIDC ID/access/
  refresh tokens are never persisted or audited.
- **OIDC providers:** `GET/POST /api/v1/auth/providers`,
  `GET/PUT/DELETE /api/v1/auth/providers/{id}` (instance-admin only,
  non-secret records with a secret-store `clientSecretRef`),
  `GET /auth/login/{provider}` + `GET /auth/callback` (authorization code
  + PKCE S256, single-use state/nonce/transaction, discovery/JWKS over
  HTTPS with loopback test exception, exact issuer/audience/azp/nonce/
  exp/nbf/iat validation, RS256/ES256 allowlist, bounded JWKS refresh),
  and `POST /auth/logout` with optional RP-initiated end-session redirect
  after local revocation. Provisioning modes are `invite-only` (default),
  `jit-domain`, `jit-group`, and `disabled`; JIT creates no implicit roles
  and group mappings reconcile managed (`provider:<id>:group:<group>`)
  bindings on login without touching manual bindings.
- **Invitations and lifecycle:** one-time hashed invites
  (`inv_...`, 72h default / 7d max) at `POST/GET /api/v1/invites`,
  `DELETE /api/v1/invites/{id}`, and public rate-limited
  `POST /api/v1/invites/{id}/redeem`; suspend/restore/tombstone-delete at
  `POST /api/v1/principals/{id}/suspend|restore|delete` with last-active-
  instance-admin and last-workspace-owner guards (409), self-suspension
  rejection, binding removal on delete, and OIDC link list/unlink at
  `GET/DELETE /api/v1/principals/{id}/identities[/{linkId}]`. Deleted
  OIDC subjects are tombstoned and cannot be silently resurrected by JIT;
  an explicit admin restore re-enables them.
- **Audit:** value-free security events for login success/failure, logout,
  CSRF/origin denials, session create/rotate/revoke, invites, principal
  lifecycle, identity link/unlink, provider changes, discovery/JWKS
  failures, JIT creation, and group reconciliation, with provider id and
  fixed reason markers (no tokens, cookies, CSRF values, codes, claims,
  email, or display metadata). Redaction utilities cover cookies, CSRF
  headers, opaque credentials, IdP tokens, and client secrets.
- **CLI/client:** `client` methods and `sandman session list|rotate|logout`,
  `user suspend|restore|delete|identities|unlink`, `invite
  create|list|revoke|redeem`, and `provider create|update|list|show|enable|
  disable|delete` wrap the same API.

Bounded-slice gaps remain explicit: the full daemon route authorization
inventory and REST/MCP/UI/SSE parity are not complete; there are no
external IdP live tests (deterministic in-process fake-provider tests cover
RS256/ES256) and no device-authorization or loopback CLI OIDC login; no
daemon-native TLS, trusted-proxy header authentication, HSTS, dashboard
login UI/CSRF wiring, local browser password form, back-channel/front-channel
logout, durable sessions, invite pre-shaped role grants, explicit
post-unlink re-link flow, or SSE session revalidation beyond normal request
auth. See [adr/0015-project-scoped-identity-and-access.md](../adr/0015-project-scoped-identity-and-access.md),
[adr/0016-multiuser-sessions-oidc.md](../adr/0016-multiuser-sessions-oidc.md),
[workspace-model.md](../concepts/workspace-model.md), and
[feature-boundaries.md](../architecture/feature-boundaries.md).

## Worker token (optional, default off)

`SANDMAN_WORKER_TOKEN` adds one shared secret to the worker-facing routes
HTTP Basic Auth does not cover: the control plane's `POST /api/v1/hosts`
join/heartbeat, `POST /api/v1/hosts/cache` worker cache reports,
`GET /api/v1/objects/{sha}` input downloads, and a worker's direct
`POST /exec`. The worker's `/service` and `/service/refresh` endpoints have
no token check in the current tree and rely on the 9595 firewall rule.
Set the same value in the daemon's and every worker's environment. With
it unset (the default), the worker token adds no gate to those routes and
they behave as before; `/service` is never token-gated.

```sh
# daemon host and every worker host: same random, high-entropy value
sudo install -m 600 /dev/null /etc/sandman/auth.env
printf 'SANDMAN_WORKER_TOKEN=%s\n' "$SANDMAN_WORKER_TOKEN" \
  | sudo tee -a /etc/sandman/auth.env >/dev/null
sudo systemctl restart sandman sandman-worker
```

The token travels in `X-Sandman-Worker-Token: Bearer <token>` (a bare
token is accepted) so one request can also carry
`Authorization: Basic ...` for the control-plane API. A direct caller
without Basic Auth may instead use `Authorization: Bearer <token>`. The
token is compared in constant time and is never logged, audited, or
echoed in an error.

When the token is required:

- an unauthenticated or wrong-token `POST /api/v1/hosts` gets `401` with
  `WWW-Authenticate: Bearer realm="sandman-worker"` before the body is
  decoded, so the host registry is not mutated;
- an unauthenticated or wrong-token `POST /api/v1/hosts/cache` cache report
  gets the same `401` before the body is decoded, and an unauthenticated or
  wrong-token `GET /api/v1/objects/{sha}` download gets the same `401`
  before the object is streamed;
- an unauthenticated or wrong-token direct `POST /exec` gets the same
  `401` before the body is decoded, so no container starts;
- worker `/service` and `/service/refresh` remain outside the token check
  and must be restricted by the fabric firewall;
- a worker still needs valid Basic Auth on registration, cache reports, and
  object downloads when the control-plane HTTP surface is gated. The token
  is an additional layer, not a replacement for Basic Auth or the firewall.

**Rollout order.** The binary upgrade is safe on its own because the
feature is default-off:

1. Upgrade the daemon and every worker with `SANDMAN_WORKER_TOKEN` unset.
   Existing joins, heartbeats, cache reports, object downloads, and exec
   continue unchanged.
2. In a maintenance window with no in-flight placed jobs, put the same
   token into the daemon's and every worker's environment (a `0600`
   systemd `EnvironmentFile`, or the cluster secret) and restart the
   whole fleet and the daemon. There is no safe mixed-token steady
   state: a daemon with the token rejects unauthenticated registration,
   cache reports, and object downloads, and a worker with the token rejects
   an unauthenticated exec push, so updating one side first strands the
   other. The in-memory registry repopulates as workers re-register on
   their next heartbeat.
3. Verify a worker rejoins and both a placed datum and
   `sandman run --worker` succeed.

**Cleartext caveat.** The token crosses plain HTTP; v1 has no TLS. It
raises the bar against accidental or opportunistic use and against a
reachable worker being an open executor, but a network observer can read
or replay it. Keep 4242 and worker exec ports restricted by the fabric
firewall. This is a shared bearer secret, not per-worker identity, mTLS,
or RBAC: any holder can join a host, report/read cached objects, or execute
work, and worker `/service` has no token check at all. Per-worker
identity/mTLS and worker-route authorization remain deferred; operator HTTP
identity is covered by
[Authentication modes and project-scoped roles](#authentication-modes-and-project-scoped-roles-optional).
`sandman run --worker` dials the worker directly, so the CLI host needs
the same `SANDMAN_WORKER_TOKEN` in its environment as well.

```sh
# Kubernetes: add the token to the existing Secret and expose it to the
# daemon and workers as SANDMAN_WORKER_TOKEN (deployment change)
kubectl -n sandman patch secret sandman-auth --type merge \
  -p "{\"stringData\":{\"workerToken\":\"$SANDMAN_WORKER_TOKEN\"}}"
```

Only expose the worker's exec endpoint where the control plane can reach
it, and prefer setting `SANDMAN_WORKER_TOKEN` whenever `-advertise` makes
it reachable off-host. See also
[worker-draining.md](worker-draining.md).

## Secret handling, environment isolation, and the mutation audit trail

- **Secrets on disk**: `<state>/secrets/` is `0700` and each secret record
  `0600`; daemon startup re-tightens state written by an earlier
  release (a missing store is normal and never blocks startup). Per-job
  bind dirs (`jobs/<id>/secrets/`) and their files use the same
  `0700`/`0600` modes.
- **Backups never carry secrets**: `GET /api/v1/backup` omits the secret
  store and prunes `jobs/<id>/secrets/`, the plaintext copies of mounted
  values. Recreate secrets after restoring.
- **The process backend gets an explicit environment**: a job run with
  `-runner process` receives an explicit allowlist
  (`PATH`, `HOME`, `TMPDIR`, `TMP`, `TEMP`, `LANG`, `LANGUAGE`, `LC_*`,
  `TZ`, `DOCKER_HOST`, `DOCKER_TLS_VERIFY`, `DOCKER_CERT_PATH`, `USER`,
  `LOGNAME`, `SHELL`) plus its own declared env, which wins on key
  conflicts. Daemon-only values such as `SANDMAN_AUTH_PASSWORD`,
  `SANDMAN_WORKER_TOKEN`, or cloud credentials never reach user code.
- **Mutation audit trail**: every mutating HTTP request (`POST`, `PUT`,
  `DELETE`, `PATCH`, including one rejected by Basic Auth) appends one
  JSON line to `<state>/audit/mutations.jsonl` (`0700` dir, `0600` file):
  timestamp, operation, method, route path, source IP, response status,
  and duration. The log is append-only and survives restarts; requests
  that only read are not recorded. Lines never contain bodies, headers,
  credentials, query strings, or secret values, and no endpoint exposes
  the file.
