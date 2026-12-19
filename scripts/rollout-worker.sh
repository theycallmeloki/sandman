#!/usr/bin/env bash
# Roll the k8s worker fleet to a new sandman image, one worker at a time.
#
# Builds and pushes <registry>/sandman:worker-v<version>, rewrites the two
# places the pin lives (hook ConfigMap and its sync test), applies the
# kustomization, restarts the hook, and then rolls each worker pod in turn:
# drain its host and wait for in-flight work to finish (unless --no-drain),
# delete only that pod, wait for the recreated pod to be Running/Ready on the
# new image, undrain the host, and finally verify the control plane reports
# the expected worker version.
#
# Usage: scripts/rollout-worker.sh <version> --yes [--registry REG] [--context KUBE_CONTEXT]
#        [--skip-push] [--drain-timeout 5m] [--drain-policy wait|cancel]
#        [--wait-timeout 10m] [--no-drain] [--no-verify]
set -euo pipefail

cd "$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

hook_file="deploy/k8s/hook-configmap.yaml"
test_file="deploy/k8s/test/sync.test.js"
sandman_bin="${SANDMAN_CLI:-sandman}"

usage() {
  cat >&2 <<'EOF'
usage: scripts/rollout-worker.sh <version> --yes [options]

  <version>             release version without the leading v (e.g. 0.3.28)
  --yes                 required: acknowledge the pin rewrite and rolling apply
  --skip-push           use the image CI already pushed; verify it exists
                        instead of building and pushing locally
  --registry REG        image registry (default: docker.io/ogmiladyloki)
  --context NAME        kubectl context (default: current context)
  --drain-timeout DUR   drain timeout recorded on each host (default: 5m)
  --drain-policy P      wait|cancel on drain timeout (default: wait)
  --wait-timeout DUR    maximum wait for drain + hook pin + each pod Ready (default: 10m)
  --no-drain            skip host drain/undrain (not recommended during jobs)
  --no-verify           skip final host-status/nodes verification
  SANDMAN_WORKER_REGISTRY  same as --registry when the flag is absent
  SANDMAN_CLI              sandman binary to use (default: sandman)
  ROLLOUT_POLL_INTERVAL    readiness poll interval seconds (default: 5)
EOF
}

fail() {
  printf 'rollout-worker: %s\n' "$*" >&2
  exit 1
}

duration_seconds() {
  local value=$1
  printf '%s\n' "$value" | grep -Eq '^[0-9]+[smh]$' || fail "invalid duration '$value' (expected e.g. 30s, 5m, 1h)"
  case "$value" in
    *s) echo $(( ${value%s} )) ;;
    *m) echo $(( ${value%m} * 60 )) ;;
    *h) echo $(( ${value%h} * 3600 )) ;;
  esac
}

version=
assume_yes=0
skip_push=0
registry=
kube_context=
 drain_timeout="5m"
 drain_policy="wait"
 wait_timeout="10m"
do_drain=1
do_verify=1
while [ "$#" -gt 0 ]; do
  case "$1" in
    --yes) assume_yes=1 ;;
    --skip-push) skip_push=1 ;;
    --registry)
      [ "$#" -ge 2 ] || fail "--registry needs a value"
      registry=$2
      shift
      ;;
    --context)
      [ "$#" -ge 2 ] || fail "--context needs a value"
      kube_context=$2
      shift
      ;;
    --drain-timeout)
      [ "$#" -ge 2 ] || fail "--drain-timeout needs a value"
      drain_timeout=$2
      shift
      ;;
    --drain-policy)
      [ "$#" -ge 2 ] || fail "--drain-policy needs a value"
      drain_policy=$2
      shift
      ;;
    --wait-timeout)
      [ "$#" -ge 2 ] || fail "--wait-timeout needs a value"
      wait_timeout=$2
      shift
      ;;
    --no-drain) do_drain=0 ;;
    --no-verify) do_verify=0 ;;
    -h|--help) usage; exit 0 ;;
    -*) fail "unknown flag: $1 (try --help)" ;;
    *)
      [ -z "$version" ] || fail "unexpected extra argument: $1"
      version=$1
      ;;
  esac
  shift
done

