# Rolling worker upgrades

`scripts/rollout-worker.sh` rolls the Kubernetes worker fleet one pod at a
time with release-pin validation, host draining, readiness/version checks,
and final verification.

## Flow

```sh
scripts/rollout-worker.sh 0.3.28 --yes
# or reuse a CI-built image:
scripts/rollout-worker.sh 0.3.28 --yes --skip-push
```

Options: `--registry REG`, `--context NAME`, `--drain-timeout DUR`
(default `5m`), `--drain-policy wait|cancel` (default `wait`),
`--wait-timeout DUR` (default `5m`), `--no-drain`, `--no-verify`.

1. **Pin validation:** reads `const workerImage` from
   `deploy/k8s/hook-configmap.yaml` and the pinned image assertion from
   `deploy/k8s/test/sync.test.js`; fails before changing anything if either
   is missing or they disagree.
2. **Image validation:** with `--skip-push`, `docker manifest inspect`
   confirms the image is pullable; without it, builds
   `deploy/k8s/Dockerfile.worker` with `--build-arg VERSION=<version>`,
   verifies the built image reports that version, and pushes it.
3. **Pin rewrite:** rewrites both pin locations to the full image reference
   and rejects a rewrite that did not take.
4. **Control-plane apply:** `kubectl apply -k deploy/k8s`, restarts the hook
   deployment, and waits for its rollout status.
5. **Roll one worker at a time** for each `app=sandman-worker` pod:
   - `sandman host drain <node> --timeout <drain-timeout>
     --cancel-policy <drain-policy> --wait --wait-timeout <wait-timeout>
     --reason rolling-upgrade-v<version> --json` (drain CLI waits until the
     host reports zero in-flight jobs/leases; honors configured policy).
   - delete only that pod (`kubectl delete pod <pod> --wait=false`);
   - poll until that pod is `Running` and `Ready` with the new image;
   - `sandman host undrain <node> --json`.
6. **Verify:** `sandman host status --json` succeeds and `sandman nodes
   --json` reports a worker version matching `<version>`.

The pin rewrite is intentionally left uncommitted for review (ArgoCD
reconciles from git; commit and push it as part of the release so git does
not drift back to the old pin on the next sync).

## Smoke validation

`scripts/rolling-upgrade-smoke.sh` runs the real rollout script against stub
`docker`/`kubectl`/`sandman` commands in a temporary copy of the pin files
and asserts the rolling order (`drain -> delete one pod -> ready on new image
-> undrain` for each worker), pin rewrite, final `nodes --json` version
verification, and rejection of mismatched release pins. Output:
`rolling-upgrade-smoke: OK`.

## Safe rollback

For the executed test-environment staged rollout/rollback drill evidence and
limitations, see [rollout-rollback-drill.md](rollout-rollback-drill.md) (run
with `scripts/rollout-rollback-drill.sh` or
`make rollout-rollback-drill`).

1. If the fault is in a newly upgraded worker, drain its host first with
   `sandman host drain <node> --timeout 5m --cancel-policy wait --wait`.
2. Re-run `scripts/rollout-worker.sh <previous-version> --yes --skip-push`
   using the known-good CI image, or revert the two pin files and
   `kubectl apply -k deploy/k8s`, restart the worker-hook deployment, and
   roll pods back one at a time with the same drain/delete/wait-ready/
   undrain sequence.
3. Verify `sandman nodes --json` reports the old version for every worker
   before undraining the last host.
4. Never in-place downgrade the daemon across a state migration boundary
   without restoring a pre-upgrade backup (see [compatibility.md](compatibility.md)
   and [backup.md](backup.md)). Worker protocol/major-version negotiation
   refuses incompatible peers with HTTP 426 and warns on supported skew, so
   stop the rollout if workers register with compatibility warnings or
   refusals.
