# sandman

<img width="1402" height="1122" alt="ChatGPT Image Aug 15, 2026, 03_26_17 PM (1)" src="https://github.com/user-attachments/assets/e22fd1eb-82fe-47ac-a124-70a0da6d0f48" />


*"Exit light, enter night."* (Metallica, "Enter Sandman")

sandman is a peer-to-peer data and compute fabric for a trusted LAN. Nodes
discover each other with zero configuration (mDNS, Bonjour-style), expose
their docker, and speak two protocols over one port: a shell-like job
protocol and a versioned-data API. Data lives in content-addressed
repositories, pipelines turn revisions into revisions, and the fleet runs
the jobs. There is no Kubernetes, no database, and no coordinator. The
daemon is the only moving part, and it is just another verb.

**Thesis: a remote docker node is just a process you can't see.** The whole
fabric is process verbs you already know: run, signals, exit codes, `&&`
chains across machines. Placement is a shell decision, so nothing needs a
scheduler or a job queue. The shell is the scheduler:

```sh
sandman nodes | grep gpu | head -1 | xargs sandman run -- pytorch/train ...
```

---

## If you've used other MLOps tools

Most of the vocabulary maps onto tools you already know. The differences are
where the fun starts.

| sandman concept | Feels like | But instead of |
|---|---|---|
| `sandman run` | `ssh` + `docker run` | a job queue or K8s `Job` |
| repos / commits / branches | `git` | a central server or object store |
| dedup'd content store | `dvc` cache | a `.dvc` layer over a cloud bucket |
| pipelines (transforms) | `Airflow` DAG tasks | a scheduler daemon with retries |
| input composition (cross/union/join) | SQL `JOIN` over datasets | orchestrator glue code |
| output repos chained | Airflow `XCom` / Kubeflow pipelines | passing artifact paths around |
| service pipelines | a long-lived microservice | one-shot batch only |
| `stats` / `dashboard` / web UI | `htop` for the fleet | Grafana + Prometheus stack |
| everything on disk as files | Unix philosophy | a control-plane database |

The mental model in one line: **commits are data; pipelines are functions;
provenance is the graph; the LAN is the cluster.** You commit data, a
pipeline sees the commit, runs a container transform, and commits the
result to its own repo, where the next pipeline picks it up. Finishing is
recursive, so chains fan out on their own: one commit and one job per stage
per wave.

Three deliberate omissions change how you operate:

- **No cluster scheduler.** Jobs are placed by the shell (`xargs sandman
  run`), or by pipeline placement labels. There is no automatic cluster
  scheduler, preemption, or resource broker; historical backfills are
  explicit (`sandman backfill`, see [docs/workflows.md](docs/workflows.md)).
- **No central database.** State is plain files under `/var/lib/sandman`
  (macOS: `~/Library/Application Support/sandman`);
  `cat /var/lib/sandman/registry` is the fleet, `ls repos/in/commits` is
  the history. Everything is inspectable with standard tools.