[ -n "$version" ] || { usage; exit 2; }
version=${version#v}
printf '%s\n' "$version" | grep -Eq '^[0-9A-Za-z][0-9A-Za-z._-]*$' \
  || fail "invalid version '$version'"
case "$drain_policy" in
  wait|cancel) ;;
  *) fail "--drain-policy must be wait or cancel" ;;
esac
duration_seconds "$drain_timeout" >/dev/null
duration_seconds "$wait_timeout" >/dev/null
poll_interval="${ROLLOUT_POLL_INTERVAL:-5}"

if [ -z "$registry" ]; then
  registry=${SANDMAN_WORKER_REGISTRY:-docker.io/ogmiladyloki}
fi
registry=${registry%/}
image="${registry:+${registry}/}sandman:worker-v${version}"

echo "rollout-worker: plan"
echo "  version:  $version"
echo "  image:    $image"
echo "  source:   $([ "$skip_push" -eq 1 ] && echo "existing (--skip-push)" || echo "build and push locally")"
echo "  pin:      set $image in $hook_file and $test_file"
echo "  apply:    kubectl ${kube_context:+--context ${kube_context} }apply -k deploy/k8s"
echo "  wait:     kubectl ${kube_context:+--context ${kube_context} }-n sandman rollout status deployment/sandman-worker-hook"
echo "  roll:     drain(${do_drain}, policy=${drain_policy}, timeout=${drain_timeout}) -> delete one worker pod -> wait Ready + image + host undrain"
echo "  verify:   $sandman_bin nodes --json; $sandman_bin host status --json"

if [ "$assume_yes" -ne 1 ]; then
  fail "refusing to rollout without --yes (nothing was changed)"
fi

command -v docker >/dev/null 2>&1 || fail "docker not found on PATH"
command -v kubectl >/dev/null 2>&1 || fail "kubectl not found on PATH"
command -v "$sandman_bin" >/dev/null 2>&1 || fail "$sandman_bin not found on PATH"

# Release pin check: both pin locations must exist and agree before rewriting.
current_hook_pin=$(sed -nE "s/.*const workerImage = '([^']*)'.*/\1/p" "$hook_file" | head -1)
current_test_pin=$(sed -nE "s/.*assert\.strictEqual\(init\.image, '([^']*)'\).*/\1/p" "$test_file" | head -1)
[ -n "$current_hook_pin" ] || fail "could not read current workerImage pin from $hook_file"
[ -n "$current_test_pin" ] || fail "could not read current pinned image assertion from $test_file"
[ "$current_hook_pin" = "$current_test_pin" ] \
  || fail "release pin mismatch: $hook_file has '$current_hook_pin' but $test_file has '$current_test_pin'"

if [ "$skip_push" -eq 1 ]; then
  echo "rollout-worker: checking existing image $image"
  docker manifest inspect "$image" >/dev/null 2>&1 \
    || fail "image $image is not pullable; push it first or drop --skip-push"
else
  echo "rollout-worker: building $image"
  docker build -f deploy/k8s/Dockerfile.worker --build-arg VERSION="$version" -t "$image" .

  image_version=$(docker run --rm "$image" -version 2>&1 | sed -n '1s/^sandman //p')
  [ "$image_version" = "$version" ] \
    || fail "image reports '$image_version', expected '$version' (refusing to push)"

  echo "rollout-worker: pushing $image"
  docker push "$image"
fi

rewrite_pin() {
  local file=$1 tmp mode
  mode=$(stat -c '%a' "$file" 2>/dev/null || stat -f '%Lp' "$file")
  tmp=$(mktemp "${file}.XXXXXX") || fail "mktemp failed for $file"
  if ! sed -E \
    -e "s#const workerImage = '[^']*'#const workerImage = '${image}'#" \
    -e "s#(assert\.strictEqual\(init\.image, ')[^']*('\))#\1${image}\2#" \
    "$file" > "$tmp"; then
    rm -f "$tmp"
    fail "could not rewrite $file"
  fi
  chmod "$mode" "$tmp"
  mv "$tmp" "$file"
}

echo "rollout-worker: pinning worker image to worker-v$version"
rewrite_pin "$hook_file"
rewrite_pin "$test_file"
grep -qF "const workerImage = '${image}'" "$hook_file" || fail "hook pin rewrite did not take"
grep -qF "'${image}'" "$test_file" || fail "sync-test pin rewrite did not take"

