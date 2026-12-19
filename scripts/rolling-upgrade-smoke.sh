#!/usr/bin/env bash
# Smoke test for scripts/rollout-worker.sh: runs the real rollout script
# against stub kubectl/sandman/docker commands and verifies the rolling
# sequence (drain -> delete one pod -> wait Ready/new image -> undrain per
# worker), pin validation/rewrite, and final fleet version verification.
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/scripts" "$work/deploy/k8s/test" "$work/bin" "$work/state"
cp "$repo_root/scripts/rollout-worker.sh" "$work/scripts/rollout-worker.sh"
cp "$repo_root/deploy/k8s/hook-configmap.yaml" "$work/deploy/k8s/hook-configmap.yaml"
cp "$repo_root/deploy/k8s/test/sync.test.js" "$work/deploy/k8s/test/sync.test.js"
chmod +x "$work/scripts/rollout-worker.sh"

version=0.3.28
image="test/sandman:worker-v${version}"

cat > "$work/state/pods" <<EOF
sandman-worker-node-a|node-a|Running|old/sandman:worker-v0.3.27|True|
sandman-worker-node-b|node-b|Running|old/sandman:worker-v0.3.27|True|
sandman-worker-node-c|node-c|Pending|old/sandman:worker-v0.3.27||2026-12-18T00:00:00Z
EOF

cat > "$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
echo "docker $*" >> "$ROLLOUT_LOG"
exit 0
EOF

cat > "$work/bin/sandman" <<'EOF'
#!/usr/bin/env bash
echo "sandman $*" >> "$ROLLOUT_LOG"
case "$1 $2" in
  "host drain") echo '{"action":"drain","host":{"name":"node"}}' ;;
  "host undrain") echo '{"action":"undrain","host":{"name":"node"}}' ;;
  "host status") echo '{"schemaVersion":1,"hosts":[]}' ;;
  "nodes --json")
    if [ "${SMOKE_LEGACY:-0}" = "1" ]; then
      printf '[{"name":"node-a","legacyProtocol":true,"compatible":true},{"name":"node-b","legacyProtocol":true,"compatible":true}]\n'
    else
      printf '[{"name":"node-a","version":"%s","compatible":true},{"name":"node-b","version":"%s","compatible":true}]\n' "$SMOKE_VERSION" "$SMOKE_VERSION"
    fi
    ;;
  *) echo '{}' ;;
esac
EOF

cat > "$work/bin/kubectl" <<'EOF'
#!/usr/bin/env bash
echo "kubectl $*" >> "$ROLLOUT_LOG"
args="$*"
case "$args" in
  *"get pods -l app=sandman-worker"*)
    if [[ "$args" == *jsonpath* ]]; then
      cat "$SMOKE_STATE/pods"
    else
      echo "NAME READY STATUS"
      echo "worker 1/1 Running"
    fi
    ;;
  *"delete pod"*)
    pod=$(printf '%s\n' "$args" | sed -nE 's/.*delete pod ([^ ]+).*/\1/p')
    pin=$(sed -nE "s/.*const workerImage = '([^']*)'.*/\1/p" deploy/k8s/hook-configmap.yaml | head -1)
    awk -v p="$pod" -v img="$pin" 'BEGIN{FS=OFS="|"} $1==p{$0=p"|"$2"|Running|"img"|True|"} {print}' "$SMOKE_STATE/pods" > "$SMOKE_STATE/pods.tmp"
    mv "$SMOKE_STATE/pods.tmp" "$SMOKE_STATE/pods"
    ;;
  *) exit 0 ;;
esac
EOF
chmod +x "$work/bin/docker" "$work/bin/sandman" "$work/bin/kubectl"

export ROLLOUT_LOG="$work/state/rollout.log"
export SMOKE_STATE="$work/state"
export SMOKE_VERSION="$version"
export ROLLOUT_POLL_INTERVAL=0.05
export PATH="$work/bin:$PATH"

(cd "$work" && scripts/rollout-worker.sh "$version" --yes --skip-push --registry test --drain-timeout 1m --wait-timeout 1m) > "$work/state/output.log" 2>&1 \
  || { echo "rolling-upgrade-smoke: rollout failed"; cat "$work/state/output.log"; exit 1; }

grep -qF "const workerImage = '${image}'" "$work/deploy/k8s/hook-configmap.yaml" \
  || { echo "rolling-upgrade-smoke: hook pin not rewritten"; exit 1; }
