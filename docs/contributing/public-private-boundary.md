# Public / private boundary policy and release checklist

Status: Stable — active policy and release checklist for the public/private
boundary. Applies to every tracked file, commit, pull request, issue, CI log,
container image, and release asset in this repository.

Owner: the repository maintainer. A release is not approved until the
checklist at the end of this document has been completed by a human.

## The rule

> Upstream generic primitives; keep private business logic, data,
> deployment, and strategy out of this repository.

MiladyOS and `sandman` are public starter-kit infrastructure. Anyone may fork
them and operate their own version. They must remain useful as general
platforms, not as a window into a private deployment's strategy or a
distribution channel for its private data. A private deployment is a user of
these platforms, not their product; public forks are allowed and are not a
support obligation.

## What may be public

- Generic platform code: scheduling, job execution, storage, registry,
  monitoring, secret handling, pipeline primitives, and their tests.
- Generic deployment templates and examples, using placeholders
  (`example.com`, `<registry>`, `<control-plane-host>`, `<cluster-domain>`)
  rather than a live private address.
- Public documentation, architecture notes, and threat models that describe
  the generic platform and its trust boundaries.
- Public keys and certificates that are intentionally published for
  discovery. A private key is never public, even when the matching
  certificate is.
- Open-source dependencies, pinned action versions, and public release
  binaries.

## What must never be committed here

- **Credentials and key material:** private keys, tokens, passwords, API
  keys, kubeconfigs, `.env` files, unsealed secrets, or CI secrets of any
  kind. Sealed-secret ciphertext is environment-specific and should be
  treated as private deployment state, not a public example.
- **Private endpoints and topology:** private domains, private registries,
  ingress hostnames, LAN addresses, node inventories, cluster names, and
  deployment values that describe a private environment.
- **Business evidence:** customer or supplier data, demand data, product or
  program data, sourcing observations, and private data rooms.
- **Financial models and results:** pricing, margin, capex, working-capital,
  payback, portfolio-return, or investment-return results for a private
  program.
- **Private roadmap:** product plans, fundraising material, investor decks,
  program portfolio, and unannounced strategy.
- **Private business logic:** qualification rules, cost models, decision
  policy, and transforms that encode a private strategy.
- **Private-repository access:** submodules, git URLs, CI checkouts, or
  build steps that require access to a private repository.

If a value would only be useful to someone trying to reproduce a private
deployment's business or environment, it does not belong here.

## Where private work lives

Private code, data, deployment values, and strategy stay in private
repositories and private data rooms. They are not vendored, mirrored,
submoduled, or fetched by CI in this repository. A public workflow must be
runnable by a fork with no private repository access and no repository
secrets beyond the fork's own publishing credentials.

A generic capability that a private deployment needs may be contributed here.
The contribution must be expressed as a platform primitive with generic
examples; the deployment's configuration and results stay private.

## Required human review

- Every pull request is reviewed by a human maintainer before merge. The
  author does not self-approve a release.
- A change that adds or edits any of the following requires an explicit
  maintainer review focused on this policy: authentication/authorization,
  secret handling, container images, registries, deploy manifests, CI
  workflows, release scripts, example data, or documentation that describes
  an environment.
- A release (tag, GitHub release, image push, release binary) requires the
  checklist below plus a recorded human sign-off in the release PR or
  workflow run.
- Ambiguous material is escalated to the maintainer; it is not deleted
  unilaterally. Prefer a report with exact paths over a risky broad deletion.

## If material leaks

1. **Do not repeat the value** in an issue, pull request, chat, commit
   message, or CI log. Refer to the file and a fingerprint, not the secret.
2. **Treat it as compromised.** Rotate or revoke the credential, key,
   token, or certificate before doing anything else. Removing a file from
   the tip does not remove it from history, forks, clones, or caches.
3. **Remove it from the working tree** in a small, reviewed commit, and add
   a scanner rule or path guard that prevents the same class of leak.
