# Installation and fleet setup

Sandman ships as one static binary (`CGO_ENABLED=0`). Download a prebuilt
release binary and put it on `PATH` to use the CLI, local `dev` loop, or run a
daemon or worker directly. This page leads with that binary-only install, then
covers the optional source build and service-managed installation, followed by
fleet setup, macOS (Apple Silicon) specifics, GPU prerequisites, ports and
state directories, and updates. For the local-first first run, see
[quickstart.md](quickstart.md).

## Requirements

- Linux or macOS (Apple Silicon or Intel).
- Docker CLI and daemon for container execution.
- A trusted private LAN for multi-machine use. Distributed workers need an
  address the control plane can dial; cross-subnet hosts can be pinned with
  `sandman attach <name> <addr>`.
- Declared pipeline images available locally or pullable from a registry;
  `sandman init`, `validate`, and `dev` do not pull arbitrarily on a cold
  host without network access.

No Kubernetes, external database, message broker, or cloud account is
required for the core workflow. One daemon per LAN is the normal shape.

## Install the binary

Tagged releases publish static binaries for Linux and macOS, each with a
matching checksum file:

| Platform | Asset | Checksum file |
| --- | --- | --- |
| Linux amd64 | `sandman-linux-amd64` | `sandman-linux-amd64.sha256` |
| Linux arm64 | `sandman-linux-arm64` | `sandman-linux-arm64.sha256` |
| macOS Intel | `sandman-darwin-amd64` | `sandman-darwin-amd64.sha256` |
| macOS Apple Silicon | `sandman-darwin-arm64` | `sandman-darwin-arm64.sha256` |

Each `.sha256` file contains the SHA-256 digest of the bare asset filename, so
`sha256sum -c` (Linux) or `shasum -a 256 -c` (macOS) verifies it in the
download directory. Choose `VERSION` from the published `vX.Y.Z` tags on the
repository's Releases page (ignore `sdk-v*` SDK releases; `sandman update --check`
reports the latest core release for an installed binary), without the leading
`v`, and set `asset` to the row for your platform. The commands download the
asset and checksum into a fresh temporary directory, abort if either download
fails, verify the new pair, and replace an existing `sandman` binary only after
verification succeeds:

```sh
VERSION=x.y.z  # published release, no leading v
asset=sandman-linux-amd64  # or sandman-linux-arm64, sandman-darwin-amd64, sandman-darwin-arm64
base="https://github.com/theycallmeloki/sandman/releases/download/v$VERSION"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-install.XXXXXX")" || exit 1
curl -fsSL "$base/$asset" -o "$tmp/$asset" || \
  { echo "download failed: $asset; not installing" >&2; rm -rf "$tmp"; exit 1; }
curl -fsSL "$base/$asset.sha256" -o "$tmp/$asset.sha256" || \
  { echo "download failed: $asset.sha256; not installing" >&2; rm -rf "$tmp"; exit 1; }
(cd "$tmp" && { sha256sum -c "$asset.sha256" || shasum -a 256 -c "$asset.sha256"; }) || \
  { echo "checksum verification failed; not installing $asset" >&2; rm -rf "$tmp"; exit 1; }
mkdir -p "$HOME/.local/bin" && install -m 0755 "$tmp/$asset" "$HOME/.local/bin/sandman" || \
  { rm -rf "$tmp"; exit 1; }
rm -rf "$tmp"
export PATH="$HOME/.local/bin:$PATH"
sandman version
```

Add `export PATH="$HOME/.local/bin:$PATH"` to your shell profile so new shells
find `sandman`; to install system-wide instead, run
`sudo install -m 0755 "$asset" /usr/local/bin/sandman` (assuming
`/usr/local/bin` is on `PATH`). The binary alone runs `init`, `validate`,
`dev`, `run`, and `sandman daemon`; no Go toolchain, Make, or service unit is
required.

Verify the first local pipeline (Docker and the `python:3.12-slim` image are
required by `dev`; see [quickstart.md](quickstart.md) for expected output):

