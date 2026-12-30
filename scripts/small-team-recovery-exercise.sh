#!/usr/bin/env bash
# Small-team offline reference deployment verification: add capacity, worker
# loss, daemon restart, and restore.
#
# Uses loopback daemons with the local process runner and real worker
# processes (registration, capacity-report observation, and graceful
# deregistration), plus focused in-process capacity and worker-loss/restart
# Go probes. No Docker container, network, Kubernetes cluster, or root is
# required, and no live state directory or secret material is touched.
#
# Environment prerequisites: bash, coreutils, awk, and free loopback TCP
# ports. Go is required only for the focused Go probes (skip them with
# --skip-go-probe; --bin or SANDMAN_BIN skips the temporary binary build).
#
# Documented by docs/operations/recommended-deployments.md (small-team
# reference deployment) and docs/operations/runbook-operations.md.
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/sandman-small-team-recovery.XXXXXX")
bin=""
daemon_pid=""
worker_a_pid=""
worker_b_pid=""
cleanup() {
	local pid
	for pid in "$worker_a_pid" "$worker_b_pid" "$daemon_pid"; do
		if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
			kill -TERM "$pid" 2>/dev/null || true
			wait "$pid" 2>/dev/null || true
		fi
	done
	rm -rf "$work"
}
trap cleanup EXIT

usage() {
	cat <<EOF
usage: ${0##*/} [--bin PATH] [--skip-go-probe]

  --bin PATH       use an existing sandman binary (default: build a temporary
                   CGO_ENABLED=0 binary from this checkout)
  --skip-go-probe  skip the focused capacity and worker-loss/restart Go tests
  -h, --help       this text
EOF
}

skip_go=0
while [ "$#" -gt 0 ]; do
	case "$1" in
		--bin)
			[ "$#" -ge 2 ] || { echo "small-team-recovery: --bin requires a path" >&2; exit 2; }
			bin=$2
			shift 2
			;;
		--bin=*)
			bin=${1#--bin=}
			shift
			;;
		--skip-go-probe)
			skip_go=1
			shift
			;;
		-h|--help)
			usage
			exit 0
			;;
		*)
			echo "small-team-recovery: unknown argument: $1 (try --help)" >&2
			exit 2
			;;
	esac
done

die() {
	echo "small-team-recovery: FAIL: $*" >&2
	exit 1
}

echo "small-team-recovery: prerequisites: bash/coreutils/awk, loopback TCP ports, temporary state; no Docker, network, cluster, root, or live state; Go probes $([ "$skip_go" -eq 0 ] && echo required || echo skipped)"

# 0. Offline fleet declarations: baseline shape and the add-capacity shape.
lab_script="$repo_root/scripts/small-team-lab.sh"
base_manifest="$repo_root/deploy/small-team/lab-fleet.env"
add_manifest="$repo_root/deploy/small-team/lab-fleet-add-capacity.env"
[ -f "$lab_script" ] || die "missing small-team helper: $lab_script"
[ -f "$base_manifest" ] || die "missing baseline manifest: $base_manifest"
[ -f "$add_manifest" ] || die "missing add-capacity manifest: $add_manifest"

bash "$lab_script" --manifest "$base_manifest" --check > "$work/plan-base.txt" 2>&1 \
	|| { cat "$work/plan-base.txt" >&2; die "baseline fleet declaration check failed"; }
grep -Eq '^workers: 2$' "$work/plan-base.txt" \
	|| { cat "$work/plan-base.txt" >&2; die "baseline declaration did not report 2 workers"; }
grep -Fq 'lab-worker-b host=192.168.1.21' "$work/plan-base.txt" \
	|| { cat "$work/plan-base.txt" >&2; die "baseline declaration is missing lab-worker-b"; }

bash "$lab_script" --manifest "$add_manifest" --check > "$work/plan-add.txt" 2>&1 \
	|| { cat "$work/plan-add.txt" >&2; die "add-capacity fleet declaration check failed"; }
