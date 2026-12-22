#!/usr/bin/env bash
# Staged rollout and rollback drill for the worker fleet lifecycle.
#
# Runs the real scripts/rollout-worker.sh against a deterministic stub
# Kubernetes/docker/sandman environment: starts from a mixed worker fleet
# (v0.3.27/v0.3.28 pods with the v0.3.29 pin staged), rolls one worker at a
# time to v0.3.29, verifies ordering and fleet version, then rolls back to
# v0.3.28 (previous known-good image) and verifies the rollback. A targeted
# Go compatibility contract probe is also run when Go is available.
#
# This is a test-environment drill: it proves orchestration, drain/undrain
# ordering, failure-independent staging, and rollback script behavior without
# touching a real cluster. Real-cluster caveats are recorded in
# docs/contributing/rollout-rollback-drill.md.
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/sandman-rollout-drill.XXXXXX")
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/scripts" "$work/deploy/k8s/test" "$work/bin" "$work/state"
cp "$repo_root/scripts/rollout-worker.sh" "$work/scripts/rollout-worker.sh"
cp "$repo_root/deploy/k8s/hook-configmap.yaml" "$work/deploy/k8s/hook-configmap.yaml"
cp "$repo_root/deploy/k8s/test/sync.test.js" "$work/deploy/k8s/test/sync.test.js"
chmod +x "$work/scripts/rollout-worker.sh"

# Mixed fleet: node-a is still on v0.3.27, node-b is on v0.3.28. The pin
# files in the copied tree are the staged v0.3.29 pin.
cat > "$work/state/pods" <<'EOF'
sandman-worker-node-a|node-a|Running|test/sandman:worker-v0.3.27|True|
sandman-worker-node-b|node-b|Running|test/sandman:worker-v0.3.28|True|
EOF

cat > "$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
echo "docker $*" >> "$ROLLOUT_LOG"
case "$1 $2" in
  "manifest inspect") exit 0 ;;
  *) exit 0 ;;
esac
EOF

cat > "$work/bin/sandman" <<'EOF'
#!/usr/bin/env bash
echo "sandman $*" >> "$ROLLOUT_LOG"
case "$1 $2" in
  "host drain")
    printf '{"action":"drain","host":{"name":"%s"}}\n' "${3:-unknown}"
    ;;
  "host undrain")
    printf '{"action":"undrain","host":{"name":"%s"}}\n' "${3:-unknown}"
    ;;
  "host status")
    printf '{"schemaVersion":1,"hosts":[],"registeredHosts":2,"inFlightJobs":0,"leaseCount":0}\n'
    ;;
  "nodes --json")
    printf '['
    first=1
    while IFS='|' read -r _pod node _phase image _ready _deleting; do
      [ -n "$node" ] || continue
      version=${image##*worker-v}
      [ "$first" -eq 1 ] || printf ','
      first=0
      printf '{"name":"%s","version":"%s","compatible":true}' "$node" "$version"
    done < "$SMOKE_STATE/pods"
    printf ']\n'
    ;;
  *) printf '{}\n' ;;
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
      while IFS='|' read -r pod _node phase image _ready _deleting; do
        [ -n "$pod" ] || continue
        if [ "$phase" = "Running" ]; then
          echo "$pod 2/2 Running $image"
        else
          echo "$pod 0/2 $phase $image"
        fi
      done < "$SMOKE_STATE/pods"
    fi
    ;;
  *"delete pod"*)
    pod=$(printf '%s\n' "$args" | sed -nE 's/.*delete pod ([^ ]+).*/\1/p')
    pin=$(sed -nE "s/.*const workerImage = '([^']*)'.*/\1/p" "$DRILL_ROOT/deploy/k8s/hook-configmap.yaml" | head -1)
    awk -v p="$pod" -v img="$pin" 'BEGIN{FS=OFS="|"} $1==p{$0=p"|"$2"|Running|"img"|True|"} {print}' "$SMOKE_STATE/pods" > "$SMOKE_STATE/pods.tmp"
    mv "$SMOKE_STATE/pods.tmp" "$SMOKE_STATE/pods"
    ;;
  *) exit 0 ;;
esac
EOF

chmod +x "$work/bin/docker" "$work/bin/sandman" "$work/bin/kubectl"

export ROLLOUT_LOG="$work/state/rollout.log"
export SMOKE_STATE="$work/state"
export DRILL_ROOT="$work"
export ROLLOUT_POLL_INTERVAL=0.05
export PATH="$work/bin:$PATH"

now_ms() {
  local ns
  ns=$(date +%s%N)
  printf '%s\n' $((ns / 1000000))
}

pin_version() {
  sed -nE "s/.*const workerImage = '.*worker-v([^']*)'.*/\1/p" \
    "$work/deploy/k8s/hook-configmap.yaml" | head -1
}

assert_pods_version() {
  local want=$1
  while IFS='|' read -r pod node phase image _ready _deleting; do
    [ -n "$pod" ] || continue
    if [ "$phase" != "Running" ] || [ "$image" != "test/sandman:worker-v${want}" ]; then
      echo "rollout-rollback-drill: FAIL: $pod is $phase on $image, want Running on test/sandman:worker-v${want}" >&2
      exit 1
    fi
  done < "$work/state/pods"
}

line_of() {
  grep -nF -- "$1" "$ROLLOUT_LOG" | tail -1 | cut -d: -f1
}