kubectl_args=()
if [ -n "$kube_context" ]; then
  kubectl_args=(--context "$kube_context")
fi

echo "rollout-worker: applying deploy/k8s"
kubectl "${kubectl_args[@]}" apply -k deploy/k8s

 echo "rollout-worker: restarting the hook to load the new pin"
 kubectl "${kubectl_args[@]}" -n sandman rollout restart deployment/sandman-worker-hook
 kubectl "${kubectl_args[@]}" -n sandman rollout status deployment/sandman-worker-hook --timeout=300s

# A freshly restarted hook pod can briefly mount a stale ConfigMap copy; if we
# delete worker pods before the hook actually serves the new pin, the
# DecoratorController recreates them with the previous image and the rollout
# stalls until the mount converges. Wait for the mounted file in the running
# hook pod to contain the target image before touching any worker pod.
echo "rollout-worker: waiting for hook deployment to serve $image"
hook_marker="const workerImage = '${image}'"
hook_deadline=$((SECONDS + $(duration_seconds "$wait_timeout")))
while :; do
  if kubectl "${kubectl_args[@]}" -n sandman exec deployment/sandman-worker-hook -- \
    node -e 'const fs=require("fs"); const want=process.argv[1]; const body=fs.readFileSync("/node/hooks/sync.js","utf8"); process.exit(body.includes(want)?0:1);' \
    "$hook_marker" >/dev/null 2>&1; then
    break
  fi
  if [ "$SECONDS" -ge "$hook_deadline" ]; then
    fail "timed out waiting for hook deployment to serve $image (stale ConfigMap mount?)"
  fi
  sleep "$poll_interval"
done

worker_pod_states() {
  kubectl "${kubectl_args[@]}" -n sandman get pods -l app=sandman-worker \
    -o jsonpath='{range .items[*]}{.metadata.name}{"|"}{.spec.nodeName}{"|"}{.status.phase}{"|"}{.spec.containers[0].image}{"|"}{.status.conditions[?(@.type=="Ready")].status}{"|"}{.metadata.deletionTimestamp}{"\n"}{end}'
}

wait_for_pod_ready() {
  local want_pod=$1 want_image=$2 deadline=$((SECONDS + $(duration_seconds "$wait_timeout")))
  while :; do
    local states
    states=$(worker_pod_states 2>/dev/null || true)
    if printf '%s\n' "$states" | awk -F'|' -v pod="$want_pod" -v img="$want_image" \
      '$1 == pod && $3 == "Running" && $4 == img && $5 == "True" && $6 == "" { found=1 } END { exit !found }'; then
      return 0
    fi
    if [ "$SECONDS" -ge "$deadline" ]; then
      fail "timed out waiting for pod $want_pod to be Running/Ready with $want_image"
    fi
    sleep "$poll_interval"
  done
}

echo "rollout-worker: listing worker pods"
pods_file=$(mktemp)
rolled_nodes_file=$(mktemp)
trap 'rm -f "$pods_file" "$rolled_nodes_file"' EXIT
worker_pod_states > "$pods_file" || fail "could not list worker pods"
pod_count=$(grep -c . "$pods_file" || true)
[ "$pod_count" -gt 0 ] || fail "no worker pods found (label app=sandman-worker)"

# Roll pods one at a time. Each iteration drains the worker's Sandman host,
# waits for zero in-flight jobs/leases, deletes only that pod, waits for the
# recreated pod to be Running/Ready on the new image, then undrains the host.
while IFS='|' read -r pod node phase _image _ready deleting; do
  [ -n "$pod" ] || continue
  if [ -n "${deleting:-}" ]; then
    echo "rollout-worker: skipping terminating pod $pod ($node)"
    continue
  fi
  if [ "$phase" != "Running" ]; then
    echo "rollout-worker: skipping non-running pod $pod ($node phase=$phase)"
    continue
  fi
  [ -n "$node" ] || fail "pod $pod has no nodeName; cannot map to a Sandman worker host"
  printf '%s\n' "$node" >> "$rolled_nodes_file"
  echo "rollout-worker: rolling $pod (node $node)"
  if [ "$do_drain" -eq 1 ]; then
    echo "rollout-worker: draining host $node"
    "$sandman_bin" host drain "$node" \
      --timeout "$drain_timeout" --cancel-policy "$drain_policy" \
      --wait --wait-timeout "$wait_timeout" \
      --reason "rolling-upgrade-v$version" --json >/dev/null \
      || fail "drain failed for host $node"
  fi
  echo "rollout-worker: deleting pod $pod"
  kubectl "${kubectl_args[@]}" -n sandman delete pod "$pod" --wait=false >/dev/null
  wait_for_pod_ready "$pod" "$image"
  echo "rollout-worker: $pod ready on $image"
  if [ "$do_drain" -eq 1 ]; then
    echo "rollout-worker: undraining host $node"
    "$sandman_bin" host undrain "$node" --json >/dev/null \
      || fail "undrain failed for host $node"
  fi