- **Optional auth on the wire.** Off by default (trusted-LAN): *the
  firewall is the auth*. Set `-auth-user` plus `-auth-password` /
  `$SANDMAN_AUTH_PASSWORD` to gate the HTTP API, MCP, and dashboard with
  HTTP Basic Auth, and `SANDMAN_WORKER_TOKEN` to gate worker join and
  `/exec`. See [Security posture](#security-posture).

## Design principles

- **Composition.** A job is argv + env + stdin. `echo data | sandman run b2 -- alpine cat`
- **Representation.** The fleet is a text file (`<state>/registry`,
  `/var/lib/sandman` by default); node knowledge is data, not code
- **Transparency.** Output streams live, like ssh; job state is a directory
  you can cat
- **Silence.** Only the job's stdout on stdout; diagnostics on stderr
- **Repair.** Exit codes return verbatim, so `&&`/`||`/`$?` compose across
  the fabric; failures surface as broken pipes, with no phantom jobs
- **Separation.** Policy lives in the shell, mechanism in docker; the
  daemon owns the docker socket, clients never see it
- **Parsimony.** One static binary, busybox-style verbs

---

## Quickstart: ten minutes to a dream

The primary first-run path is local and needs no daemon install:

```sh
sandman init python-etl demo
cd demo
sandman validate sandman.yaml
sandman dev --once
```

`sandman init` scaffolds one of six offline templates, `sandman validate`
checks the project file offline, and `sandman dev --once` runs the sample
pipeline in an isolated local control plane and worker under `.sandman/dev/`.
Prerequisites, expected output, and next steps are in
[docs/quickstart.md](docs/quickstart.md); the full reference is
[docs/local-workflows.md](docs/local-workflows.md).

What follows is the fleet path: install the background daemon, then run
jobs and version data across the LAN. Requirements: Linux or macOS (Apple
Silicon or Intel), a LAN with multicast (one L2 segment), and docker. On
macOS that means Docker Desktop, started at least once (see
[macOS](#macos-apple-silicon)).

### 1. Install the daemon

```sh
make build                # or: CGO_ENABLED=0 go build -o sandman .
sudo make install         # binary + systemd unit
sudo systemctl enable --now sandman
```

On macOS the same command installs a per-user launchd agent instead, with
no sudo and no systemd (see [macOS](#macos-apple-silicon)):

```sh
make install daemon
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/dev.sandman.daemon.plist
```

That's it. The node advertises `_sandman._tcp` and browses for peers at
boot, so it joins the fleet by itself. Nothing to register, nothing to
configure. (To skip the Go toolchain on the target, see
[Updating the binary](#updating-the-binary).)

### 2. Run a job on a remote node

```sh
sandman nodes             # who's awake?
sandman run b2 -- alpine echo "exit light, enter night"
```

`sandman run` behaves like ssh: stdin pipes through, stdout/stderr stream
live, Ctrl-C becomes SIGINT on the remote container (twice = SIGKILL), and
the container's exit code returns verbatim:

```sh
sandman run b2 -- alpine sh -c 'exit 7'; echo $?    # 7
```

The container is ephemeral, here tonight and gone by morning; only the exit
code remains.

### 3. Version some data

Repos hold immutable revisions (commits) on branches:

```sh
sandman repo create in
sandman put features.csv in@master:features.csv    # → wrote in@master:features.csv (…)
sandman ls in@master
sandman get in@master:features.csv                 # stdout; -o file writes to disk
```

`put` is cp-like: sources first, destination last. A directory uploads its
whole tree, `-` reads stdin, and one transfer is one commit. `get` fetches
a single file to stdout (pipe it anywhere), while `-o` writes to a file,
directory, or glob match; `sandman get in@master -o snap/` downloads the
whole repo. Every commit is a dream you can revisit, and a tag is the name
you give one so you can find it again later.

### 4. Point a pipeline at it

```sh
sandman pipeline create clean --image alpine \
  --sh 'cp $in/* $OUT/' --input in@master
```

Builder flags cover the common cases (`--gpu 1`, `--parallelism 4`,
`--memory 100M`, `--cron '@every 5m'`, `--env K=V`, `--placement exec`,
…); `--sh` runs the script as `sh -c '<script>'`, the natural form for
`$in`/`$OUT` and redirects, while `--cmd` splits into an exec-form argv.
The full spec file stays available via `-f spec.json` (or `-` for stdin).
Once the pipeline subscribes to the `in` repo, the next commit triggers one
job; the job's `OUT` directory becomes a new commit in the pipeline's own
output repo (`clean`). Each input reaches the environment as a variable
named after it (`$in` = the datum's input directory), plus `OUT`,
`JOB_ID`, `OUTPUT_COMMIT`, and `<input>_COMMIT`.

### 5. Chain a second stage

Point another pipeline at the first one's output repo:

```sh
curl -X POST localhost:4242/api/v1/pipelines -d '{
  "name":"train",
  "transform":{"image":"pytorch/pytorch","cmd":["python","train.py"]},
  "input":{"repo":"clean","glob":"/*"}
}'
```

Now commit once and the whole chain runs: `in` → `clean` → `train`, one job
and one commit per stage. That's a DAG. The daemon (the **Master of
Puppets**) pulls the strings: every commit records which commit begot it
(provenance), and the control plane walks those strings to decide what runs
next (see [The control plane](#the-control-plane-master-of-puppets)).

Then walk away: the pipeline runs while you sleep.

---

## Core concepts

### The fleet

A fleet is a set of nodes that can see each other. Each node runs the same
binary in one of two roles:

- **daemon**: the control plane (default; binds `:4242`, publishes mDNS).
  Expect one daemon per LAN. It owns the docker socket, serves the API and
  web UI, and places pipeline jobs.
- **worker**: an execution host (`sandman worker`). It registers with the
  daemon and runs the jobs placed on it, with no control-plane duties. See
  [Adding an execution worker](#adding-an-execution-worker).

Nodes discover each other via mDNS/DNS-SD (`_sandman._tcp`) and merge
registries over TCP, so discovery is eventual and self-healing. Cross-L2
subnets use `sandman attach` for static peers.

### Repos, commits, branches, tags

- **Repo**: a named, versioned dataset. Repos are auto-created as pipeline
  outputs; inputs must exist (or be another pipeline's output).
- **Commit**: an immutable revision. Writing files happens into an *open*
  commit; `finish` seals it and triggers subscribed pipelines.
- **Branch**: a movable pointer to a commit. Finishing a commit advances
  its branch; the "view" of a branch is the accumulated content of its
  ancestry, newest write to a path wins.
- **Content addressing**: file content is stored by SHA, so identical
  content across commits is stored once (dedup is automatic).
- **Tags**: durable global names bound to a commit's content.

### Pipelines, transforms, jobs, datums

- **Pipeline**: a function composed of an input spec, a transform (image +
  command), and output config. Versioned: every update is a new immutable
  version.
- **Transform**: the container image and command that do the work (plus
  stdin, retries, timeouts, environment, resources, and more; see
  [Pipelines in depth](#pipelines-in-depth)).
- **Job**: one execution of a pipeline for one input revision. Runs a
  docker container with the datum's files, captures logs, commits `OUT`.
- **Datum**: the unit of work, one per file (or directory subtree) matched
  by the input glob. A job processes its datums with a worker pool sized by
  the pipeline's parallelism.

### The DAG and provenance

Pipelines chain: a pipeline's output repo is a normal repo, so another
pipeline can consume it. Every output commit records its provenance, the
input commits and spec version that produced it. That record is the graph
edge; the daemon walks edges to propagate work downstream and to answer
"what does this commit depend on?"

Key DAG laws:

- One commit and one job per stage per wave. A mid-DAG commit propagates
  forward only and never re-triggers a stage that does not consume it.
- A racing pair of input commits on the two sides of a cross never
  double-spawns the pairing job.
- A job with no datums settles successful with nothing to produce; an
  empty wave never propagates.
- A failed stage fails every downstream stage: the failure is recorded as
  un-executed jobs, and flushing the failing commit reports every stage's
  terminal state.

---

## The control plane (Master of Puppets)

*"Master of puppets, I'm pulling your strings."* (Metallica,
"Master of Puppets")

The daemon is the Master; pipelines are the puppets; **provenance is the
string**. Every commit carries its parentage, so the Master always knows
whose strings to pull, in what order, and what to do when a string goes
slack (an empty wave) or snaps (a failure).

### Discovery

Each daemon publishes a `_sandman._tcp.local.` service (TXT records carry
docker version and arch) and browses the same type. Peers are kept in the
registry file with a last-seen timestamp and are forgotten after 90s of
silence; a graceful shutdown announces an mDNS goodbye so peers drop the
node immediately. `cat <state>/registry` is the fleet.

mDNS on Linux delivers multicast to one socket per packet when several
processes share UDP 5353 (reuseport hashing), so a specific peer pair can
be starved while others work. The daemon therefore also gossips: each
maintenance tick it pulls one known peer's registry over the wire (`NODES`
verb) and merges it; mDNS bootstraps, TCP converges. Discovery is eventual
and never a hard dependency.

### Jobs

A job is an ephemeral `docker run`: the daemon creates the container with a
scratch workdir, starts it attached, and relays the three fds over the
connection. Exit codes come from `docker start -a` (never `docker wait`,
which lies on `--rm` containers); signal deaths report 128+signal,
shell-style. If the client vanishes, the daemon kills the container,
leaving no orphans. Containers are named `sandman-<jobid>` and labeled with
their owning node, so a fresh daemon prunes only the containers its own
crashed predecessor left behind.

### Wire protocol

Line-oriented text over TCP; control lines, length-prefixed frames for data:

```
C: HELLO sandman/0.1
S: OK node=b2 docker=29.6.1
C: RUN
C: b2-4172-88123
C: alpine
C: CMD
C: sh
C: -c
C: echo hi
C: (blank line ends argv)
S: RUNNING b2-4172-88123
C: DATA <len>   (stdin, streaming)
C: SIGNAL INT
C: EOF
S: OUT <0|1> <len>   (stdout/stderr, streaming)
S: EXIT 0
```

One job per connection and no idle timeout, so long jobs hang like local
processes.

### One port, two protocols

The JSON API lives on the **same port** as the job protocol: each
connection is routed by its first bytes (an HTTP method line goes to the
API, `HELLO` to the text protocol). The web UI rides that port too. No
separate server and no second port to remember.

---

## The fleet

### Commands

```sh
sandman daemon                # run the node side (TCP :4242, mDNS)
sandman nodes                 # list registered hosts (asks the daemon; --local for mDNS)
sandman status                # one glance: daemon version, hosts, pipelines, jobs
sandman usage [--since <ref|dur>] [--pipeline <name>] [--json]   # measured usage report
sandman cost estimate --job <id>|--backfill <id> [--json]        # cost estimate from usage + assumptions
sandman cost compare <job:left> <job:right> [--json]             # right-minus-left cost deltas
sandman check [--json]        # fsck + recovery health indicators
sandman doctor [--json] [--fail-on-critical]   # aggregate operational report
sandman explain pipeline|job|commit|worker <ref> [--json]   # bounded diagnostics
sandman commit diff <id> [--against <ref>] [--json]
sandman commit rebase <id> [--onto <ref>] [--json]
sandman commit recover <id> [--json]
sandman dag                   # pipeline/repo topology (summary, --json, --format dot)
sandman dag --pipeline extract --format dot   # upstream + downstream subgraph
sandman stats                 # poll every node; fleet state as JSONL on stdout
sandman dashboard             # live TUI: nodes, containers, per-container cpu/mem
sandman run <node> -- <image> <cmd...>   # stream a job; exit code is the container's
sandman run -e K=V b2 -- alpine sh -c 'echo $K'
sandman run --worker w1 --env HF_TOKEN=… -- python:3.12-slim \
  python -c 'print("runs where the pipeline runs")'
                                          # execute ad hoc on a worker
sandman attach <name> <addr>  # static peer (non-mDNS networks)
sandman detach <name>
sandman update [--check]      # check GitHub releases and install the latest build
```

`sandman run --worker <name>` executes an arbitrary image/argv on a
registered execution host instead of a daemon: name resolution uses the
control plane's host registry (the same list `sandman nodes` shows), the
request carries zero input sides, output streams live, and the exit code
is the container's. `--env K=V` (or `-e`, repeatable) sets the container
environment; the client's own log line masks values whose names look
secret (`*KEY*`, `*TOKEN*`, `*SECRET*`), though the values still reach the
container. This is how a transform author validates `uv run script.py`
inside the exact image and host a pipeline will use. An unknown name or an
unreachable worker fails with an explanation; a Ctrl-C cancels the request
and the worker kills the container.

`sandman nodes` asks the control plane for its registered execution hosts
(name, address, placement labels, GPUs with allocation state), the same
authoritative view the dashboard renders. Without a reachable daemon it
falls back to the local mDNS browse (`--local` forces the browse);
`--json` emits the raw host records. `sandman status` is the first thing
to type when something feels off: daemon version, registered hosts (GPU
hosts called out), pipeline states, and job states.

The `ADDR` column is where the **control plane** dials to place work, which
is not the same thing as a `sandman run <node>` target: `run` speaks the
job protocol, served by a daemon (`sandman run <daemon> -- …`, or any
`host:port` that answers it). A worker's endpoint answers the placement API
instead, and pointing `run <node>` at it is rejected with an explanation.
Work on a worker is placed by a pipeline carrying that worker's
`--placement` label, or run ad hoc with `run --worker <name>`.

Ad-hoc streaming is additive on the worker's `/exec` (an optional `stream`
field); the daemon RUN protocol is unchanged. Against a worker older than
this build the command still runs and returns the right exit code, but
output arrives when the run finishes rather than live. To get live output
on the lab fleet, upgrade the **worker** (and use the new CLI); the daemon
may stay at v0.2.53.

Cross-subnet nodes (no multicast): `sandman attach wan-node 10.0.0.9:4242`
adds a static peer; `detach` removes it.

### Adding an execution worker

A machine that runs jobs for your control plane. It needs docker and a
trusted LAN; make and curl are fetched if missing:

```sh
curl -sSL https://raw.githubusercontent.com/theycallmeloki/sandman/main/install.sh | sh
```

One command, everything auto-filled: worker name (hostname), exec port
(4343), advertise address (the host's default-route LAN IP, so the daemon
can dial back and place jobs), and the control plane, which the worker
discovers itself via mDNS (`role=daemon`; the fleet expects one daemon per
LAN). The worker's systemd unit is written with these values baked in; edit
`/etc/systemd/system/sandman-worker.service` and run
`systemctl restart sandman-worker` to change them. On macOS the same
script writes `~/Library/LaunchAgents/dev.sandman.worker.plist`, loads it
with `launchctl`, and needs no root. Set `CONTROL` to skip discovery:

```sh
CONTROL=http://192.168.1.147:4242 \
  curl -sSL https://raw.githubusercontent.com/theycallmeloki/sandman/main/install.sh | sh
```

The equivalent manual flags: `sandman worker -name <host> -port <n>
-advertise <host:port> -control <url> -label <label> -gpu <index>`. `-port
0` (the default) binds an ephemeral exec port; `-advertise` is required for
placement on a remote host and binds the exec endpoint on all interfaces.
Without `SANDMAN_WORKER_TOKEN` the endpoint is unauthenticated, so only set
it when the control plane is on another host (preferably with the token set
on both ends). `-label` and `-gpu` are repeatable: `-gpu` limits which
detected NVIDIA devices the worker makes schedulable (default: every GPU
`nvidia-smi` reports).

### macOS (Apple Silicon)

Everything the daemon, worker, CLI, and dashboard do on Linux works on
macOS; only the pieces that are OS-shaped differ.

Install with no root at all: the binary goes in `~/.local/bin/sandman`,
the state directory in `~/Library/Application Support/sandman`, and the
service in `~/Library/LaunchAgents` (Docker Desktop is per-user anyway, so
nothing here has a reason to be root-owned):

```sh
make install daemon
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/dev.sandman.daemon.plist
```

Before that, Docker Desktop has to be installed and started once: the first
launch installs its privileged helper and populates `~/.docker/bin`, which
is where its CLI lives on a Mac that has no other docker client. The agent
is written with that directory on its `PATH` (plus `/usr/local/bin` for a
host where the privileged helper linked the CLI there, and Homebrew's
`/opt/homebrew/bin`), because a LaunchAgent never reads `~/.zprofile` (where
Docker Desktop announces itself to shells), and every job is launched
through the docker CLI. Without it the daemon starts, advertises over mDNS,
reports `docker=?` in its log, and fails every job it places. Docker
Desktop must be running whenever the node is; keep its File Sharing list on
the defaults (`/Users` shared) or the job bind mounts below come up empty.

Re-running the install over a loaded agent needs a bootout first
(`launchctl bootout gui/$(id -u)/dev.sandman.daemon`); `make uninstall`
does both. Logs go to `~/Library/Logs/sandman/daemon.log`: launchd has no
journal, so the agent is written with `StandardOutPath`/`StandardErrorPath`
and the `PATH` described above. `make install worker` and `install.sh` do
the same for the worker, with its flags baked into `ProgramArguments`.

Three surprises await a first macOS node:

- **The agent is per-user, so it starts at login.** There is no root
  daemon and no `/Library/LaunchDaemons` equivalent: a Mac sitting at the
  login window runs nothing and advertises nothing. `launchctl print
  gui/$(id -u)/dev.sandman.daemon` is the check that it is up.
- **The application firewall has to allow it.** The daemon binds `:4242`
  on every interface, so with the macOS application firewall enabled
  (Settings → Network → Firewall) `sandman` needs incoming connections
  allowed, or the fleet cannot reach the node while local commands still
  work. macOS may also ask for permission to find devices on the local
  network, which is what mDNS discovery uses.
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
the default, which is how a node keeps its state on a scratch volume.

What is different on macOS:

- **No GPU placement.** There is no NVIDIA driver or container runtime on
  Apple Silicon, so a worker advertises no GPUs and a pipeline that
  requests one is reported unplaceable rather than silently run on the CPU
  (the same behaviour as any Linux host without a driver).
- **No host cpu utilization.** The counter the Linux sampler reads
  (`/proc/stat`) has no cheap macOS equivalent: `sysctl kern.cp_time` is
  gone on modern macOS, and the Mach route needs cgo, which the static
  release build forbids. `sandman stats` and the dashboard report the
  memory figures but leave cpu-busy at zero. Job execution is unaffected.
- **Container I/O crosses the Docker Desktop VM.** Correctness is the
  same; per-datum throughput is lower than a native Linux docker, and the
  gap grows with the number of files a datum touches.
- **Images need an arm64 manifest.** A user-supplied amd64-only image
  fails as a provisioning error, since the spec has no `--platform`
  override.
- **Memory requests are advisory.** `--memory` and `--cpus` limits apply,
  but Docker Desktop does not enforce `--memory-reservation`.
- **The state directory's filesystem decides which names can coexist.**
  macOS's default APFS volume is case-insensitive: there `Data.txt` and
  `data.txt` are one file, though they are two distinct paths in the store.
  A repo, pipeline, secret, or tag whose name differs only in case from an
  existing one is refused with an error naming the existing entry, and a
  commit refuses a path that differs only in case from another path of the
  same revision. Both are accepted on a case-sensitive volume, so the Linux
  behaviour is unchanged. One case cannot be caught before it happens:
  a *transform* that writes both `OUT/Result.txt` and `OUT/result.txt` writes
  them onto a single host file, so the second replaces the first and the
  output commit carries only one. Name such outputs distinctly, or run the
  node with `-state` on a case-sensitive volume.
- **mDNS shares UDP 5353 with the system responder.** If discovery seems
  unreliable on a host, `sandman attach <name> <addr>` pins a peer
  statically; discovery is never a hard dependency, since the registry
  also converges over TCP.

### GPUs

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
holds 2 devices for the job's lifetime, and parallel pipelines
each get their own device. GPU placement composes with labels (`placement`
still pins the machine class; `-gpu <index>` on the worker filters which
of its devices are schedulable, e.g. reserving one GPU for another
workload). Like an unsatisfiable label, a GPU request no host can satisfy
surfaces as the pipeline's crashed state naming the missing capacity, with
no silent fallback. GPU work requires a registered execution host: a local
(unplaced) run requesting GPUs fails provisioning explicitly.
The fleet view shows each host's devices with their allocation state.

### Stats and dashboard

The `STATS` wire verb answers with every running container on the node plus
live resource usage (cpu %, mem bytes/limit, pids) as JSON lines, and the
host's own figures ride in the header: cpu count, real memory from
/proc/meminfo, and host-wide cpu utilization sampled over the daemon's 5s
tick. The client polls every known node and emits **JSONL to stdout**, one
object per node and pipe-friendly:

```sh
sandman stats | jq -r '[.node, .hostCpuPerc, .hostMemPerc] | @tsv'
```

`sandman dashboard` is a thin renderer over the same data: a tview/tcell
TUI (the Go equivalent of htop's ncurses) with a cell-based table layout
that adapts to any terminal size, colors, and `q`/ctrl-c to quit. Each node
row carries its own cpu/mem gauge; the rows below it break the node down
per container. On short terminals the table scrolls with the mouse wheel,
`j`/`k`, `PgUp`/`PgDn`, `Home`/`End`. Any tool can consume the JSONL; the
dashboard is only one consumer. For a browser, the daemon also serves a
read-only web console (see [Web UI](#web-ui)).

---

## The data plane: repos, commits, files

All endpoints hang off `/api/v1` on the daemon's port.

### The CLI

Every endpoint has a cobra verb; the ergonomic ones are the cp/less-style
file verbs. `-addr` selects the control plane (or `SANDMAN_ADDR`); it
works in leading position or after the verb.

When the daemon requires HTTP Basic Auth, pass `-auth-user` with either
`-auth-password` or `-auth-password-file` (or set `SANDMAN_AUTH_USER` and
`SANDMAN_AUTH_PASSWORD` / `SANDMAN_AUTH_PASSWORD_FILE`); the CLI attaches
the credentials to every control-plane request. Prefer the environment or
the secret file: a password flag is visible in the process list:

```sh
sandman put data.csv in@master:data.csv        # upload: src(s) then dest
sandman put dataset/ in@master:dataset         #   whole tree, one commit
sandman put - data.json < data.json            #   stdin
sandman put f.csv <commit-id>:f.csv            #   into an open commit
sandman get in@master:data.csv                 # download: stdout
sandman get in@master:data.csv -o data.csv     #   -o writes a file
sandman get in@master:dataset -o out/          #   a directory tree
sandman get 'in@master:data/*.csv' -o out/     #   a glob of files
sandman get in@master -o snap/                 #   the whole repo
sandman ls [in@master[:path]]                  # repos, or files in a repo
sandman cat in@master:data.csv                 # files to stdout
sandman watch ./data in@master:data            # mirror a local dir as immutable commits (docs/watch.md)
sandman validate sandman.yaml                  # validate a declarative project file (docs/project-definition.md)
sandman contract validate -f orders.json        # strict local dataset contract validation (docs/dataset-contracts.md)
sandman contract apply -f orders.json           # immutable version assignment for a dataset contract
sandman contract bind --contract orders --repo data --path '/*.csv'
sandman contract check data@master --json       # deterministic contract/drift report and evidence
sandman plan sandman.yaml                      # dry-run project create/update/secret/drift plan
sandman apply sandman.yaml                     # apply a validated project in one transaction
sandman job reproduce <id> --export manifest.json   # export a replay manifest (docs/reproduce-replay.md)
sandman job replay <id> [--failed-only] [--json] # replay recorded inputs, version, and image
sandman artifacts <id> [--json]                # list job artifacts and availability
sandman fetch <id>:/path --output <path> [--json] # fetch a declared job artifact (pipeline shortcuts supported)
sandman storage [--json]                       # state accounting and reclaimable storage (docs/storage-retention.md)
sandman retention plan [--json]                # dry-run retention policy preview
sandman retention apply --yes [--json]         # gated retention apply (review plan first)
sandman gc --dry-run [--json]                  # read-only reclaim plan (docs/storage-retention.md)
sandman job compare <job-a> <job-b> [--json]   # compare manifests and lineage (docs/job-compare.md)
sandman status [project] [--json]              # fleet one-glance, or project drift/health status
sandman backfill plan [repo] --json            # dry-run historical backfill plan (docs/backfill.md)
sandman backfill execute [repo]                # run a selective backfill (docs/workflows.md)
sandman backfill status <id> [--json]          # durable backfill progress and item states
sandman backfill cancel <id>                   # graceful cancel: stop new dispatch, report running jobs
sandman ps [pipeline]                          # jobs (job list -s filters state)
sandman dag                                    # repos/pipelines graph; --json or --format dot
sandman dag --pipeline build --format json     # subgraph around one pipeline
```

End-to-end examples for manifests and export, replay and compare, artifact
listing and secure fetch, declarative projects, watch, and selective backfill
are in [docs/workflows.md](docs/workflows.md). Shared JSON field conventions,
schema versions, the error envelope, exit codes, streams, and secret
redaction are documented in [docs/json-contracts.md](docs/json-contracts.md).

Transfers over a megabyte show progress on stderr when stderr is a
terminal (`--no-progress` disables); stdout stays clean for scripts.
Every list verb takes `--json` for machine output, and missing repos and
unreachable daemons get pointed fixes instead of bare errors. Shell
completion: `sandman completion bash|zsh|fish`.

`pipeline create`/`update` take either a spec file (`-f`, `-` for stdin)
or a name with builder flags (`--image`, `--sh '<script>'` for
`sh -c`-style scripts, `--cmd` for an exec-form argv, `--input
repo[@branch]`, `--glob`, `--cron`, `--parallelism`, `--gpu`, `--memory`,
`--cpu`, `--placement`, `--standby`, `--autoscaling`, `--env K=V`,
`--secret`, `--reprocess`). `pipeline run <name> --wait` starts a job and
blocks until it settles, exiting non-zero unless it succeeded; `logs
[pipeline-or-job]` takes the subject positionally.

### Context packs

`sandman context` validates and evaluates a local, versioned **context
pack**: terms, relations, evidence requirements, and optional
evidence-bound claims for a class of subject. Evaluation is offline and
deterministic; it reports weighted coverage, the status of every
requirement (`satisfied`, `missing`, `unknown`, `stale`, `revoked`), and the
actions that would settle each unmet requirement.

```sh
sandman context validate --pack ./context
sandman context coverage --pack ./context --subject ./subject.json
sandman context claims verify --pack ./context --json
sandman context trace --pack ./context --claim dataset.example.quality
```

Claims live in `claims/*.json` and bind a statement to the exact evidence
files, pack definitions, and evaluator contract it was certified against.
`claims verify` exits non-zero when a binding drifted; coverage treats a
stale or revoked claim as unsatisfied, with the reason and settling action.
A subject's facts must be `Estimate`-shaped (`value`, `unit`, `evidence`,
`source`, `as_of`); a bare number or an undeclared grade is `unknown`,
never a satisfied fact. Coverage is not a decision: the owning system
keeps authority over the value.

A pipeline may opt into a preflight gate with `requires`: `{"pack":
"repo@branch", "path": "context", "subject": "example"}` reads the pack from
that branch's head at dispatch, evaluates the subject, and refuses to run the
job unless every applicable requirement is satisfied. A refusal is recorded on
the job (`failure`, reason `context requirement not satisfied: ...`), writes
no output commit, and leaves the pipeline running so the next input or a
corrected pack is evaluated afresh. Pipelines without `requires` are
unaffected. See [docs/context-packs.md](docs/context-packs.md#pipeline-preflight-requires).

A daemon started with `-context-pack <dir>` serves the pack read-only over
MCP: `context_get`, `coverage_get`, `claims_status`, and `evidence_trace`.
The tools read `subjects/<id>.json`, never browse raw records, and return
`unknown`/`missing`/`stale`/`revoked` with a reason and settle action rather
than a bare zero. The public repository owns the mechanism and a neutral
example; a deployment's pack (terms, requirements, thresholds, settling
actions, claims) is private state. The full contract is in
[docs/context-packs.md](docs/context-packs.md).

### Repositories

- `POST/GET/DELETE /api/v1/repos[/{name}]`: create, list, inspect
  (name, size, branches), delete. `DELETE` honors `?force=1` (a pipeline's
  output repo is protected from accidental deletion); the internal `spec`
  repository holding pipeline definitions can never be deleted.

### Branches

- `GET /api/v1/repos/{name}/branches` lists them, `GET …/{branch}/head`
  returns the branch's head commit, and `GET …/{branch}` inspects one.
- `POST /api/v1/repos/{name}/branches/{branch}` creates a branch
  (optionally with a `head`); `DELETE …/{branch}` removes it. Retargeting a
  watched branch onto an existing finished commit processes it exactly
  once. Unfinished commits are refused with `409`.

### Commits

- `POST /api/v1/repos/{repo}/commits`: start a revision on a branch.
- `PUT /api/v1/commits/{id}/files/{path}`: write a file into an open
  revision.
- `DELETE /api/v1/commits/{id}/files/{path}`: tombstone a path. The file
  is removed from the branch's view at this revision, and a pipeline's
  output reflects the deletion (the deleted file is absent, not stale).
- `POST /api/v1/commits/{id}/files/{path}`: copy a file or directory
  subtree from another commit (destinations already in the view are
  rejected; so are paths already written in the open commit).
- `POST /api/v1/commits/{id}/finish`: close it (`empty: true` makes it an
  explicit empty commit: nothing is readable through it, even at the head).
- `GET /api/v1/commits/{id}` / `GET …/files` / `GET …/files/{path}`: read;
  `?download=true` adds an attachment disposition, and the content type is
  sniffed from the bytes.
- `DELETE /api/v1/commits/{id}`: remove a commit and everything derived
  from it (see [Commit deletion](#commit-deletion)).

### Tags

- `PUT/GET/DELETE /api/v1/tags/{name}` / `GET /api/v1/tags`: durable
  global names bound to file content, listed with their object reference.

### File-level features

- **Delimited uploads**: upload data split into records at a delimiter,
  each stored at `path/<i>`; with a header, the first chunk is replicated
  into every record's file. Appending under the same header continues the
  numbering, so earlier records keep their identity and dedup skips them; a
  changed header re-identifies every record and replaces them, so all are
  reprocessed. Files can also be ingested from an HTTP URL.
- **File revision history**: the revisions of a path across a commit's
  ancestry, newest first, with full-depth listings supported on
  multi-commit cross outputs.
- **Symlinked output**: a transform may emit its output as symbolic links.
  The output revision stores the linked content (a link to a file yields
  the target's content at the link's path; a link to a directory, its
  files), and a linked file's stored content is identical to the input's:
  referenced, not copied. Links to the in-container input paths
  (`/sandman/in/...`, `/sandman/view/...`) and to temp files the transform
  wrote (the job's directory is mounted at the container's `/tmp`) are
  resolved when the output is scanned.

### Secrets

Named metadata blobs with create/inspect/list/delete (the type is reported
as "Opaque", the creation timestamp is system-assigned). Pipelines bind
them explicitly: `transform.secrets` names existing secrets and mounts
each as a file at `MountPath/<key>` and/or an environment variable. On the
daemon host the secret store (`<state>/secrets/`) is `0700` and each
record `0600`; a job's mounted copies are also `0700`/`0600`. The store is
never included in a backup (see [Backup and restore](#backup-and-restore)).
The trusted-LAN model (no tokens; see
[Security posture](#security-posture)) means any peer on the LAN can
manage secrets and bind them into pipelines.

---

## Pipelines in depth

### Anatomy of a pipeline

```json
{
  "name": "clean",
  "transform": {"image": "alpine", "cmd": ["sh", "-c", "cp $in/* $OUT/"]},
  "input": {"repo": "in", "glob": "/*"},
  "parallelism": {"constant": 1},
  "outputBranch": "master",
  "reprocess": false,
  "standby": false,
  "description": "copies the input, filtered"
}
```

The input is a repo plus a glob; the job sees each input as an environment
variable named after it whose value is the input directory (so `$repo/*`
addresses the data). Jobs also receive `OUT`, `JOB_ID`, `OUTPUT_COMMIT`,
and `<input>_COMMIT`; the full input view is mounted read-only at
`/sandman/view/<input>`.

The executable contract is mirrored in `client/` and enforced by
`conformance/`:

- Finishing a commit triggers one job per subscribed pipeline; the job's
  `OUT` directory becomes a new commit in the pipeline's output repo
  (named after the pipeline). Finishing is recursive, so pipelines chain.
- A pipeline created over existing history processes the branch head once.
- A stopped pipeline replays the commits finished while it was stopped when
  started (the backlog, consumed together as one job over the branch head).
- Updating a pipeline applies a new version, kills its in-flight jobs, and
  processes the input head under the new transform.
- A pipeline with no command and no stdin copies inputs to output; with
  stdin but no command it is accepted and immediately fails.
- A failed job preserves the outputs of its successful datums. An upload
  failure finishes the output commit empty; a killed or manually failed job
  finishes its own empty revision so downstream stages still trigger.
- A commit's view accumulates across its ancestors: the newest write to a
  path wins, and a tombstoned path (`DeleteFile`) is gone. The job for the
  head revision always sees the full accumulated content.
- Pipeline states: `running`, `standby`, `paused` (stopped), `failure`,
  `crashed`.

### Lifecycle

- `POST/GET/DELETE /api/v1/pipelines[/{name}]`: create, list, inspect,
  delete. The create body carries `update: true` to apply a new version
  (creating when absent); `reprocess: true` is a persisted spec field:
  every job re-executes all of its datums instead of skipping datums
  unchanged from a previous successful run. Every update processes the
  input head. `DELETE` honors `?force=1` (removes a mid-DAG pipeline
  despite downstream consumers) and `?keepRepo=1` (preserves the output
  repo for reuse). `GET` takes `?history=<n>` (`0` current version, `n`
  current plus n older, `-1` every version), `?name=` and
  `?allowIncomplete=1` (lists pipelines whose definition is lost, by name
  only); inspection takes `?ancestry=<k>` for historical versions.
- `POST /api/v1/pipelines/{name}/stop` / `/start`: pause or resume. A
  stopped pipeline ignores new commits and replays them on start; an update
  does not restart it.
- **Manual pipeline runs**: `POST …/pipelines/{name}/run` triggers a job
  on demand: with no provenance it re-processes the current branch heads;
  with explicit provenance it processes exactly those input revisions
  (validated: a commit outside the pipeline's input lineage or two commits
  of one branch are rejected; a pipeline with nothing to process cannot be
  run); with a job id it re-executes that job's input pairing. A run's
  output never propagates downstream; a manual run is not a processing
  wave. Deleting an already-deleted pipeline is a no-op.
- **Provisioning failures**: a pipeline whose execution environment cannot
  be provisioned (a nonexistent image, obviously invalid or
  plausible-but-absent) converges on the crashed state with a recorded
  reason instead of hanging; one whose output repo is deleted mid-run
  fails with a reason. Both recover by updating the pipeline.
- **Config extraction**: inspecting a pipeline echoes every
  user-settable field (transform, parallelism, chunk spec, queue size,
  autoscaling, standby, output branch, reprocess, stats, spout,
  description) with the input's name/branch defaults materialized,
  deep-equal to the creation request; request flags (update) are not
  echoed, and an unsupported execution framework (e.g. TFJob) is rejected
  at creation naming it.

### Datums and parallelism

A job processes its input as per-datum units of work: every path matched by
the input glob is a datum (a directory match is a datum of its whole
subtree), executed by a bounded worker pool sized by
`parallelism.constant` and capped at the datum count. Each datum runs the
transform against its own files (`$<input>` is the datum's input dir); its
output merges into the job's single output commit, files at the same path
from different datums concatenating in datum order (the order is not
contractual). Datums whose content is unchanged from a previous successful
run are skipped and their output carried forward, unless `reprocess` is
set. `transform.datumTries` retries a failing datum that many times, one
log entry per attempt; the transform's `acceptReturnCode` applies per
datum. A failing datum fails the job, with the reason naming the datum, and
the job's `processed`/`recovered`/`failed`/`skipped` fields count the
outcomes.

- **Per-datum statistics**: `enableStats: true` in the pipeline spec
  (one-way: an update cannot disable it) records each datum's outcome,
  input/output files, process time, and timing. `GET
  /api/v1/jobs/{id}/datums` lists them: live during execution (queued
  datums included as pending), state-ordered (failed, recovered, success,
  skipped), paginated with `?limit=&page=` and an out-of-range error;
  `GET …/datums/{datumID}` inspects one (an error when stats are off).
  The pipeline's output repo gains a `stats` branch (one commit per job
  holding one record file per datum) that downstream pipelines can consume.
- **Scheduling knobs**: `chunkSpec` (a target datum count or chunk size)
  groups a side's glob matches into datums without changing the output;
  `maxQueueSize` bounds each worker's pending datums; `autoscaling` sizes
  the worker pool to the datum count, capped at the configured parallelism
  (scale-to-zero via standby). A running job's `workers` status reports
  each worker's current datum, its start time, and its queue, and
  `POST /api/v1/jobs/{id}/datums/{datumID}/restart` aborts a datum and
  starts it over with fresh progress.

### Environment, retries, and resources

The transform's full contract: `env` (static environment), `stdin` /
`errCmd` / `errStdin` (a command run when the primary fails for a datum; if
it succeeds the datum is *recovered*, not failed), `user` and `workdir` for
the container, `acceptReturnCode`, `datumTries`, plus `datumTimeout` and
`jobTimeout` bounding a single datum's and the whole job's execution.
`podSpec` / `podPatch` customize the execution environment
(see [Customization](#customization)), and `secrets` binds stored secrets
in (see [Secrets](#secrets)).

Resource requests and limits declared on a pipeline (memory, CPU, disk)
are applied to the environment that executes its jobs: memory limits become
docker `--memory`, requests `--memory-reservation`, CPU `--cpus` (a CPU
request maps to the allocation; a disk request is recorded but not
enforceable on docker's default driver). No declared resources → none
injected.

### Standby: sleep with one eye open

`standby: true` in the pipeline spec makes the pipeline idle in the standby
state with no work. It activates (state `running`) when input arrives and
returns to standby once the work settles. Stopping it pauses it; commits
written while paused never wake it. No fixed activation cap and no
warm-participant contract (tuning choices, not requirements). A standby
pipeline that cannot be provisioned degrades to crashed, not to a degraded
standby state.

### Job queueing

A pipeline's jobs run strictly one at a time, in spawn order: successive
input commits queue on the pipeline's gate and come up in commit order, so
with parallelism 1 exactly one job runs. Cancelling the running job lets
the next queued job start, and cancelling one job never cancels the
others; a cancel that arrives while a job is queued settles it killed
without doing any work. The system stays correct under a burst of rapid
revisions across many pipelines: every revision is consumed with a job,
the head converges, and the job index stays queryable.

### DAG behavior

- **Propagation**: chains produce exactly one commit and one job per stage
  per wave, repeatedly; a mid-DAG commit propagates forward only, never
  re-triggering stages that do not consume it. A failed stage fails every
  downstream stage: the failure propagates through the DAG as recorded,
  un-executed jobs, and flushing the failing commit reports every stage's
  terminal state instead of erroring.
- **Provenance pairing**: a cross whose sides derive from the same source
  branch pairs them at the same source revision: a trigger that would
  pair a fresh commit with the other side's still-stale head is deferred
  until the other side catches up, so diamond DAGs (A→B, A→C, D=cross(B,C))
  produce exactly one commit per source revision per repository, never one
  per dependency path. A downstream pipeline can consume an upstream
  pipeline's output as one arm of a cross.
- **Output branches + deferred processing**: a pipeline's `outputBranch`
  names where its output goes (default `master`); output commits parent
  against that branch's head. Pipelines trigger on watched branch heads:
  a commit on a non-watched branch produces no jobs (and flushes to zero
  immediately), retargeting the watched branch onto an existing commit
  (`CreateBranch`) processes it exactly once, and a downstream stage that
  watches a different branch of an upstream repo does not run until that
  branch is promoted onto the output commit.
- **Transactions**: `POST /api/v1/transactions` opens one; `POST
  /api/v1/pipelines?transaction=<id>` stages a create or update into it;
  `POST …/transactions/{id}/finish` applies every staged operation
  atomically, all or nothing, and `DELETE …/{id}` aborts. Pipelines
  staged together may consume each other's output (the input repo need
  not exist yet); after finish the chain runs end to end, and updating
  two pipelines in one transaction yields exactly one new job and one new
  commit per pipeline. Finishing fails with "outside of transaction" if a
  staged pipeline was modified outside the transaction meanwhile.

### Commit deletion

`DeleteCommit` (by id or `repo@branch`) removes a commit and everything
derived from it across the whole downstream DAG: every commit whose
provenance includes it, and the jobs that consumed them. Surviving commits
whose parent was removed become the first commit of their branch, and
branch heads that pointed at a removed commit move to the nearest surviving
ancestor or disappear, so the DAG stays functional. Deleting a branch head
supersedes the in-flight job processing it: the job is cancelled and
removed, the branch reverts to the previous commit, and later commits are
processed normally.

### Input types

- **Cross inputs**: `input.cross` is a list of file-scoped inputs whose
  datums combine as the cartesian product: a job's datum set is one glob
  match from every side. Each side is addressable by its own name
  (`$<name>` and `$<name>_COMMIT`); `input.branch` selects a side's branch
  (default master). Every input commit on any side creates a job pairing
  that commit with the other sides' current heads (a side with no head yet
  contributes no datums), and flushing a set of commits
  (`client.FlushSet`) returns only the pairing job. Datum enumeration is
  available standalone via `POST /api/v1/datums`.
- **Union inputs**: a union exposes its branches under one namespace and
  merges same-named files by concatenation in branch order, one datum per
  distinct path; the merge is tracked per occurrence, so removing a file
  from every branch is detected as a removal, never hidden by hash
  matching. Branches may be plain repos, crosses (each constituent repo
  its own directory, every file once per cross combination), or nested
  unions; a cross's immediate branches must expose distinct namespaces,
  and a cross of unions with the same alias is rejected at creation.
  A union inside a cross resolves its branches' heads independently (two
  branches of one repo stay distinct) and the cross's other legs resolve
  to their branch heads at job-creation time.
- **Join and group inputs**: a join pairs files across repositories by a
  captured glob group (`JoinOn` selects it, e.g. `$1` or `$1$3`): a datum
  exists for every key present in all members, containing one file per
  member; an outer member's unmatched keys each form a datum carrying only
  that member's file, with the absent members' directories unexposed. A
  group collects every file sharing a `GroupBy` capture value across all
  members into one datum (union, never a cross product), and a group whose
  members carry join-ons joins first then groups the whole pairs.
- **Lazy inputs**: the lazy flag is part of the input spec and is recorded
  on every job's input snapshot, through output-repo hops; lazy jobs
  complete even when some input files go unread. The glob `/` selects the
  whole commit as one datum. Output upload rejects special files (pipes,
  sockets, devices); a transform that emits one fails the job promptly
  instead of hanging the scan.
- **Cron inputs**: an input with a schedule (`@every <duration>`) ticks on
  its own clock: each tick commits a file named by the tick time (UTC
  RFC3339, a legal path) to the input's auto-created repository (named
  after the pipeline and the input), triggering the pipeline and its
  downstream. Overwrite mode tombstones the previous tick so the branch
  holds exactly one tick file; crosses of cron and regular inputs run when
  both are available. `TriggerCron` creates the tick immediately on every
  cron input of the pipeline, and scheduled ticks keep flowing around it.
  Rapid spec updates never restart the ticker, so the cadence survives with
  no bursts or stalls.
- **Size triggers**: an input with a `Trigger` accumulates the bytes newly
  committed to its watched branch (durably, via a ledger file, so an
  interruption neither loses nor double-counts), and every completed
  threshold unit commits the accumulated view to the input's dedicated
  accumulation branch, derived from the pipeline and the input's position
  and reused across updates so state is never orphaned; the pipeline runs
  on that branch. One oversized commit fires once per threshold unit,
  accumulation resets after firing, and triggers compose across a DAG.
- **Git inputs**: an input with a `git` field points at an external
  repository (URL + tracked branch, default `master`): the daemon mirrors
  it into its own repo, and `POST /api/v1/git/push` commits the pushed
  revision into that repository and triggers the pipeline. Pushes to any
  other branch are ignored entirely. Git inputs need no repo or glob and
  share a single namespace (two git inputs with the same derived name are
  rejected). A revision is normally delivered as its full working tree,
  but an edit can be delivered as a delta instead:
  `POST /api/v1/git/delta` with the changed files' full contents plus the
  deleted paths: the daemon applies the edit onto the repository's
  existing tree as one new commit (unchanged paths untouched, resolved
  through ancestry) and re-triggers exactly like a push. A delta
  optionally names the external revision it was made against (`base`);
  when set it must equal the revision recorded at the mapped head
  (`.git/HEAD`) or the delta produces no commit and fails the bound
  pipelines with a reason naming both revisions; a later delta with the
  matching base recovers. A delta onto a repository with no head yet
  bootstraps a partial revision when no base is set. The `patch` verb
  closes the edit loop from a real checkout: `sandman patch [dir]`
  computes the worktree's changed/new/deleted paths against a base
  (default HEAD: uncommitted edits, constant base for agent loops) and
  delivers them as the delta, without staging, committing, or pushing
  anything. The delta receiver keeps sandman's git inputs
  credential-free: edits arrive as patches against the mirror, never as
  credentials or clones.
- **Spouts**: the insomniacs of the DAG, a pipeline with no input whose
  transform runs in the background, committing each data-bearing cycle to
  its own output branch (accumulating or replacing per the overwrite
  option) and its marker directory to a separate markers branch. Every
  spout commit records its pipeline's specification commit as provenance,
  so updates start observable provenance epochs and a spec commit's
  subvenants are its spout output plus the downstream output; the marker
  directory is per-pipeline, so a plain update continues the marker while
  a reprocess update resets it. The job settles when the transform's loop
  ends; a stop, update, or delete kills it. Deleting the spout's head
  commit does not stop it, downstream pipelines consume its output
  normally, a spout with a declared input is rejected, and a marker name
  with glob metacharacters is rejected.

### Service pipelines

A pipeline with a `service` block runs its transform as one long-lived
process instead of a batch: the process listens on an **internal port**
(the declared `internalPort`) and the daemon binds an **external port**
on the control-plane host (`externalPort`) and proxies it to the process
wherever it runs, locally or on a placed execution host through the
worker's service endpoints. Clients only ever need the control-plane
host's address. New input revisions are re-materialized into the served
directory without restarting the process. The proxy endpoint carries the
pipeline's annotations (the user's own plus a system `pipelineName`
annotation), and `GET /api/v1/services` / `/services/{name}` inspect the
running services. A service pipeline is a microservice whose data is a
versioned repo.

### Egress

`transform.egress` (or the pipeline's egress field) names an external
output destination the job's finished output is copied to **after** the
output commit succeeds: `file://<dir>` materializes the output files into
the directory, replacing its previous contents. Any other scheme is
refused at provisioning. A failed egress write settles the job as a failure
with an egress-related reason even though the output commit itself
succeeded; output success alone cannot make the job successful when the
destination could not be written.

### Customization

A transform may carry a `podSpec` (a JSON document in the sandman
vocabulary) and/or a `podPatch` (an RFC 6902 modification list applied to
the document in order); both are validated as JSON at creation, and
malformed customization fails pipeline creation. The vocabulary:

```json
{
  "env": {"NAME": "value"},
  "volumes": {
    "<name>": {"hostPath": "/host/path"},
    "<other>": {"emptyDir": true}
  },
  "workdir": "/sandman/out"
}
```

Volumes mount at `/sandman/volumes/<name>` inside the environment, so user
code reaches them at a stable path. Every execution participant, including
each datum's container on a placed worker, is provisioned from the
customized document.

---

## Observing

### Logs

`GET /api/v1/logs` lists a job's log lines: every container's stdout/stderr
is captured timestamped and complete. `?pipeline=` or `?job=` (either a job id
or its output commit) select the stream; `?datumPath=` and `?datum=` (a
file path or its content hash) narrow by input file and require a pipeline
or job; `?since=` is a relative window excluding older lines; `?follow=1`
streams new lines live as they are produced (newline-delimited
`{"line":…}` until the client disconnects). An unconstrained query
searches every job's logs.

### Jobs and datums

`GET /api/v1/jobs[/{id}]` lists jobs; `?pipeline=`, `?outputCommit=`,
`?state=` (repeatable), `?history=` (version depth), `?full=1` (each job's
own version's transform and input spec, so history survives updates).
Listing jobs of a pipeline that does not exist is an error. Job inspection
accepts a job id or its output commit. Each job record distinguishes
queue-entry time (`started`) from the real execution start
(`executionStarted`, stamped when the pipeline gate hands the job its
slot) and carries the resolved immutable image digest (`imageDigest`)
beside the declared image reference (`image`). A job that never executed
has no `executionStarted`; a digest the execution backend could not
observe is JSON `null`, an explicit unknown rather than a zero or a
fabricated value. The `run-observability/v1` projection uses exactly
these fields for queue wait and execution duration.
`POST …/{id}/cancel` and `…/stop`
kill the in-flight work and mark the job killed; `DELETE …/{id}` removes
the record after finalizing its output revision; `GET …/{id}/wait` blocks
until the job is terminal. Datums live under
`GET /api/v1/jobs/{id}/datums` (list, inspect, restart; see
[Datums and parallelism](#datums-and-parallelism)).

Every terminal job also has an immutable reproducibility manifest
(`GET /api/v1/jobs/{id}/manifest` and
`GET /api/v1/commits/{output-commit}/manifest`, client
`GetJobManifest`/`GetCommitManifest`): the redacted record of input
bindings (repo, branch, commit), pipeline version, image reference and
resolved digest, worker/runtime identity, output commit, attempts, and
timestamps. Environment variables and secret bindings appear by name only;
values are never recorded. The manifest is part of the durable job record,
so retries and restarts preserve it. Export it with `sandman job reproduce
<job-id> --export manifest.json`, replay the recorded execution with
`sandman job replay <job-id> [--failed-only]`, and compare two jobs with
`sandman job compare <job-a> <job-b> [--json]`; see
[docs/reproduce-replay.md](docs/reproduce-replay.md),
[docs/job-compare.md](docs/job-compare.md), and
[docs/workflows.md](docs/workflows.md).

Jobs can explicitly declare output artifacts with
`POST /api/v1/jobs/{id}/artifacts` (`{"paths":["report.csv","dir"],
"source":"out"}`, or `{"directory":"dir"}`; `source` defaults to `out`
and may be `artifacts` for the job's scratch artifact directory). Relative
 paths are validated; traversal and escaping symlinks are rejected. Once
captured, `GET /api/v1/jobs/{id}/artifacts` returns the durable manifest
(relative path, size, SHA-256 digest, content type, producer) and
`GET /api/v1/jobs/{id}/artifacts/{path…}` fetches the content. Artifacts
are stored under `<state>/artifacts/` (included in backups), independent
of job scratch retention, so they remain fetchable after `in`/`out`/scratch
pruning; deleting a job removes its artifacts. Responses never expose
host paths. List declared artifacts with `sandman artifacts <job-id> [--json]`
and fetch one securely with `sandman fetch <job-id>:/path --output <path>
[--overwrite]`; see [docs/artifacts-cli.md](docs/artifacts-cli.md) and
[docs/workflows.md](docs/workflows.md).

Flushing is a client-side wait: poll jobs until every job for a revision,
including downstream stages, is terminal (the `client.Flush` helper does
exactly that, confirming the graph has stopped growing, and terminating
empty when every consumer is stopped or failed). The CLI's `sandman flush
commit <repo@branch>` wraps it.

### Metrics

`/api/v1/metrics` serves Prometheus-format invocation counters and latency
sum/count aggregates for file reads (split by outcome into two series),
file writes, and job listings (one series each).

### Web UI

A read-only dashboard ships embedded in the daemon: point a browser at the
daemon's port (`http://<host>:4242`) and you get an operator's console
organized around questions, not resource types:

- **Flow**: is the DAG moving, and how does data flow? A pulse row
  (jobs running/queued, datums in flight, failures in the last 24h,
  pipelines in trouble), a live chain diagram built from the pipeline
  graph, node state chips, and per-job progress bars that animate only
  while a job is running.
- **DAG**: the whole fabric graph from `GET /api/v1/dag`: every pipeline
  and every repo it consumes or produces, laid out left-to-right. Solid
  edges are repo inputs, dashed edges are output repos; clicking a node
  opens its spec summary. `?format=dot` on the endpoint (or
  `sandman dag --format dot`) renders the same graph for Graphviz.
- **Attention**: is anything wrong? Problem pipelines, failed/killed jobs
  with inline reasons, failed datums (when per-datum stats are enabled),
  and hosts whose heartbeat has gone stale. An ALL-CLEAR empty state when
  nothing is.
- **Jobs**: what happened? Filter by pipeline, state, and version, with
  live progress.
- **Fleet**: what runs where? Execution hosts with heartbeat freshness,
  service pipelines, and the build.
- **Dataset**: a routed revision workflow page at
  `#/datasets/<repo>/<ref>/<tab>` for Browse, Preview, Compare, Lineage,
  Quality, History, Consumers, Promote, and Rollback. Tabs/deep links keep
  file paths, base/compare refs, and pagination in the hash query; the page
  loads bounded dataset page APIs and links into pipelines/jobs. Profiling is
  available through `GET /api/v1/datasets/profile` and the client SDKs; usage
  and bounds are in [docs/dataset-exploration.md](docs/dataset-exploration.md).
  Promote and
  Rollback render the full read-only plan (blocking, warnings, diff,
  validation, provenance, downstream, delivery) and allow a confirmed,
  idempotency-keyed apply through the guarded `POST /api/v1/promotions`
  endpoint, with a copyable CLI fallback and same-origin/CSRF + Basic Auth
  enforcement.

Drill from pipeline → job → datum with per-job logs and live auto-refresh
while jobs run, and follow pipeline/source links into the dataset page. A
persistent header pulse and an attention badge follow you across views. The
dashboard is served on the same port as the API (`GET /` serves the page,
`/ui/*` its assets; the API's `/api/v1/...` routes and the uniform JSON 404
for unknown paths are untouched). All ordinary writes still go through the
CLI (`sandman pipeline start`, `run`, `update`, …); the sole browser mutation
is the guarded, confirmed promotion/rollback apply on the dataset page. No
build step: the dashboard is plain Vue 3 loaded from a CDN at runtime (ESM
import map); only the page and its assets are embedded.

---

## Operations

### State is plain files

Under the state dir (`/var/lib/sandman` on Linux,
`~/Library/Application Support/sandman` on macOS, or whatever
`-state`/`$SANDMAN_STATE` names), cat it:

```
repos/<repo>/refs/<branch>       one-line commit ids
repos/<repo>/commits/<id>.json   revision records
repos/<repo>/.objects/<sha>/…    file content, content-addressed (dedup)
repos/spec/…                     internal repo: one spec commit per pipeline definition
pipelines/<name>.json            pipeline records (current version)
pipelines/versions/<name>/<v>.json  immutable version history (ancestry)
jobs/<id>/job.json               job records (+ in/ and out/ scratch dirs)
logs/<jobid>.jsonl               captured container output, timestamped lines
transactions/<id>/000000.json    staged transaction operations, in order
```

Every top-level state entry's owner, authority, backup/restore, retention,
reset, GC protection, consistency checks, diagnostics, and schema/upgrade
contract is declared in [docs/state-ownership.md](docs/state-ownership.md).

Data-plane CLI verbs default to the local daemon
(`-addr`, or `$SANDMAN_ADDR`); a remote control plane is one flag away:
`sandman -addr 192.168.1.15:4242 pipeline list`.

### Backup and restore

- `GET /api/v1/backup`: control-plane state as a tar.gz with a versioned
  manifest, holding repos, tags, pipelines, jobs, dedup, logs, spout
  markers, transactions, triggers, deliveries, operation journal, recovery
  and health state, audit, artifacts, backfills, metadata schema state, and
  tombstones; the complete inventory, exclusions, and per-root ownership are
  declared in [docs/state-ownership.md](docs/state-ownership.md). Verify with
  `sandman backup verify` before restore. **Secret material is excluded**: the secret store
  (`secrets/`) and the per-job mounted secret copies
  (`jobs/<id>/secrets/`) are never archived, so a backup cannot leak
  plaintext values. The store part is captured under the store's write
  lock (the single-writer's buffer), so the archive is a consistent
  point-in-time state (a captured ref always has its commit in the same
  archive). After a restore, recreate the secrets (bindings in pipeline
  specs and job records name secrets only, never their values).
- `sandman backup [dest]`: same, from the CLI.
- Restore: stop the daemon, verify the archive, extract into the state dir, start.
- `POST /api/v1/reset?yes=1` / `sandman reset --yes`: destroy every repo,
  pipeline, job, secret, tag, spout marker, and trigger ledger; the
  internal `spec` repo is recreated empty and the fleet keeps running.
  Refuses without `yes=1`, is idempotent, and refuses to run on corrupted
  metadata.
- **Garbage collection**: `POST /api/v1/gc` (`CollectGarbage`) reclaims
  durable blobs no longer referenced by any commit tree, tag, or spec
  record; it refuses while a job is running, and it never touches
  reachable data (automatic collection defaults off). Stopping a pipeline
  ends its in-flight work, so collection can proceed.
- `POST /api/v1/check` / `sandman check`: a consistency check (the fsck
  analog) over the control-plane state.
- **Operational health**: `GET /api/v1/health` (client `Health()`),
  `sandman check [--json]`, `sandman doctor [--json] [--fail-on-critical]`,
  and the dashboard's Attention view all read the same snapshot. The
  snapshot's stable JSON (`schemaVersion: 1`) reports `status`
  (`healthy|degraded|critical`), `daemon`, `hosts`, `pipelines`,
  `pendingDeliveries` (`pendingCommitDeliveries` + `pendingTriggerDeliveries`),
  `oldestUndeliveredRevision`, `interruptedTransactions` (+ IDs),
  `orphanedCommits`, `staleOpenCommits` (+ `oldestOpenCommit`),
  `unavailableWorkers`, `failedMetadataWrites`,
  `lastSuccessfulBackup` (+ age seconds), `reclaimableStorage`,
  `storage` capacity, and `issues`. Indicators come from existing
  delivery/transaction/repo metadata and small durable counters under
  `<state>/health/state.json`, never from a full job-history scan; an
  unreadable daemon or health endpoint is reported as unavailable/unknown,
  not as a zero healthy report. `staleOpenCommitAge` is 24h; a backup older
  than 7d or more than 64 MiB reclaimable raises a warning; filesystem usage
  at 85%/95% raises warning/critical storage pressure. `sandman doctor
  --fail-on-critical` exits `2` when `status` is `critical` (after printing
  the report/JSON), and the health surface contains names, counts,
  timestamps, and sizes only, never secret values or free-form failure
  text.
- **Operations runbooks and metrics**: `docs/runbook-operations.md` covers
  doctor/check, backup verify/restore, storage/retention dry-runs, stale-head
  recovery, and explain workflows; `docs/runbook-alerts.md` maps every alert
  to an action; `docs/reference-document-intelligence-runbook.md` is the
  end-to-end operator walkthrough for the checked-in document-intelligence
  reference application under `examples/document-intelligence/`; `docs/metrics.md` documents Prometheus recovery/delivery
  gauges; `docs/recovery-indexes.md` documents A10 indexes and compaction;
  `docs/job-compare.md` and `docs/backfill.md` document comparison and
  historical backfill; `docs/workflows.md` collects copy-pasteable
  end-to-end examples for manifests, replay, artifacts, projects, watch,
   and backfill; `docs/json-contracts.md` defines the shared JSON output
   conventions, schema versions, error envelopes, exit codes, and redaction
   rules; `docs/dataset-exploration.md` documents dataset page usage, preview
   and profiling bounds, promotion/rollback actions, and accessibility
   behavior; `docs/dataset-contracts.md` documents versioned dataset contracts,
  compatibility, expectations, drift reports, quality integration, and the
  checked-in contract/drift fixtures; `docs/workspace-model.md` documents workspace/environment
  declarations, ownership, project bindings, and the identity/RBAC/multi-tenancy
  boundary (including the opt-in `rbac` slice and its explicit gaps; see
  `docs/m13-boundaries.md`).
- **Explain and recovery**: `sandman explain pipeline|job|commit|worker
  <ref> [--json]` and `GET /api/v1/explain/{pipeline,job,commit,worker}/...`
  expose bounded readiness, placement, provenance, delivery, and conflict
  diagnostics without scanning full job history or dumping unbounded logs.
  `sandman commit diff|rebase|recover` (`GET /api/v1/commits/{id}/diff`,
  `POST /api/v1/commits/{id}/rebase`, `POST /api/v1/commits/{id}/recover`)
  report conflicting paths, preserve commit identity on clean rebase, and
  fail safely with exact next commands on stale heads or unresolved conflicts.
- **Job scratch retention**: a terminal job's `in`, `out`, `view`, `datum`,
  and `tmp` trees are scratch, not data; the output commit is
  authoritative. The daemon keeps `in`/`out` for `-job-retention` (default
  `168h`; `0` disables) and the inode-heavy `view`/`datum`/`tmp` for
  `-job-view-retention` (default `6h`; `0` disables), sweeping hourly and
  at startup. `job.json`, logs, output commits, tags, provenance, and captured job
  artifacts (`<state>/artifacts/`) survive every sweep. Run one on demand with `sandman job prune
  [--older-than 168h] [--dry-run]` (`POST /api/v1/jobs/prune`). This
  matters when the state filesystem fills its *inodes* while block space
  remains, a common long-lived-fabric failure. A reboot does not help.
  Resizing ext4 adds inodes only in proportion to the new block groups;
  the inode-to-block ratio is fixed at `mkfs`, so a tiny-file workload can
  still exhaust them. Pruning scratch, or moving the state to a filesystem
  with a denser inode budget (XFS allocates inodes dynamically), is the
  reliable fix.

### Updating the binary

- **Self-update**: `sandman update` checks GitHub releases and installs the
  latest published build over the binary that is running (so an install
  outside `/usr/local/bin`, such as a macOS `~/.local/bin` or a Homebrew
  prefix, updates in place rather than growing a second copy); `--check`
  reports without installing. `$SANDMAN_UPDATE_PATH` overrides the target.
- **Release install**: `sudo make install-release VERSION=0.2.22` (no
  leading `v`) installs the newest published release binary instead of
  building, with no Go toolchain needed on the target. The download goes to
  a private mktemp dir and is checksum-verified before install.
- `sudo make install` builds from source and installs the binary plus both
  systemd units (`sandman.service`, `sandman-worker.service`), so a node
  can switch roles without reinstalling; `make install daemon` vs
  `make install worker` only picks the enable hint. If your Go lives
  outside root's `secure_path`, pass it: `sudo make GO=$HOME/sdk/go/bin/go
  install`. On macOS the same target writes launchd agents under `$HOME`
  and needs no sudo (see [macOS](#macos-apple-silicon)).

### Cutting a release

The release workflow (`.github/workflows/release.yml`) builds and publishes
on every pushed `v*` tag, with no manual build or upload:

```sh
git tag v0.2.22 && git push origin v0.2.22
```

It builds with the tag baked in (`-X main.Version`), checksum-ships
`sandman-<os>-<arch>` + `.sha256` for linux/amd64, linux/arm64,
darwin/amd64, and darwin/arm64, and creates the release with a changelog of
the commits since the previous tag. All four are static (`CGO_ENABLED=0`)
and built on one runner; `make install-release` and `sandman update` select
the asset by `uname -s`/`uname -m` on the target.

### Rolling the fleet

`sandman update` per node, workers first, the daemon last (its restart is a
brief control-plane blip that the workers' heartbeats ride through). An
update replaces the file, not the running process: the daemon keeps
executing the old build (and `sandman status` reports its version) until it
is restarted (`systemctl restart sandman` on Linux,
`launchctl kickstart -k gui/$(id -u)/dev.sandman.daemon` on macOS). The
companion `sandman-pipelines` checkout ships a `roll-update.sh` that walks
a fixed fleet manifest over ssh, restarts each unit only when an update was
installed, and prints the final fleet view.

---

## Security posture

Trusted-LAN by default: **the firewall is the auth**. Turn on HTTP Basic
Auth to gate the HTTP surface, or opt into the bounded `rbac` multi-user slice
described under [Authentication modes and project-scoped roles](#authentication-modes-and-project-scoped-roles-optional);
route authorization coverage is incomplete and there is no daemon TLS.
Workspaces and environments remain an ownership and configuration model, not
physical tenant isolation; see
[docs/workspace-model.md](docs/workspace-model.md) and
[docs/m13-boundaries.md](docs/m13-boundaries.md) for the identity/RBAC/
multi-tenancy boundary and deferred scope. The daemon is the only thing that touches
the docker socket; clients speak the text protocol and never see it. A raw
docker socket is root-equivalent, so treat this fabric accordingly: private
networks, or an L2 segment you control.

### Public/private boundary

Sandman is a generic public control plane. Private business logic, pipeline
specs and data, credentials, customer or supplier records, program
economics, and a private deployment's endpoints and topology do not belong
in this repository. See
[docs/security/public-private-boundary.md](docs/security/public-private-boundary.md)
for the boundary rule, the review requirement, the release checklist, and
the procedure for handling leaked material.

### HTTP Basic Auth (optional, default off)

Set both a user and a password to gate the daemon's HTTP surface: the JSON
API, the MCP transport, and the embedded dashboard/UI. With neither set
(the default), the port behaves exactly as before.

```sh
# flags (password visible in the process list)
sandman daemon -auth-user ops -auth-password 's3cret'

# environment (preferred)
SANDMAN_AUTH_USER=ops SANDMAN_AUTH_PASSWORD='s3cret' sandman daemon

# secret file (preferred; trailing newline trimmed)
install -m 600 /dev/null /etc/sandman/auth.pass
printf '%s\n' 's3cret' > /etc/sandman/auth.pass
SANDMAN_AUTH_USER=ops SANDMAN_AUTH_PASSWORD_FILE=/etc/sandman/auth.pass sandman daemon
```

The flag forms are `-auth-user`, `-auth-password`, and
`-auth-password-file`; the env forms are `SANDMAN_AUTH_USER`,
`SANDMAN_AUTH_PASSWORD`, and `SANDMAN_AUTH_PASSWORD_FILE`. Credentials
are compared in constant time. Basic credential configuration is
all-or-nothing: a partial pair (a user with no password, or the reverse), or
a literal password plus a password file, is rejected at startup. Credentials never
appear in daemon logs or startup error messages. The Basic credential pair is
all-or-nothing; see [Authentication modes and project-scoped roles](#authentication-modes-and-project-scoped-roles-optional)
for the opt-in `rbac` slice, sessions/OIDC, and their explicit gaps.

Unauthenticated requests to the HTTP surface get
`401` with `WWW-Authenticate: Basic realm="sandman"` and the API's usual
JSON error body; every other error keeps its existing shape. Clients
opt in with `client.New(addr, client.WithBasicAuth(user, pass))`; the CLI
uses `-auth-user` plus the password/env/file forms above. `curl` uses
`-u user:pass`.

The fabric's text protocol (the same port's non-HTTP verbs) is a separate
protocol and is **not** covered by HTTP Basic Auth. The worker's host
*registration* goes through `POST /api/v1/hosts`, which is part of the
authenticated HTTP API; a worker can send the same credentials through
`SANDMAN_AUTH_USER`/`SANDMAN_AUTH_PASSWORD` (or the matching worker
flags). The in-cluster worker hook injects those values from the
`sandman/sandman-auth` Secret, and the Prometheus ServiceMonitor reads
the monitoring-namespace copy.

```sh
# Kubernetes worker and scrape credential (same values as the daemon)
kubectl -n sandman create secret generic sandman-auth \
  --from-literal=username=laneone --from-literal=password='replace-me'
kubectl -n monitoring create secret generic sandman-auth \
  --from-literal=username=laneone --from-literal=password='replace-me'
```

The worker image must be new enough to send those credentials; the hook
pins a versioned image tag, not `latest`. A worker that does not send them
is rejected by an auth-enabled daemon and simply fails to join the fleet.

### Authentication modes and project-scoped roles (optional)

`-auth-mode` / `SANDMAN_AUTH_MODE` selects `disabled`, `legacy-basic`, or
`rbac`. Empty mode keeps the historical behavior (Basic credentials present
means `legacy-basic`, otherwise `disabled`). `legacy-basic` preserves the
single global Basic credential, which maps to the built-in `basic-operator`
compatibility principal (instance-admin plus owner on every workspace);
`disabled` remains the trusted-LAN default and has no authorization.

`rbac` enables deny-by-default authorization over durable users (`operator`
principals with salted PBKDF2 password hashes), service accounts, and
hashed service/session tokens. Built-in roles are `owner`, `admin`,
`editor`, `operator`, and `viewer` for workspace/environment/project scopes,
plus `instance-admin` and `instance-auditor` for instance scope. Role
bindings live in `workspaces/access.json`; principals and token metadata
live under `identity/`. Plaintext passwords and tokens are never stored:
token plaintext is returned once on creation/rotation, and list/inspect
responses are metadata only. Disabling a principal or revoking/rotating a
token takes effect immediately; password rotation revokes local sessions.

Missing or invalid credentials return `401`; a visible scope without the
required permission returns `403`; resources in a workspace the caller
cannot view return `404`. State-changing and security audit records are
value-free and gain actor/scope/decision attribution in
`audit/mutations.jsonl` and `audit/security.jsonl`.

```sh
# start in rbac mode; legacy Basic remains the compatibility administrator
SANDMAN_AUTH_MODE=rbac SANDMAN_AUTH_USER=ops \
  SANDMAN_AUTH_PASSWORD_FILE=/etc/sandman/auth.pass sandman daemon

# inspect and administer principals, tokens, and scoped grants
sandman access whoami
sandman user create alice --password-env ALICE_INITIAL_PASSWORD
sandman service-account create ci-svc
sandman token create <service-account-id> --label ci
sandman access grant --principal <principal-id> --role editor \
  --workspace ml-platform --environment dev --project docs-extract
sandman access list --workspace ml-platform
```

Clients opt into service/session credentials with
`client.WithBearerToken(token)` and `-auth-token` / `-auth-token-file` (or
`SANDMAN_AUTH_TOKEN` / `SANDMAN_AUTH_TOKEN_FILE`). Tokens are `smn_...`
(service) or `ssn_...` (ephemeral local session) and are not accepted on
worker join/registration routes; the worker token remains separate. Local
sessions are in-memory only and vanish on daemon restart.

In `rbac` mode, the bounded multi-user operational slice from
[ADR 0016](docs/m13-multiuser-sessions-oidc-design.md) adds:

- **Session lifecycle:** opaque Bearer sessions (`POST /api/v1/auth/sessions`,
  rotate/list/logout-all/logout/revoke) and OIDC browser cookie sessions
  (`HttpOnly`, `SameSite=Lax`, `Path=/`, `Secure` + `__Host-` prefix over
  HTTPS), bounded absolute/idle expiry (12h/30m defaults), throttled
  last-seen updates, bounded per-principal/global maps, and immediate
  revocation on logout, password rotation, suspension, deletion, identity
  unlink, and provider disable/delete. Cookie sessions require a
  per-session CSRF token (`GET /api/v1/auth/csrf` + `X-Sandman-CSRF`) and
  same-origin `Origin`/`Sec-Fetch-Site` checks on every unsafe method;
  Bearer clients are exempt, and conflicting credential schemes are
  rejected rather than retried in fallback order. Plain-HTTP non-loopback
  cookie issuance is refused (`session_cookie_requires_tls`); loopback
  HTTP is allowed for local development. Passwords and OIDC ID/access/
  refresh tokens are never persisted or audited.
- **OIDC providers:** `GET/POST /api/v1/auth/providers`,
  `GET/PUT/DELETE /api/v1/auth/providers/{id}` (instance-admin only,
  non-secret records with a secret-store `clientSecretRef`),
  `GET /auth/login/{provider}` + `GET /auth/callback` (authorization code
  + PKCE S256, single-use state/nonce/transaction, discovery/JWKS over
  HTTPS with loopback test exception, exact issuer/audience/azp/nonce/
  exp/nbf/iat validation, RS256/ES256 allowlist, bounded JWKS refresh),
  and `POST /auth/logout` with optional RP-initiated end-session redirect
  after local revocation. Provisioning modes are `invite-only` (default),
  `jit-domain`, `jit-group`, and `disabled`; JIT creates no implicit roles
  and group mappings reconcile managed (`provider:<id>:group:<group>`)
  bindings on login without touching manual bindings.
- **Invitations and lifecycle:** one-time hashed invites
  (`inv_...`, 72h default / 7d max) at `POST/GET /api/v1/invites`,
  `DELETE /api/v1/invites/{id}`, and public rate-limited
  `POST /api/v1/invites/{id}/redeem`; suspend/restore/tombstone-delete at
  `POST /api/v1/principals/{id}/suspend|restore|delete` with last-active-
  instance-admin and last-workspace-owner guards (409), self-suspension
  rejection, binding removal on delete, and OIDC link list/unlink at
  `GET/DELETE /api/v1/principals/{id}/identities[/{linkId}]`. Deleted
  OIDC subjects are tombstoned and cannot be silently resurrected by JIT;
  an explicit admin restore re-enables them.
- **Audit:** value-free security events for login success/failure, logout,
  CSRF/origin denials, session create/rotate/revoke, invites, principal
  lifecycle, identity link/unlink, provider changes, discovery/JWKS
  failures, JIT creation, and group reconciliation, with provider id and
  fixed reason markers (no tokens, cookies, CSRF values, codes, claims,
  email, or display metadata). Redaction utilities cover cookies, CSRF
  headers, opaque credentials, IdP tokens, and client secrets.
- **CLI/client:** `client` methods and `sandman session list|rotate|logout`,
  `user suspend|restore|delete|identities|unlink`, `invite
  create|list|revoke|redeem`, and `provider create|update|list|show|enable|
  disable|delete` wrap the same API.

Bounded-slice gaps remain explicit: the full daemon route authorization
inventory and REST/MCP/UI/SSE parity are not complete; there are no
external IdP live tests (deterministic in-process fake-provider tests cover
RS256/ES256) and no device-authorization or loopback CLI OIDC login; no
daemon-native TLS,
trusted-proxy header authentication, HSTS, dashboard login UI/CSRF
wiring, local browser password form, back-channel/front-channel logout,
durable sessions, invite pre-shaped role grants, explicit post-unlink
re-link flow, or SSE session revalidation beyond normal request auth.

### Worker token (optional, default off)

`SANDMAN_WORKER_TOKEN` adds one shared secret to the two worker-facing
protocols HTTP Basic Auth does not cover: the control plane's
`POST /api/v1/hosts` join/heartbeat and a worker's direct `POST /exec`.
Set the same value in the daemon's and every worker's environment. With
it unset (the default), both paths behave exactly as before.

```sh
# daemon host and every worker host: same random, high-entropy value
sudo touch /etc/sandman/auth.env
sudo chmod 600 /etc/sandman/auth.env
echo 'SANDMAN_WORKER_TOKEN=replace-with-a-long-random-value' \
  | sudo tee -a /etc/sandman/auth.env >/dev/null
sudo systemctl restart sandman sandman-worker
```

The token travels in `X-Sandman-Worker-Token: Bearer <token>` (a bare
token is accepted) so one request can also carry
`Authorization: Basic ...` for the control-plane API. A direct caller
without Basic Auth may instead use `Authorization: Bearer <token>`. The
token is compared in constant time and is never logged, audited, or
echoed in an error.

When the token is required:

- an unauthenticated or wrong-token `POST /api/v1/hosts` gets `401` with
  `WWW-Authenticate: Bearer realm="sandman-worker"` before the body is
  decoded, so the host registry is not mutated;
- an unauthenticated or wrong-token direct `POST /exec` gets the same
  `401` before the body is decoded, so no container starts;
- a worker still needs valid Basic Auth on registration when the
  control-plane HTTP surface is gated. The token is an additional layer,
  not a replacement for Basic Auth or the firewall.

**Rollout order.** The binary upgrade is safe on its own because the
feature is default-off:

1. Upgrade the daemon and every worker with `SANDMAN_WORKER_TOKEN` unset.
   Existing joins, heartbeats, and exec continue unchanged.
2. In a maintenance window with no in-flight placed jobs, put the same
   token into the daemon's and every worker's environment (a `0600`
   systemd `EnvironmentFile`, or the cluster secret) and restart the
   whole fleet and the daemon. There is no safe mixed-token steady
   state: a daemon with the token rejects unauthenticated registration,
   and a worker with the token rejects an unauthenticated exec push, so
   updating one side first strands the other. The in-memory registry
   repopulates as workers re-register on their next heartbeat.
3. Verify a worker rejoins and both a placed datum and
   `sandman run --worker` succeed.

**Cleartext caveat.** The token crosses plain HTTP; v1 has no TLS. It
raises the bar against accidental or opportunistic use and against a
reachable worker being an open executor, but a network observer can read
or replay it. Keep 4242/9595 restricted by the fabric firewall. This is
a shared bearer secret, not per-worker identity, mTLS, or RBAC: any
holder can join a host or execute work. Per-worker identity/mTLS and
worker-route authorization remain deferred; operator HTTP identity is covered
by [Authentication modes and project-scoped roles](#authentication-modes-and-project-scoped-roles-optional).
`sandman run --worker` dials the worker directly, so the CLI host needs
the same `SANDMAN_WORKER_TOKEN` in its environment as well.

```sh
# Kubernetes: add the token to the existing Secret and expose it to the
# daemon and workers as SANDMAN_WORKER_TOKEN (deployment change)
kubectl -n sandman patch secret sandman-auth --type merge \
  -p '{"stringData":{"workerToken":"replace-with-a-long-random-value"}}'
```

Only expose the worker's exec endpoint where the control plane can reach
it, and prefer setting `SANDMAN_WORKER_TOKEN` whenever `-advertise` makes
it reachable off-host.

### Secret handling, environment isolation, and the mutation audit trail

- **Secrets on disk**: `<state>/secrets/` is `0700` and each secret record
  `0600`; daemon startup re-tightens state written by an earlier
  release (a missing store is normal and never blocks startup). Per-job
  bind dirs (`jobs/<id>/secrets/`) and their files use the same
  `0700`/`0600` modes.
- **Backups never carry secrets**: `GET /api/v1/backup` omits the secret
  store and prunes `jobs/<id>/secrets/`, the plaintext copies of mounted
  values. Recreate secrets after restoring.
- **The process backend gets an explicit environment**: a job run with
  `-runner process` receives an explicit allowlist
  (`PATH`, `HOME`, `TMPDIR`, `TMP`, `TEMP`, `LANG`, `LANGUAGE`, `LC_*`,
  `TZ`, `DOCKER_HOST`, `DOCKER_TLS_VERIFY`, `DOCKER_CERT_PATH`, `USER`,
  `LOGNAME`, `SHELL`) plus its own declared env, which wins on key
  conflicts. Daemon-only values such as `SANDMAN_AUTH_PASSWORD`,
  `SANDMAN_WORKER_TOKEN`, or cloud credentials never reach user code.
- **Mutation audit trail**: every mutating HTTP request (`POST`, `PUT`,
  `DELETE`, `PATCH`, including one rejected by Basic Auth) appends one
  JSON line to `<state>/audit/mutations.jsonl` (`0700` dir, `0600` file):
  timestamp, operation, method, route path, source IP, response status,
  and duration. The log is append-only and survives restarts; requests
  that only read are not recorded. Lines never contain bodies, headers,
  credentials, query strings, or secret values, and no endpoint exposes
  the file.

---

## Limitations

- mDNS is link-local: discovery works on one broadcast segment; `attach`
  covers the rest
- Trusted-LAN by default: HTTP Basic Auth is optional and covers the HTTP
  API/MCP/dashboard plus worker registration when configured; the text
  protocol is unauthenticated and worker `/exec` is unauthenticated unless
  `SANDMAN_WORKER_TOKEN` is set on both ends (see [Security posture](#security-posture))
- No automatic cluster scheduler: pipelines process commits in order, one
  job at a time per pipeline; parallelism and autoscaling are per-pipeline.
  Historical backfill is explicit (`sandman backfill plan|execute|status|cancel`;
  see [docs/workflows.md](docs/workflows.md))
- Fabric `run` artifacts stay in the node's scratch dir
  (`<state>/jobs/<id>/`); only explicitly declared job artifacts captured
  into durable storage are listed and fetched by `sandman artifacts` and
  `sandman fetch`. Pipeline outputs remain repository commits, retrieved with
  `sandman get` (see [docs/workflows.md](docs/workflows.md))
- Inputs are file-scoped (repo + glob); the daemon itself does not watch
  host directories. `sandman watch <dir> <repo@branch:path>` bridges a local
  source directory into immutable repository revisions (debounced batches,
  ignore/delete rules, incomplete-file detection, and periodic
  reconciliation; see [docs/watch.md](docs/watch.md)); cron inputs and
  size triggers cover scheduled and volume-based ingestion

---

## The contract: client library and conformance suite

The `client` package is the typed Go client for the whole API, and the
conformance suite (`go test ./conformance/`) is the behaviour contract: one
test per spec record, driving this API through the `client` package against
a booted daemon. If you change behaviour, the suite is what says so.

```sh
curl -X POST localhost:4242/api/v1/repos        -d '{"name":"in"}'
curl -X POST localhost:4242/api/v1/pipelines    -d '{"name":"cp","transform":{"image":"alpine","cmd":["sh","-c","cp $in/* $OUT/"]},"input":{"repo":"in","glob":"/*"}}'
curl -X POST localhost:4242/api/v1/repos/in/commits -d '{}'   # → commit id
# PUT files…, finish, then flush for the job
```

The CLI mirrors the same surface (`sandman repo`, `commit`, `branch`,
`get`, `put`, `patch`, `file`, `check`, `pipeline`, `job`, `datum`,
`flush`, `secret`, `tag`, `logs`, `transaction`, `backup`, `reset`,
`doctor`, `explain`, `validate`, `plan`, `apply`, `storage`, `retention`,
`gc`, `backfill`, `artifacts`, `fetch`, `watch`, `status`), so every operation
in this document has a shell verb;
[docs/workflows.md](docs/workflows.md) shows end-to-end examples, and
`sandman version` prints both the binary and daemon versions.

## Development

```sh
make build        # static binary
go vet ./...      # sanity
go test ./conformance/   # behaviour contract: boots a daemon, drives the API
```

Test fabric on one host (mDNS loopback lets two daemons see each other):

```sh
./sandman daemon -name b1 -port 4242 -state /tmp/sandman-a &
./sandman daemon -name b2 -port 4243 -state /tmp/sandman-b &
sleep 3 && ./sandman nodes -state /tmp/sandman-a
echo hi | ./sandman run -state /tmp/sandman-a b2 -- alpine cat
```

Two environment knobs cover running the suite somewhere slower than a native
Linux runner (Docker Desktop behind a VM, a loaded laptop):

- `SANDMAN_TEST_TIMEOUT_FACTOR` scales every wait budget (default `1`). The
  container-start and spout-cycle budgets are tuned for native docker; on
  Docker Desktop give them headroom, e.g. `SANDMAN_TEST_TIMEOUT_FACTOR=3`.
- `SANDMAN_TEST_TMP` moves the suite's scratch state (default `os.TempDir()`).
  On macOS that default is `/var/folders/…`, which Docker Desktop shares but
  **colima does not**: colima's VM mounts `$HOME` only, so the container-gated
  tests otherwise fail with empty bind mounts. Point it somewhere the VM
  shares: `SANDMAN_TEST_TMP=$HOME/.cache/sandman-tests`.

---

*"Dreams of war, dreams of liars, dreams of dragon's fire, and of things
that will bite."* The DAG runs all night. Check the logs in the morning.
