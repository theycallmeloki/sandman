#!/usr/bin/env bash
# Roll the k8s worker fleet to a new sandman image.
#
# Builds and pushes <registry>/sandman:worker-v<version>, rewrites the two
# places the pin lives (hook ConfigMap and its sync test), applies the
# kustomization, and waits for the hook deployment. The registry defaults
# to the one already in the hook config, so no private endpoint is
# hardcoded here.
#
# Usage: scripts/rollout-worker.sh <version> --yes [--registry REG] [--context KUBE_CONTEXT]
set -euo pipefail

cd "$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

hook_file="deploy/k8s/hook-configmap.yaml"
test_file="deploy/k8s/test/sync.test.js"

usage() {
  cat >&2 <<'EOF'
usage: scripts/rollout-worker.sh <version> --yes [--registry REG] [--context KUBE_CONTEXT]

  <version>           release version without the leading v (e.g. 0.2.59)
  --yes               required: acknowledge build, push, pin rewrite and apply
  --registry REG      image registry (default: derived from the current hook pin)
  --context NAME      kubectl context (default: current context)
EOF
}

fail() {
  printf 'rollout-worker: %s\n' "$*" >&2
  exit 1
}

version=
assume_yes=0
registry=
kube_context=
while [ "$#" -gt 0 ]; do
  case "$1" in
    --yes) assume_yes=1 ;;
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

hook_image=$(sed -n "s/.*const workerImage = '\([^']*\)'.*/\1/p" "$hook_file" | head -n 1)
[ -n "$hook_image" ] || fail "could not find the workerImage pin in $hook_file"
hook_image=${hook_image#docker://}
hook_image=${hook_image#docker:}
current_registry=
case "$hook_image" in
  */*) current_registry=${hook_image%/*} ;;
esac

if [ -z "$registry" ]; then
  registry=$current_registry
fi
registry=${registry%/}
image="${registry:+${registry}/}sandman:worker-v${version}"

echo "rollout-worker: plan"
echo "  version:  $version"
echo "  image:    $image"
echo "  pin:      rewrite sandman:worker-v* in $hook_file and $test_file"
echo "  apply:    kubectl ${kube_context:+--context ${kube_context} }apply -k deploy/k8s"
echo "  wait:     kubectl ${kube_context:+--context ${kube_context} }-n sandman rollout status deployment/sandman-worker-hook"
echo "  verify:   sandman nodes --json; sandman status"

if [ "$assume_yes" -ne 1 ]; then
  fail "refusing to rollout without --yes (nothing was changed)"
fi

command -v docker >/dev/null 2>&1 || fail "docker not found on PATH"
command -v kubectl >/dev/null 2>&1 || fail "kubectl not found on PATH"

echo "rollout-worker: building $image"
docker build -f deploy/k8s/Dockerfile.worker --build-arg VERSION="$version" -t "$image" .

# The image must report the version it is pinned as; a stale build cache or
# a Dockerfile that ignores the build arg would otherwise roll the fleet to
# a binary whose /api/v1/version lies. The first line is the baked binary
# version (the daemon probe that follows may fail inside the container).
image_version=$(docker run --rm "$image" -version 2>&1 | sed -n '1s/^sandman //p')
[ "$image_version" = "$version" ] \
  || fail "image reports '$image_version', expected '$version' (refusing to push)"

echo "rollout-worker: pushing $image"
docker push "$image"

# Rewrite both pins to the new suffix. A temp file plus mv keeps this
# portable across GNU and BSD sed (no sed -i), and the postcondition
# catches a pin whose format drifted from the sed expression.
rewrite_pin() {
  local file=$1 tmp mode
  mode=$(stat -c '%a' "$file" 2>/dev/null || stat -f '%Lp' "$file")
  tmp=$(mktemp "${file}.XXXXXX") || fail "mktemp failed for $file"
  if ! sed -E "s#sandman:worker-v[A-Za-z0-9._-]+#sandman:worker-v${version}#g" "$file" > "$tmp"; then
    rm -f "$tmp"
    fail "could not rewrite $file"
  fi
  chmod "$mode" "$tmp"
  mv "$tmp" "$file"
  grep -q "sandman:worker-v${version}" "$file" || fail "rewrite did not take in $file"
}

echo "rollout-worker: pinning worker image to worker-v$version"
rewrite_pin "$hook_file"
rewrite_pin "$test_file"

kubectl_args=()
if [ -n "$kube_context" ]; then
  kubectl_args=(--context "$kube_context")
fi

echo "rollout-worker: applying deploy/k8s"
kubectl "${kubectl_args[@]}" apply -k deploy/k8s

echo "rollout-worker: waiting for deployment/sandman-worker-hook"
kubectl "${kubectl_args[@]}" -n sandman rollout status deployment/sandman-worker-hook --timeout=300s

echo "rollout-worker: worker pods"
kubectl "${kubectl_args[@]}" -n sandman get pods -l app=sandman-worker

cat <<EOF

rollout-worker: done. Verify the fleet:
  sandman nodes --json   # control plane reports each worker's version
  sandman status

The pin change is left uncommitted for review:
  git diff -- $hook_file $test_file
EOF
