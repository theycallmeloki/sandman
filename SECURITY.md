# Security policy

Sandman is a single-team, private-LAN control plane. Its threat model,
authentication limits, and public/private repository boundary are part of the
product contract; this file says how to report a security issue, which
versions receive fixes, and what is in or out of scope.

## Reporting a vulnerability

Do **not** open a public issue, pull request, discussion, or commit that
contains exploit details, credentials, tokens, private keys, customer data,
private endpoints, or other sensitive material. Do not post the values in a
chat or CI log either.

1. Use GitHub private vulnerability reporting from the repository's
   **Security** tab ("Report a vulnerability") and create a security advisory
   at
   <https://github.com/theycallmeloki/sandman/security/advisories/new>.
   This is the preferred channel and keeps the report private to the
   maintainers.
2. If private reporting is not enabled or unavailable, open a minimal public
   issue that asks the maintainers for a private reporting channel. Include
   only the repository, affected version or commit, and a one-line summary;
   do not include reproduction steps, payloads, logs, or secrets in that
   issue.
3. For a deployment operated by someone other than this public repository's
   maintainers (a fork, an internal build, or a private installation), report
   the issue to that deployment's operator. This public repository cannot
   access or fix private deployments, and its maintainers are not the
   security contact for them.

Each report should include, as applicable:

- affected version, tag, commit, or release asset and operating system;
- the trust boundary or documented default being crossed, and the expected
  versus observed behavior;
- minimal reproduction steps or proof of concept, using synthetic data and
  placeholder hostnames/credentials;
- potential impact (credential exposure, authorization bypass, data access,
  container or host impact);
- whether the issue is already public, and any disclosure deadline you
  propose.

