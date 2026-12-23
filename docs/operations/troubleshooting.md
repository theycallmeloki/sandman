# Troubleshooting and diagnostics

Status: Stable — current symptom-to-cause fixes for local projects, contexts, deployment, and remote jobs.

## Symptom fixes

Local project, context, deployment, and remote-job failures share the same CLI
error envelopes and exit codes; see
[json-contracts.md](../reference/json-contracts.md#error-envelope). Detailed
`dev` lifecycle and log behavior is in
[local-dev.md](../reference/local-dev.md); template and `init` conflict rules
are in [templates.md](../reference/templates.md); distributed deployment and
worker setup are in
[installation.md](../getting-started/installation.md#deploy-a-project-to-a-distributed-control-plane).

| Symptom | Cause and fix |
| --- | --- |
| `init` conflict, exit `1` | Modified managed file, unmanaged path collision, project name mismatch, or `template_mismatch`. Inspect reported paths; `--force` replaces modified managed files only; seeded files stay `kept`; use a fresh directory for a different template. No files are written on conflict. |
| `init` missing template, exit `2` | Non-interactive invocation without a template (including `--json`). Pass one of the six names; prompts happen only on a TTY without `--json` or `--non-interactive`. |
| `dev`: `validation_failed` | Invalid `sandman.yaml`, a `.sandman`/`.sandman/dev` symlink escaping the project, missing sample directory/file from the manifest, invalid manifest, or missing primary pipeline. Fix the file or restore generated files; no child process starts. |
| `dev`: `prerequisite failed: docker is required ...` | A placed pipeline or GPU request requires a worker. The message names the placement labels and images and includes `class=<class>`, `root cause:`, and `remediation:`. Classes: `docker_cli_missing` (install Docker on `PATH`), `docker_daemon_unreachable` (start the Docker daemon), `docker_socket_permission_denied` (grant access to the Docker socket), `docker_image_missing` (image not local and registry unreachable; pre-pull/load it), `docker_registry_unavailable` (check registry access, credentials, or image reference), and `placement_unavailable` (GPU request with no local GPUs). Preflight fails before starting children. |
| `dev`: `startup failed` or `dev: apply`/`bootstrap`/`start primary pipeline` with `logs:` | The daemon or worker exited before ready, or apply/bootstrap/pipeline start failed. The error includes log tails when available and the daemon/worker/dev log paths plus an inspect/fix/re-run hint. Read `.sandman/dev/logs/daemon.log`, `worker.log`, and `dev.log`. |
| `dev` image not present locally | For a timed or offline run, pre-pull `python:3.12-slim` (for templates) or the configured image on the Docker host (`docker pull <image>`). When the local image is missing and the registry is reachable, preflight accepts it because Docker can pull it at run time; when the registry is unreachable, preflight fails with `docker_image_missing` and remediation to pull or load the image. |
| `dev` busy port | Explicit port held on `127.0.0.1` (`class=port_in_use`): use `--port 0` or another `--port N`; update `.sandman/contexts.yaml` dev address if `--context dev` clients must match. Long-running `dev` warns in its ready banner when the override differs from the context file. |
| `dev` lock error | One session per project. A dead recorded process is recovered automatically; an alive unverified pid is refused with the pid and manual cleanup step. Stop the active session or use a separate project. |
| `dev` stops: `child exited unexpectedly` | Daemon or worker died; the other child is stopped, lock cleaned, and the child's log tail is reported. Inspect `.sandman/dev/logs/daemon.log`, `worker.log`, and `dev.log`. |
| `--context` is `not_found` | `prod` is commented out in the seeded contexts file, the name is misspelled, or the contexts file is missing. Add the entry or pass `--contexts-file`. Error message lists available contexts. |
| `--context` is `validation_failed` | Malformed YAML, unknown field, duplicate key, literal credential, invalid `host:port`, project mismatch, both auth sources, or missing auth env/file. Fix before retrying; no network request is sent. |
| `--context` with `--addr`/`--auth-*` exits `2` | Context selection and explicit address/auth flags are mutually exclusive. Remove one side. |
| `apply` refuses missing secrets | Declare names in `sandman.yaml`, create values out of band with `sandman secret create <name> <json|->`, then apply again. Never put secret values in project or context files. |
| `apply` reports drift | Live state changed since the plan, or another actor modified declared pipelines/repos. Re-run `plan` to inspect, then apply once the drift is understood; apply is transactional and never deletes undeclared resources. |
| `apply` ambiguous response | Connection loss or EOF: retry with the same `--idempotency-key` so the daemon discovers the original deployment outcome instead of duplicating it. The error message names the key. |
| `status` says `in-sync` but waiting for input | The pipeline is deployed and healthy, but its input branch has no finished head. Publish input data explicitly with `sandman put` (sample data is never auto-uploaded to prod). |
| Remote job stays queued | Verify a worker with the required label is registered (`sandman nodes --addr <addr>`) and reachable; see [installation.md](../getting-started/installation.md#deploy-a-project-to-a-distributed-control-plane) and [worker-placement.md](worker-placement.md). Check `status` waiting reasons and `sandman explain pipeline <name>`. |
| 401/403 or `unauthorized` | Control plane Basic Auth is enabled. Use a context with `authUser` plus `authPasswordEnv`/`authPasswordFile`, or pass `--auth-user` and `--auth-password-file` to non-project commands. For off-host worker registration and `/exec`, see [authentication.md](authentication.md#worker-token-optional-default-off). |
| Logs empty for a successful job | Template transforms emit no stdout. Use `sandman ps`/`sandman status`, the output commit from `get`, and `.sandman/dev/logs/*` for dev; job execution is still recorded in the manifest. |

## Command reference

| Command | Purpose | Key flags |
| --- | --- | --- |
| `sandman init [template] [directory]` | scaffold one of six templates offline | `--name`, `--force`, `--json`, `--non-interactive` |
| `sandman validate <file>` | validate `sandman.yaml` offline | `--json` |
| `sandman dev [sandman.yaml]` | isolated local control plane, worker, apply, sample bootstrap, pipeline, watch | `--port`, `--worker-port`, `--once`, `--clean`, `--timeout`, `--runner`, `--json` |
| `sandman plan <file>` | read-only plan against live state | `--context`, `--environment`, `--contexts-file`, `--json` |
| `sandman apply <file>` | transactional apply of repos/pipelines | `--context`, `--environment`, `--contexts-file`, `--idempotency-key`, `--json` |
| `sandman status <project>` | project status, drift, health, recent failures | `--context`, `--environment`, `--contexts-file`, `--json` |
| `sandman workspace migrate-contexts [<sandman.yaml>]` | generate `.sandman/workspace.yaml` bindings from contexts without rewriting contexts | `--dry-run`, `--force`, `--workspace`, `--environment-map`, `--contexts-file`, `--bindings-file`, `--apply`, `--json` |
| `sandman workspace health <workspace> <environment>` | derived read-only health for one environment (filtered pipelines, queue, deliveries, quota, storage, alerts) | `--json` |
| `sandman daemon` | control plane (default port 4242, all interfaces, mDNS) | `-state`, `-port`, `-name`, `-runner`, `-bind`, `-no-mdns`, `-auth-user`, `-auth-password`, `-auth-password-file` |
| `sandman worker` | execution host | `-control`, `-name`, `-port`, `-advertise`, `-label`, `-gpu`, `-auth-user`, `-auth-password`, `-auth-password-file` |
| `sandman put <src>... <repo@branch:path>` | upload data, one commit per transfer | `--addr`, `--auth-*`, `--append`, `--sha256`, `--resumable` |
| `sandman ls [repo@branch[:path]]` | list repos or files | `--addr`, `--json` |
| `sandman get <repo@branch:path>` | read a file to stdout or `-o` | `--addr`, `-o/--output` |
| `sandman logs [pipeline-or-job]` | job and pipeline logs | `--job`, `--pipeline`, `--follow`, `--since`, `--addr` |
| `sandman ps [pipeline]` | list jobs | `--state`, `--input-commit`, `--json`, `--addr` |
| `sandman nodes` | list registered hosts (placement labels, addresses) | `--addr`, `--json`, `--local` |