grep -Eq '^workers: 3$' "$work/plan-add.txt" \
	|| { cat "$work/plan-add.txt" >&2; die "add-capacity declaration did not report 3 workers"; }
grep -Fq 'lab-worker-c host=192.168.1.22' "$work/plan-add.txt" \
	|| { cat "$work/plan-add.txt" >&2; die "add-capacity declaration is missing lab-worker-c"; }

bash "$lab_script" --manifest "$add_manifest" --render "$work/manifests-add-capacity" \
	> "$work/render-add.txt" 2>&1 \
	|| { cat "$work/render-add.txt" >&2; die "add-capacity manifest render failed"; }
[ -f "$work/manifests-add-capacity/lab-worker-c/sandman-worker.service" ] \
	|| die "add-capacity render did not produce the lab-worker-c worker unit"
[ -f "$work/manifests-add-capacity/fleet-summary.json" ] \
	|| die "add-capacity render did not produce fleet-summary.json"
echo "small-team-recovery: add-capacity declaration verified offline (2 -> 3 workers; lab-worker-c unit rendered)"

# 1. Deterministic in-process capacity and worker-loss/restart probes.
if [ "$skip_go" -eq 0 ]; then
	if ! command -v go >/dev/null 2>&1; then
		die "Go is required for the focused Go probes unless --skip-go-probe is passed"
	fi
	echo "small-team-recovery: running focused capacity and worker-loss/restart Go probes"
	(cd "$repo_root" && CGO_ENABLED=0 GOTOOLCHAIN="${GOTOOLCHAIN:-go1.26.5}" \
		scripts/run-selected-tests go test -count=1 \
			-run '^(TestBuildCapacityReportDeterministicAndExplicitMissing|TestWorkerLossReleasesLeaseAndRestartHasNoOrphanRunningState)$' . ./internal/capacity) \
		> "$work/go-probe.log" 2>&1 \
		|| { cat "$work/go-probe.log" >&2; die "capacity/worker-loss/restart Go probes failed"; }
else
	echo "small-team-recovery: skipping Go capacity/worker-loss/restart probes (--skip-go-probe)"
fi

if [ -z "$bin" ]; then
	if [ -n "${SANDMAN_BIN:-}" ]; then
		bin=$SANDMAN_BIN
	elif command -v go >/dev/null 2>&1; then
		(cd "$repo_root" && CGO_ENABLED=0 GOTOOLCHAIN="${GOTOOLCHAIN:-go1.26.5}" \
			go build -trimpath -o "$work/sandman" .) > "$work/build.log" 2>&1 \
			|| { cat "$work/build.log" >&2; die "building sandman binary failed"; }
		bin=$work/sandman
	else
		die "no sandman binary available: pass --bin PATH, set SANDMAN_BIN, or install Go"
	fi
fi
[ -x "$bin" ] || die "sandman binary is not executable: $bin"

