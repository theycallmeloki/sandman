# Rolling worker upgrades

`scripts/rollout-worker.sh` rolls the Kubernetes worker fleet one pod at a
time with release-pin validation, host draining, readiness/version checks,
and final verification. Supported release windows, mixed daemon/CLI/worker
behavior, and verified-combination reports are summarized in
[upgrade-compatibility.md](upgrade-compatibility.md); daemon state migrations
remain an offline stop-upgrade-validate procedure.

## Flow

```sh
scripts/rollout-worker.sh 0.3.28 --yes
# or reuse a CI-built image:
scripts/rollout-worker.sh 0.3.28 --yes --skip-push
```

Options: `--registry REG`, `--context NAME`, `--drain-timeout DUR`
(default `5m`), `--drain-policy wait|cancel` (default `wait`),
`--wait-timeout DUR` (default `10m`; bounds drain, hook-pin convergence, and
each pod Ready wait), `--no-drain`, `--no-verify`.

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
   deployment, waits for its rollout status, then polls the running hook
   pod's mounted `/node/hooks/sync.js` until it contains the target image
   before touching any worker pod. A freshly restarted hook pod can briefly
   mount a stale ConfigMap copy; deleting pods before the hook serves the new
   pin recreates them with the previous image and stalls the rollout.
5. **Roll one worker at a time** for each `app=sandman-worker` pod:
   - `sandman host drain <node> --timeout <drain-timeout>
     --cancel-policy <drain-policy> --wait --wait-timeout <wait-timeout>
     --reason rolling-upgrade-v<version> --json` (drain CLI waits until the
     host reports zero in-flight jobs/leases; honors configured policy).
   - delete only that pod (`kubectl delete pod <pod> --wait=false`);
   - poll until that pod is `Running` and `Ready` with the new image;
   - `sandman host undrain <node> --json`.
6. **Verify:** `sandman host status --json` succeeds and every rolled worker
   host is present in `sandman nodes --json` and `compatible: true`. Current
   workers must report `<version>`; pre-capability workers that omit
   version/protocol (for example `worker-v0.3.28`) are accepted only as
   explicit `legacyProtocol: true` registrations after their pod image was
   verified Ready.

The pin rewrite is intentionally left uncommitted for review (ArgoCD
reconciles from git; commit and push it as part of the release so git does
not drift back to the old pin on the next sync).

## Smoke validation

`scripts/rolling-upgrade-smoke.sh` runs the real rollout script against stub
`docker`/`kubectl`/`sandman` commands in a temporary copy of the pin files
and asserts the rolling order (`hook pin wait -> drain -> delete one pod ->
ready on new image -> undrain` for each worker), pin rewrite, versioned and
legacy `nodes --json` verification, and rejection of mismatched release
pins. Output:
`rolling-upgrade-smoke: OK`.

## Safe rollback

For the executed test-environment staged rollout/rollback drill evidence and
limitations, see [rollout-rollback-drill.md](../contributing/rollout-rollback-drill.md) (run
with `scripts/rollout-rollback-drill.sh` or
`make rollout-rollback-drill`).

1. If the fault is in a newly upgraded worker, drain its host first with
   `sandman host drain <node> --timeout 5m --cancel-policy wait --wait`.
2. If ArgoCD automated sync/selfHeal tracks a git revision still pinned to
   the newer image, pause automated sync for the `sandman` Application (or
   commit the rollback pin to git) before applying the rollback pin; restore
   the `syncPolicy` after the drill/rollback so git stays authoritative.
3. Re-run `scripts/rollout-worker.sh <previous-version> --yes --skip-push`
   using the known-good CI image, or revert the two pin files and
   `kubectl apply -k deploy/k8s`, restart the worker-hook deployment, wait
   until the hook serves the old pin, and roll pods back one at a time with
   the same drain/delete/wait-ready/undrain sequence.
4. Verify every rolled host is present and compatible in
   `sandman nodes --json` before considering the rollback complete. Current
   workers report the old version; pre-capability releases such as
   `worker-v0.3.28` register with `version` omitted/`legacyProtocol: true`
   and `compatible: true` (see [compatibility.md](../reference/compatibility.md)).
5. `scripts/rollout-worker.sh` verifies the hook serves the target pin and
   defaults `--wait-timeout` to `10m`; keep a margin above observed pod/image
   and ConfigMap convergence time.
6. Never in-place downgrade the daemon across a state migration boundary
   without restoring a pre-upgrade backup (see [compatibility.md](../reference/compatibility.md)
   and [backup.md](backup.md)). Worker protocol/major-version negotiation
   refuses incompatible peers with HTTP 426 and warns on supported skew, so
   stop the rollout if workers register with compatibility warnings or
   refusals.

## Rolling the binary fleet

For a non-Kubernetes fleet, run `sandman update` per node, workers first,
the daemon last (its restart is a brief control-plane blip that workers'
heartbeats ride through). An update replaces the file, not the running
process: the daemon keeps executing the old build (and `sandman status`
reports its version) until it is restarted (`systemctl restart sandman` on
Linux, `launchctl kickstart -k gui/$(id -u)/dev.sandman.daemon` on macOS).

Update workers one at a time, verify they rejoin with the expected version
(`sandman nodes --json` and `sandman status`), then update and restart the
daemon. If an update introduces a compatibility warning or refusal, stop and
follow the rollback sequence above. An optional companion checkout may ship
a script that walks a fixed fleet manifest over ssh, restarts each unit only
when an update was installed, and prints the final fleet view; the core
procedure is the per-node update order above.