```sh
sandman init python-etl python-etl-demo
cd python-etl-demo
sandman validate sandman.yaml
sandman dev --once
```

## Build from source

Building from source requires Go 1.26.5 and `make`:

```sh
make build                # static binary at ./sandman
./sandman version
```

Without Make, `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o sandman .`
produces the same static binary. Put `./sandman` on `PATH`; the service-managed
installation below is optional.

## Service-managed installation

Use the service-managed path when a node should start at boot and keep
running, either as a daemon control plane or a worker. On Linux,
`sudo make install` builds from source and installs the binary plus both
systemd units (`sandman.service`, `sandman-worker.service`);
`sudo make install-release VERSION=x.y.z` installs the published release
binary instead, checksum-verifies it, and needs no Go toolchain on the target.
`make install` and `make install-release` both install both systemd units, so
a node can switch roles without reinstalling; `make install daemon` and
`make install worker` only pick the enable hint. If your Go lives outside
root's `secure_path`, pass it: `sudo make GO=$HOME/sdk/go/bin/go install`.

```sh
sudo make install                        # from source (Go 1.26.5 + make)
# or install a published release binary (no Go toolchain):
sudo make install-release VERSION=x.y.z
sudo systemctl enable --now sandman
```

On macOS the same targets write per-user launchd agents under `$HOME` and
need no sudo (see [macOS (Apple Silicon)](#macos-apple-silicon)):

```sh
make install daemon                      # from source
# or: make install-release VERSION=x.y.z daemon
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/dev.sandman.daemon.plist
```

The node advertises `_sandman._tcp` and browses for peers at boot, so it
joins the fleet without registration. By default the daemon binds TCP
`:4242` and owns the Docker socket. State lives under `/var/lib/sandman`
on Linux and `~/Library/Application Support/sandman` on macOS; `-state` or
`$SANDMAN_STATE` overrides it. Keep `4242` and worker exec ports private to
the fabric. The install script uses `4343`; `sandman worker -port` defaults
to `0` (ephemeral), so pass a fixed port when peers must dial it directly.

## Verify remote execution

Once another daemon is visible, direct peer execution behaves like `ssh`
with containers:

```sh
sandman nodes
sandman run b2 -- alpine echo "hello from b2"
```

`run` streams stdin through, streams stdout/stderr live, turns Ctrl-C into
SIGINT on the remote container (twice = SIGKILL), and returns the
container's exit code verbatim:

```sh
sandman run b2 -- alpine sh -c 'exit 7'; echo $?    # 7
```

The container is ephemeral: no repository commit, provenance record, or
automatic retry. `sandman run <node>` speaks the job protocol served by a
daemon. A worker's endpoint answers the placement API instead; target a
worker ad hoc with `sandman run --worker <name>`. Work on a worker is placed
by a pipeline carrying that worker's placement label, or run ad hoc with
`run --worker`. See [cli-reference.md](../reference/cli-reference.md) for the full verb
inventory and [architecture.md](../architecture/architecture.md) for the protocol.

## Adding an execution worker

A worker runs containers for your control plane. It needs Docker and a
trusted LAN. The install script fetches missing `make`/`curl` and fills in
worker name (hostname), exec port, advertise address, and control plane
discovery via mDNS:

```sh
curl -sSL https://raw.githubusercontent.com/theycallmeloki/sandman/main/install.sh | sh
```

The worker's systemd unit is written with these values baked in; edit
`/etc/systemd/system/sandman-worker.service` and run `systemctl restart
sandman-worker` to change them. On macOS the same script writes
`~/Library/LaunchAgents/dev.sandman.worker.plist`, loads it with
`launchctl`, and needs no root. Set `CONTROL` to skip discovery:

```sh
CONTROL=http://10.0.0.5:4242 \
  curl -sSL https://raw.githubusercontent.com/theycallmeloki/sandman/main/install.sh | sh
```

Manual equivalent:

```sh
sandman worker -name <host> -port <n> -advertise <host:port> \
  -control <url> -label <label> -gpu <index>
```

- `-port 0` (the default) binds an ephemeral exec port; `-advertise` is
  required for placement on a remote host and binds the exec endpoint on
  all interfaces.
- `-label` and `-gpu` are repeatable. `-gpu` limits which detected NVIDIA
  devices the worker makes schedulable (default: every GPU `nvidia-smi`
  reports).
- `SANDMAN_WORKER_TOKEN` is a shared secret for worker registration and
  `/exec`. Set it on both the daemon and every worker whenever `-advertise`
  makes `/exec` reachable off-host. Without it the endpoint is
  unauthenticated. See [authentication.md](../operations/authentication.md#worker-token-optional-default-off).

See [worker-placement.md](../operations/worker-placement.md) for placement labels,
resource requests, scoring, and `explain`.

## Deploy a project to a distributed control plane

The local-first quickstart runs the project under `dev`. The same project
definition can run against a second control plane with a worker, either on
the same machine (loopback test) or on another machine on a trusted private
network. One control plane per LAN is the normal shape. Reaching the daemon
or a worker is effectively equivalent to running containers as a privileged
user on that host; keep `4242` and worker exec ports private.

The end-to-end workflow test runs this sequence from an empty directory
through local dev, a second control plane plus worker, explicit sample
publication, remote job completion, and clean shutdown; phase targets are in
[adr/0003-project-workflow-ux.md](../adr/0003-project-workflow-ux.md). Targets
are not measured guarantees; real container execution depends on the host and
image cache.

### Add a production context

The seeded `.sandman/contexts.yaml` contains only the local `dev` context and
a commented `prod` example. Add a real `prod` entry pointing at the control
plane before using `--context prod`; contexts are local, secret-free endpoint
descriptions, unrelated to `sandman context` context packs. The file schema,
auth sources (`authPasswordEnv`/`authPasswordFile`), project assertion,
context/flag exclusivity, and workspace/environment bindings are owned by
[deployment-contexts.md](../reference/deployment-contexts.md). Never put a
literal password or token in the contexts file.

### Start a control plane and worker

A distributed control plane is an ordinary Sandman daemon (`sandman daemon`)
with a Sandman worker (`sandman worker`) registered to it; templates carry
`placement: cpu`, so a worker started with `-label cpu` satisfies that
placement wherever it runs. For a second control plane on the same machine
(loopback only, isolated state), start the Sandman daemon and a Sandman worker
in separate terminals or background jobs:

```sh
sandman daemon -name prod-daemon -port 14243 \
  -state /tmp/sandman-prod-state -bind 127.0.0.1 -no-mdns &
sandman worker -control http://127.0.0.1:14243 -name prod-worker \
  -port 0 -label cpu &
```

For a remote worker on a trusted LAN, the daemon uses its normal all-interface
bind and mDNS (or a static `-control` URL), and the worker must be reachable
by the control plane:

```sh
# on the control-plane host (default port 4242, all interfaces, mDNS on)
sandman daemon -name control -state /var/lib/sandman

# on the execution host, which needs Docker and python:3.12-slim
sandman worker -control http://<control-plane-host>:4242 \
  -name worker-1 -port 4343 -advertise <worker-host>:4343 -label cpu
```

A worker without `-advertise` binds its exec endpoint on loopback only, so
placement on a remote host requires `-advertise <host:port>`. `-advertise`
also binds the endpoint on all interfaces; when the control plane and worker
are on different hosts, set the same `SANDMAN_WORKER_TOKEN` on both ends to
gate registration and `/exec`. Without it the endpoint is unauthenticated;
see [authentication.md](../operations/authentication.md#worker-token-optional-default-off).
mDNS discovery works on one L2 segment; routed hosts use a static `-control`
URL or `sandman attach <name> <addr>`. Repeat `-label` for each placement
label the worker should bear, and verify registration with `sandman nodes
--addr <control-plane-host:port>` (name, address, labels) before publishing
data. Service-managed daemon and worker installs use the systemd/launchd
units in [Service-managed installation](#service-managed-installation) and
[Adding an execution worker](#adding-an-execution-worker) above.

### Plan, apply, and publish sample input

Configure the `prod` context to point at that control plane (uncomment the
seeded `prod` example in `.sandman/contexts.yaml` or add an entry). `apply`
creates the declared repositories and pipelines on this control plane without
copying local `dev` commits or history, so capture remote commit IDs for
remote branches, promotion, and rollback; the
[progression guide](progression-guide.md#2-distributed-progression-deploy-to-a-fresh-control-plane-and-publish-inputs)
walks the complete project-side tutorial. Then run:

```sh
sandman plan sandman.yaml --context prod
sandman apply sandman.yaml --context prod
sandman status sandman.yaml --context prod
```

Plan is read-only; apply creates the declared repositories and pipelines
atomically and refuses missing declared secrets. It never uploads sample data:
the local sample is bootstrap input for `dev` only, so publishing to another
control plane is an explicit `sandman put`. `put` accepts the same
`--context` selection as the project commands (using `./sandman.yaml` and
`./.sandman/contexts.yaml` from the current checkout) and cannot be combined
with explicit `--addr`/`--auth-*` flags. Without a context, use `--addr` plus
`--auth-*` or the corresponding environment variables. The connection and
auth resolution rules, including precedence and project-relative file
locations, are owned by
[deployment-contexts.md](../reference/deployment-contexts.md#connection-and-auth-model);
the project-side walkthrough from empty remote repositories through promotion
and rollback is in the
[progression guide](progression-guide.md#2-distributed-progression-deploy-to-a-fresh-control-plane-and-publish-inputs):

```sh
sandman put data/orders.csv raw@master:orders.csv --context prod
```

If the control plane has HTTP Basic Auth enabled, configure `authUser` with
`authPasswordEnv` or `authPasswordFile` in the `prod` context (never a
literal credential), or without a context supply `--auth-user` plus
`--auth-password` or `--auth-password-file`. Example output (commit ID
varies; illustrative):

```text
wrote raw@master:orders.csv (157 B, commit 484f485e182c2285)
```

The commit triggers the subscribed `transform` pipeline on the control plane.
Wait for it and verify artifacts, logs, and status:

```sh
sandman status sandman.yaml --context prod
sandman ps --addr <prod-address>
sandman ls transform@master --addr <prod-address>
sandman get transform@master:summary.json --addr <prod-address>
sandman logs --job <job-id> --addr <prod-address>
```

Example successful result (runtime IDs and addresses vary; illustrative):

```text
$ sandman ls transform@master --addr 10.0.0.5:4242
PATH          SIZE
clean.csv     126 B
summary.json  83 B

$ sandman get transform@master:summary.json --addr 10.0.0.5:4242
{
  "inputFiles": 1,
  "rowsRead": 5,
  "rowsWritten": 4,
  "totalAmount": 272.5
}
```

`status --context prod` reports `status: in-sync`, deployed repos/pipelines,
and no drift. The template transforms print nothing, so `sandman logs --job
<job-id>` can be empty for a successful job; the job record, output commit,
and manifest prove execution. A second `sandman apply sandman.yaml --context
prod --json` against unchanged state is a no-op: `"noChanges": true` with
empty created/updated lists, no new job, and no new commit.

Stop a loopback control plane cleanly by sending `SIGTERM` to the worker
first, then the daemon, and waiting for both to exit; both log graceful
shutdown and deregistration. Capture the background PIDs at start so you can
stop them cleanly, then remove the isolated `-state` directory for a fresh
rerun or keep it to preserve remote history; the
[progression guide](progression-guide.md#5-stop-clean-up-and-rerun-the-distributed-tutorial)
owns that procedure and the tutorial state directory, and
[shutdown.md](../operations/shutdown.md) documents the daemon and worker
shutdown contracts. A service-managed node stops through its unit
(`systemctl` on Linux, `launchctl` on macOS).

## macOS (Apple Silicon)

Everything the daemon, worker, CLI, and dashboard do on Linux works on
macOS; only OS-shaped pieces differ. Install with no root: the binary goes
in `~/.local/bin/sandman`, state in `~/Library/Application Support/sandman`,
and the service in `~/Library/LaunchAgents` (Docker Desktop is per-user
anyway):

```sh
make install daemon
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/dev.sandman.daemon.plist
```

Docker Desktop must be installed and started once before that: the first
launch installs its privileged helper and populates `~/.docker/bin`, where
its CLI lives on a Mac with no other docker client. The agent is written
with that directory on its `PATH` (plus `/usr/local/bin` and Homebrew's
`/opt/homebrew/bin`), because a LaunchAgent never reads `~/.zprofile` and
every job is launched through the docker CLI. Without it the daemon starts,
advertises over mDNS, reports `docker=?` in its log, and fails every job it
places. Docker Desktop must be running whenever the node is; keep its File
Sharing list on the defaults (`/Users` shared) or job bind mounts come up
empty.

Re-running the install over a loaded agent needs a bootout first
(`launchctl bootout gui/$(id -u)/dev.sandman.daemon`); `make uninstall`
does both. Logs go to `~/Library/Logs/sandman/daemon.log`: launchd has no
journal, so the agent writes `StandardOutPath`/`StandardErrorPath` with the
`PATH` above. `make install worker` and `install.sh` do the same for the
worker, with its flags baked into `ProgramArguments`.

Three surprises await a first macOS node:

- **The agent is per-user, so it starts at login.** There is no root daemon
  and no `/Library/LaunchDaemons` equivalent: a Mac at the login window runs
  nothing and advertises nothing. `launchctl print
  gui/$(id -u)/dev.sandman.daemon` checks that it is up.
- **The application firewall has to allow it.** The daemon binds `:4242` on
  every interface, so with the macOS application firewall enabled (Settings
  → Network → Firewall) `sandman` needs incoming connections allowed, or the
  fleet cannot reach the node while local commands still work. macOS may
  also ask for permission to find devices on the local network, which is
  what mDNS discovery uses.
- **Nothing needs signing or un-quarantining.** A locally built binary has
  no quarantine flag, and the release asset is fetched by `curl` or Go's
  HTTP client rather than a browser, so Gatekeeper never blocks it.

Why the paths move: every job's input, scratch, and output directories are
bind-mounted into a container from under the state directory, and Docker
Desktop shares only a few host paths with its VM (`/Users`, `/Volumes`,
`/private`, `/tmp`). Under `/var/lib` those mounts come up empty, so the
transform would see no input and write output the daemon never observes.
`~/Library/Application Support/sandman` is both user-owned and shared, so
the mounts work. On either OS `-state <dir>` or `$SANDMAN_STATE` overrides
the default, which is how a node keeps state on a scratch volume.

What is different on macOS:

- **No GPU placement.** There is no NVIDIA driver or container runtime on
  Apple Silicon, so a worker advertises no GPUs and a pipeline that requests
  one is reported unplaceable rather than silently run on the CPU (the same
  behaviour as any Linux host without a driver).
- **No host CPU utilization.** `/proc/stat` has no cheap macOS equivalent:
  `sysctl kern.cp_time` is gone on modern macOS, and the Mach route needs
  cgo, which the static release build forbids. `sandman stats` and the
  dashboard report memory figures but leave cpu-busy at zero. Job execution
  is unaffected.
- **Container I/O crosses the Docker Desktop VM.** Correctness is the same;
  per-datum throughput is lower than native Linux docker, and the gap grows
  with the number of files a datum touches.
- **Images need an arm64 manifest.** A user-supplied amd64-only image fails
  as a provisioning error, since the spec has no `--platform` override.
- **Memory requests are advisory.** `--memory` and `--cpus` limits apply,
  but Docker Desktop does not enforce `--memory-reservation`.
- **The state directory's filesystem decides which names can coexist.**
  macOS's default APFS volume is case-insensitive: there `Data.txt` and
  `data.txt` are one file, though they are two distinct paths in the store.
  A repo, pipeline, secret, or tag whose name differs only in case from an
  existing one is refused with an error naming the existing entry, and a
  commit refuses a path that differs only in case from another path of the
  same revision. Both are accepted on a case-sensitive volume, so Linux
  behavior is unchanged. One case cannot be caught before it happens: a
  transform that writes both `OUT/Result.txt` and `OUT/result.txt` writes
  them onto a single host file, so the second replaces the first and the
  output commit carries only one. Name such outputs distinctly, or run the
  node with `-state` on a case-sensitive volume.
- **mDNS shares UDP 5353 with the system responder.** If discovery seems
  unreliable on a host, `sandman attach <name> <addr>` pins a peer
  statically; discovery is never a hard dependency, since the registry also
  converges over TCP.

## GPUs

GPU work is a counted resource on the same registry. A label can only say
"this host has GPUs"; it cannot say "this job gets one of two, exclusively".
A worker advertises its devices (`nvidia-smi` at startup: index, name,
memory) with its registration, and a pipeline requests them in the spec:

```json
{
  "transform": {
    "image": "nvidia/cuda:12.4.1-base-ubuntu22.04",
    "cmd": ["nvidia-smi", "-L"],
    "resourceRequests": {"gpu": 1}
  },
  "parallelism": {"constant": 1}
}
```

The control plane allocates **specific device indices** from a live host
with enough free devices (never `--gpus all`), and the job's containers see
exactly their own device (`--gpus device=0`, per pool worker). The
reservation is the pool's ceiling: `parallelism` 2 with 1 GPU per datum
holds 2 devices for the job's lifetime, and parallel pipelines each get
their own device. GPU placement composes with labels (`placement` still
pins the machine class; `-gpu <index>` on the worker filters which of its
devices are schedulable, e.g. reserving one GPU for another workload). Like
an unsatisfiable label, a GPU request no host can satisfy surfaces as the
pipeline's crashed state naming the missing capacity, with no silent
 fallback. GPU work requires a registered execution host: a local (unplaced)
 run requesting GPUs fails provisioning explicitly. The fleet view shows
 each host's devices with their allocation state. For a real CUDA kernel
 executed directly through the driver API outside Sandman placement, see the
 opt-in [hardware-backed GPU inference example](../../examples/hardware-gpu-inference/README.md);
 it skips without a CUDA driver or device and never falls back to CPU.

## Updating the binary

- **Self-update:** `sandman update` checks core `vX.Y.Z` GitHub releases
  (ignoring `sdk-v*` SDK releases) and installs the latest published build
  over the binary that is running (so an install outside `/usr/local/bin`,
  such as a macOS `~/.local/bin` or a Homebrew prefix, updates in place rather
  than growing a second copy); `--check` reports without installing.
  `$SANDMAN_UPDATE_PATH` overrides the target.
- **Release install:** `sudo make install-release VERSION=<version>` (no
  leading `v`) installs the newest published release binary instead of
  building, with no Go toolchain needed on the target. The download goes to
  a private mktemp dir and is checksum-verified before install.
- **From source:** `sudo make install` builds and installs the binary plus
  both systemd units. On macOS the same target writes launchd agents under
  `$HOME` and needs no sudo.

An update replaces the file, not the running process: the daemon keeps
executing the old build (and `sandman status` reports its version) until it
is restarted (`systemctl restart sandman` on Linux, `launchctl kickstart -k
gui/$(id -u)/dev.sandman.daemon` on macOS). When rolling a fleet, update and
restart workers first, then the daemon last (its restart is a brief
control-plane blip that workers' heartbeats ride through). See
[rolling-upgrades.md](../operations/rolling-upgrades.md) and
[upgrade-recovery.md](../operations/upgrade-recovery.md) for fleet rollout and recovery.
