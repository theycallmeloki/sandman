#!/usr/bin/env bash
# Small-team offline recovery exercise: worker loss and daemon restart/restore.
#
# Uses a loopback daemon with the local process runner and a real worker
# process (registration + graceful deregistration), plus the focused
# in-process worker-loss/restart Go probe. No Docker container, network, or
# Kubernetes cluster is required, and no real state directory is touched.
#
# Documented by docs/operations/recommended-deployments.md (small-team
# reference deployment) and docs/operations/runbook-operations.md.
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/sandman-small-team-recovery.XXXXXX")
bin=""
daemon_pid=""
worker_pid=""
cleanup() {
	local pid
	for pid in "$worker_pid" "$daemon_pid"; do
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
  --skip-go-probe  skip the focused worker-loss/restart Go test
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

# 1. Deterministic in-process worker-loss, lease release, and restart probe.
if [ "$skip_go" -eq 0 ]; then
	if ! command -v go >/dev/null 2>&1; then
		die "Go is required for the worker-loss probe unless --skip-go-probe is passed"
	fi
	echo "small-team-recovery: running focused worker-loss/restart Go probe"
	(cd "$repo_root" && CGO_ENABLED=0 GOTOOLCHAIN="${GOTOOLCHAIN:-go1.26.5}" \
		scripts/run-selected-tests go test -count=1 \
			-run '^TestWorkerLossReleasesLeaseAndRestartHasNoOrphanRunningState$' .) \
		> "$work/worker-loss-probe.log" 2>&1 \
		|| { cat "$work/worker-loss-probe.log" >&2; die "worker-loss/restart Go probe failed"; }
else
	echo "small-team-recovery: skipping Go worker-loss probe (--skip-go-probe)"
fi

# 2. Real loopback daemon + worker lifecycle, graceful worker loss, restart,
#    backup verify/restore-drill, and restored-daemon readback.
state="$work/state"
restored="$work/restored"
archive="$work/lab-backup.tar.gz"
port=$(pick_port) || die "could not find a free loopback port"
wport=$(pick_port) || die "could not find a free worker exec port"
addr="127.0.0.1:$port"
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

wait_worker_registered() {
	"$bin" -addr "$addr" host status --json 2>/dev/null | grep -Eq '"name"[[:space:]]*:[[:space:]]*"lab-worker-a"'
}

wait_worker_gone() {
	! "$bin" -addr "$addr" host status --json 2>/dev/null | grep -Eq '"name"[[:space:]]*:[[:space:]]*"lab-worker-a"'
}

mkdir -p "$state" "$work/worker-state"
start_daemon "$state" "$work/daemon-a.log"

"$bin" worker -name lab-worker-a -control "http://$addr" \
	-port "$wport" -advertise "127.0.0.1:$wport" \
	-label cpu -label batch > "$work/worker-a.log" 2>&1 &
worker_pid=$!
wait_for "worker registration" 100 wait_worker_registered \
	|| { cat "$work/worker-a.log" >&2; cat "$work/daemon-a.log" >&2; exit 1; }
echo "small-team-recovery: worker registered with daemon"

# Build user-visible authoritative state, then snapshot it.
"$bin" -addr "$addr" repo create lab >/dev/null
printf '%s' "$marker" | "$bin" -addr "$addr" tag put lab-marker - >/dev/null
"$bin" -addr "$addr" backup "$archive" >/dev/null
[ -s "$archive" ] || die "backup archive was not written"

# Graceful worker loss: SIGTERM drains and deregisters immediately.
stop_proc "$worker_pid" "worker"
worker_pid=""
wait_for "worker deregistration" 100 wait_worker_gone \
	|| { cat "$work/worker-a.log" >&2; cat "$work/daemon-a.log" >&2; exit 1; }
echo "small-team-recovery: worker stopped and deregistered cleanly"

# Daemon restart on the same state directory.
stop_proc "$daemon_pid" "daemon"
daemon_pid=""
start_daemon "$state" "$work/daemon-b.log"
got=$("$bin" -addr "$addr" tag get lab-marker)
[ "$got" = "$marker" ] || die "state after daemon restart lost marker (got '$got')"
"$bin" -addr "$addr" repo inspect lab >/dev/null
stop_proc "$daemon_pid" "daemon"
daemon_pid=""
echo "small-team-recovery: daemon restart preserved authoritative state"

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
stop_proc "$daemon_pid" "daemon"
daemon_pid=""
echo "small-team-recovery: restored daemon served state and check passed"

echo "small-team-recovery: OK (worker loss probe + registration/deregistration + daemon restart + backup verify + deep restore-drill + restored-daemon readback)"