4. **Rewrite history only with the owner's explicit approval** and after
   coordinating clone/fork cleanup. A history rewrite is never a substitute
   for rotation.
5. **Record the incident**: what leaked, where, the rotation reference, the
   removal commit, and the follow-up. Keep the record in the private
   operations repository, not here.
6. **Public forks cannot be recalled.** Assume published material is public
   forever and rotate accordingly.
7. If the material is ambiguous (a plausible generic default, a public
   reference deployment address, a sealed secret), **report it with exact
   paths and severity** instead of making a broad deletion.
8. **Report privately.** Use the repository's private vulnerability
   reporting channel from [SECURITY.md](../../SECURITY.md#reporting-a-vulnerability)
   (the Security tab's "Report a vulnerability" / security advisory), not a
   public issue, pull request, discussion, or commit containing the value or
   exploit details. If private reporting is unavailable, open only a minimal
   public issue asking for a private channel, with the path and a
   non-reversible fingerprint and no secret value or reproduction details.

## Enforcement

- `.github/workflows/security.yml` runs a pinned secret scan and the
  release-hygiene check on every push to the main branch, every pull
  request, and manually.
- `scripts/secret-scan.sh` pins the scanner version and verifies its
  checksum. It scans the working tree and, on pull requests, the new commit
  range. It fails on a finding and never requires a private repository or a
  repository secret.
- `scripts/release-hygiene.sh` checks the tracked tree for credential-shaped
  files, private key blocks, private-repository access in the scanner
  workflow, and the presence of this policy. A pre-existing finding is
  recorded, with an owner and a reason, in
  `scripts/release-hygiene-baseline.txt`; that ledger is debt, not a blanket
  exception, and any new occurrence fails the gate. The gate also fails when
  a ledger entry lacks an owner or reason, or names a path that is no longer
  tracked.
- `.gitleaks.toml` carries platform key-material rules, so the pinned secret
  scan catches them in the working tree and in new commits.
- The `Release` tag workflow depends on a `hygiene` job that runs the same
  two scripts. A tag cannot publish when either check fails.
- Exceptions to a blocking rule require a reviewed allowlist entry with a
  written justification. Silence is not an exception.

## Release checklist

Complete before creating a tag, GitHub release, image push, or release
binary:

- [ ] `./scripts/release-hygiene.sh` passes locally and in CI.
- [ ] `./scripts/secret-scan.sh --tree` passes; a pull request also scans
      its new commits.
- [ ] The full applicable test suite and build pass on the release commit.
- [ ] Release notes and the changelog mention no private endpoint,
      credential, customer/supplier evidence, financial model, or
      unannounced roadmap.
- [ ] No workflow, image, or deploy template added by the release requires a
      private repository or a secret the public project does not own.
- [ ] Container images and artifacts are built from the public commit and
      pinned by digest or immutable tag; no mutable `:latest` dependency is
      introduced for a private deployment.
- [ ] A human maintainer has reviewed the diff since the previous release
      against this policy and recorded sign-off.
- [ ] Any known residual risk is written down in the release PR; it is not
      silently accepted. Every path in `scripts/release-hygiene-baseline.txt`
      has an owner and was not added by this release.

## Repository-specific notes (sandman)

Sandman is a generic job/data control plane. Do not add private pipeline
specs, business data, customer or supplier evidence, private image
references, or a live private deployment address to code, tests, examples,
or docs. Deployment manifests in `deploy/` are public reference material:
they may carry a reference LAN address, but never a credential or business
data, and new private addresses must not be added.

The worker image reference in `deploy/k8s/hook-configmap.yaml` and the test
that asserts it are public, version-pinned DockerHub references
(`docker.io/ogmiladyloki/sandman:worker-vX.Y.Z`). Update them together; do
not add a private registry or ingress reference. Generic material uses
`registry.example` or another placeholder.
