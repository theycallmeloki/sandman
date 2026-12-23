#!/usr/bin/env bash
# Small-team reference fleet helper: validate deploy/small-team/lab-fleet.env
# and render host-local systemd firewall/worker manifests offline.
#
# This script never applies manifests, never contacts a host, never writes
# credentials, and never mutates Kubernetes. It only renders files under
# --render DIR and prints the capacity/placement expectations for the shape.
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
manifest="$repo_root/deploy/small-team/lab-fleet.env"
out_dir=""
dry_run=0
check_only=1

usage() {
	cat <<EOF
usage: ${0##*/} [--manifest FILE] [--check | --dry-run] [--render DIR]

  --manifest FILE  fleet declaration (default: deploy/small-team/lab-fleet.env)
  --check          validate the declaration and print the placement/capacity plan
  --dry-run        alias for --check; print what --render would write, write nothing
  --render DIR     write rendered systemd units and fleet-summary.json under DIR
  -h, --help       this text

The script is offline and deterministic. It accepts 1..4 workers and rejects
malformed values instead of guessing. Secrets are never part of the manifest.
EOF
}

die() {
	echo "small-team-lab: $*" >&2
	exit 1
}

while [ "$#" -gt 0 ]; do
	case "$1" in
		--manifest)
			[ "$#" -ge 2 ] || die "--manifest requires a path"
			manifest=$2
			shift 2
			;;
		--manifest=*)
			manifest=${1#--manifest=}
			shift
			;;
		--check)
			check_only=1
			shift
			;;
		--dry-run)
			dry_run=1
			check_only=1
			shift
			;;
		--render)
			[ "$#" -ge 2 ] || die "--render requires a directory"
			out_dir=$2
			check_only=0
			shift 2
			;;
		--render=*)
			out_dir=${1#--render=}
			check_only=0
			shift
			;;
		-h|--help)
			usage
			exit 0
			;;
		*)
			die "unknown argument: $1 (try --help)"
			;;
	esac
done

[ -f "$manifest" ] || die "manifest not found: $manifest"

declare -A M=()
while IFS= read -r line || [ -n "$line" ]; do
	line=${line%$'\r'}
	case "$line" in
		''|'#'*) continue ;;
	esac
	case "$line" in
		*=*) ;;
		*) die "invalid manifest line (expected KEY=VALUE): $line" ;;
	esac
	key=${line%%=*}
	val=${line#*=}
	case "$key" in
		''|[!A-Z]*|*[!A-Z0-9_]*)
			die "invalid manifest key: $key"
			;;
	esac
	case "$key" in
		*SECRET*|*TOKEN*|*PASSWORD*|*CREDENTIAL*)
			die "manifest must not carry secrets or credentials ($key); use host-side /etc/sandman/auth.env"
			;;
	esac
	if [ -n "${M[$key]+x}" ]; then
		die "duplicate manifest key: $key"
	fi
	val=${val#"${val%%[![:space:]]*}"}
	val=${val%"${val##*[![:space:]]}"}
	case "$val" in
		\"*\")
			val=${val#\"}
			val=${val%\"}
			;;
	esac
	M[$key]=$val
done < "$manifest"

need() {
	local key=$1
	[ -n "${M[$key]:-}" ] || die "manifest is missing $key"
}

safe_token() { # value label
	case "$1" in
		''|*[!A-Za-z0-9._-]*) die "$2 must match [A-Za-z0-9._-]+: $1" ;;
	esac
}

safe_host() { # value label
	case "$1" in
		''|*[[:space:]]*|*\"*|*\'*) die "$2 is not a host/address: $1" ;;
	esac
}

safe_port() { # value label
	case "$1" in
		''|*[!0-9]*) die "$2 must be numeric: $1" ;;
	esac
	[ "$1" -ge 1 ] && [ "$1" -le 65535 ] || die "$2 out of range: $1"
}

safe_list() { # value label
	local item
	[ -n "$1" ] || die "$2 must not be empty"
	IFS=',' read -r -a _items <<< "$1"
	for item in "${_items[@]}"; do
		safe_token "$item" "$2 item"
	done
}

safe_gpu_list() { # value label
	local item
	[ -z "$1" ] && return 0
	IFS=',' read -r -a _items <<< "$1"
	for item in "${_items[@]}"; do
		case "$item" in
			''|*[!0-9]*) die "$2 must be comma-separated GPU indices: $1" ;;
		esac
	done
}

