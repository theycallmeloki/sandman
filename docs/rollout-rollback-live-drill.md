# Live-cluster rollout and rollback drill (M9 `.5.12`)

This report records the executed live-cluster drill on 2026-12-19:
active Kubernetes workers were rolled from `worker-v0.3.29` back to
`worker-v0.3.28` against the running `0.3.29` daemon, observed as a mixed
fleet, then rolled forward to `worker-v0.3.29` and verified. The control-plane
daemon (`192.168.1.15:4242`, version `0.3.29`) remained unchanged; in-place
daemon downgrade across a state migration boundary is not a supported rollback
path (restore a verified pre-upgrade backup instead).

## Environment and baseline

- Kubernetes context: `admin@miladyos`.
- Active worker nodes: `talos-5oi-fsg`, `talos-e03-w4r`, `talos-of4-m85`
  (Ready). `talos-koo-1jr` was `NotReady,SchedulingDisabled`; its worker pod
  remained `0/2 Pending/Terminating` and was skipped by the rollout script, as
  designed.
- Daemon: `sandman 0.3.29` at `192.168.1.15:4242`, compatible with 5 hosts
  (including local `miladyos-r42` and remote-process `miladyos-sandmand`
  workers, which stayed on `0.3.29` throughout).
- Baseline fleet (`sandman host status --json`, 2026-12-19T06:06:20Z): 5 registered
  hosts, 0 drained/draining, 0 in-flight jobs, 0 leases; all 5 reported
  `version: 0.3.29`, `protocol: 1`, `compatible: true`.
- Baseline K8s pods: the three active workers `2/2 Running` on
  `docker.io/ogmiladyloki/sandman:worker-v0.3.29`; `sandman-worker-talos-koo-1jr`
  `0/2 Pending` on `worker-v0.3.29`.
- ArgoCD: `sandman` Application `Synced/Healthy` at revision
  `aa077bfa1ab3f53055013b11a745d97e5fc6ba7d`, with syncPolicy
  `{"automated":{"prune":true,"selfHeal":true},"syncOptions":["CreateNamespace=true"]}`.

## Commands and guardrails

Because git `main` remains pinned to `worker-v0.3.29` while the drill
temporarily rolled to `worker-v0.3.28`, ArgoCD automated sync/selfHeal was
paused for the drill and restored exactly afterward:

```sh
# capture original spec.syncPolicy, then pause
kubectl -n argocd patch application sandman --type merge \
  -p '{"spec":{"syncPolicy":null}}'

scripts/rollout-worker.sh 0.3.28 --yes --skip-push
# capture mixed-version fleet evidence, then roll forward
scripts/rollout-worker.sh 0.3.29 --yes --skip-push

# restore original spec.syncPolicy and hard-refresh
kubectl -n argocd patch application sandman --type merge \
  -p '{"spec":{"syncPolicy":{"automated":{"prune":true,"selfHeal":true},"syncOptions":["CreateNamespace=true"]}}}'
kubectl -n argocd annotate application sandman argocd.argoproj.io/refresh=hard --overwrite
```

The live run used the rollout script with legacy-worker verification support
(described under Findings/fixes). Deploy pin files were rewritten to
`worker-v0.3.28` during rollback and back to `worker-v0.3.29` during
roll-forward; after the drill both pins matched committed `HEAD` exactly.

## Rollback result (`0.3.29` -> `0.3.28`)

Command start `06:06:21Z`, end `06:09:31Z`; observed wall time **189,990 ms
(3m10s)**.

- Image manifest check + pin rewrite + `kubectl apply -k` + hook restart:
  `06:06:21Z`–`06:06:32Z`.
- Per-worker sequence (strictly serial `drain -> delete -> Ready/new image ->
  undrain`):
  - `talos-5oi-fsg`: deleted `06:06:32Z`, Ready on `worker-v0.3.28`
    `06:09:10Z` (**158s**);
  - `talos-e03-w4r`: deleted `06:09:10Z`, Ready `06:09:20Z` (**10s**);
  - `talos-of4-m85`: deleted `06:09:20Z`, Ready `06:09:30Z` (**10s**);
  - `sandman-worker-talos-koo-1jr` skipped (non-running/Pending/Terminating).
- Script verification succeeded: all three rolled worker nodes registered and
  were compatible as legacy peers.

Mixed-fleet snapshot at `06:09:31Z`:

| Host | Reported version | Protocol | Legacy | Compatible | Pod image |
| --- | --- | --- | --- | --- | --- |
| `miladyos-r42` | `0.3.29` | `1` | no | `true` | local process |
| `miladyos-sandmand` | `0.3.29` | `1` | no | `true` | remote process |
| `talos-5oi-fsg` | omitted | omitted | `true` | `true` | `worker-v0.3.28` |
| `talos-e03-w4r` | omitted | omitted | `true` | `true` | `worker-v0.3.28` |
| `talos-of4-m85` | omitted | omitted | `true` | `true` | `worker-v0.3.28` |

The three legacy hosts carried the daemon compatibility warning:
`legacy worker protocol: registration omitted protocol/version/capabilities;
supported with legacy inline input and no streaming/drain features advertised`.
All active pods were `2/2 Running` on `worker-v0.3.28`; `host status --json`
showed 5 registered hosts, all active/undrained, 0 in-flight jobs, 0 leases.
The mixed fleet therefore had current `0.3.29` daemon + mixed legacy/current
workers, all reported compatible.

## Roll-forward result (`0.3.28` -> `0.3.29`)

