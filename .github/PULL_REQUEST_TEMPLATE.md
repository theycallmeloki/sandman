# Pull request

## Behavioral summary

- What changes for users, operators, API/SDK clients, or stored state?
- What is intentionally out of scope?
- Public issue/ADR references only (see
  [documentation conventions](../docs/documentation-conventions.md)).

## Tests and edge cases

List the checks you actually ran, including edge cases, with exact commands
and results (not "looks good").

| Command | Result (pass/fail, counts, skips) |
| --- | --- |
| e.g. focused `go test ...` target | |

- [ ] Focused tests cover the changed behavior and relevant edge cases
  (failure/cancel/retry, empty or boundary input, migration, auth failure).
- [ ] Behavior/contract changes are reflected in `go test ./conformance/`
  (targeted subset is fine; note what was not run).
- [ ] `gofmt -l .` is clean, `go vet ./...` passes, and `make build` succeeds.
- [ ] Docs/code touched by a rename or policy change pass
  `make check-lifecycle-docs-policy`.

Test environment knobs and conventions are in
[CONTRIBUTING.md](../CONTRIBUTING.md).

## Compatibility and migration

- [ ] No change to API/JSON wire fields, CLI flags, environment variables,
  persisted state paths, or schema versions; or the change adds a documented
  compatibility/deprecation path.
- [ ] Compatibility impact stated in
  [docs/reference/compatibility.md](../docs/reference/compatibility.md); release/binary matrix
  changes update
  [docs/contributing/compatibility-binary-matrix.md](../docs/contributing/compatibility-binary-matrix.md).
- [ ] Relevant checks run: `make test-compatibility`,
  `make test-compatibility-binary`, or
  `make test-compatibility-releases` (note which apply).
- [ ] Existing installations/state have a migration or upgrade step; old and
  new binaries interoperate as documented.

## Docs and maturity

- [ ] User/operator docs updated to match behavior; reader navigation updated
  in [docs/README.md](../docs/README.md).
- [ ] Document status/maturity labels are accurate (canonical `Stable`,
  `Preview`, `Experimental`, `Design`, `Historical`, or `Generated`; the page
  `Status:` line and docs-home row agree) and
  [docs/architecture/feature-boundaries.md](../docs/architecture/feature-boundaries.md) reflects scope
  changes.
- [ ] `docs/operations/state-ownership.md` regenerated from `internal/stateinventory` if
  state changed; never hand-edited.
- [ ] Links resolve and changed lifecycle/state/correctness docs pass
  `make check-lifecycle-docs-policy`.
- [ ] Names describe behavior, capability, contract, or version, not
  development history; historical material belongs under
  `docs/audits/archive/` per the
  [documentation conventions](../docs/documentation-conventions.md).

## Security and secret handling

Report security vulnerabilities privately under
[SECURITY.md](../SECURITY.md#reporting-a-vulnerability), not in a public issue
or pull request.

- [ ] No credentials, key material, tokens, private endpoints/topology,
  customer or business data, or private-repository access were added; the
  change follows the
  [public/private boundary](../docs/contributing/public-private-boundary.md).
- [ ] Changes touching authentication/authorization, secret handling,
  container images, registries, deploy manifests, CI workflows, release
  scripts, example data, or environment docs request explicit maintainer
  review under that policy.
- [ ] `./scripts/release-hygiene.sh` and `./scripts/secret-scan.sh --tree`
  pass locally (CI's Security workflow also scans new commits).
- [ ] Any new workflow/script remains fork-safe and needs no repository
  secret or private repository.

## Rollout and release-note impact

- [ ] Operator rollout/upgrade steps and restart requirements are stated
  (see [installation](../docs/getting-started/installation.md),
  [rolling upgrades](../docs/operations/rolling-upgrades.md), and
  [upgrade recovery](../docs/operations/upgrade-recovery.md)).
- [ ] Release-note/changelog entry or "no release-note impact" is stated;
  user-visible behavior changes are described in user terms. Use a
  `Release-Note-Category:` / `Release-Note-Summary:` commit trailer when the
  default release-note classification or wording needs an explicit override
  (see [release qualification](../docs/contributing/release-qualification.md#release-note-generation)).
- [ ] Qualification registry/matrix changes pass
  `scripts/qualification-matrix.sh --check` and follow
  [release qualification](../docs/contributing/release-qualification.md) and
  [qualification matrix](../docs/contributing/qualification-matrix.md).
- [ ] CI gate or required-check changes (for example the required
  `correctness` job) are called out and coordinated.

## Rollback and risk notes

- [ ] Rollback path and ability to run the previous binary/state is stated
  (or the reason it is not reversible).
- [ ] Known risks, residual issues, and follow-ups that are intentionally
  out of scope are listed here.
