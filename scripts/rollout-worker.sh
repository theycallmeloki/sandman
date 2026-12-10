#!/usr/bin/env bash
# Roll the k8s worker fleet to a new sandman image.
#
# Builds and pushes <registry>/sandman:worker-v<version>, rewrites the two
# places the pin lives (hook ConfigMap and its sync test), applies the
# kustomization, and waits for the hook deployment. The registry defaults
# to the public DockerHub namespace the fleet pulls from; override it with
# --registry (or SANDMAN_WORKER_REGISTRY) for another registry.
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
  --yes               required: acknowledge the pin rewrite and apply
  --skip-push         use the image CI already pushed; verify it exists instead
                      of building and pushing locally (no DockerHub auth needed)
  --registry REG      image registry (default: docker.io/ogmiladyloki)
  --context NAME      kubectl context (default: current context)
  SANDMAN_WORKER_REGISTRY  same as --registry when the flag is absent
EOF
}

fail() {
  printf 'rollout-worker: %s\n' "$*" >&2
  exit 1
}

version=
assume_yes=0
skip_push=0
registry=
kube_context=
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
echo "  verify:   sandman nodes --json; sandman status"

if [ "$assume_yes" -ne 1 ]; then
  fail "refusing to rollout without --yes (nothing was changed)"
fi

command -v docker >/dev/null 2>&1 || fail "docker not found on PATH"
command -v kubectl >/dev/null 2>&1 || fail "kubectl not found on PATH"

if [ "$skip_push" -eq 1 ]; then
  # CI already built and version-verified the image. Confirm it is actually
  # pullable before rewriting the pin: a pin whose image is absent puts
  # every worker into ImagePullBackOff.
  echo "rollout-worker: checking existing image $image"
  docker manifest inspect "$image" >/dev/null 2>&1 \
    || fail "image $image is not pullable; push it first or drop --skip-push"
else
  echo "rollout-worker: building $image"
  docker build -f deploy/k8s/Dockerfile.worker --build-arg VERSION="$version" -t "$image" .

  # The image must report the version it is pinned as; a stale build cache
  # or a Dockerfile that ignores the build arg would otherwise roll the
  # fleet to a binary whose /api/v1/version lies. The first line is the
  # baked binary version (the daemon probe that follows may fail inside
  # the container).
  image_version=$(docker run --rm "$image" -version 2>&1 | sed -n '1s/^sandman //p')
  [ "$image_version" = "$version" ] \
    || fail "image reports '$image_version', expected '$version' (refusing to push)"

  echo "rollout-worker: pushing $image"
  docker push "$image"
fi

# Rewrite both pins to the full image reference — including the registry
# prefix, so a move from one registry to another actually changes where the
# workers pull. A temp file plus mv keeps this portable across GNU and BSD
# sed (no sed -i), and the postcondition catches a pin whose format drifted
# from the sed expression.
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
  grep -qF "$image" "$file" || fail "rewrite did not take in $file"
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

echo "rollout-worker: restarting the hook to load the new pin"
kubectl "${kubectl_args[@]}" -n sandman rollout restart deployment/sandman-worker-hook
kubectl "${kubectl_args[@]}" -n sandman rollout status deployment/sandman-worker-hook --timeout=300s

echo "rollout-worker: recreating worker pods with $image"
kubectl "${kubectl_args[@]}" -n sandman delete pod -l app=sandman-worker --wait=false || true

echo "rollout-worker: waiting for worker pods to run the new image"
deadline=$((SECONDS + 300))
while :; do
  pod_state=$(kubectl "${kubectl_args[@]}" -n sandman get pods -l app=sandman-worker \
    -o jsonpath='{range .items[*]}{.status.phase}{" "}{.spec.containers[0].image}{"\n"}{end}' 2>/dev/null || true)
  total=$(printf '%s\n' "$pod_state" | grep -c . || true)
  ready=$(printf '%s\n' "$pod_state" | awk -v img="$image" '$1 == "Running" && index($2, img) > 0 { n++ } END { print n+0 }')
  if [ "$total" -gt 0 ] && [ "$ready" -eq "$total" ]; then
    break
  fi
  if [ "$SECONDS" -ge "$deadline" ]; then
    fail "timed out waiting for worker pods to run $image (check kubectl -n sandman get pods)"
  fi
  sleep 5
done

echo "rollout-worker: worker pods"
kubectl "${kubectl_args[@]}" -n sandman get pods -l app=sandman-worker

cat <<EOF

rollout-worker: done. Verify the fleet:
  sandman nodes --json   # control plane reports each worker's version
  sandman status

The pin change is left uncommitted for review:
  git diff -- $hook_file $test_file

Commit and push it as part of the release: ArgoCD reconciles deploy/k8s
from git, so an uncommitted pin drifts back on the next sync.
EOF