pick_port() {
	local p i
	for i in $(seq 1 200); do
		p=$((20000 + RANDOM % 20000))
		if ! (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then
			printf '%s' "$p"
			return 0
		fi
	done
	return 1
}

wait_for() { # description attempts command...
	local desc=$1 attempts=$2
	shift 2
	local i
	for i in $(seq 1 "$attempts"); do
		if "$@" >/dev/null 2>&1; then
			return 0
		fi
		sleep 0.1
	done
	die "timed out waiting for $desc"
}

stop_proc() { # pid label
	local pid=$1 label=$2
	kill -TERM "$pid" 2>/dev/null || true
	wait "$pid" 2>/dev/null || true
}

# 2. Real loopback daemon, add-capacity worker registration, graceful worker
#    loss, daemon restart, backup verify/restore-drill, and restored-daemon
#    readback.
state="$work/state"
restored="$work/restored"
archive="$work/lab-backup.tar.gz"
addr=""
marker="small-team-restore-ok"

start_daemon() { # state_dir log_file
	local state_dir=$1 log=$2 p
	p=$(pick_port) || die "could not find a free loopback port"
	"$bin" daemon -state "$state_dir" -bind 127.0.0.1 -port "$p" \
		-runner process -no-mdns -name lab-daemon \
		-shutdown-policy cancel -shutdown-timeout 2s > "$log" 2>&1 &
	daemon_pid=$!
	addr="127.0.0.1:$p"
	wait_for "daemon at $addr" 100 "$bin" -addr "$addr" repo list --json \
		|| { cat "$log" >&2; exit 1; }
}

host_status_has() {
	"$bin" -addr "$addr" host status --json 2>/dev/null | grep -Eq "\"name\"[[:space:]]*:[[:space:]]*\"$1\""
}

host_status_lacks() {
	! host_status_has "$1"
}

capacity_field() { # field file
	awk -v field="$1" '
		/"workers"[[:space:]]*:[[:space:]]*\{/ { in_workers=1; next }
		in_workers && /\}/ { in_workers=0; next }
		in_workers {
			pat = "\"" field "\"[[:space:]]*:[[:space:]]*"
			if ($0 ~ pat) {
				sub("^.*" pat, "")
				sub(/[^0-9].*$/, "")
				print
				exit
			}
		}
	' "$2"
}

expect_capacity() { # registered live label
	local want_reg=$1 want_live=$2 label=$3 got_reg got_live
	"$bin" -addr "$addr" capacity report --json > "$work/capacity.json" 2> "$work/capacity.err" \
		|| { cat "$work/capacity.err" >&2; cat "$work/capacity.json" >&2; die "capacity report failed during $label"; }
	got_reg=$(capacity_field registered "$work/capacity.json")
	got_live=$(capacity_field live "$work/capacity.json")
	[ "$got_reg" = "$want_reg" ] \
		|| { cat "$work/capacity.json" >&2; die "$label: capacity workers.registered=$got_reg, want $want_reg"; }
	[ "$got_live" = "$want_live" ] \
		|| { cat "$work/capacity.json" >&2; die "$label: capacity workers.live=$got_live, want $want_live"; }
	echo "small-team-recovery: $label capacity workers.registered=$got_reg workers.live=$got_live"
}

mkdir -p "$state" "$work/worker-state"
start_daemon "$state" "$work/daemon-a.log"

wport_a=$(pick_port) || die "could not find a free loopback port"
"$bin" worker -name lab-worker-a -control "http://$addr" \
	-port "$wport_a" -advertise "127.0.0.1:$wport_a" \
	-label cpu -label batch > "$work/worker-a.log" 2>&1 &
worker_a_pid=$!
wait_for "worker lab-worker-a registration" 100 host_status_has lab-worker-a \
	|| { cat "$work/worker-a.log" >&2; cat "$work/daemon-a.log" >&2; exit 1; }
echo "small-team-recovery: worker lab-worker-a registered with daemon"
expect_capacity 1 1 "baseline fleet"

# Add capacity: start a second worker with the declared gpu/cpu/batch labels
# and require the live capacity report and host registry to observe it.
wport_b=$(pick_port) || die "could not find a free loopback port"
"$bin" worker -name lab-worker-b -control "http://$addr" \
	-port "$wport_b" -advertise "127.0.0.1:$wport_b" \
	-label gpu -label cpu -label batch > "$work/worker-b.log" 2>&1 &
worker_b_pid=$!
wait_for "worker lab-worker-b registration" 100 host_status_has lab-worker-b \
	|| { cat "$work/worker-b.log" >&2; cat "$work/daemon-a.log" >&2; exit 1; }
host_status_has lab-worker-a || die "adding lab-worker-b dropped lab-worker-a from host status"
expect_capacity 2 2 "add-capacity fleet"
echo "small-team-recovery: add capacity observed (lab-worker-b joined; host status lists both workers)"

# Build user-visible authoritative state, then snapshot it.
"$bin" -addr "$addr" repo create lab >/dev/null
printf '%s' "$marker" | "$bin" -addr "$addr" tag put lab-marker - >/dev/null
"$bin" -addr "$addr" backup "$archive" >/dev/null
[ -s "$archive" ] || die "backup archive was not written"

# Graceful worker loss: SIGTERM drains and deregisters immediately; the
# surviving worker and reduced capacity must remain visible.
stop_proc "$worker_a_pid" "worker"
worker_a_pid=""
wait_for "worker lab-worker-a deregistration" 100 host_status_lacks lab-worker-a \
	|| { cat "$work/worker-a.log" >&2; cat "$work/daemon-a.log" >&2; exit 1; }
host_status_has lab-worker-b || die "worker loss also removed surviving lab-worker-b"
expect_capacity 1 1 "post-worker-loss fleet"
echo "small-team-recovery: graceful worker loss observed (lab-worker-a deregistered; lab-worker-b survived)"

stop_proc "$worker_b_pid" "worker"
worker_b_pid=""
wait_for "worker lab-worker-b deregistration" 100 host_status_lacks lab-worker-b \
	|| { cat "$work/worker-b.log" >&2; cat "$work/daemon-a.log" >&2; exit 1; }
expect_capacity 0 0 "zero-worker fleet"
echo "small-team-recovery: workers stopped and deregistered cleanly"

# Daemon restart on the same state directory.
stop_proc "$daemon_pid" "daemon"
daemon_pid=""
start_daemon "$state" "$work/daemon-b.log"
got=$("$bin" -addr "$addr" tag get lab-marker)
[ "$got" = "$marker" ] || die "state after daemon restart lost marker (got '$got')"
"$bin" -addr "$addr" repo inspect lab >/dev/null
expect_capacity 0 0 "post-restart fleet"
stop_proc "$daemon_pid" "daemon"
daemon_pid=""
echo "small-team-recovery: daemon restart preserved authoritative state with an empty in-memory host registry"

# Offline archive verification and isolated restore drill (also the restore).
"$bin" backup verify "$archive" > "$work/verify.log" 2>&1 \
	|| { cat "$work/verify.log" >&2; die "backup verify failed"; }
"$bin" backup restore-drill "$archive" --deep --json --target "$restored" \
	> "$work/drill.json" 2> "$work/drill.err" \
	|| { cat "$work/drill.err" >&2; cat "$work/drill.json" >&2; die "backup restore-drill failed"; }
grep -Eq '"status"[[:space:]]*:[[:space:]]*"success"' "$work/drill.json" \
	|| { cat "$work/drill.json" >&2; die "restore-drill did not report success"; }
grep -Eq '"stateInventoryOk"[[:space:]]*:[[:space:]]*true' "$work/drill.json" \
	|| { cat "$work/drill.json" >&2; die "restore-drill state inventory check did not pass"; }
echo "small-team-recovery: backup verify and deep restore-drill passed"

# Start the daemon on the restored directory and read state back via CLI.
start_daemon "$restored" "$work/daemon-restored.log"
got=$("$bin" -addr "$addr" tag get lab-marker)
[ "$got" = "$marker" ] || die "restored state lost marker (got '$got')"
"$bin" -addr "$addr" repo inspect lab >/dev/null
"$bin" -addr "$addr" check --json > "$work/restored-check.json" 2> "$work/restored-check.err" \
	|| { cat "$work/restored-check.err" >&2; cat "$work/restored-check.json" >&2; die "restored daemon check failed"; }
expect_capacity 0 0 "restored fleet"
stop_proc "$daemon_pid" "daemon"
daemon_pid=""
echo "small-team-recovery: restored daemon served state and check passed"

echo "small-team-recovery: OK (add-capacity declaration 2 -> 3 + Go capacity/worker-loss probes + live capacity 1 -> 2 -> 1 -> 0 + daemon restart + backup verify + deep restore-drill + restored-daemon readback)"
