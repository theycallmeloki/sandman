# CLI reference

Status: Stable — current CLI verb, flag, address, and output contract for the
documented product surfaces.

Every API operation has a CLI verb. `-addr` selects the control plane (or
`SANDMAN_ADDR`) and works in leading position or after the verb. When the
daemon requires HTTP Basic Auth, pass `-auth-user` with either
`-auth-password` or `-auth-password-file` (or set `SANDMAN_AUTH_USER` and
`SANDMAN_AUTH_PASSWORD` / `SANDMAN_AUTH_PASSWORD_FILE`); prefer the
environment or the secret file, since a password flag is visible in the
process list. Service/session tokens use `-auth-token` /
`-auth-token-file` (or `SANDMAN_AUTH_TOKEN` / `SANDMAN_AUTH_TOKEN_FILE`).

## Fleet and operations

```sh
sandman daemon                # run the node side (TCP :4242, mDNS)
sandman nodes                 # list registered hosts (asks the daemon; --local for mDNS)
sandman status                # one glance: daemon version, hosts, pipelines, jobs, disposition health
sandman usage [--since <ref|dur>] [--pipeline <name>] [--json]   # measured usage report
sandman cost estimate --job <id>|--backfill <id> [--json]        # cost estimate from usage + assumptions
sandman cost compare <job:left> <job:right> [--json]             # right-minus-left cost deltas
sandman check [--json]        # fsck + recovery health indicators, disposition diagnostics
sandman doctor [--json] [--fail-on-critical]   # aggregate operational report, disposition diagnostics
sandman explain pipeline|job|commit|worker|revision <ref> [--json]   # bounded diagnostics
sandman job inspect <id> [--json]      # includes revision assessment + producer-disposition summary
sandman commit inspect <id>            # commit metadata + read-only producer-disposition summary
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
sandman version               # binary and daemon versions
```

`sandman run --worker <name>` executes an arbitrary image/argv on a
registered execution host instead of a daemon: name resolution uses the
control plane's host registry (the same list `sandman nodes` shows), the
request carries zero input sides, output streams live, and the exit code
is the container's. `--env K=V` (or `-e`, repeatable) sets the container
environment; the client's own log line masks values whose names look
secret (`*KEY*`, `*TOKEN*`, `*SECRET*`), though the values still reach the
container. It is the ad-hoc way to run a command in the exact image and on
the host a pipeline will use. An unknown name or an unreachable worker
fails with an explanation; a Ctrl-C cancels the request and the worker
kills the container.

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
field); the daemon RUN protocol is unchanged. Against an older worker the
command still runs and returns the right exit code, but output arrives when
the run finishes rather than live. To get live output, upgrade the worker
and use the matching CLI; see [compatibility.md](compatibility.md).

Cross-subnet nodes (no multicast): `sandman attach wan-node 10.0.0.9:4242`
adds a static peer; `detach` removes it.

## Data, projects, and pipelines

```sh
sandman put data.csv in@master:data.csv        # upload: src(s) then dest
sandman get in@master:data.csv -o data.csv     # download (stdout without -o)
sandman ls [in@master[:path]]                  # repos, or files in a repo
sandman cat in@master:data.csv                 # files to stdout
sandman watch ./data in@master:data            # mirror a local dir as immutable commits (watch.md)
sandman validate sandman.yaml                  # validate a declarative project file (project-definition.md)
sandman dev --once                             # isolated local control plane and worker
sandman plan sandman.yaml --context prod       # dry-run plan for a running control plane (requires prod context)
sandman apply sandman.yaml --context prod      # apply a validated project in one transaction (requires prod context)
sandman status [project] [--json]              # fleet one-glance, or project drift/health status
sandman contract validate -f orders.json       # strict local dataset contract validation (dataset-contracts.md)
sandman contract apply -f orders.json          # immutable version assignment for a dataset contract
sandman contract bind --contract orders --repo data --path '/*.csv'
sandman contract check data@master --json      # deterministic contract/drift report and evidence
sandman job reproduce <id> --export manifest.json   # export a replay manifest (reproduce-replay.md)
sandman job replay <id> [--failed-only] [--json] # replay recorded inputs, version, and image
sandman artifacts <id> [--json]                # list job artifacts and availability
sandman fetch <id>:/path --output <path> [--json] # fetch a declared job artifact (pipeline shortcuts supported)
sandman storage [--json]                       # state accounting, disposition root counts/bytes, reclaimable storage (storage-retention.md)
sandman retention plan [--json]                # dry-run retention policy preview
sandman retention apply --yes [--json]         # gated retention apply (review plan first)
sandman gc --dry-run [--json]                  # read-only reclaim plan (storage-retention.md)
sandman job compare <job-a> <job-b> [--json]   # compare manifests and lineage (job-compare.md)
sandman compare <base> <head> [--destination <repo@branch>] [--json]   # unified revision comparison (revision-comparison-and-promotion.md)
sandman investigate <repo@rev> [--base <ref>] [--destination <repo@branch>] [--destination-commit <commit>] [--job <job>] [--pipeline <pipeline>] [--snapshot <digest>] [--detail] [--incident] [--addr <host:port>] [--json]  # concise assessment summary and compact stages by default; --detail adds full stages and copyable incident summary (dataset-exploration.md)
sandman explain revision <repo@rev> [--destination <repo@branch>] [--json]   # compare one revision with its parent
sandman backfill plan [repo] --json            # dry-run historical backfill plan (backfill.md)
sandman backfill execute [repo]                # run a selective backfill (workflows.md)
sandman backfill status <id> [--json]          # durable backfill progress and item states
sandman backfill cancel <id>                   # graceful cancel: stop new dispatch, report running jobs
sandman dispositions backfill [--limit N] [--all] [--dry-run] [--json]  # bounded resumable producer-disposition backfill (migrations.md)
sandman ps [pipeline]                          # jobs (job list -s filters state)
sandman dag                                    # repos/pipelines graph; --json or --format dot
sandman dag --pipeline build --format json     # subgraph around one pipeline
sandman flush commit <repo@branch>             # wait for every job for a revision to settle
```

