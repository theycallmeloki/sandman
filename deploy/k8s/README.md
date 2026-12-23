# Sandman on Kubernetes

The `sandman` ArgoCD application applies this directory into the `sandman`
namespace. It contains the per-node privileged worker fleet, the
metacontroller hook, and the Prometheus monitor for the LAN Sandman daemon.

## HTTP Basic Auth

When the daemon is configured with HTTP Basic Auth, the worker fleet and
Prometheus must use the same credentials. Create the two Kubernetes
Secrets out of band (never commit the values):

```sh
kubectl -n sandman create secret generic sandman-auth \
  --from-literal=username=operator \
  --from-literal=password='replace-me'
kubectl -n monitoring create secret generic sandman-auth \
  --from-literal=username=operator \
  --from-literal=password='replace-me'
```

- `hook-configmap.yaml` injects `SANDMAN_AUTH_USER` and
  `SANDMAN_AUTH_PASSWORD` into each worker from `sandman/sandman-auth`.
  Workers use those credentials for `/api/v1/hosts` registration.
- It also injects `SANDMAN_WORKER_TOKEN` from the optional `workerToken`
  key in the same Secret. Leave that key absent to keep worker-token
  enforcement off (the default); when the daemon sets
  `SANDMAN_WORKER_TOKEN`, add the key with the same value and restart the
  worker fleet. See `deploy/ops/README.md` for the rollout order and the
  no-TLS caveat.
- `sandmand-monitor.yaml` attaches the same credentials to the
  ServiceMonitor scrape.
- The worker image must be new enough to send the credentials; see
  "Releasing and rolling the worker image" for the pinned tag and how a
  rollout updates it.

If the daemon has auth disabled, the headers are harmless but the Secrets
may be omitted once the hook is also updated to not require them.

## Releasing and rolling the worker image

Releases are tag-driven: pushing `vX.Y.Z` runs
`.github/workflows/release.yml`, which publishes the binaries stamped
`X.Y.Z` (no leading `v`) and, when the `DOCKERHUB_USERNAME` /
`DOCKERHUB_TOKEN` repository secrets are present, builds and pushes
`docker.io/ogmiladyloki/sandman:worker-vX.Y.Z`. The image is built from
`deploy/k8s/Dockerfile.worker` with the same version, and the job refuses
to push if `sandman -version` inside the image does not report `X.Y.Z`.
Without the secrets the release is binary-only and the image job skips
with a warning.

The k8s worker fleet is pinned separately, so after the release:

```sh
# Confirm the hook pin, the hook test pin and a freshly built binary agree.
make release-check VERSION=x.y.z

# Rewrite both pins, apply the kustomization, and wait for the hook.
# The default registry is docker.io/ogmiladyloki; --registry overrides it.
# --skip-push uses the CI-built image and verifies it is pullable first, so
# no local DockerHub auth is needed.
scripts/rollout-worker.sh x.y.z --yes --skip-push
```

To build and push from a workstation instead of CI:

```sh
docker login -u ogmiladyloki
make worker-push VERSION=x.y.z     # builds and pushes the DockerHub tag
scripts/rollout-worker.sh x.y.z --yes
```

Then verify the rollout:

```sh
kubectl -n sandman get pods -l app=sandman-worker
sandman nodes --json   # each worker's reported version
sandman status
```

Pin invariant: the hook's `workerImage` (hook-configmap.yaml), the
`init.image` assertion (test/sync.test.js), and the pushed image tag must
all be the same `sandman:worker-vX.Y.Z` reference. `make release-check
VERSION=x.y.z` enforces the first two and builds a temp binary to assert
`sandman -version` reports `x.y.z`; `--no-build` skips the binary check.
`rollout-worker.sh` leaves the pin edit uncommitted so it can be reviewed
and committed with the release. Commit and push it: ArgoCD reconciles
`deploy/k8s` from git, so an uncommitted pin is reverted on the next sync.

The namespace is `ogmiladyloki` in three places: the `WORKER_REGISTRY`
default in the Makefile, the `IMAGE` in the release workflow, and the
`rollout-worker.sh` default. Change them together if the fleet moves to
another account or registry.

## NetworkPolicy and hostNetwork

`networkpolicy.yaml` adds a default-deny ingress policy for the `sandman`
namespace and allows only TCP 80 to the `sandman-worker-hook` pod that
metacontroller calls. It is deliberately narrow: it covers the ordinary
hook pod, not the worker fleet. It is only effective with a CNI that
implements NetworkPolicy; on a CNI without enforcement this is a no-op.

The worker pods are created with `hostNetwork: true` and a privileged
dockerd-in-Docker sidecar. **Pod NetworkPolicy does not apply to
hostNetwork pods.** The worker's exec endpoint on TCP 9595 (open unless
`SANDMAN_WORKER_TOKEN` is set, and then still only token-gated over
cleartext) and its traffic to the LAN daemon on 4242 are therefore not
restricted by this manifest. The node/CNI rule remains required:

- enforce 4242 only from operator/worker CIDRs and 9595 only from the
  control-plane host on each node (host firewall, or a CNI that actually
  covers hostNetwork pods);
- `deploy/ops/sandman-fabric-firewall.sh` and `deploy/ops/README.md` are
  the reference host-side rule and runbook.

If metacontroller runs in a known namespace, narrow the hook ingress rule
with a `namespaceSelector` instead of allowing the port from any source.
Validate the directory with `kubectl kustomize deploy/k8s` before letting
ArgoCD reconcile it.

## Worker exec firewall

Each worker pod runs a privileged `hostNetwork` init container from the same pinned worker image (`sandman:worker-v<version>`, see above). The init container installs a `sandman_fabric_worker` nftables table that allows TCP 9595 only from `192.168.1.15` and drops all other ingress to that port. This is required because worker pods are `hostNetwork`; Kubernetes NetworkPolicy cannot cover their socket. The init container is fail-closed: if the firewall cannot be applied, the worker does not start. There is no separate firewall image or DaemonSet.