grep -qF "${image}" "$work/deploy/k8s/test/sync.test.js" \
  || { echo "rolling-upgrade-smoke: sync test pin not rewritten"; exit 1; }

line() { grep -nF -- "$1" "$ROLLOUT_LOG" | head -1 | cut -d: -f1; }
drain_a=$(line "sandman host drain node-a")
delete_a=$(line "kubectl -n sandman delete pod sandman-worker-node-a --wait=false")
undrain_a=$(line "sandman host undrain node-a")
drain_b=$(line "sandman host drain node-b")
delete_b=$(line "kubectl -n sandman delete pod sandman-worker-node-b --wait=false")
undrain_b=$(line "sandman host undrain node-b")
nodes=$(line "sandman nodes --json")
hook_wait=$(line "kubectl -n sandman exec deployment/sandman-worker-hook")
[ -n "$drain_a" ] && [ -n "$delete_a" ] && [ -n "$undrain_a" ] && [ -n "$drain_b" ] && [ -n "$delete_b" ] && [ -n "$undrain_b" ] && [ -n "$nodes" ] && [ -n "$hook_wait" ] \
  || { echo "rolling-upgrade-smoke: missing expected rollout commands"; cat "$ROLLOUT_LOG"; exit 1; }
[ "$hook_wait" -lt "$drain_a" ] && [ "$drain_a" -lt "$delete_a" ] && [ "$delete_a" -lt "$undrain_a" ] && [ "$undrain_a" -lt "$drain_b" ] && [ "$drain_b" -lt "$delete_b" ] && [ "$delete_b" -lt "$undrain_b" ] && [ "$undrain_b" -lt "$nodes" ] \
  || { echo "rolling-upgrade-smoke: rolling order violated"; cat "$ROLLOUT_LOG"; exit 1; }
grep -qF "draining host node-a" "$work/state/output.log" \
  && grep -qF "sandman-worker-node-a ready on ${image}" "$work/state/output.log" \
  || { echo "rolling-upgrade-smoke: readiness output missing"; cat "$work/state/output.log"; exit 1; }

# Pin mismatch must fail before rewriting/applying.
cp "$repo_root/deploy/k8s/test/sync.test.js" "$work/deploy/k8s/test/sync.test.js"
sed -E "0,/const workerImage = '[^']*'/s//const workerImage = 'mismatch\/sandman:worker-v0.0.0'/" "$work/deploy/k8s/hook-configmap.yaml" > "$work/deploy/k8s/hook-configmap.yaml.tmp"
mv "$work/deploy/k8s/hook-configmap.yaml.tmp" "$work/deploy/k8s/hook-configmap.yaml"
if (cd "$work" && scripts/rollout-worker.sh "$version" --yes --skip-push --registry test) > "$work/state/mismatch.log" 2>&1; then
  echo "rolling-upgrade-smoke: pin mismatch was not rejected"
  exit 1
fi
grep -qF "release pin mismatch" "$work/state/mismatch.log" \
  || { echo "rolling-upgrade-smoke: pin mismatch error missing"; cat "$work/state/mismatch.log"; exit 1; }

# Roll back to a pre-capability (legacy protocol) worker release: the daemon
# reports no version for legacy hosts, so verification must accept compatible
# legacyProtocol registrations for the rolled pods.
cp "$repo_root/deploy/k8s/hook-configmap.yaml" "$work/deploy/k8s/hook-configmap.yaml"
cp "$repo_root/deploy/k8s/test/sync.test.js" "$work/deploy/k8s/test/sync.test.js"
: > "$ROLLOUT_LOG"
(cd "$work" && SMOKE_LEGACY=1 scripts/rollout-worker.sh 0.3.27 --yes --skip-push --registry test \
  --drain-timeout 1m --wait-timeout 1m) > "$work/state/legacy.log" 2>&1 \
  || { echo "rolling-upgrade-smoke: legacy rollback failed"; cat "$work/state/legacy.log"; exit 1; }
grep -qF "verified node-a as legacy worker" "$work/state/legacy.log" \
  && grep -qF "verified node-b as legacy worker" "$work/state/legacy.log" \
  && grep -qF "const workerImage = 'test/sandman:worker-v0.3.27'" "$work/deploy/k8s/hook-configmap.yaml" \
  || { echo "rolling-upgrade-smoke: legacy verification evidence missing"; cat "$work/state/legacy.log"; exit 1; }

echo "rolling-upgrade-smoke: OK (drain -> upgrade -> ready -> undrain -> verify for 2 workers; legacy rollback and pin checks passed)"