safe_cidr() { # value label
	local item
	IFS=',' read -r -a _items <<< "$1"
	for item in "${_items[@]}"; do
		case "$item" in
			''|*[[:space:]]*|*\"*|*\'*) die "$2 is not a CIDR: $item" ;;
		esac
		case "$item" in
			*/*) ;;
			*) die "$2 must include a prefix length: $item" ;;
		esac
	done
}

need FLEET_NAME
need DAEMON_NAME
need DAEMON_HOST
need DAEMON_PORT
need STATE_DIR
need OPERATOR_CIDRS
need WORKER_COUNT
need BACKUP_INTERVAL
need BACKUP_RETENTION_COUNT
need BACKUP_RETENTION_AGE

safe_token "${M[FLEET_NAME]}" FLEET_NAME
safe_token "${M[DAEMON_NAME]}" DAEMON_NAME
safe_host "${M[DAEMON_HOST]}" DAEMON_HOST
safe_port "${M[DAEMON_PORT]}" DAEMON_PORT
case "${M[STATE_DIR]}" in
	/*) ;;
	*) die "STATE_DIR must be an absolute path: ${M[STATE_DIR]}" ;;
esac
safe_cidr "${M[OPERATOR_CIDRS]}" OPERATOR_CIDRS
case "${M[WORKER_COUNT]}" in
	[1-4]) ;;
	*) die "WORKER_COUNT must be 1..4, got: ${M[WORKER_COUNT]}" ;;
esac
case "${M[BACKUP_RETENTION_COUNT]}" in
	''|*[!0-9]*) die "BACKUP_RETENTION_COUNT must be numeric: ${M[BACKUP_RETENTION_COUNT]}" ;;
	0) die "BACKUP_RETENTION_COUNT must be at least 1" ;;
esac
case "${M[BACKUP_INTERVAL]}" in
	''|*[!0-9a-z]*) die "BACKUP_INTERVAL must be a short Go duration such as 24h: ${M[BACKUP_INTERVAL]}" ;;
esac
case "${M[BACKUP_RETENTION_AGE]}" in
	''|*[!0-9a-z]*) die "BACKUP_RETENTION_AGE must be a short Go duration such as 720h: ${M[BACKUP_RETENTION_AGE]}" ;;
esac

worker_count=${M[WORKER_COUNT]}
declare -a worker_names=() worker_hosts=() worker_ports=() worker_adv=() worker_labels=()
declare -A seen_names=([${M[DAEMON_NAME]}]=1)
for i in $(seq 1 "$worker_count"); do
	for suffix in NAME HOST EXEC_PORT ADVERTISE LABELS; do
		need "WORKER_${i}_${suffix}"
	done
	name=${M[WORKER_${i}_NAME]}
	safe_token "$name" "WORKER_${i}_NAME"
	[ -z "${seen_names[$name]:-}" ] || die "duplicate host name: $name"
	seen_names[$name]=1
	host=${M[WORKER_${i}_HOST]}
	safe_host "$host" "WORKER_${i}_HOST"
	port=${M[WORKER_${i}_EXEC_PORT]}
	safe_port "$port" "WORKER_${i}_EXEC_PORT"
	adv=${M[WORKER_${i}_ADVERTISE]}
	safe_host "$adv" "WORKER_${i}_ADVERTISE"
	case "$adv" in
		*:$port) ;;
		*) die "WORKER_${i}_ADVERTISE must end with :$port (got $adv)" ;;
	esac
	labels=${M[WORKER_${i}_LABELS]}
	safe_list "$labels" "WORKER_${i}_LABELS"
	safe_gpu_list "${M[WORKER_${i}_GPUS]:-}" "WORKER_${i}_GPUS"
	worker_names+=("$name")
	worker_hosts+=("$host")
	worker_ports+=("$port")
	worker_adv+=("$adv")
	worker_labels+=("$labels")
done

# Reject unknown WORKER_<n>_* entries beyond WORKER_COUNT so a typo cannot
# silently create a phantom worker in the declaration.
for key in "${!M[@]}"; do
	case "$key" in
		WORKER_[0-9]*_*)
			idx=${key#WORKER_}
			idx=${idx%%_*}
			[ "$idx" -ge 1 ] && [ "$idx" -le "$worker_count" ] 2>/dev/null \
				|| die "worker entry for WORKER_${idx}_* exceeds WORKER_COUNT=$worker_count"
			;;
	esac
done

worker_summary() {
	local i name host port labels gpus suffix
	for i in $(seq 1 "$worker_count"); do
		name=${worker_names[$((i - 1))]}
		host=${worker_hosts[$((i - 1))]}
		port=${worker_ports[$((i - 1))]}
		labels=${worker_labels[$((i - 1))]}
		gpus=${M[WORKER_${i}_GPUS]:-}
		printf '  %s host=%s exec=%s advertise=%s labels=%s' \
			"$name" "$host" "$port" "${worker_adv[$((i - 1))]}" "$labels"
		if [ -n "$gpus" ]; then
			printf ' gpus=%s' "$gpus"
		fi
		printf '\n'
	done
}

render_files() {
	local dest=$1
	local i name suffix labels gpus flags
	mkdir -p "$dest/daemon"
	for i in $(seq 1 "$worker_count"); do
		name=${worker_names[$((i - 1))]}
		mkdir -p "$dest/$name"
		labels=${worker_labels[$((i - 1))]}
		gpus=${M[WORKER_${i}_GPUS]:-}
		flags="-name $name -control http://${M[DAEMON_HOST]}:${M[DAEMON_PORT]} -port ${worker_ports[$((i - 1))]} -advertise ${worker_adv[$((i - 1))]}"
		IFS=',' read -r -a _labels <<< "$labels"
		for label in "${_labels[@]}"; do
			flags="$flags -label $label"
		done
		if [ -n "$gpus" ]; then
			IFS=',' read -r -a _gpus <<< "$gpus"
			for gpu in "${_gpus[@]}"; do
				flags="$flags -gpu $gpu"
			done
		fi
		# Keep the checked-in unit as the single source for hardening, users,
		# groups, and EnvironmentFile; only ExecStart is host-specific.
		awk -v line="ExecStart=/usr/local/bin/sandman worker $flags" '
			/^ExecStart=\/usr\/local\/bin\/sandman worker$/ { print line; found=1; next }
			{ print }
			END { if (!found) exit 1 }
		' "$repo_root/deploy/sandman-worker.service" > "$dest/$name/sandman-worker.service" \
			|| die "deploy/sandman-worker.service is missing the expected ExecStart template line"
	done

	{
		printf '# Rendered from %s for the %s small-team reference shape.\n' \
			"${manifest#"$repo_root"/}" "${M[FLEET_NAME]}"
		printf '# Install at /usr/local/sbin/sandman-fabric-firewall and adjust as needed.\n'
		printf '[Unit]\n'
		printf 'Description=Sandman fabric daemon firewall\n'
		printf 'After=network-online.target\n'
		printf 'Wants=network-online.target\n\n'
		printf '[Service]\n'
		printf 'Type=oneshot\n'
		printf 'RemainAfterExit=yes\n'
		printf 'ExecStart=/usr/local/sbin/sandman-fabric-firewall --role daemon'
		IFS=',' read -r -a _cidrs <<< "${M[OPERATOR_CIDRS]}"
		for cidr in "${_cidrs[@]}"; do
			printf ' \\\n  --peer %s' "$cidr"
		done
		for i in $(seq 1 "$worker_count"); do
			host=${worker_hosts[$((i - 1))]}
			case "$host" in
				*:*) peer="${host}/128" ;;
				*) peer="${host}/32" ;;
			esac
			printf ' \\\n  --peer %s' "$peer"
		done
		printf '\n\n[Install]\nWantedBy=multi-user.target\n'
	} > "$dest/daemon/sandman-fabric-firewall.service"

	{
		printf '{\n'
		printf '  "schemaVersion": 1,\n'
		printf '  "fleet": "%s",\n' "${M[FLEET_NAME]}"
		printf '  "daemon": {\n'
		printf '    "name": "%s",\n' "${M[DAEMON_NAME]}"
		printf '    "host": "%s",\n' "${M[DAEMON_HOST]}"
		printf '    "port": %s,\n' "${M[DAEMON_PORT]}"
		printf '    "stateDir": "%s",\n' "${M[STATE_DIR]}"
		printf '    "operatorCidrs": ['
		first=1
		IFS=',' read -r -a _cidrs <<< "${M[OPERATOR_CIDRS]}"
		for cidr in "${_cidrs[@]}"; do
			[ "$first" -eq 1 ] || printf ', '
			first=0
			printf '"%s"' "$cidr"
		done
		printf ']\n'
		printf '  },\n'
		printf '  "workers": [\n'
		for i in $(seq 1 "$worker_count"); do
			[ "$i" -eq 1 ] || printf ',\n'
			name=${worker_names[$((i - 1))]}
			port=${worker_ports[$((i - 1))]}
			labels=${worker_labels[$((i - 1))]}
			gpus=${M[WORKER_${i}_GPUS]:-}
			printf '    {\n'
			printf '      "name": "%s",\n' "$name"
			printf '      "host": "%s",\n' "${worker_hosts[$((i - 1))]}"
			printf '      "execPort": %s,\n' "$port"
			printf '      "advertise": "%s",\n' "${worker_adv[$((i - 1))]}"
			printf '      "labels": ['
			first=1
			IFS=',' read -r -a _labels <<< "$labels"
			for label in "${_labels[@]}"; do
				[ "$first" -eq 1 ] || printf ', '
				first=0
				printf '"%s"' "$label"
			done
			printf '],\n'
			printf '      "gpus": ['
			first=1
			if [ -n "$gpus" ]; then
				IFS=',' read -r -a _gpus <<< "$gpus"
				for gpu in "${_gpus[@]}"; do
					[ "$first" -eq 1 ] || printf ', '
					first=0
					printf '%s' "$gpu"
				done
			fi
			printf ']\n'
			printf '    }'
		done
		printf '\n  ],\n'
		printf '  "backup": {\n'
		printf '    "interval": "%s",\n' "${M[BACKUP_INTERVAL]}"
		printf '    "retentionCount": %s,\n' "${M[BACKUP_RETENTION_COUNT]}"
		printf '    "retentionAge": "%s"\n' "${M[BACKUP_RETENTION_AGE]}"
		printf '  }\n'
		printf '}\n'
	} > "$dest/fleet-summary.json"
}

print_plan() {
	local label
	printf 'small-team-lab: OK (%s)\n' "${M[FLEET_NAME]}"
	printf 'daemon: %s host=%s port=%s state=%s\n' \
		"${M[DAEMON_NAME]}" "${M[DAEMON_HOST]}" "${M[DAEMON_PORT]}" "${M[STATE_DIR]}"
	printf 'workers: %s\n' "$worker_count"
	worker_summary
	printf 'firewall: TCP %s from operator CIDRs (%s) and worker hosts; worker exec ports from %s only\n' \
		"${M[DAEMON_PORT]}" "${M[OPERATOR_CIDRS]}" "${M[DAEMON_HOST]}"
	printf 'backup: every %s, verify=true, retain %s archives / %s, plus an off-host copy\n' \
		"${M[BACKUP_INTERVAL]}" "${M[BACKUP_RETENTION_COUNT]}" "${M[BACKUP_RETENTION_AGE]}"
	printf 'placement/capacity expectations:\n'
	printf '  - unlabelled pipelines stay on the daemon local runner; remote work declares a matching -label\n'
	for i in $(seq 1 "$worker_count"); do
		label=${worker_labels[$((i - 1))]}
		printf '  - %s is selected for [%s]; a host pin to a drained/unknown host is unplaceable\n' \
			"${worker_names[$((i - 1))]}" "$label"
	done
	printf '  - worker heartbeat TTL is 30s; a lost worker fails the affected attempt and releases its lease\n'
	printf '  - a daemon restart reconciles stale running records; there is no automatic job resume or control-plane HA\n'
	printf '  - drain a worker before maintenance; its existing leases finish and queued work re-places after undrain\n'
	printf '  - configure HTTP Basic Auth and one shared SANDMAN_WORKER_TOKEN in /etc/sandman/auth.env on all hosts\n'
	if [ "$dry_run" -eq 1 ] || [ "$check_only" -eq 1 ] && [ -z "$out_dir" ]; then
		printf 'render would write: daemon/sandman-fabric-firewall.service, '
		local i
		for i in $(seq 1 "$worker_count"); do
			printf '%s/sandman-worker.service, ' "${worker_names[$((i - 1))]}"
		done
		printf 'fleet-summary.json\n'
	fi
}

if [ "$check_only" -eq 1 ]; then
	print_plan
	exit 0
fi

[ -n "$out_dir" ] || die "--render requires a directory"
mkdir -p "$out_dir"
render_files "$out_dir"
print_plan
printf 'rendered manifests under %s (not applied)\n' "$out_dir"
