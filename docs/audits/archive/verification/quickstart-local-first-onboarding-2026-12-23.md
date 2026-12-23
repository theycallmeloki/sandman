# Local-first quickstart onboarding verification

> [!NOTE]
> Archived engineering record (frozen history). This is a dated verification
> record for the local-first quickstart and single-machine onboarding path.
> It is historical evidence, not current product or operator documentation.
> Current commands and behavior remain in
> [`quickstart.md`](../../../getting-started/quickstart.md) and
> [`local-workflows.md`](../../../getting-started/local-workflows.md).

## Provenance and environment

| Field | Value |
| --- | --- |
| Verification date | 2026-12-23 (UTC) |
| Worktree / revision | `/tmp/sandman-fifth-g192`, detached at `748f260` |
| Working tree | Documentation precision fix for the `--port` mismatch warning plus this verification record and archive index row; no production code or tests changed |
| Host | Linux 7.3.0-1004-oem x86_64 |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; GNU Make; Bash; `CGO_ENABLED=0`; Python 3.14.4 |
| Container runtime | Docker client/server 29.1.3; `python:3.12-slim` present locally (`sha256:d348349087e7...`) |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; isolated temporary `HOME` and project directories; no Kubernetes, release, or live-host state operations |

## Prerequisites exercised

- A built `sandman` binary from `make build` (`sandman 0.3.73`); build took
  1.23 s in this worktree.
- Linux host with Bash, GNU Make, and Go 1.26.5. `python3` was available for
  the offline smoke target; the templates themselves run Python inside the
  worker container.
- Docker CLI and a running daemon for `dev`, plus the template image
  `python:3.12-slim` already present on the Docker host. A no-op
  `docker pull python:3.12-slim` check against the local image returned
  "Image is up to date" in 2.74 s.
- Loopback port `127.0.0.1:14242` free for the default run; `--port 0` was
  also exercised and bound an ephemeral loopback port.
- A fresh empty project directory with no prior `.sandman/dev/`.

## Onboarding commands and timings

All timings are wall-clock elapsed measured with `date +%s%N` around each
command in a fresh temporary directory. The primary flow is the exact command
sequence in `docs/getting-started/quickstart.md`:

| Step | Command | Exit | Observed time |
| --- | --- | --- | --- |
| Build CLI | `make build` | 0 | 1.23 s |
| 1 | `sandman init python-etl python-etl-demo` | 0 | 132 ms |
| 2 | `cd python-etl-demo && sandman validate sandman.yaml` | 0 | 122 ms |
| 3 | `sandman dev --once` | 0 | 1,774 ms |
| Total | init + validate + dev from an empty directory | 0 | **2,029 ms (~2.0 s)** |

The measured first-run flow completed in about two seconds after the binary
was built, well inside the five-minute onboarding expectation. The slowest
step was the real local Docker-backed `dev --once` run; `init` and `validate`
were each ~0.1 s and completely offline.

## Observed output and exit codes

### `init`

Exit `0`; stdout matched the documented output shape (seven created files,
sample mapping, next steps), and stderr was empty:

```text
Initialized python-etl project python-etl-demo in /tmp/g192-quickstart-yy280w/work/python-etl-demo
  created   .gitignore
  created   .sandman/contexts.yaml
  created   .sandman/template.json
  created   .sandman/workspace.yaml
  created   README.md
  created   data/orders.csv
  created   sandman.yaml
Sample data:
  raw@master:orders.csv
Next steps:
  cd /tmp/g192-quickstart-yy280w/work/python-etl-demo
  sandman dev --once
```

`--json` without a template exited `2` with a `usage_error` envelope listing
the six template names, as documented.

### `validate`

Exit `0`; stdout matched the documented summary, stderr empty:

```text
ok: sandman.yaml
  project:   python-etl-demo (sandman/v1)
  repos:     1
  inputs:    1
  images:    1
  resources: 0
  secrets:   0
  pipelines: 1
```