# --- Upgrade: mixed fleet -> v0.3.29, one worker at a time ------------------
: > "$ROLLOUT_LOG"
upgrade_start=$(now_ms)
(cd "$work" && scripts/rollout-worker.sh 0.3.29 --yes --skip-push --registry test \
  --drain-timeout 1m --wait-timeout 1m) > "$work/state/upgrade.log" 2>&1 \
  || { echo "rollout-rollback-drill: upgrade failed"; cat "$work/state/upgrade.log"; exit 1; }
upgrade_ms=$(( $(now_ms) - upgrade_start ))
[ "$(pin_version)" = "0.3.29" ] || { echo "rollout-rollback-drill: upgrade pin not 0.3.29" >&2; exit 1; }
assert_pods_version 0.3.29
grep -qF "const workerImage = 'test/sandman:worker-v0.3.29'" "$work/deploy/k8s/hook-configmap.yaml" \
  || { echo "rollout-rollback-drill: hook pin mismatch after upgrade" >&2; exit 1; }
grep -qF "'test/sandman:worker-v0.3.29'" "$work/deploy/k8s/test/sync.test.js" \
  || { echo "rollout-rollback-drill: sync-test pin mismatch after upgrade" >&2; exit 1; }

a_drain=$(line_of "sandman host drain node-a")
a_delete=$(line_of "kubectl -n sandman delete pod sandman-worker-node-a --wait=false")
a_undrain=$(line_of "sandman host undrain node-a")
b_drain=$(line_of "sandman host drain node-b")
b_delete=$(line_of "kubectl -n sandman delete pod sandman-worker-node-b --wait=false")
b_undrain=$(line_of "sandman host undrain node-b")
if ! [ "$a_drain" -lt "$a_delete" ] || ! [ "$a_delete" -lt "$a_undrain" ] ||
  ! [ "$a_undrain" -lt "$b_drain" ] || ! [ "$b_drain" -lt "$b_delete" ] || ! [ "$b_delete" -lt "$b_undrain" ]; then
  echo "rollout-rollback-drill: FAIL: upgrade was not serial drain/delete/undrain per worker" >&2
  nl -ba "$ROLLOUT_LOG" >&2
  exit 1
fi

# --- Rollback: converged v0.3.29 -> previous known-good v0.3.28 ------------
: > "$ROLLOUT_LOG"
rollback_start=$(now_ms)
(cd "$work" && scripts/rollout-worker.sh 0.3.28 --yes --skip-push --registry test \
  --drain-timeout 1m --wait-timeout 1m) > "$work/state/rollback.log" 2>&1 \
  || { echo "rollout-rollback-drill: rollback failed"; cat "$work/state/rollback.log"; exit 1; }
rollback_ms=$(( $(now_ms) - rollback_start ))
[ "$(pin_version)" = "0.3.28" ] || { echo "rollout-rollback-drill: rollback pin not 0.3.28" >&2; exit 1; }
assert_pods_version 0.3.28
grep -qF "const workerImage = 'test/sandman:worker-v0.3.28'" "$work/deploy/k8s/hook-configmap.yaml" \
  || { echo "rollout-rollback-drill: hook pin mismatch after rollback" >&2; exit 1; }
grep -qF "'test/sandman:worker-v0.3.28'" "$work/deploy/k8s/test/sync.test.js" \
  || { echo "rollout-rollback-drill: sync-test pin mismatch after rollback" >&2; exit 1; }

a_drain=$(line_of "sandman host drain node-a")
a_delete=$(line_of "kubectl -n sandman delete pod sandman-worker-node-a --wait=false")
a_undrain=$(line_of "sandman host undrain node-a")
b_drain=$(line_of "sandman host drain node-b")
b_delete=$(line_of "kubectl -n sandman delete pod sandman-worker-node-b --wait=false")
b_undrain=$(line_of "sandman host undrain node-b")
if ! [ "$a_drain" -lt "$a_delete" ] || ! [ "$a_delete" -lt "$a_undrain" ] ||
  ! [ "$a_undrain" -lt "$b_drain" ] || ! [ "$b_drain" -lt "$b_delete" ] || ! [ "$b_delete" -lt "$b_undrain" ]; then
  echo "rollout-rollback-drill: FAIL: rollback was not serial drain/delete/undrain per worker" >&2
  nl -ba "$ROLLOUT_LOG" >&2
  exit 1
fi

# --- Compatibility probe (mixed-version wire contract) ---------------------
compat_status="skipped (go unavailable)"
if command -v go >/dev/null 2>&1; then
  unset SANDMAN_ADDR SANDMAN_AUTH_USER SANDMAN_AUTH_PASSWORD SANDMAN_AUTH_PASSWORD_FILE
  (cd "$repo_root" && CGO_ENABLED=0 GOTOOLCHAIN="${GOTOOLCHAIN:-go1.26.5}" \
    scripts/run-selected-tests go test -count=1 -run '^TestCompatibilityMatrixMixedWorkerDaemonWireContracts$' .) > "$work/state/compat.log" 2>&1 \
    || { echo "rollout-rollback-drill: compatibility probe failed"; cat "$work/state/compat.log"; exit 1; }
  compat_status="passed"
fi

echo "rollout-rollback-drill: OK"
echo "  environment: stub kubectl/docker/sandman + real scripts/rollout-worker.sh"
echo "  initial fleet: node-a worker-v0.3.27, node-b worker-v0.3.28; staged pin 0.3.29"
echo "  upgrade: mixed -> 0.3.29, serial drain/delete/undrain verified, elapsed_ms=${upgrade_ms}"
echo "  rollback: 0.3.29 -> 0.3.28, pins+serial action+fleet verification passed, elapsed_ms=${rollback_ms}"
echo "  compatibility probe: ${compat_status}"