`pipeline create`/`update` take either a spec file (`-f`, `-` for stdin)
or a name with builder flags (`--image`, `--sh '<script>'` for
`sh -c`-style scripts, `--cmd` for an exec-form argv, `--input
repo[@branch]`, `--glob`, `--cron`, `--parallelism`, `--gpu`, `--memory`,
`--cpu`, `--placement`, `--standby`, `--autoscaling`, `--env K=V`,
`--secret`, `--reprocess`). `pipeline run <name> --wait` starts a job and
blocks until it settles, exiting non-zero unless it succeeded; `logs
[pipeline-or-job]` takes the subject positionally.

Context-pack verbs:

```sh
sandman context validate --pack ./context
sandman context validate --pack ./context --ontology ./people.ontology.yaml --mapping ./people.mapping.yaml
sandman context list --pack ./context --ontology ./people.ontology.yaml --json
sandman context import --ontology ./people.ontology.yaml --mapping ./people.mapping.yaml --json
sandman context coverage --pack ./context --subject ./subject.json
sandman context resolve  --pack ./context --query "retry backoff"
sandman context resolve  --pack ./context --subject component.resolve --json
sandman context claims verify --pack ./context --json
sandman context trace --pack ./context --claim dataset.example.quality
sandman context diff --pack ./context --against <rev-or-dir> --json
```

See [context-packs.md](../guides/context-packs.md) for the pack contract, pipeline
preflight `requires`, and the daemon's read-only MCP tools.

### Bounded capability and security verbs

These opt-in/bounded surfaces have their own authoritative contracts; commands
use the same `-addr`, auth flags, JSON envelope, redaction, and exit-code
conventions as the rest of the CLI:

```sh
# Opt-in rbac identity/sessions/OIDC (see operations/authentication.md)
sandman access whoami|list|grant|revoke
sandman user create|list|suspend|restore|delete|identities|unlink
sandman service-account create|list|delete
sandman token create|list|revoke|rotate
sandman session list|rotate|logout
sandman invite create|list|revoke|redeem
sandman provider create|update|list|show|enable|disable|delete

# Bounded approval/risk-gate requests (see guides/promotion.md and feature-boundaries.md)
sandman promote approval request|list|show|approve|reject|cancel|revoke

# Bounded selected replication path (see guides/dataset-replication.md)
sandman replication installation|status|peer|grant|link|revision|import|tombstone ...

# Opt-in filesystem object-store mirror (see operations/shared-object-storage.md)
sandman object-store status|config|set|migrate|verify|rollback

# Read-only in-process federation prototype status (see architecture/federated-execution-prototype.md)
sandman federation status

# Capacity report/history/config/sample (see operations/capacity-planning.md)
sandman capacity report|history|config|set|sample
```

The exact JSON shapes for shared capacity/approval/promotion contracts are in
[json-contracts.md](json-contracts.md); capability maturity and
compatibility claims are in the
[capability support matrix](capability-support-matrix.md), and current
enforcement boundaries and non-claims are in
[feature-boundaries.md](../architecture/feature-boundaries.md).

Transfers over a megabyte show progress on stderr when stderr is a
terminal (`--no-progress` disables); stdout stays clean for scripts.
Every list verb takes `--json` for machine output, and missing repos and
unreachable daemons get pointed fixes instead of bare errors. Shell
completion: `sandman completion bash|zsh|fish`.

## API example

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
`gc`, `backfill`, `artifacts`, `fetch`, `watch`, `status`). End-to-end
examples are in [workflows.md](../guides/workflows.md); shared JSON field
conventions, schema versions, the error envelope, exit codes, streams, and
secret redaction are in [json-contracts.md](json-contracts.md). See also
[command-guide.md](command-guide.md) for the command guide and
[api contracts](../guides/workflows.md).
