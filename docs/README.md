# Sandman documentation

Start with the journey that matches what you are trying to do. The root
[README](../README.md) is the product overview, [CONTRIBUTING.md](../CONTRIBUTING.md)
covers development and release work, and [SECURITY.md](../SECURITY.md) is the
vulnerability-reporting entrypoint. Page `Status:` metadata follows
[documentation-conventions.md](documentation-conventions.md).

**All pages:** the generated [documentation catalogue](reference/documentation-catalogue.md)
indexes every active guide, reference, architecture record, ADR, and policy.

## Get started

- [Quickstart](getting-started/quickstart.md) — first local pipeline from an empty directory.
- [Installation and fleet setup](getting-started/installation.md) — binary install, daemon hosts, and workers.
- [Local project workflows](getting-started/local-workflows.md) — `init`, `validate`, `plan`, `apply`, and `dev`.
- [Runnable examples](examples/README.md) — reference projects and their specifications.

## Understand

- [Product positioning](concepts/product-positioning.md) — target users, guarantees, and trust boundary.
- [Architecture overview](architecture/architecture.md) — control plane, workers, jobs, and state.
- [Correctness invariants](architecture/correctness-invariants.md) — normative behavior contracts and limits.
- [Compatibility and mixed-version interoperation](architecture/compatibility.md) — rolling-upgrade guarantees.

## Build

- [Declarative project definitions](guides/project-definition.md) — `sandman.yaml` structure and validation.
- [End-to-end workflows](guides/workflows.md) — pipelines, jobs, replay, and backfill paths.
- [Dataset contracts and drift](guides/dataset-contracts.md) — contract fixtures and failure behavior.
- [Source connectors](connectors/README.md) — connector landing index and per-source guides.

## Investigate

- [Observing runs](guides/observing.md) — status, logs, metrics, and health.
- [Failure recovery](guides/failure-recovery.md) — diagnose and recover failed jobs and revisions.
- [Revision comparison and promotion](guides/revision-comparison-and-promotion.md) — compare, assess, and promote revisions.

## Operate

- [Operations](operations/operations.md) — day-two ownership, limits, and procedures.
- [Operations runbook](operations/runbook-operations.md) — incident and recovery procedures.
- [Backup, restore, and verification](operations/backup.md) — archives, drills, and semantic verification.
- [Rolling upgrades and upgrade recovery](operations/upgrade-recovery.md) — drain, upgrade, and roll back safely.
- [Authentication and trust boundary](operations/authentication.md) — private-network assumptions and controls.

## Reference

- [Command guide](reference/command-guide.md) — commands grouped by task and workflow.
- [CLI reference](reference/cli-reference.md) — syntax, flags, and examples.
- [JSON output and scripting contracts](reference/json-contracts.md) — schemas, envelopes, and exit codes.
- [Cross-release compatibility matrix](reference/compatibility.md) — supported version pairs and evidence lanes.
- [Capability support matrix](reference/capability-support-matrix.md) — generated capability maturity and limits.

## Contribute

- [Documentation conventions](documentation-conventions.md) — single documentation policy: placement, naming, maturity, history, and generated docs.
- [Test environment](contributing/test-environment.md) — determinism, isolation, and focused test targets.
- [Release qualification gates](contributing/release-qualification.md) — required gates and CI/release wiring.
- [Regression coverage map](contributing/regression-coverage-map.md) — invariants mapped to tests and gates.
- [Public/private boundary](contributing/public-private-boundary.md) — what belongs in the repository.

## Historical records

Point-in-time audit, verification, recheck, acceptance, planning,
benchmark-investigation, and manual-test records are frozen and
non-authoritative in the [engineering archive](audits/archive/README.md). They
are not part of the current reading path; see the
[archive index](audits/archive/README.md#archive-index) for retained evidence
and provenance.

## Maintenance

- Add a page to the matching category above and label its maturity per
  [documentation-conventions.md](documentation-conventions.md); the generated
  catalogue indexes all pages.
- Keep generated files (`state-ownership.md`, `qualification-matrix.md`,
  `reference/capability-support-matrix.md`, `reference/documentation-catalogue.md`)
  synchronized from their sources.
- Keep new investigations out of the active reading path; follow
  [documentation-conventions.md](documentation-conventions.md#current-documentation-and-historical-records).
- Run `scripts/check-lifecycle-docs-policy.sh --static-only` after doc or link
  changes; see [link-checking.md](contributing/link-checking.md) for fixes.