If you find leaked material in the repository or its history, follow the
leak-response rules in
[`docs/contributing/public-private-boundary.md`](docs/contributing/public-private-boundary.md#if-material-leaks):
do not repeat the value, treat it as compromised and rotate it, and report
the exact path plus a non-reversible fingerprint instead of the secret.
Never paste a live secret into an advisory, issue, or commit.

## Supported versions

Sandman publishes semantic-versioned `vX.Y.Z` release tags and release
binaries. Security fixes are made on the current development line and in the
newest published release.

| Version | Security fixes | Notes |
| --- | --- | --- |
| Latest published release (non-prerelease `vX.Y.Z` tag with release binaries and checksums on the repository's Releases page) | Supported | Fixes ship as a new release tag; upgrade to the latest release. Draft, prerelease, withdrawn, and yanked tags are not supported releases. |
| `main` branch | Supported | Development integration; fixes land here before the next release. Not a deployment artifact. |
| Older releases (including previous compatibility releases) | No security-fix commitment | No LTS branches, per-minor maintenance branches, or backports. Upgrade to the latest release for security fixes. |

For clarity, this security-fix window is different from the compatibility
support window. The compatibility support policy defines an upgrade,
mixed-version, worker-fleet, and backup-restore contract for the current
release and the two preceding published releases (`{N, N-1, N-2}`); being
inside that compatibility window does **not** mean a release receives
security fixes or backports. Compatibility support for `N-1` and `N-2` is
not a security-support promise; upgrade to the latest published release to
receive security fixes.

Upgrade and state-migration compatibility is a separate contract, not a
security-support promise. See
[`docs/contributing/compatibility-support-policy.md`](docs/contributing/compatibility-support-policy.md),
[`docs/reference/compatibility.md`](docs/reference/compatibility.md),
[`docs/getting-started/installation.md`](docs/getting-started/installation.md#updating-the-binary),
[`docs/operations/rolling-upgrades.md`](docs/operations/rolling-upgrades.md), and
[`docs/operations/upgrade-recovery.md`](docs/operations/upgrade-recovery.md). Worker images and
daemon/worker protocol expectations are pinned in
[`docs/reference/compatibility.md`](docs/reference/compatibility.md) and
[`docs/operations/worker-draining.md`](docs/operations/worker-draining.md); a mixed-version fleet
must keep the shared worker token and protocol rules in mind.

## Trust assumptions and secure defaults

The deployment shape is one control plane per private LAN, one producing team,
and explicit operator control of the hosts. The security boundary is the
private network plus host firewall/ingress/CNI rules, not the optional
authentication layers. Keep the daemon port (default `4242`) and worker exec
port (default `9595`) private to the fabric; never expose them to the internet
or an untrusted LAN.

Defaults and limits you must account for before deploying:

- **No daemon TLS and no mTLS.** Credentials, cookies, job payloads, and
  optional worker tokens cross plaintext HTTP. A network observer can read or
  replay them. Terminate TLS in front of the daemon only where that deployment
  explicitly supports it; the daemon itself provides no transport security.
- **Authentication defaults to `disabled`.** With `-auth-mode` /
  `SANDMAN_AUTH_MODE` unset, Basic credentials present select `legacy-basic`
  (one global credential); otherwise the HTTP surface is unauthenticated.
  The optional `rbac` mode is a bounded, deny-by-default slice: route
  authorization is not complete across all REST, MCP, dashboard, and SSE
  surfaces. Do not present it as complete RBAC or tenant isolation.
- **The non-HTTP text protocol on `4242` is outside all HTTP auth modes.**
  Basic Auth and `rbac` do not cover it; firewall rules must restrict the
  port to the operator and worker hosts.
- **Worker authentication is optional and shared.** `SANDMAN_WORKER_TOKEN`
  (default off) is one shared plaintext bearer secret for host registration,
  worker cache/object routes, and `/exec`; it is not per-worker identity,
  mTLS, or authorization. A direct `/exec` without the token is
  unauthenticated when it is unset, and worker `/service` has no token check.
  Secret **environment** bindings travel in plaintext job requests; secret
  **file** mounts stay control-plane-local.
- **The Docker socket is root-equivalent.** The daemon and any worker with a
  Docker socket or privileged Docker-in-Docker sidecar can start privileged
  containers and effectively become root on that host. Running the daemon as
  a non-root service user is not a security boundary against a malicious job.
- **Kubernetes worker pods are privileged and use `hostNetwork`.** Pod
  NetworkPolicy does not cover `hostNetwork`; host or host-capable CNI rules
  are required. Cluster compromise is node/host compromise.
- **Workspaces and environments are not tenancy.** They scope ownership and
  configuration only. There is no physical tenant isolation, and any
  requirement for multiple teams, external writers, untrusted workers,
  regulated data, or differentiated access triggers the deferred identity,
  RBAC, and tenancy work described in the threat model.
- **Secrets are control-plane state, not configuration.** Secrets live in the
  daemon's secret store (`0700` directory, `0600` records and job mount files),
  not in `sandman.yaml`; backups omit secret material and process-backend jobs
  receive an explicit environment allowlist. Host root can still read state,
  audit files, and memory. Recreate secrets after restore; do not place
  credentials in pipeline specs, examples, or repository files.
- **Audit is best-effort and value-free.** Mutation and security audit records
  help detect misuse but have no request bodies, headers, query strings, or
  secrets, and host root can tamper with or delete the files. Audit is not a
  substitute for authorization or an external tamper-evident log.
- **mDNS discovery is link-local.** It advertises the daemon on the local
  segment; attach only for routed peers and restrict the segment accordingly.
- **Bounded opt-in features add boundaries, not new trust.** The filesystem
  object mirror is derived data written by the daemon, not shared authority;
  replication peer grants are scoped read-only credentials with pinned peer
  identities and TLS validation for transport, not per-user identity; the
  federation package is an in-memory prototype with no live network boundary.
  See [`docs/architecture/feature-boundaries.md`](docs/architecture/feature-boundaries.md) for the
  implemented-versus-deferred record.

If any of the threat model's seven deferral conditions no longer holds (for
example a second team writes pipelines or secrets, ingress is widened, or
4242/9595 are reachable beyond the named peers), stop treating the LAN as the
security boundary and complete the deferred work before processing production
data.

## Threat model and boundary documentation

Read these before evaluating a finding or hardening a deployment:

- [Threat model and deferral conditions](docs/concepts/sandman-threat-model.md) —
  trust boundaries, adversaries, principal risks, residual risks, the seven
  deferral conditions, and when full RBAC/tenancy becomes required.
- [Authentication and trust boundary](docs/operations/authentication.md) —
  auth modes, `legacy-basic`, the bounded `rbac` slice, sessions/OIDC,
  worker token, secret handling, environment isolation, and mutation audit.
- [Public/private boundary policy and release checklist](docs/contributing/public-private-boundary.md) —
  what may be public, what must never be committed, required human review,
  leak response, and release hygiene gates.
- [Feature boundaries](docs/architecture/feature-boundaries.md) — implemented bounded
  slices and explicit gaps for identity, approvals, storage, replication,
  federation, and capacity.
- [Workspace model and identity/RBAC boundary](docs/concepts/workspace-model.md#identity-rbac-and-multi-tenancy-boundary) —
  why workspace/environment ownership is not tenancy.
- [Operations runbook](deploy/ops/README.md) — service user, firewall rules,
  rollback, and host hardening steps.
- [Release qualification](docs/contributing/release-qualification.md) — qualification gates
  and evidence expectations for a release.
- [Dataset replication and trust](docs/architecture/dataset-replication-and-trust.md) —
  replication key, pin, and transport boundaries where replication is enabled.

## Residual risks

These are accepted limitations of the current single-team private-LAN
deployment, not hidden claims of safety. See the threat model for the full
table and mitigation evidence.

- Unauthenticated worker `/exec` (and unauthenticated `/service`) when
  `SANDMAN_WORKER_TOKEN` is unset; the shared token gates registration,
  cache/object routes, and `/exec` but is plaintext and not per-worker
  identity, and `/service` has no token check. A reachable worker is an
  executor unless the host firewall is applied on every node.
- Unauthenticated non-HTTP text protocol on `4242`; HTTP auth does not cover
  it, and no TLS protects either protocol.
- Partial HTTP route authorization in `rbac`; an authenticated caller may
  reach routes that authenticate but lack a resource-permission check.
  Partial coverage is a false-isolation risk and must not be described as
  complete RBAC.
- Session, cookie, CSRF, OIDC, and IdP exposure: no daemon-native TLS,
  sessions lost on restart, a compromised or misconfigured IdP can assert
  identities, and host root can read state and audit files.
- Promotion approval actor resolution is not fully wired to RBAC
  session/token principals; approval identity gaps fail closed but remain
  deferred.
- Secret material is excluded from backups, the secret store and job mount
  copies use `0700`/`0600` modes, and process-backend jobs receive an explicit
  environment allowlist. These properties are covered by tests in this tree,
  but the running binary must include them and host root can still read
  state, backup archives, logs, audit files, and process memory. Backups
  still contain non-secret control-plane state and must be protected
  accordingly.
- Docker socket and privileged DinD/hostNetwork workers are root-equivalent;
  job containers are not a hostile-tenant sandbox.
- Broad `4242`/`9595` exposure from missing or incomplete host/CNI rules turns
  a LAN misconfiguration into remote execution. The repository supplies rule
  artifacts and runbooks, not automatic enforcement.
- No daemon TLS means credentials and data are readable on-path; mDNS and
  agent egress can widen same-segment or autonomous access if not restricted.
- Audit records are best-effort and can be tampered with by host root.
- Bounded object mirror, pull replication, and federation slices have
  explicit gaps (no production-qualified replication, no live federation, no
  physical tenancy) documented in
  [`docs/architecture/feature-boundaries.md`](docs/architecture/feature-boundaries.md).

## Scope

### In scope

Reports are welcome for vulnerabilities in this repository's code,
configuration, scripts, workflows, and documentation, including:

- authentication or authorization bypass inside a documented mode, such as
  an `rbac` route that skips its wired permission check, token/credential
  scheme confusion, scope bypass, session fixation/revocation failure, CSRF
  or same-origin check bypass, or an authentication path that is weaker than
  documented;
- secret exposure through backups, job mounts, state files, process
  environments, logs, audit records, error messages, CLI output, or API
  responses where the documentation promises exclusion or redaction;
- path traversal, unsafe archive extraction, symlink/TOCTOU issues, SSRF or
  redirect bypass, TLS verification bypass, or signature/checksum
  verification bypass in connectors, object storage, replication, backup,
  updater, or release artifacts;
- a transform/job crossing a documented container, mount, network, or
  process-environment isolation boundary without already having host-root or
  Docker-socket access;
- a default or documented configuration that silently exposes a port,
  credential, secret, or capability contrary to this policy or the threat
  model;
- credentials, private keys, private endpoints, or other material forbidden
  by the public/private boundary present in the tracked tree or repository
  history;
- a documented security control (worker token, backup redaction, secret file
  modes, audit, qualification gate) that is claimed as implemented but is
  missing or fails closed/open incorrectly in the current tree.

### Out of scope

- Exposing `4242`, worker exec ports, MCP, or REST to an untrusted network or
  the internet, or omitting the host firewall, ingress CIDR restriction, or
  CNI/hostNetwork rule. The private-LAN requirement is explicit; an exposed
  deployment violating the documented trust assumptions is not by itself a
  product vulnerability.
- Compromise of the control-plane host, a worker host, a node, host root,
  the Docker socket, a privileged Docker-in-Docker sidecar, or operator
  credentials. These are root-equivalent by design.
- Known deferred or documented limitations: no daemon TLS, no per-worker
  identity/mTLS, no complete `rbac` route inventory, no physical tenancy,
  no production-qualified replication, no live federation, and the residual
  risks listed above. Report these only if you can show a behavior that
  contradicts the documentation, crosses a claimed mitigation, or turns a
  documented limitation into a new impact at the intended private-LAN
  boundary.
- Denial of service, resource exhaustion, or data corruption caused by a
  trusted operator submitting intentionally unbounded work, or by running
  unsupported/stale versions past the supported version policy.
- Vulnerabilities in third-party dependencies, container images, language
  runtimes, or infrastructure not maintained in this repository; report them
  upstream, and to this project only if Sandman's usage makes the impact
  materially different.
- Social engineering, phishing, physical access, and vulnerabilities that
  require attacking a different installation or a third party's deployment.
- Issues that can only be reproduced in a private fork or private deployment
  and are not present in the public repository; report those to that
  deployment's operator.

If a finding is borderline, report it privately with the threat model
reference and let the maintainers assess it. Ambiguous material or leaked
credentials should be reported with exact paths and severity rather than by
deleting files unilaterally.

## Safe disclosure expectations

- Test only against systems and data you own or are explicitly authorized to
  test. Prefer a local, isolated deployment with synthetic data, and stop as
  soon as you have demonstrated the impact.
- Do not access, modify, exfiltrate, or retain other people's data; do not
  pivot beyond the minimum needed to prove the issue; do not leave
  persistence, change production state, or disrupt service.
- Keep the report private. Do not publish details, proof-of-concept code, or
  indicators before a fix or mitigation is released, unless the maintainers
  and reporter agree to a different coordinated date.
- Give the maintainers a reasonable opportunity to investigate and remediate
  before public disclosure. We aim to acknowledge good-faith reports and
  coordinate a disclosure timeline with the reporter; there is no fixed
  response SLA, and complex issues or releases may need more time. A typical
  coordinated window is up to 90 days, with earlier disclosure possible when
  a fix or mitigation is available and agreed.
- Do not include live secrets in the report. Use synthetic values or a
  fingerprint, and if a secret has leaked, rotate it before or during
  reporting as described in the public/private boundary policy. Public forks
  cannot be recalled; treat published material as public forever.
- Once a fix ships, maintainers may publish a GitHub Security Advisory and,
  where warranted, request a CVE, with credit to the reporter if desired.
  We will not require you to publish exploit details or waive responsible
  testing requirements.