### `dev --once` (real Docker)

Exit `0`; all six progress phases, prerequisites line, bootstrap/apply/job
summary, cleanup, output location, and next steps matched the documented
shape, with stderr empty. Representative observed lines:

```text
phase 1/6 preflight: checking project and prerequisites
prerequisites: docker=ok (required for placed pipeline labels=cpu); worker=sandman-dev-python-etl-demo labels=cpu; images=python:3.12-slim
phase 2/6 start: launching local control plane at 127.0.0.1:14242 and worker sandman-dev-python-etl-demo labels=cpu
...
job: sandman-dev-python-etl-demo-daemon-13f08fa29a24 transform success output=03e8e6383122ab77
cleanup: daemonStopped=true workerStopped=true stateRemoved=false
output: transform@master commit 03e8e6383122ab77 files=clean.csv, summary.json
```

`.sandman/dev/` contained state, logs, cache, run, watch, and
`bootstrap.json` as documented; the generated `.gitignore` ignores
`.sandman/dev/`.

`dev --once --json` on a fresh project exited `0` with zero stderr bytes and
emitted one `DevSummary` document on stdout (no phase lines). The summary
reported `schemaVersion: 1`, successful `transform` job, `cleanup`
`daemonStopped=true`, `workerStopped=true`, `stateRemoved=false`.

A follow-up `dev --once --clean --json` run exited `0` with
`cleanup.stateRemoved=true`; dev-owned paths were removed and only the empty
`.sandman/dev` directory remained.

`dev --once --port 0` exited `0`, bound `127.0.0.1:44757`, and printed the
effective address in the summary and next steps; no warning line is printed
in `--once` mode.

### All six templates

Each template was initialized, validated, and run with `dev --once` from a
fresh directory in an isolated temporary `HOME`. Every command exited `0`:

| Template | `init` | `validate` | `dev --once` | Wall time | Output line |
| --- | --- | --- | --- | --- | --- |
| `python-etl` | 0 | 0 | 0 | 1,450 ms | `transform@master` (`clean.csv`, `summary.json`) |
| `document-ocr` | 0 | 0 | 0 | 1,363 ms | `ocr@master` (`ocr.json`, `ocr.txt`) |
| `embeddings` | 0 | 0 | 0 | 1,342 ms | `embed@master` (`embeddings.jsonl`, `index.json`) |
| `model-evaluation` | 0 | 0 | 0 | 1,334 ms | `evaluate@master` (`metrics.json`, `report.md`) |
| `image-processing` | 0 | 0 | 0 | 1,360 ms | `process@master` (`processed.ppm`, `stats.json`) |
| `repository-analysis` | 0 | 0 | 0 | 1,419 ms | `analyze@master` (`analysis.json`, `summary.md`) |

### Interactive watch loop

Long-running `sandman dev --json` on a fresh `python-etl` project:

- emitted `ready`, `bootstrap`, `applied`, and job `running`/`success` events;
- `sandman status sandman.yaml --context dev` exited `0` with
  `status: in-sync` and health showing the running pipeline;
- `sandman plan sandman.yaml --context dev` exited `0` with `noop transform
  (v1)`;
- `sandman ls transform@master --addr 127.0.0.1:14242` and
  `sandman get transform@master:summary.json --addr 127.0.0.1:14242` exited
  `0` while the session was running (`clean.csv`, `summary.json`; summary
  JSON returned);
- appending a row to `data/orders.csv` triggered a second job that reached
  `success` and changed the output commit and summary (`rowsRead` 5 -> 6,
  `rowsWritten` 4 -> 5);
- `SIGINT` produced a `stopped` event with `exitCode: 130`, daemon and worker
  stopped, and `.sandman/dev/run/lock`/`session.json` were absent afterward.

Long-running `sandman dev --port 0 --json` exited `130` on `SIGINT` and its
`ready` event carried the documented port-mismatch warning:

```text
dev uses port 41887 but .sandman/contexts.yaml dev context points to 127.0.0.1:14242; --context dev clients must use 127.0.0.1:41887 or the context file must be edited
```

### Docker-unavailable fallback

With `docker` absent from `PATH`, in a fresh directory and isolated `HOME`:

- `sandman init` exited `0`; `sandman validate` exited `0`;
- `sandman dev --once` exited `1`, wrote only the phase 1 progress line to
  stdout, wrote `sandman: prerequisite failed: docker is required for placed
  pipelines (placement labels=cpu); images=python:3.12-slim: docker CLI not
  found on PATH ...` to stderr, started no children, and left
  `.sandman/dev/` absent.

With the Docker CLI present but `DOCKER_HOST` pointing at a nonexistent
socket, `init` and `validate` exited `0` while `dev --once` exited `1`
with `prerequisite failed` naming the labels and image and `container runtime
unavailable: docker version failed`, again leaving `.sandman/dev/` absent.

## Checks run

| Check | Command | Observed result |
| --- | --- | --- |
| Offline quickstart smoke | `make test-local-first-smoke` | **PASS**: `ok sandman/internal/cli 2.501s` (wall 50.1 s) |
| CLI, project, and template packages | `CGO_ENABLED=0 go test -count=1 -timeout 5m ./internal/cli ./internal/project ./internal/templates` | **PASS**: `ok` for all three packages (`20.972s`, `0.029s`, `0.019s`) |
| Docs link, terminology, and lifecycle policy | `make check-lifecycle-docs-policy` | **PASS** (re-run after edits): link-check scanned 195 Markdown files, 5,617 internal links, 801 heading anchors; terminology guard scanned 205 Markdown docs and 510 non-test Go files with 28 allowlist rules; state-ownership sync/registry and lifecycle alignment guards `ok`; `lifecycle-docs-policy: OK` |
| Selected test inventory | `make check-test-inventory` | **PASS**: `test-inventory: OK (selectors=4 tests=133 benchmarks=12)` |
| Zero-selection guard | `make test-test-selection-guard` | **PASS**: `run-selected-tests-test: OK` |
| Public secret scan | `scripts/secret-scan.sh --tree` | **PASS** (re-run after edits): scanned working tree (~25.48 MB) in 1.22 s; `no leaks found`; `secret-scan: clean` |

The docs policy and secret scan above are the post-edit results after the
documentation fix and this record were added.

## Defect found and fixed

The quickstart/local-workflows documentation said unconditionally that
`dev` prints a warning when `--port` differs from the `dev` context port.
Observed behavior: the warning is carried by the long-running `dev` ready
banner and `ready` JSON event, while `dev --once --port 0` exits `0` and
prints only the effective address in its summary (no warning line). The docs
were corrected minimally to scope the warning to long-running mode in
[`quickstart.md`](../../../getting-started/quickstart.md) and
[`local-workflows.md`](../../../getting-started/local-workflows.md). No
production code or tests were changed, and no other quickstart defect was
found.

## Result and residual limits

The documented local-first quickstart (generate, offline validate, real
single-machine `dev --once`), all six templates, the offline/Clean/JSON flag
paths, the interactive watch loop, the Docker-unavailable preflight boundary,
and the contributor quickstart smoke target were verified. A new user with
the prerequisites present can complete the primary quickstart in about two
seconds after building the binary, well within five minutes.

Limitations:

- Verification used a Linux host with Docker already running and
  `python:3.12-slim` pre-present; a cold first run that must pull the image
  over the network was not measured, and network access was not required for
  the offline smoke target.
- The Docker-unavailable boundary was verified by removing `docker` from
  `PATH` and by forcing an unreachable `DOCKER_HOST`; a physically stopped
  Docker daemon and non-Linux hosts were not exercised.
- Multi-machine/remote-control-plane deployment, Kubernetes, release
  qualification, benchmarks, and the full `./conformance` suite were
  intentionally out of scope.
