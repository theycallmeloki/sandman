# Staged rollout and rollback drill

Status: Historical — executed test-environment drill record, observed
2026-12-19.

This report records the executed test-environment drill for
[`scripts/rollout-rollback-drill.sh`](../../scripts/rollout-rollback-drill.sh).
It exercises the real `scripts/rollout-worker.sh` orchestration against a
deterministic stub Kubernetes/docker/sandman environment, then runs the
mixed worker/daemon compatibility contract probe.

## Executed command

```sh
scripts/rollout-rollback-drill.sh
```

Observed on 2026-12-19 in a clean repository checkout; exit code `0`,
total wall time about 5.1 seconds (the compatibility Go probe accounts for
most of it).

## Environment and initial state

- Real script under test: `scripts/rollout-worker.sh` (copy in the drill's
  temporary tree).
- Stubs: `kubectl` (pod list/delete/apply/rollout), `docker manifest inspect`,
  and `sandman` (`host drain`, `host undrain`, `host status`, `nodes --json`).
  Pod delete updates the stub pod's image from the current hook pin; `nodes
  --json` derives worker versions from the stub pod images, so the script's
  final fleet-version verification is exercised rather than skipped.
- Initial mixed fleet: `sandman-worker-node-a` on
  `test/sandman:worker-v0.3.27`, `sandman-worker-node-b` on
  `test/sandman:worker-v0.3.28`; the copied deploy pins were staged at
  `worker-v0.3.29`.
- Poll interval `ROLLOUT_POLL_INTERVAL=0.05`; per-worker drain/wait timeouts
  `1m`.

## Upgrade result

Command invoked by the drill:

```sh
scripts/rollout-worker.sh 0.3.29 --yes --skip-push --registry test \
  --drain-timeout 1m --wait-timeout 1m
```

Observed elapsed: `214 ms` (stub waits are immediate; this measures script
orchestration overhead, not real pod scheduling or drain time). Verified:

- both deploy pin locations (`deploy/k8s/hook-configmap.yaml` and
  `deploy/k8s/test/sync.test.js`) changed to `test/sandman:worker-v0.3.29`;
- both running pods converged to `Running` on
  `test/sandman:worker-v0.3.29`;
- the action log verifies strict per-worker serialization:
  `drain node-a -> delete node-a -> undrain node-a -> drain node-b ->
  delete node-b -> undrain node-b`;
- final `host status --json` and `nodes --json` verification passed.

## Rollback result

The drill then ran the same script for the previous known-good release:

```sh
scripts/rollout-worker.sh 0.3.28 --yes --skip-push --registry test \
  --drain-timeout 1m --wait-timeout 1m
```

Observed elapsed: `212 ms`. Verified:

- both deploy pins rewrote to `test/sandman:worker-v0.3.28`;
- both running pods converged to `Running` on
  `test/sandman:worker-v0.3.28`;
- the same strict serial drain/delete/undrain ordering held for both workers;
- final fleet-version verification passed.

## Compatibility behavior

The drill ran the targeted mixed-version contract probe:

```sh
go test -count=1 -run '^TestCompatibilityMatrixMixedWorkerDaemonWireContracts$' .
```

Result: `passed` (reported by the drill). The broader expected-outcome matrix
(`make test-compatibility`) covers old/new CLI, daemon, worker, registration
token, capability/version negotiation, state/backup fixtures, and
pass/fail/unsupported outcomes; see [compatibility.md](../reference/compatibility.md).

## Follow-ups and limitations

1. **Stub environment, separate from the live-cluster drill.** This drill
   proves orchestration, pin rewriting, serial drain/delete/undrain ordering,
   final version verification, and scripted rollback behavior without touching
   a cluster. It does not measure real Kubernetes scheduling, pod readiness
   latency, hook ConfigMap convergence, or real drain convergence. A separate
   live-cluster drill was executed on the active K8s workers; no standalone
   report is checked in.
2. **Daemon downgrade boundary.** Worker rollback to the prior image is not a
   daemon/state downgrade. Never downgrade the daemon across a state migration
   boundary without restoring a pre-upgrade backup; see
   [compatibility.md](../reference/compatibility.md) and
   [upgrade-recovery.md](../operations/upgrade-recovery.md).
3. **Real `v0.3.29` fleet context.** The stub drill did not touch production.
   A separate live-cluster drill later rolled the three active K8s workers
   (`worker-1`, `worker-2`, `worker-3`) back to `worker-v0.3.28`
   and forward to `worker-v0.3.29`; `worker-4` remained `0/2 Pending`
   because its node is NotReady.
4. **Pin commit discipline.** `rollout-worker.sh` intentionally leaves the two
   pin files modified for review/commit; the drill copies the tree, so no
   repository pin was changed.
5. **Runbook gap addressed.** The operator sequence and rollback constraints
   are documented in [rolling-upgrades.md](../operations/rolling-upgrades.md),
   [worker-draining.md](../operations/worker-draining.md), and
   [runbook-operations.md](../operations/runbook-operations.md); this drill report is linked
   from the rolling-upgrade and operations runbooks.