Command start `06:09:31Z`, end `06:14:33Z`; observed wall time **302,166 ms
(5m02s)**.

- Image manifest check + pin rewrite + apply + hook restart:
  `06:09:31Z`–`06:09:43Z`.
- Per-worker sequence:
  - `talos-5oi-fsg`: deleted `06:09:43Z`, Ready on `worker-v0.3.29`
    `06:14:12Z` (**269s**);
  - `talos-e03-w4r`: deleted `06:14:12Z`, Ready `06:14:22Z` (**10s**);
  - `talos-of4-m85`: deleted `06:14:22Z`, Ready `06:14:33Z` (**11s**);
  - `sandman-worker-talos-koo-1jr` skipped.
- Final verification: all three rolled nodes reported
  `version: 0.3.29`, `protocol: 1`, `compatible: true`.

Final state at `06:14:33Z`:

- Daemon `0.3.29`; all 5 registered hosts report `0.3.29`, protocol `1`,
  compatible `true`; 0 drained/draining, 0 in-flight jobs, 0 leases.
- Three active K8s worker pods `2/2 Running` on
  `docker.io/ogmiladyloki/sandman:worker-v0.3.29`.
- `sandman-worker-talos-koo-1jr` remained `0/2 Terminating/Pending`
  (`talos-koo-1jr` node `Unknown`/unschedulable), unchanged by the drill.
- Live hook ConfigMap serves
  `const workerImage = 'docker.io/ogmiladyloki/sandman:worker-v0.3.29'`;
  hook Deployment `1/1` running.
- Deploy pins match committed `HEAD` (`git diff --exit-code` on both pin files
  passed). ArgoCD syncPolicy restored exactly and Application is
  `Synced/Healthy` at revision
  `aa077bfa1ab3f53055013b11a745d97e5fc6ba7d`.

## Findings and fixes from the live run

1. **Legacy workers omit advertised version/protocol.** `worker-v0.3.28`
   registers as legacy protocol: `sandman nodes --json` omits `version` and
   `protocol`, sets `legacyProtocol: true`, `compatible: true`, and a
   compatibility warning. The pre-drill `rollout-worker.sh` final check
   required `"version":"<target>"` and failed on valid legacy rollback. Fixed
   to verify every rolled node by name: require registration and
   `compatible: true`; accept omitted version only with
   `legacyProtocol: true` after the pod was verified Ready on the target image;
   require exact `<version>` when advertised. Smoke coverage was added for the
   legacy rollback path (`scripts/rolling-upgrade-smoke.sh`).
2. **Stale hook ConfigMap mount caused long first-pod delays.** Kubernetes
   events showed the first recreated worker pod using the previous image before
   being replaced with the target image:
   - rollback: `talos-5oi-fsg` pod recreated as `worker-v0.3.29` at
     `06:06:39Z`, then killed/recreated as `worker-v0.3.28` at `06:09:01Z`;
   - roll-forward: recreated as `worker-v0.3.28` at `06:09:47Z`, then
     killed/recreated as `worker-v0.3.29` at `06:13:59Z`.
   The hook Deployment rollout itself completed promptly (`06:06:32Z` and
   `06:09:43Z`), so the initial render was serving a stale ConfigMap copy.
   The original 5m `--wait-timeout` was only ~31s above the observed 269s
   delay. Hardened `rollout-worker.sh` to poll the running hook pod's mounted
   `/node/hooks/sync.js` for the target image before deleting worker pods and
   raised the default `--wait-timeout` to `10m`. The hook probe was validated
   against the live hook pod (target marker returns 0; wrong marker returns 1)
   and the rollout smoke/deterministic drill pass; the full live soak was not
   repeated to avoid unnecessary churn.
3. **ArgoCD selfHeal must be paused for a live rollback drill when git still
   pins the newer image.** Otherwise the live hook ConfigMap drifts back to
   git's pin during the drill. This was paused and restored exactly; documented
   in [rolling-upgrades.md](rolling-upgrades.md).
4. **`talos-koo-1jr` node remains NotReady/SchedulingDisabled.** Its worker pod
   was skipped; the live drill qualified the three active worker nodes only.
   Node recovery requires the operator decision recorded in
   [third-audit-archive.md](third-audit-archive.md); do not force-delete or
   uncordon without approval. `restart`/rollback for that node remains
   unexercised until it is Ready.
5. **Daemon downgrade boundary.** The daemon was intentionally left at
   `0.3.29`. In-place daemon downgrade across state migrations is unsupported;
   daemon rollback requires restoring a verified pre-upgrade backup
   ([compatibility.md](compatibility.md), [upgrade-recovery.md](upgrade-recovery.md)).
6. **No live job execution during the legacy window.** Mixed-fleet
   registration, compatibility negotiation, drain/undrain, pod readiness,
   image verification, and pin/Argo state were exercised live; no production
   job was submitted specifically during the v0.3.28 window. Wire-level
   execution compatibility remains covered by
   `make test-compatibility` and the expected-outcome matrix.

## Follow-ups

- Repair `talos-koo-1jr` through the operator-approved cluster recovery path,
  then include it in a future rolling check.
- Optionally pre-pull target worker images on active nodes and re-run the
  hardened hook-pin wait during a maintenance window; expect the first-pod
  delay to drop once ConfigMap convergence and image availability are warm.
- Keep the ArgoCD pause/restore step in the rollback runbook for drill
  scenarios; for a real rollback, either commit the rollback pin to git or
  keep automated sync paused until the fleet converges.