done < "$pods_file"

[ -s "$rolled_nodes_file" ] || fail "no running worker pods were rolled"

echo "rollout-worker: worker pods"
kubectl "${kubectl_args[@]}" -n sandman get pods -l app=sandman-worker

if [ "$do_verify" -eq 1 ]; then
  echo "rollout-worker: verifying host status and fleet versions"
  "$sandman_bin" host status --json >/dev/null || fail "host status verification failed"
  nodes_json=$("$sandman_bin" nodes --json) || fail "nodes verification failed"
  # Verify each rolled worker host by name. Current workers advertise their
  # version; pre-capability releases (for example worker-v0.3.28) register as
  # legacy protocol peers and omit version, so accept those only when the host
  # is compatible and explicitly marked legacyProtocol for the target pod image
  # already verified above.
  nodes_flat=$(printf '%s' "$nodes_json" | tr -d '\n' | awk '{gsub(/[}][[:space:]]*,[[:space:]]*[{]/, "}\n{"); print}')
  verify_deadline=$((SECONDS + $(duration_seconds "$wait_timeout")))
  while IFS= read -r node; do
    [ -n "$node" ] || continue
    node_line=""
    while :; do
      node_line=$(printf '%s\n' "$nodes_flat" | grep -E "\"name\"[[:space:]]*:[[:space:]]*\"${node}\"" | head -1 || true)
      [ -n "$node_line" ] && break
      if [ "$SECONDS" -ge "$verify_deadline" ]; then
        break
      fi
      sleep "$poll_interval"
    done
    [ -n "$node_line" ] || fail "fleet verification failed: rolled worker $node is not registered"
    printf '%s' "$node_line" | grep -Eq '"compatible"[[:space:]]*:[[:space:]]*true' \
      || fail "fleet verification failed: rolled worker $node is registered but not compatible"
    got_version=$(printf '%s' "$node_line" | sed -nE 's/.*"version"[[:space:]]*:[[:space:]]*"([^"]*)".*/\1/p')
    if [ -n "$got_version" ]; then
      [ "$got_version" = "$version" ] \
        || fail "fleet verification failed: worker $node reports version $got_version, want $version"
      echo "rollout-worker: verified $node on version $got_version"
    else
      printf '%s' "$node_line" | grep -Eq '"legacyProtocol"[[:space:]]*:[[:space:]]*true' \
        || fail "fleet verification failed: worker $node reports no version and is not a legacy registration"
      echo "rollout-worker: verified $node as legacy worker (no advertised version; pod image $image)"
    fi
  done < "$rolled_nodes_file"
fi

cat <<EOF

rollout-worker: done. Verify the fleet:
  $sandman_bin host status --json
  $sandman_bin nodes --json
  $sandman_bin status

Rollback (safe):
  1. If the failure is in a newly upgraded worker, drain its host first:
     $sandman_bin host drain <node> --timeout 5m --cancel-policy wait --wait
  2. Re-run this script for the previous known-good version with --skip-push
     (its CI image must still exist), or revert the pin files and apply:
     git checkout -- $hook_file $test_file
     kubectl ${kube_context:+--context ${kube_context} } apply -k deploy/k8s
  3. Restart the hook and roll pods back one at a time with the same
     drain/delete/wait-ready/undrain sequence; verify nodes report the old
     version before undraining the last host. Never downgrade the daemon
     below a state migration boundary without restoring a pre-upgrade backup.

The pin change is left uncommitted for review:
  git diff -- $hook_file $test_file

Commit and push it as part of the release: ArgoCD reconciles deploy/k8s
from git, so an uncommitted pin drifts back on the next sync.
EOF
