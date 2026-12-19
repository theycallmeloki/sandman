#!/usr/bin/env bash
# Bounded, resumable multi-day sustained workload qualification harness.
#
# Exercises real Sandman operations against an isolated loopback daemon and a
# dedicated state directory: repository/commit creation, a pipeline with a
# quality declaration, job run/flush and success verification, daemon restart
# and persistence verification, retention plan/apply, backup/verify, and
# promotion plan/apply. A schema-versioned checkpoint makes campaigns
# resumable, and every invocation writes a schema-versioned report that
# distinguishes failures, unsupported operations, and missing evidence.
#
# The orchestration and JSON handling live in an embedded Python helper; this
# bash entrypoint only checks for python3 and forwards all arguments verbatim.
set -euo pipefail

if ! command -v python3 >/dev/null 2>&1; then
  echo "sustained-workload: FAIL: python3 is required" >&2
  exit 1
fi

exec python3 - "$@" <<'PY'
import argparse
import datetime
import hashlib
import json
import os
import re
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time

SCHEMA_VERSION = 1
KIND_CHECKPOINT = "sandman-sustained-workload-checkpoint"
KIND_REPORT = "sandman-sustained-workload-report"

CHECK_NAMES = (
    "jobs",
    "daemonRestarts",
    "retention",
    "backups",
    "quality",
    "promotion",
)

DURATION_KEYS = (
    "sourceRepoCommitMs",
    "pipelineJobMs",
    "qualityCheckMs",
    "daemonRestartMs",
    "retentionMs",
    "backupMs",
    "promotionMs",
    "totalMs",
)

TERMINAL_JOB_STATES = {"success", "failure", "killed", "skipped"}

LIMITATIONS = [
    "Each cycle is one wall-clock sample on the current host and isolated sandbox; durations are not a statistical distribution.",
    "The daemon runs with the local process execution backend on loopback only (mDNS disabled); container, Kubernetes, fleet, and production-cluster behavior is not exercised.",
    "No external network, remote host, Kubernetes cluster, or ArgoCD/release system is contacted or modified.",
    "The quality gate's internal evaluation runs inside the pipeline job and is included in pipelineJobMs; qualityCheckMs measures only the harness's evidence verification step.",
    "Daemon idle time and multi-day soak behavior between cycles are not accelerated or simulated; a real multi-day campaign must be run on a host for its full wall-clock duration.",
    "This harness does not establish release, Kubernetes, or production qualification and does not promote features in any qualification registry.",
]


class HarnessError(Exception):
    pass


class CheckFailure(Exception):
    def __init__(self, status, reason, evidence=None):
        super().__init__(reason)
        self.status = status
        self.reason = reason
        self.evidence = evidence or {}


class Terminated(Exception):
    def __init__(self, signum):
        super().__init__(f"terminated by signal {signum}")
        self.signum = signum


def die(message, code=1):
    print(f"sustained-workload: FAIL: {message}", file=sys.stderr)
    raise SystemExit(code)


def now_iso():
    return (
        datetime.datetime.now(datetime.timezone.utc)
        .replace(microsecond=0)
        .isoformat()
        .replace("+00:00", "Z")
    )


def parse_iso(value):
    text = value.strip()
    if text.endswith("Z"):
        text = text[:-1] + "+00:00"
    dt = datetime.datetime.fromisoformat(text)
    if dt.tzinfo is None:
        dt = dt.replace(tzinfo=datetime.timezone.utc)
    return dt.timestamp()


def elapsed_ms(start):
    return int(round((time.monotonic() - start) * 1000))


def decode(data):
    if data is None:
        return ""
    if isinstance(data, bytes):
        return data.decode("utf-8", "replace")
    return str(data)


def bounded(text, limit=400):
    if text is None:
        return ""
    compact = " ".join(str(text).split())
    if len(compact) > limit:
        return compact[: limit - 3] + "..."
    return compact


def read_text(path, limit=2000):
    try:
        with open(path, "r", encoding="utf-8", errors="replace") as fh:
            return fh.read(limit)
    except OSError:
        return ""


def atomic_write_json(path, doc):
    if path == "-":
        sys.stdout.write(json.dumps(doc, indent=2, sort_keys=True) + "\n")
        sys.stdout.flush()
        return
    directory = os.path.dirname(os.path.abspath(path))
    if directory:
        os.makedirs(directory, exist_ok=True)
    fd, tmp_path = tempfile.mkstemp(prefix=".tmp-json-", dir=directory)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            json.dump(doc, fh, indent=2, sort_keys=True)
            fh.write("\n")
            fh.flush()
            os.fsync(fh.fileno())
        os.replace(tmp_path, path)
    finally:
        if os.path.exists(tmp_path):
            try:
                os.unlink(tmp_path)
            except OSError:
                pass


def load_json_file(path, what):
    try:
        with open(path, "r", encoding="utf-8") as fh:
            return json.load(fh)
    except FileNotFoundError:
        raise HarnessError(f"{what} not found: {path}")
    except (OSError, json.JSONDecodeError) as exc:
        raise HarnessError(f"cannot read {what} {path}: {exc}")


def parse_duration_seconds(value, flag):
    if value is None:
        raise HarnessError(f"{flag} requires a duration")
    text = str(value).strip()
    if not text:
        raise HarnessError(f"{flag} requires a duration")
    if text == "0":
        return 0.0
    units = {
        "ns": 1e-9,
        "us": 1e-6,
        "µs": 1e-6,
        "ms": 1e-3,
        "s": 1.0,
        "m": 60.0,
        "h": 3600.0,
    }
    pattern = re.compile(r"([0-9]+(?:\.[0-9]+)?)(ns|us|µs|ms|s|m|h)")
    pos = 0
    total = 0.0
    for match in pattern.finditer(text):
        if match.start() != pos:
            break
        total += float(match.group(1)) * units[match.group(2)]
        pos = match.end()
    if pos != len(text) or pos == 0 or not re.match(r"^[0-9]", text):
        raise HarnessError(
            f"{flag} must be a non-negative Go-style duration (for example 0s, 15m, 72h): {value!r}"
        )
    if total < 0:
        raise HarnessError(f"{flag} must not be negative")
    return total


def free_port():
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]
    finally:
        sock.close()


def resolve_binary():
    override = os.environ.get("SANDMAN_BIN") or os.environ.get("SANDMAN_CLI")
    candidate = override or "sandman"
    if os.sep in candidate or candidate.startswith("."):
        path = os.path.abspath(os.path.expanduser(candidate))
        if not os.path.isfile(path):
            raise HarnessError(
                f"sandman binary not found: {candidate} "
                "(set SANDMAN_BIN or SANDMAN_CLI to an executable sandman binary, or put sandman on PATH)"
            )
        if not os.access(path, os.X_OK):
            raise HarnessError(f"sandman binary is not executable: {path}")
        return path
    found = shutil.which(candidate)
    if not found:
        raise HarnessError(
            f"sandman binary not found: {candidate!r} is not on PATH "
            "(set SANDMAN_BIN or SANDMAN_CLI to an executable sandman binary)"
        )
    return os.path.abspath(found)


def cli_status_from_output(rc, out, err):
    if rc == 0:
        return "passed"
    text = f"{err}\n{out}".lower()
    for needle in (
        "unknown command",
        "unknown subcommand",
        "no such command",
        "not supported",
        "unsupported",
        "unimplemented",
        "flag provided but not defined",
        "unknown flag",
    ):
        if needle in text:
            return "unsupported"
    return "failed"


def empty_check():
    return {
        "status": "not_run",
        "durationMs": 0,
        "reason": None,
        "evidence": {},
    }


def make_check(outcome):
    return {
        "status": outcome["status"],
        "durationMs": int(outcome["durationMs"]),
        "reason": outcome["reason"],
        "evidence": outcome["evidence"],
    }


def not_run_outcome(reason):
    return {
        "status": "not_run",
        "reason": reason,
        "evidence": {},
        "durationMs": 0,
        "result": None,
    }


def aggregate_checks(cycles):
    result = {}
    for name in CHECK_NAMES:
        counts = {
            "cyclesPassed": 0,
            "cyclesFailed": 0,
            "cyclesUnsupported": 0,
            "cyclesMissingEvidence": 0,
            "cyclesNotRun": 0,
        }
        passed_cycles = []
        for record in cycles:
            check = (record.get("checks") or {}).get(name) or {}
            status = check.get("status")
            if status == "passed":
                counts["cyclesPassed"] += 1
                passed_cycles.append(record.get("cycle"))
            elif status == "failed":
                counts["cyclesFailed"] += 1
            elif status == "unsupported":
                counts["cyclesUnsupported"] += 1
            elif status == "missing_evidence":
                counts["cyclesMissingEvidence"] += 1
            else:
                counts["cyclesNotRun"] += 1
        if counts["cyclesFailed"] > 0:
            status = "failed"
        elif counts["cyclesMissingEvidence"] > 0:
            status = "missing_evidence"
        elif counts["cyclesUnsupported"] > 0:
            status = "unsupported"
        elif counts["cyclesNotRun"] > 0:
            status = "incomplete" if counts["cyclesPassed"] > 0 else "not_run"
        elif counts["cyclesPassed"] > 0:
            status = "passed"
        else:
            status = "not_run"
        entry = dict(counts)
        entry["status"] = status
        entry["lastCycle"] = passed_cycles[-1] if passed_cycles else None
        result[name] = entry
    return result


def aggregate_cycle_status(checks):
    statuses = [checks[name]["status"] for name in CHECK_NAMES]
    if all(status == "passed" for status in statuses):
        return "succeeded"
    if "failed" in statuses:
        return "failed"
    if "missing_evidence" in statuses:
        return "missing_evidence"
    if "unsupported" in statuses:
        return "unsupported"
    return "incomplete"


class Campaign:
    def __init__(self, args, bin_path, state_dir, temp_state, checkpoint_path, report_path):
        self.args = args
        self.bin_path = bin_path
        self.state_dir = state_dir
        self.temp_state = temp_state
        self.checkpoint_path = checkpoint_path
        self.report_path = report_path
        self.daemon_state = os.path.join(state_dir, "daemon")
        self.work_dir = os.path.join(state_dir, "work")
        self.backups_dir = os.path.join(state_dir, "backups")
        self.home_dir = os.path.join(state_dir, "home")
        self.tmp_dir = os.path.join(state_dir, "tmp")
        self.logs_dir = os.path.join(state_dir, "logs")
        for path in (
            self.daemon_state,
            self.work_dir,
            self.backups_dir,
            self.home_dir,
            self.tmp_dir,
            self.logs_dir,
        ):
            os.makedirs(path, exist_ok=True)
        self.clean_env = {
            "PATH": os.environ.get("PATH", "/usr/local/bin:/usr/bin:/bin"),
            "HOME": self.home_dir,
            "TMPDIR": self.tmp_dir,
            "LANG": "C",
            "TZ": "UTC",
        }
        self.campaign_id = "sw-" + hashlib.sha256(
            os.path.realpath(state_dir).encode("utf-8")
        ).hexdigest()[:16]
        self.proc = None
        self.addr = None
        self.daemon_generation = 0
        self.daemon_log = None
        self.checkpoint = None

    # ---- process helpers ----

    def run_clean(self, cmd, timeout=15):
        try:
            cp = subprocess.run(
                cmd,
                env=self.clean_env,
                cwd=self.work_dir,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                timeout=timeout,
            )
            return cp.returncode, decode(cp.stdout), decode(cp.stderr)
        except subprocess.TimeoutExpired as exc:
            return 124, decode(exc.stdout), decode(exc.stderr) + f"\ntimed out after {timeout}s"
        except OSError as exc:
            return 127, "", str(exc)

    def cli(self, args, timeout=90):
        if not self.addr:
            return 1, "", "daemon address is not configured"
        return self.run_clean([self.bin_path, "-addr", self.addr, *args], timeout=timeout)

    def binary_version(self):
        rc, out, err = self.run_clean(
            [self.bin_path, "-addr", "127.0.0.1:1", "-version"], timeout=15
        )
        line = next((row.strip() for row in out.splitlines() if row.strip()), "")
        if line.startswith("sandman "):
            return line[len("sandman ") :].strip() or "unknown"
        if rc != 0 and err:
            return "unknown"
        return line or "unknown"

    def start_daemon(self):
        if self.proc is not None and self.proc.poll() is None:
            return
        self.daemon_generation += 1
        port = free_port()
        self.addr = f"127.0.0.1:{port}"
        self.daemon_log = os.path.join(
            self.logs_dir, f"daemon-generation-{self.daemon_generation}.log"
        )
        log_fh = open(self.daemon_log, "wb")
        cmd = [
            self.bin_path,
            "daemon",
            "-state",
            self.daemon_state,
            "-port",
            str(port),
            "-bind",
            "127.0.0.1",
            "-no-mdns",
            "-name",
            f"sustained-workload-{os.getpid()}",
            "-runner",
            "process",
        ]
        try:
            self.proc = subprocess.Popen(
                cmd,
                env=self.clean_env,
                cwd=self.work_dir,
                stdin=subprocess.DEVNULL,
                stdout=log_fh,
                stderr=subprocess.STDOUT,
            )
        finally:
            log_fh.close()
        deadline = time.monotonic() + 20.0
        while time.monotonic() < deadline:
            if self.proc.poll() is not None:
                tail = bounded(read_text(self.daemon_log, 2000), 600)
                rc = self.proc.returncode
                self.proc = None
                raise CheckFailure(
                    "failed",
                    f"daemon exited before becoming ready (rc={rc}): {tail}",
                    {"daemonLog": self.daemon_log},
                )
            rc, out, err = self.cli(["version"], timeout=5)
            if rc == 0:
                for line in out.splitlines():
                    if line.startswith("daemon: ") and "not reachable" not in line:
                        return
            time.sleep(0.05)
        tail = bounded(read_text(self.daemon_log, 2000), 600)
        self.stop_daemon()
        raise CheckFailure(
            "failed",
            f"daemon did not become ready on {self.addr}: {tail}",
            {"daemonLog": self.daemon_log},
        )

    def stop_daemon(self):
        proc = self.proc
        self.proc = None
        if proc is None:
            return
        if proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(timeout=15)
            except subprocess.TimeoutExpired:
                proc.kill()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    pass

    def daemon_alive(self):
        return self.proc is not None and self.proc.poll() is None

    def cleanup(self):
        try:
            self.stop_daemon()
        finally:
            if self.temp_state and not self.args.keep_state:
                shutil.rmtree(self.state_dir, ignore_errors=True)
            elif self.args.keep_state or self.temp_state:
                print(
                    f"sustained-workload: state dir kept at {self.state_dir}",
                    file=sys.stderr,
                )

    # ---- checkpoint helpers ----

    def load_or_init_checkpoint(self, effective_options):
        if self.args.resume:
            cp = load_json_file(self.checkpoint_path, "checkpoint")
            if cp.get("schemaVersion") != SCHEMA_VERSION or cp.get("kind") != KIND_CHECKPOINT:
                raise HarnessError(
                    f"unsupported checkpoint schema/kind in {self.checkpoint_path}: "
                    f"schemaVersion={cp.get('schemaVersion')!r} kind={cp.get('kind')!r}"
                )
            if cp.get("campaignId") != self.campaign_id:
                raise HarnessError(
                    "checkpoint campaignId does not match this state directory "
                    f"(checkpoint={cp.get('campaignId')!r}, state dir={self.campaign_id!r}); "
                    "resume with the checkpoint's original --state-dir"
                )
            if not isinstance(cp.get("cycles"), list):
                raise HarnessError("checkpoint is missing a valid cycles list")
            if not isinstance(cp.get("runs"), list):
                cp["runs"] = []
            now = now_iso()
            cp["options"] = effective_options
            cp["binary"] = {"path": self.bin_path, "version": self.binary_version()}
            cp["status"] = "running"
            cp["stopReason"] = None
            cp["updatedAt"] = now
            cp["finishedAt"] = None
            cp["cycleCounts"] = self.counts(cp["cycles"], effective_options["cycles"])
            cp["checks"] = aggregate_checks(cp["cycles"])
            self.checkpoint = cp
            self.save_checkpoint()
            return cp
        if os.path.exists(self.checkpoint_path):
            raise HarnessError(
                f"checkpoint already exists: {self.checkpoint_path}; "
                "pass --resume to continue it, or choose a new --checkpoint/--state-dir"
            )
        now = now_iso()
        cp = {
            "schemaVersion": SCHEMA_VERSION,
            "kind": KIND_CHECKPOINT,
            "campaignId": self.campaign_id,
            "status": "running",
            "stopReason": None,
            "createdAt": now,
            "startedAt": now,
            "updatedAt": now,
            "finishedAt": None,
            "binary": {"path": self.bin_path, "version": self.binary_version()},
            "stateDir": self.state_dir,
            "options": effective_options,
            "cycleCounts": self.counts([], effective_options["cycles"]),
            "cycles": [],
            "checks": aggregate_checks([]),
            "runs": [],
        }
        self.checkpoint = cp
        self.save_checkpoint()
        return cp

    def counts(self, cycles, target):
        succeeded = sum(1 for c in cycles if c.get("status") == "succeeded")
        failed = sum(1 for c in cycles if c.get("status") != "succeeded")
        return {
            "target": target,
            "total": len(cycles),
            "completed": succeeded,
            "succeeded": succeeded,
            "failed": failed,
        }

    def save_checkpoint(self):
        cp = self.checkpoint
        cp["updatedAt"] = now_iso()
        cp["checks"] = aggregate_checks(cp.get("cycles") or [])
        atomic_write_json(self.checkpoint_path, cp)

    def write_report(self):
        cp = self.checkpoint
        cycles = cp.get("cycles") or []
        checks = cp.get("checks") or {}
        all_checks_passed = bool(cycles) and all(
            (record.get("checks") or {}).get(name, {}).get("status") == "passed"
            for record in cycles
            for name in CHECK_NAMES
        )
        failures = []
        unsupported = []
        missing = []
        not_run = []
        for record in sorted(cycles, key=lambda c: c.get("cycle", 0)):
            for name in CHECK_NAMES:
                check = (record.get("checks") or {}).get(name) or {}
                item = {
                    "cycle": record.get("cycle"),
                    "check": name,
                    "status": check.get("status"),
                    "reason": check.get("reason"),
                }
                if check.get("status") == "failed":
                    failures.append(item)
                elif check.get("status") == "unsupported":
                    unsupported.append(item)
                elif check.get("status") == "missing_evidence":
                    missing.append(item)
                elif check.get("status") == "not_run":
                    not_run.append(item)
        campaign_status = cp.get("status")
        completed = cp.get("cycleCounts", {}).get("completed", 0)
        if failures or campaign_status == "failed":
            summary_status = "failed"
        elif campaign_status == "interrupted":
            summary_status = "incomplete"
        elif campaign_status == "completed":
            summary_status = "passed" if all_checks_passed else "failed"
        elif campaign_status == "stopped_by_duration":
            summary_status = "bounded_stop" if not failures else "failed"
        else:
            summary_status = "incomplete" if completed else "not_run"
        report = {
            "schemaVersion": SCHEMA_VERSION,
            "kind": KIND_REPORT,
            "campaignId": self.campaign_id,
            "generatedAt": now_iso(),
            "campaign": {
                "status": campaign_status,
                "stopReason": cp.get("stopReason"),
                "createdAt": cp.get("createdAt"),
                "startedAt": cp.get("startedAt"),
                "updatedAt": cp.get("updatedAt"),
                "finishedAt": cp.get("finishedAt"),
                "binary": cp.get("binary"),
                "options": cp.get("options"),
                "stateDir": self.state_dir,
                "checkpointFile": self.checkpoint_path,
            },
            "cycleCounts": cp.get("cycleCounts"),
            "cycles": cycles,
            "checks": checks,
            "runs": cp.get("runs") or [],
            "summary": {
                "status": summary_status,
                "allChecksPassed": all_checks_passed,
                "cyclesCompleted": completed,
                "cyclesFailed": sum(
                    1 for c in cycles if c.get("status") != "succeeded"
                ),
                "failures": failures,
                "unsupported": unsupported,
                "missingEvidence": missing,
                "notRun": not_run,
            },
            "measurement": {
                "clock": "single wall-clock sample per harness step, milliseconds; not a statistical distribution",
                "measured": list(DURATION_KEYS),
                "unmeasured": [
                    "quality gate internal evaluation time (included in pipelineJobMs; only the harness evidence verification step is measured as qualityCheckMs)",
                    "daemon idle time and full multi-day soak behavior between cycles",
                    "host CPU/memory/disk usage and container/fleet/Kubernetes behavior",
                    "operator human time, off-host backup copy, and restore drills",
                ],
            },
            "limitations": list(LIMITATIONS),
        }
        atomic_write_json(self.report_path, report)
        return report

    # ---- CLI parsing helpers ----

    def parse_json_output(self, out, what, fallback_err=""):
        try:
            return json.loads(out)
        except json.JSONDecodeError as exc:
            raise CheckFailure(
                "missing_evidence",
                f"{what}: output is not valid JSON ({exc})",
                {"stdout": bounded(out), "stderr": bounded(fallback_err)},
            )

    def parse_json_list(self, out, what, fallback_err=""):
        value = self.parse_json_output(out, what, fallback_err)
        if value is None:
            return []
        if not isinstance(value, list):
            raise CheckFailure(
                "missing_evidence",
                f"{what}: JSON is not a list",
                {"stdout": bounded(out)},
            )
        return value

    def cli_failure(self, what, rc, out, err, evidence=None):
        status = cli_status_from_output(rc, out, err)
        return CheckFailure(
            status,
            f"{what} failed (rc={rc}): {bounded(err or out)}",
            {
                "returncode": rc,
                "stdout": bounded(out),
                "stderr": bounded(err),
                **(evidence or {}),
            },
        )

    def ensure_repo(self, name):
        rc, out, err = self.cli(["repo", "list", "--json"])
        if rc != 0:
            raise self.cli_failure("repo list", rc, out, err)
        repos = self.parse_json_list(out, "repo list", err)
        if any(isinstance(r, dict) and r.get("name") == name for r in repos):
            return False
        rc, out, err = self.cli(["repo", "create", name])
        if rc != 0:
            raise self.cli_failure(f"repo create {name}", rc, out, err)
        return True

    def branch_map(self, repo):
        rc, out, err = self.cli(["branch", "list", repo, "--json"])
        if rc != 0:
            raise self.cli_failure(f"branch list {repo}", rc, out, err)
        branches = self.parse_json_list(out, f"branch list {repo}", err)
        result = {}
        for b in branches:
            if isinstance(b, dict) and b.get("branch"):
                result[b["branch"]] = b.get("head") or ""
        return result

    def list_pipelines(self):
        rc, out, err = self.cli(["pipeline", "list", "--json"])
        if rc != 0:
            raise self.cli_failure("pipeline list", rc, out, err)
        return self.parse_json_list(out, "pipeline list", err)

    def extract_pipeline(self, name):
        rc, out, err = self.cli(["pipeline", "extract", name])
        if rc != 0:
            raise self.cli_failure(f"pipeline extract {name}", rc, out, err)
        spec = self.parse_json_output(out, f"pipeline extract {name}", err)
        if not isinstance(spec, dict):
            raise CheckFailure(
                "missing_evidence",
                f"pipeline extract {name} did not return an object",
                {"stdout": bounded(out)},
            )
        return spec

    def job_list_for_commit(self, pipeline, commit):
        rc, out, err = self.cli(
            ["job", "list", pipeline, "--input-commit", commit, "--json"]
        )
        if rc != 0:
            raise self.cli_failure(
                f"job list {pipeline} --input-commit {commit}", rc, out, err
            )
        return self.parse_json_list(out, "job list", err)

    def find_job(self, pipeline, commit, jobs=None):
        if jobs is None:
            jobs = self.job_list_for_commit(pipeline, commit)
        matches = [j for j in jobs if isinstance(j, dict) and j.get("pipeline") == pipeline]
        for job in matches:
            commits = job.get("inputCommits") or []
            if commit in commits:
                return job
        if len(matches) == 1:
            return matches[0]
        return matches[0] if matches else None

    # ---- cycle steps ----

    def ensure_production_branch(self, repo, workdir):
        branches = self.branch_map(repo)
        production = branches.get("production")
        if production:
            return production, False
        master_head = branches.get("master") or ""
        seed_created = False
        if not master_head:
            rc, out, err = self.cli(["commit", "start", f"{repo}@master"])
            if rc != 0:
                raise self.cli_failure(f"commit start {repo}@master (seed)", rc, out, err)
            seed_commit = out.strip().splitlines()[-1].strip() if out.strip() else ""
            if not seed_commit:
                raise CheckFailure(
                    "missing_evidence",
                    f"commit start {repo}@master (seed) returned no commit id",
                    {"stdout": bounded(out)},
                )
            seed_file = os.path.join(workdir, f"seed-{repo}.txt")
            with open(seed_file, "w", encoding="utf-8") as fh:
                fh.write("sustained-workload seed commit\n")
            rc, out, err = self.cli(["put", seed_file, f"{seed_commit}:seed.txt"])
            if rc != 0:
                raise self.cli_failure(f"put seed into {seed_commit}", rc, out, err)
            rc, out, err = self.cli(["commit", "finish", seed_commit])
            if rc != 0:
                raise self.cli_failure(f"commit finish {seed_commit} (seed)", rc, out, err)
            master_head = seed_commit
            seed_created = True
        rc, out, err = self.cli(["branch", "create", repo, "production", master_head])
        if rc != 0:
            raise self.cli_failure(
                f"branch create {repo} production {master_head}", rc, out, err
            )
        branches = self.branch_map(repo)
        production = branches.get("production") or ""
        if production != master_head:
            raise CheckFailure(
                "failed",
                f"branch create {repo} production reported success but head is {production!r}, want {master_head!r}",
                {"branches": branches},
            )
        return production, seed_created

    def do_source_commit(self, ctx):
        input_repo = f"swin{ctx['cycle']}"
        pipeline_repo = f"swp{ctx['cycle']}"
        ctx["input_repo"] = input_repo
        ctx["pipeline_name"] = pipeline_repo
        created_input = self.ensure_repo(input_repo)
        created_output = self.ensure_repo(pipeline_repo)
        production_base, seed_created = self.ensure_production_branch(
            pipeline_repo, ctx["workdir"]
        )
        ctx["production_base"] = production_base
        rc, out, err = self.cli(["commit", "start", f"{input_repo}@master"])
        if rc != 0:
            raise self.cli_failure(f"commit start {input_repo}@master", rc, out, err)
        commit = out.strip().splitlines()[-1].strip() if out.strip() else ""
        if not commit:
            raise CheckFailure(
                "missing_evidence",
                f"commit start {input_repo}@master returned no commit id",
                {"stdout": bounded(out)},
            )
        filename = f"input-{ctx['cycle']}-{ctx['attempt']}.txt"
        marker = (
            f"sustained-workload campaign={self.campaign_id} "
            f"cycle={ctx['cycle']} attempt={ctx['attempt']}\n"
        )
        local_file = os.path.join(ctx["workdir"], filename)
        with open(local_file, "w", encoding="utf-8") as fh:
            fh.write(marker)
        rc, out, err = self.cli(["put", local_file, f"{commit}:{filename}"])
        if rc != 0:
            raise self.cli_failure(f"put into open commit {commit}", rc, out, err)
        rc, out, err = self.cli(["commit", "finish", commit])
        if rc != 0:
            raise self.cli_failure(f"commit finish {commit}", rc, out, err)
        branches = self.branch_map(input_repo)
        head = branches.get("master") or ""
        if not head:
            raise CheckFailure(
                "missing_evidence",
                f"branch list {input_repo} returned no master head after commit finish",
                {"branches": branches},
            )
        if head != commit:
            raise CheckFailure(
                "failed",
                f"{input_repo}@master head is {head}, want finished commit {commit}",
                {"branches": branches},
            )
        ctx.update(
            {
                "commit": commit,
                "filename": filename,
                "marker": marker,
                "input_repo": input_repo,
                "pipeline_name": pipeline_repo,
            }
        )
        evidence = {
            "inputRepo": input_repo,
            "outputRepo": pipeline_repo,
            "inputRepoCreated": created_input,
            "outputRepoCreated": created_output,
            "commit": commit,
            "branchHead": head,
            "inputFile": filename,
            "productionBaseHead": production_base,
            "productionSeedCommitCreated": seed_created,
        }
        return evidence, commit

    def do_pipeline_job(self, ctx):
        pipeline_name = ctx["pipeline_name"]
        input_repo = ctx["input_repo"]
        repo_var = input_repo  # repo names here are alphanumeric (swin<cycle>)
        transform_script = (
            f"cat ${{{repo_var}}}/* > ${{OUT}}/out.txt; "
            "printf 'ok\\n' > ${OUT}/marker.txt"
        )
        spec = {
            "name": pipeline_name,
            "transform": {
                "image": "alpine",
                "cmd": ["sh", "-c", transform_script],
            },
            "input": {"repo": input_repo, "glob": "/*"},
            "quality": {
                "minFiles": 2,
                "requiredPaths": ["out.txt", "marker.txt"],
            },
        }
        pipelines = self.list_pipelines()
        exists = any(
            isinstance(p, dict) and p.get("name") == pipeline_name for p in pipelines
        )
        created = False
        if not exists:
            spec_path = os.path.join(ctx["workdir"], "pipeline.json")
            with open(spec_path, "w", encoding="utf-8") as fh:
                json.dump(spec, fh, indent=2, sort_keys=True)
                fh.write("\n")
            rc, out, err = self.cli(["pipeline", "create", "-f", spec_path])
            if rc != 0:
                raise self.cli_failure(
                    f"pipeline create {pipeline_name}", rc, out, err, {"spec": spec}
                )
            created = True
        extracted = self.extract_pipeline(pipeline_name)
        quality_decl = extracted.get("quality")
        if not isinstance(quality_decl, dict) or not quality_decl:
            raise CheckFailure(
                "missing_evidence",
                f"pipeline {pipeline_name} spec has no persisted quality declaration",
                {"pipelineSpec": extracted},
            )
        ctx["pipeline_quality"] = quality_decl
        ctx["pipeline_quality_declared"] = True

        # Wait for the downstream job triggered by the pipeline create or the
        # new input commit to become visible.
        deadline = time.monotonic() + 30.0
        job = None
        last_fetch_error = None
        while time.monotonic() < deadline:
            try:
                jobs = self.job_list_for_commit(pipeline_name, ctx["commit"])
            except CheckFailure as exc:
                last_fetch_error = exc
                if exc.status == "unsupported":
                    raise
                time.sleep(0.1)
                continue
            except HarnessError as exc:
                last_fetch_error = exc
                time.sleep(0.1)
                continue
            job = self.find_job(pipeline_name, ctx["commit"], jobs)
            if job is not None:
                break
            time.sleep(0.1)
        if job is None:
            detail = str(last_fetch_error) if last_fetch_error else "no job matched the input commit"
            raise CheckFailure(
                "failed",
                f"no downstream job became visible for commit {ctx['commit']}: {detail}",
                {
                    "pipeline": pipeline_name,
                    "commit": ctx["commit"],
                    "lastError": bounded(str(last_fetch_error or "")),
                },
            )
        ctx["job"] = job
        job_id = job.get("id") or ""
        if not job_id:
            raise CheckFailure(
                "missing_evidence",
                "job list returned a job without an id",
                {"job": job},
            )

        flush_rc, flush_out, flush_err = self.cli(
            ["flush", "commit", f"{input_repo}@master", "--timeout", "2m"],
            timeout=150,
        )
        # Fetch the settled record after flush (flush normally waits for it).
        settle_deadline = time.monotonic() + 30.0
        job = None
        while time.monotonic() < settle_deadline:
            jobs = self.job_list_for_commit(pipeline_name, ctx["commit"])
            candidate = self.find_job(pipeline_name, ctx["commit"], jobs)
            if candidate is not None:
                job = candidate
                if job.get("state") in TERMINAL_JOB_STATES:
                    break
            time.sleep(0.1)
        if job is None:
            raise CheckFailure(
                "missing_evidence",
                "job record disappeared after flush",
                {"flush": {"returncode": flush_rc, "stdout": bounded(flush_out), "stderr": bounded(flush_err)}},
            )
        ctx["job"] = job
        job_state = job.get("state")
        job_reason = job.get("reason") or ""
        output_commit = job.get("outputCommit") or ""
        base_evidence = {
            "pipeline": pipeline_name,
            "pipelineCreated": created,
            "qualityDeclared": True,
            "jobId": job.get("id"),
            "jobState": job_state,
            "outputCommit": output_commit,
            "flush": {
                "returncode": flush_rc,
                "stdout": bounded(flush_out, 300),
                "stderr": bounded(flush_err, 300),
            },
        }
        if job_state not in TERMINAL_JOB_STATES:
            raise CheckFailure(
                "failed",
                f"job {job.get('id')} did not settle (state={job_state!r})",
                base_evidence,
            )
        if job_state != "success":
            raise CheckFailure(
                "failed",
                f"job {job.get('id')} settled {job_state!r}: {bounded(job_reason)}",
                base_evidence,
            )
        if flush_rc != 0:
            raise CheckFailure(
                cli_status_from_output(flush_rc, flush_out, flush_err),
                f"flush commit failed after job settled success (rc={flush_rc}): {bounded(flush_err or flush_out)}",
                base_evidence,
            )
        if not output_commit:
            raise CheckFailure(
                "missing_evidence",
                f"successful job {job.get('id')} has no outputCommit",
                base_evidence,
            )
        rc, out, err = self.cli(["file", "get", f"{pipeline_name}@master:out.txt"])
        if rc != 0:
            raise CheckFailure(
                "missing_evidence",
                f"pipeline output out.txt not retrievable: {bounded(err or out)}",
                base_evidence,
            )
        marker_text = ctx["marker"].strip()
        if marker_text not in out:
            raise CheckFailure(
                "failed",
                "pipeline output out.txt does not contain the cycle input marker",
                {"outputSample": bounded(out), **base_evidence},
            )
        rc2, out2, err2 = self.cli(["file", "get", f"{pipeline_name}@master:marker.txt"])
        if rc2 != 0 or "ok" not in out2:
            raise CheckFailure(
                "missing_evidence",
                f"pipeline output marker.txt missing or unexpected: {bounded(err2 or out2)}",
                base_evidence,
            )
        ctx["output_commit"] = output_commit
        evidence = dict(base_evidence)
        evidence["outputFileVerified"] = True
        evidence["markerFileVerified"] = True
        return evidence, job

    def do_quality(self, ctx):
        pipeline_name = ctx.get("pipeline_name")
        commit = ctx.get("commit")
        if not pipeline_name or not commit:
            raise CheckFailure(
                "not_run",
                "pipeline job prerequisites did not complete",
                {},
            )
        if not ctx.get("pipeline_quality_declared"):
            raise CheckFailure(
                "failed",
                "pipeline quality declaration was not verified in the pipeline spec",
                {"pipeline": pipeline_name},
            )
        jobs = self.job_list_for_commit(pipeline_name, commit)
        job = self.find_job(pipeline_name, commit, jobs)
        if job is None:
            raise CheckFailure(
                "missing_evidence",
                f"job record for commit {commit} not found while verifying quality",
                {"pipeline": pipeline_name, "commit": commit},
            )
        quality = job.get("quality")
        if not isinstance(quality, dict) or not quality:
            raise CheckFailure(
                "missing_evidence",
                f"job {job.get('id')} record has no quality summary",
                {
                    "pipeline": pipeline_name,
                    "pipelineQualityDeclared": ctx.get("pipeline_quality"),
                    "jobId": job.get("id"),
                },
            )
        state = quality.get("state")
        passed = quality.get("passed")
        report_available = quality.get("reportAvailable")
        evidence = {
            "pipeline": pipeline_name,
            "pipelineQualityDeclared": True,
            "declaredQuality": ctx.get("pipeline_quality"),
            "jobId": job.get("id"),
            "jobState": job.get("state"),
            "jobQuality": {
                "state": state,
                "passed": passed,
                "quarantined": quality.get("quarantined"),
                "policy": quality.get("policy"),
                "reason": quality.get("reason"),
                "failedChecks": quality.get("failedChecks") or [],
                "reportAvailable": report_available,
                "reportError": quality.get("reportError"),
            },
        }
        if state == "passed" and passed is True:
            if report_available is not True:
                raise CheckFailure(
                    "missing_evidence",
                    f"quality gate passed but report availability is not confirmed (reportAvailable={report_available!r})",
                    evidence,
                )
            return evidence, quality
        raise CheckFailure(
            "failed",
            f"quality gate outcome state={state!r} passed={passed!r} reason={bounded(quality.get('reason') or '')}",
            evidence,
        )

    def do_restart(self, ctx):
        self.stop_daemon()
        self.start_daemon()
        evidence = {
            "daemonRestart": True,
            "daemonGeneration": self.daemon_generation,
            "daemonLog": os.path.basename(self.daemon_log or ""),
        }
        rc, out, err = self.cli(["version"])
        if rc != 0 or "not reachable" in out:
            raise CheckFailure(
                "failed",
                f"daemon not reachable after restart: {bounded(err or out)}",
                evidence,
            )
        input_repo = ctx["input_repo"]
        pipeline_name = ctx["pipeline_name"]
        branches_in = self.branch_map(input_repo)
        head_in = branches_in.get("master") or ""
        evidence["inputBranchHead"] = head_in
        if head_in != ctx["commit"]:
            raise CheckFailure(
                "failed",
                f"after restart {input_repo}@master head is {head_in!r}, want {ctx['commit']!r}",
                evidence,
            )
        branches_out = self.branch_map(pipeline_name)
        production_head = branches_out.get("production") or ""
        output_head = branches_out.get("master") or ""
        evidence["productionHead"] = production_head
        evidence["outputBranchHead"] = output_head
        if production_head != ctx["production_base"]:
            raise CheckFailure(
                "failed",
                f"after restart {pipeline_name}@production head is {production_head!r}, want {ctx['production_base']!r}",
                evidence,
            )
        if output_head != ctx.get("output_commit"):
            raise CheckFailure(
                "failed",
                f"after restart {pipeline_name}@master head is {output_head!r}, want output commit {ctx.get('output_commit')!r}",
                evidence,
            )
        rc, out, err = self.cli(["pipeline", "inspect", pipeline_name])
        if rc != 0:
            raise self.cli_failure(
                f"pipeline inspect {pipeline_name} after restart", rc, out, err, evidence
            )
        state_match = re.search(r"^\s*state\s*:\s*(\S+)", out, re.MULTILINE)
        pipeline_state = state_match.group(1) if state_match else ""
        evidence["pipelineState"] = pipeline_state
        if not pipeline_state:
            raise CheckFailure(
                "missing_evidence",
                "pipeline inspect after restart did not report a state",
                {"stdout": bounded(out), **evidence},
            )
        spec = self.extract_pipeline(pipeline_name)
        if spec.get("name") != pipeline_name or not isinstance(spec.get("quality"), dict):
            raise CheckFailure(
                "failed",
                f"pipeline {pipeline_name} definition/quality did not persist across restart",
                {"pipelineSpec": spec, **evidence},
            )
        job = self.find_job(pipeline_name, ctx["commit"])
        if job is None:
            raise CheckFailure(
                "failed",
                f"job record for commit {ctx['commit']} did not persist across restart",
                evidence,
            )
        evidence["persistedJobId"] = job.get("id")
        evidence["persistedJobState"] = job.get("state")
        if job.get("state") != "success":
            raise CheckFailure(
                "failed",
                f"job persisted across restart with state {job.get('state')!r}, want success",
                evidence,
            )
        quality = job.get("quality") or {}
        evidence["persistedQualityState"] = quality.get("state")
        if quality.get("state") != "passed" or quality.get("passed") is not True:
            raise CheckFailure(
                "failed",
                f"job quality did not persist across restart (state={quality.get('state')!r})",
                evidence,
            )
        rc, out, err = self.cli(["file", "get", f"{pipeline_name}@master:out.txt"])
        if rc != 0:
            raise CheckFailure(
                "missing_evidence",
                f"output file not retrievable after restart: {bounded(err or out)}",
                evidence,
            )
        if ctx["marker"].strip() not in out:
            raise CheckFailure(
                "failed",
                "output file content changed or lost its marker across restart",
                evidence,
            )
        evidence["outputFileVerified"] = True
        return evidence, True

    def do_retention(self, ctx):
        plan_rc, plan_out, plan_err = self.cli(["retention", "plan", "--json"])
        if plan_rc != 0:
            raise self.cli_failure("retention plan", plan_rc, plan_out, plan_err)
        plan = self.parse_json_output(plan_out, "retention plan", plan_err)
        if not isinstance(plan, dict):
            raise CheckFailure(
                "missing_evidence",
                "retention plan JSON is not an object",
                {"stdout": bounded(plan_out)},
            )
        required_plan = (
            "schemaVersion",
            "generatedAt",
            "policies",
            "categories",
            "totalRemove",
            "totalRemoveBytes",
        )
        missing_plan = [k for k in required_plan if k not in plan]
        if missing_plan:
            raise CheckFailure(
                "missing_evidence",
                f"retention plan is missing fields: {', '.join(missing_plan)}",
                {"plan": plan},
            )
        if plan.get("schemaVersion") != 1:
            raise CheckFailure(
                "failed",
                f"retention plan schemaVersion={plan.get('schemaVersion')!r}, want 1",
                {"plan": plan},
            )
        apply_rc, apply_out, apply_err = self.cli(
            ["retention", "apply", "--yes", "--json"]
        )
        if apply_rc != 0:
            raise CheckFailure(
                cli_status_from_output(apply_rc, apply_out, apply_err),
                f"retention apply failed (rc={apply_rc}): {bounded(apply_err or apply_out)}",
                {
                    "plan": {
                        "generatedAt": plan.get("generatedAt"),
                        "totalRemove": plan.get("totalRemove"),
                        "totalRemoveBytes": plan.get("totalRemoveBytes"),
                    },
                    "applyStdout": bounded(apply_out),
                    "applyStderr": bounded(apply_err),
                },
            )
        applied = self.parse_json_output(apply_out, "retention apply", apply_err)
        if not isinstance(applied, dict):
            raise CheckFailure(
                "missing_evidence",
                "retention apply JSON is not an object",
                {"stdout": bounded(apply_out)},
            )
        required_apply = (
            "schemaVersion",
            "applied",
            "categories",
            "totalRemoved",
            "reclaimedBytes",
        )
        missing_apply = [k for k in required_apply if k not in applied]
        if missing_apply:
            raise CheckFailure(
                "missing_evidence",
                f"retention apply is missing fields: {', '.join(missing_apply)}",
                {"apply": applied},
            )
        if applied.get("schemaVersion") != 1:
            raise CheckFailure(
                "failed",
                f"retention apply schemaVersion={applied.get('schemaVersion')!r}, want 1",
                {"apply": applied},
            )
        apply_errors = applied.get("errors") or []
        apply_skipped = applied.get("skipped") or []
        if not isinstance(apply_errors, list) or not isinstance(apply_skipped, list):
            raise CheckFailure(
                "missing_evidence",
                "retention apply skipped/errors fields are not lists",
                {"apply": applied},
            )
        if applied.get("applied") is not True or apply_errors:
            raise CheckFailure(
                "failed",
                f"retention apply did not complete cleanly: applied={applied.get('applied')!r} errors={apply_errors!r}",
                {"apply": applied},
            )
        category_summary = []
        for cat in plan.get("categories") or []:
            if isinstance(cat, dict):
                category_summary.append(
                    {
                        "name": cat.get("name"),
                        "remove": cat.get("remove"),
                        "retained": cat.get("retained"),
                        "protected": cat.get("protected"),
                        "removeBytes": cat.get("removeBytes"),
                    }
                )
        evidence = {
            "plan": {
                "schemaVersion": plan.get("schemaVersion"),
                "generatedAt": plan.get("generatedAt"),
                "policies": plan.get("policies"),
                "categories": category_summary,
                "totalRemove": plan.get("totalRemove"),
                "totalRemoveBytes": plan.get("totalRemoveBytes"),
                "activeJobs": plan.get("activeJobs"),
                "pendingDeliveries": plan.get("pendingDeliveries"),
            },
            "apply": {
                "schemaVersion": applied.get("schemaVersion"),
                "applied": applied.get("applied"),
                "totalRemoved": applied.get("totalRemoved"),
                "reclaimedBytes": applied.get("reclaimedBytes"),
                "skipped": apply_skipped,
                "errors": apply_errors,
                "planGeneratedAt": applied.get("planGeneratedAt"),
            },
        }
        return evidence, True

    def do_backup(self, ctx):
        archive = os.path.join(
            self.backups_dir, f"cycle-{ctx['cycle']}-attempt-{ctx['attempt']}.tar.gz"
        )
        if os.path.exists(archive):
            try:
                os.unlink(archive)
            except OSError:
                pass
        rc, out, err = self.cli(["backup", archive], timeout=120)
        if rc != 0:
            raise self.cli_failure("backup", rc, out, err, {"archive": archive})
        if not os.path.isfile(archive) or os.path.getsize(archive) <= 0:
            raise CheckFailure(
                "missing_evidence",
                "backup command succeeded but the archive is missing or empty",
                {"archive": archive, "stdout": bounded(out)},
            )
        archive_bytes = os.path.getsize(archive)
        rc, out, err = self.cli(["backup", "verify", archive], timeout=120)
        if rc != 0:
            raise self.cli_failure(
                "backup verify", rc, out, err, {"archive": archive, "archiveBytes": archive_bytes}
            )
        verify_line = next(
            (line.strip() for line in out.splitlines() if line.strip().startswith("verified ")),
            "",
        )
        evidence = {
            "archive": archive,
            "archiveBytes": archive_bytes,
            "verifyOutput": bounded(verify_line, 300),
        }
        if not verify_line:
            raise CheckFailure(
                "missing_evidence",
                "backup verify did not report a verified manifest",
                {"stdout": bounded(out), "stderr": bounded(err), **evidence},
            )
        match = re.match(
            r"^verified .*: (?P<format>\S+) v(?P<version>\d+), (?P<entries>\d+) entries, (?P<bytes>\d+) bytes, created (?P<created>\S+)$",
            verify_line,
        )
        if match:
            evidence["manifest"] = {
                "format": match.group("format"),
                "version": int(match.group("version")),
                "entries": int(match.group("entries")),
                "bytes": int(match.group("bytes")),
                "createdAt": match.group("created"),
            }
        return evidence, True

    def do_promotion(self, ctx):
        pipeline_name = ctx["pipeline_name"]
        source_head = ctx.get("output_commit") or ""
        branches = self.branch_map(pipeline_name)
        live_master = branches.get("master") or ""
        production_head = branches.get("production") or ""
        if not source_head:
            raise CheckFailure(
                "missing_evidence",
                "no pipeline output commit is available for promotion",
                {"branches": branches},
            )
        if live_master != source_head:
            raise CheckFailure(
                "failed",
                f"{pipeline_name}@master head is {live_master!r}, want output commit {source_head!r}",
                {"branches": branches},
            )
        if not production_head:
            raise CheckFailure(
                "missing_evidence",
                f"{pipeline_name}@production branch is missing",
                {"branches": branches},
            )
        plan_rc, plan_out, plan_err = self.cli(
            [
                "promote",
                "plan",
                f"{pipeline_name}@master",
                "--to",
                f"{pipeline_name}@production",
                "--json",
            ]
        )
        if plan_rc != 0:
            raise CheckFailure(
                cli_status_from_output(plan_rc, plan_out, plan_err),
                f"promote plan failed (rc={plan_rc}): {bounded(plan_err or plan_out)}",
                {"stdout": bounded(plan_out), "stderr": bounded(plan_err)},
            )
        plan = self.parse_json_output(plan_out, "promote plan", plan_err)
        if not isinstance(plan, dict):
            raise CheckFailure(
                "missing_evidence",
                "promote plan JSON is not an object",
                {"stdout": bounded(plan_out)},
            )
        if "applyable" not in plan:
            raise CheckFailure(
                "missing_evidence",
                "promote plan is missing applyable",
                {"plan": plan},
            )
        if plan.get("applyable") is not True:
            raise CheckFailure(
                "failed",
                f"promotion plan is not applyable: {bounded(json.dumps(plan.get('blocking') or []))}",
                {"plan": plan},
            )
        expected_head = plan.get("expectedDestinationHead") or ""
        plan_hash = plan.get("planHash") or ""
        if not expected_head or not plan_hash:
            raise CheckFailure(
                "missing_evidence",
                "promote plan is missing expectedDestinationHead or planHash",
                {"plan": plan},
            )
        if expected_head != production_head:
            raise CheckFailure(
                "failed",
                f"promote plan expectedDestinationHead={expected_head!r}, live production head={production_head!r}",
                {"plan": plan, "branches": branches},
            )
        idem_key = f"sw-{self.campaign_id[3:11]}-c{ctx['cycle']}-a{ctx['attempt']}"
        apply_rc, apply_out, apply_err = self.cli(
            [
                "promote",
                "apply",
                f"{pipeline_name}@master",
                "--to",
                f"{pipeline_name}@production",
                "--expect-head",
                expected_head,
                "--expect-plan",
                plan_hash,
                "--idempotency-key",
                idem_key,
                "--json",
            ]
        )
        if apply_rc != 0:
            raise CheckFailure(
                cli_status_from_output(apply_rc, apply_out, apply_err),
                f"promote apply failed (rc={apply_rc}): {bounded(apply_err or apply_out)}",
                {
                    "planHash": plan_hash,
                    "expectedDestinationHead": expected_head,
                    "idempotencyKey": idem_key,
                    "stdout": bounded(apply_out),
                    "stderr": bounded(apply_err),
                },
            )
        record = self.parse_json_output(apply_out, "promote apply", apply_err)
        if not isinstance(record, dict):
            raise CheckFailure(
                "missing_evidence",
                "promote apply JSON is not an object",
                {"stdout": bounded(apply_out)},
            )
        status = record.get("status")
        result = record.get("result") or {}
        result_revision = record.get("resultRevision") or ""
        evidence = {
            "source": f"{pipeline_name}@master",
            "destination": f"{pipeline_name}@production",
            "planHash": plan_hash,
            "applyable": True,
            "expectedDestinationHead": expected_head,
            "status": status,
            "resultRevision": result_revision,
            "branchMoved": bool(result.get("branchMoved")),
            "idempotencyKey": idem_key,
            "replayed": record.get("replayed", False),
        }
        if status != "completed":
            raise CheckFailure(
                "failed",
                f"promotion status is {status!r}, want completed",
                evidence,
            )
        if not result_revision:
            raise CheckFailure(
                "missing_evidence",
                "promotion record is missing resultRevision",
                evidence,
            )
        if result_revision != source_head:
            raise CheckFailure(
                "failed",
                f"promotion resultRevision={result_revision!r}, want source commit {source_head!r}",
                evidence,
            )
        new_head = self.branch_map(pipeline_name).get("production") or ""
        evidence["destinationHead"] = new_head
        if new_head != result_revision:
            raise CheckFailure(
                "failed",
                f"{pipeline_name}@production head is {new_head!r}, want {result_revision!r}",
                evidence,
            )
        return evidence, True

    def execute_step(self, fn, *args):
        t0 = time.monotonic()
        try:
            evidence, result = fn(*args)
            return {
                "status": "passed",
                "reason": None,
                "evidence": evidence or {},
                "durationMs": elapsed_ms(t0),
                "result": result,
            }
        except CheckFailure as exc:
            return {
                "status": exc.status,
                "reason": exc.reason,
                "evidence": exc.evidence,
                "durationMs": elapsed_ms(t0),
                "result": None,
            }
        except Exception as exc:  # harness bug or unexpected I/O failure
            return {
                "status": "failed",
                "reason": f"unexpected harness error: {type(exc).__name__}: {exc}",
                "evidence": {},
                "durationMs": elapsed_ms(t0),
                "result": None,
            }

    def run_cycle(self, index, attempt):
        started_iso = now_iso()
        t0 = time.monotonic()
        ctx = {
            "cycle": index,
            "attempt": attempt,
            "workdir": os.path.join(self.work_dir, f"cycle-{index}-attempt-{attempt}"),
        }
        os.makedirs(ctx["workdir"], exist_ok=True)
        checks = {name: empty_check() for name in CHECK_NAMES}
        durations = {key: 0 for key in DURATION_KEYS}

        source = self.execute_step(self.do_source_commit, ctx)
        durations["sourceRepoCommitMs"] = source["durationMs"]
        if source["status"] == "passed":
            pipeline_job = self.execute_step(self.do_pipeline_job, ctx)
            durations["pipelineJobMs"] = pipeline_job["durationMs"]
        else:
            pipeline_job = not_run_outcome("source repo/commit step did not pass")
        if source["status"] == "passed" and pipeline_job["status"] == "passed":
            jobs_outcome = {
                "status": "passed",
                "reason": None,
                "evidence": {
                    "sourceRepoCommit": source["evidence"],
                    "pipelineJob": pipeline_job["evidence"],
                },
                "durationMs": source["durationMs"] + pipeline_job["durationMs"],
            }
        elif source["status"] != "passed":
            jobs_outcome = {
                "status": source["status"],
                "reason": f"source repo/commit step: {source['reason']}",
                "evidence": {
                    "sourceRepoCommit": source["evidence"],
                    "pipelineJob": pipeline_job["evidence"],
                },
                "durationMs": source["durationMs"] + pipeline_job["durationMs"],
            }
        else:
            jobs_outcome = {
                "status": pipeline_job["status"],
                "reason": f"pipeline/job step: {pipeline_job['reason']}",
                "evidence": {
                    "sourceRepoCommit": source["evidence"],
                    "pipelineJob": pipeline_job["evidence"],
                },
                "durationMs": source["durationMs"] + pipeline_job["durationMs"],
            }
        checks["jobs"] = make_check(jobs_outcome)

        if ctx.get("pipeline_name") and ctx.get("commit"):
            quality = self.execute_step(self.do_quality, ctx)
        else:
            quality = not_run_outcome("pipeline job prerequisites did not complete")
        checks["quality"] = make_check(quality)
        durations["qualityCheckMs"] = quality["durationMs"]

        if jobs_outcome["status"] == "passed":
            restart = self.execute_step(self.do_restart, ctx)
        else:
            restart = not_run_outcome("jobs check did not pass")
        checks["daemonRestarts"] = make_check(restart)
        durations["daemonRestartMs"] = restart["durationMs"]

        if jobs_outcome["status"] == "passed" and self.daemon_alive():
            retention = self.execute_step(self.do_retention, ctx)
        else:
            retention = not_run_outcome(
                "jobs check did not pass or daemon is not running"
            )
        checks["retention"] = make_check(retention)
        durations["retentionMs"] = retention["durationMs"]

        if jobs_outcome["status"] == "passed" and self.daemon_alive():
            backup = self.execute_step(self.do_backup, ctx)
        else:
            backup = not_run_outcome(
                "jobs check did not pass or daemon is not running"
            )
        checks["backups"] = make_check(backup)
        durations["backupMs"] = backup["durationMs"]

        if (
            jobs_outcome["status"] == "passed"
            and restart["status"] == "passed"
            and self.daemon_alive()
        ):
            promotion = self.execute_step(self.do_promotion, ctx)
        else:
            promotion = not_run_outcome(
                "jobs/restart checks did not pass or daemon is not running"
            )
        checks["promotion"] = make_check(promotion)
        durations["promotionMs"] = promotion["durationMs"]

        total_ms = elapsed_ms(t0)
        durations["totalMs"] = total_ms
        status = aggregate_cycle_status(checks)
        record = {
            "cycle": index,
            "attempt": attempt,
            "status": status,
            "startedAt": started_iso,
            "finishedAt": now_iso(),
            "durationMs": total_ms,
            "durationsMs": durations,
            "checks": checks,
        }
        return record

    def apply_cycle_record(self, record):
        cp = self.checkpoint
        cycles = [c for c in cp.get("cycles", []) if c.get("cycle") != record["cycle"]]
        cycles.append(record)
        cycles.sort(key=lambda c: c.get("cycle", 0))
        cp["cycles"] = cycles
        cp["cycleCounts"] = self.counts(cycles, cp["options"]["cycles"])
        cp["updatedAt"] = now_iso()
        self.save_checkpoint()

    def next_cycle_index(self):
        existing = {
            c.get("cycle"): c for c in self.checkpoint.get("cycles", []) if isinstance(c, dict)
        }
        index = 1
        while True:
            record = existing.get(index)
            if record is not None and record.get("status") == "succeeded":
                index += 1
                continue
            return index, record

    def run(self):
        args = self.args
        if args.resume:
            stored = load_json_file(self.checkpoint_path, "checkpoint")
            stored_opts = stored.get("options") or {}
            cycles_target = (
                args.cycles if args.cycles is not None else stored_opts.get("cycles")
            )
            interval_str = (
                args.interval if args.interval is not None else stored_opts.get("interval")
            )
            duration_str = (
                args.duration
                if args.duration is not None
                else stored_opts.get("duration")
            )
            if cycles_target is None:
                raise HarnessError("checkpoint options are missing cycles")
            interval_seconds = parse_duration_seconds(interval_str, "--interval")
            duration_seconds = (
                parse_duration_seconds(duration_str, "--duration")
                if duration_str is not None
                else None
            )
        else:
            interval_str = args.interval if args.interval is not None else "0s"
            duration_str = args.duration
            interval_seconds = parse_duration_seconds(interval_str, "--interval")
            duration_seconds = (
                parse_duration_seconds(duration_str, "--duration")
                if duration_str is not None
                else None
            )
            if args.cycles is not None:
                cycles_target = args.cycles
            elif duration_str is not None:
                cycles_target = 0
            else:
                cycles_target = 1
        if cycles_target is None or not isinstance(cycles_target, int) or cycles_target < 0:
            raise HarnessError("--cycles must be a non-negative integer")
        if interval_seconds < 0:
            raise HarnessError("--interval must not be negative")
        if duration_seconds is not None and duration_seconds < 0:
            raise HarnessError("--duration must not be negative")
        if cycles_target == 0 and duration_seconds is None:
            raise HarnessError("--cycles 0 requires --duration to bound the campaign")
        effective_options = {
            "cycles": cycles_target,
            "interval": interval_str,
            "intervalSeconds": interval_seconds,
            "duration": duration_str,
            "durationSeconds": duration_seconds,
        }
        self.checkpoint = self.load_or_init_checkpoint(effective_options)
        cp = self.checkpoint
        run_started = now_iso()
        skipped_count = sum(
            1 for c in cp.get("cycles", []) if c.get("status") == "succeeded"
        )
        executed = 0
        stop_status = None
        stop_reason = None
        try:
            self.start_daemon()
            while True:
                completed = sum(
                    1 for c in cp.get("cycles", []) if c.get("status") == "succeeded"
                )
                if cycles_target > 0 and completed >= cycles_target:
                    stop_status = "completed"
                    stop_reason = "cycle_target_reached"
                    break
                if duration_seconds is not None:
                    elapsed = time.time() - parse_iso(cp["startedAt"])
                    if elapsed >= duration_seconds:
                        stop_status = "stopped_by_duration"
                        stop_reason = "duration_bound_reached"
                        break
                index, previous = self.next_cycle_index()
                attempt = int(previous.get("attempt", 1)) + 1 if previous else 1
                record = self.run_cycle(index, attempt)
                self.apply_cycle_record(record)
                executed += 1
                if record["status"] != "succeeded":
                    stop_status = "failed"
                    stop_reason = f"cycle_{record['status']}"
                    break
                completed = sum(
                    1
                    for c in cp.get("cycles", [])
                    if c.get("status") == "succeeded"
                )
                if cycles_target > 0 and completed >= cycles_target:
                    continue
                if duration_seconds is not None:
                    elapsed = time.time() - parse_iso(cp["startedAt"])
                    if elapsed >= duration_seconds:
                        continue
                if interval_seconds > 0:
                    sleep_for = interval_seconds
                    if duration_seconds is not None:
                        remaining = duration_seconds - (
                            time.time() - parse_iso(cp["startedAt"])
                        )
                        if remaining <= 0:
                            continue
                        sleep_for = min(sleep_for, remaining)
                    time.sleep(sleep_for)
        except Terminated as exc:
            stop_status = "interrupted"
            stop_reason = f"signal_{exc.signum}"
            signal_code = 128 + exc.signum
        except CheckFailure as exc:
            stop_status = "failed"
            stop_reason = f"harness_error: {bounded(exc.reason)}"
            signal_code = 1
        except (HarnessError, OSError) as exc:
            stop_status = "failed"
            stop_reason = f"harness_error: {bounded(str(exc))}"
            signal_code = 1
        else:
            signal_code = 0
        if stop_status is None:
            stop_status = "failed"
            stop_reason = "harness_error: no stop status recorded"
            signal_code = 1
        finished = now_iso()
        cp["status"] = stop_status
        cp["stopReason"] = stop_reason
        cp["finishedAt"] = finished
        cp["updatedAt"] = finished
        cp["cycleCounts"] = self.counts(cp.get("cycles", []), cycles_target)
        run_entry = {
            "run": len(cp.get("runs", [])) + 1,
            "startedAt": run_started,
            "finishedAt": finished,
            "resumed": bool(args.resume),
            "cyclesExecuted": executed,
            "cyclesSkipped": skipped_count,
            "status": stop_status,
            "stopReason": stop_reason,
        }
        cp.setdefault("runs", []).append(run_entry)
        cp["checks"] = aggregate_checks(cp.get("cycles", []))
        self.save_checkpoint()
        report = self.write_report()
        summary = report["summary"]["status"]
        print(
            f"sustained-workload: campaign {self.campaign_id} {stop_status} "
            f"({stop_reason}); cycles completed={cp['cycleCounts']['completed']} "
            f"target={cycles_target}; summary={summary}",
            file=sys.stderr,
        )
        report_dest = "stdout" if self.report_path == "-" else self.report_path
        print(f"sustained-workload: report written to {report_dest}", file=sys.stderr)
        if signal_code != 0:
            raise SystemExit(signal_code)
        if stop_status == "failed":
            raise SystemExit(1)
        return 0


def parse_args(argv):
    parser = argparse.ArgumentParser(
        prog="scripts/sustained-workload.sh",
        description=(
            "Bounded, resumable multi-day sustained workload qualification harness "
            "for sandman using an isolated loopback daemon and state directory."
        ),
        epilog=(
            "Environment: SANDMAN_BIN or SANDMAN_CLI overrides the sandman binary "
            "(default: sandman from PATH). The harness never builds a binary and "
            "never contacts Kubernetes, production hosts, or external networks."
        ),
    )
    parser.add_argument(
        "--cycles",
        type=int,
        default=None,
        metavar="N",
        help="total cycle target for the campaign (default: 1, or 0 unbounded when --duration is set; 0 requires --duration)",
    )
    parser.add_argument(
        "--interval",
        default=None,
        metavar="DURATION",
        help="delay between cycles as a Go duration (default on a new campaign: 0s)",
    )
    parser.add_argument(
        "--duration",
        default=None,
        metavar="DURATION",
        help="bounded campaign wall-clock limit from campaign start as a Go duration (for example 72h); 0 stops before the first cycle",
    )
    parser.add_argument(
        "--state-dir",
        default=None,
        metavar="DIR",
        help="campaign state directory (default: a temporary directory removed on exit)",
    )
    parser.add_argument(
        "--checkpoint",
        default=None,
        metavar="FILE",
        help="checkpoint JSON path (default: <state-dir>/checkpoint.json)",
    )
    parser.add_argument(
        "--resume",
        action="store_true",
        help="resume from an existing checkpoint, skipping already completed cycles",
    )
    parser.add_argument(
        "--report",
        default=None,
        metavar="FILE",
        help="report JSON path (default: <state-dir>/report.json with --state-dir, otherwise stdout; '-' writes to stdout)",
    )
    parser.add_argument(
        "--keep-state",
        action="store_true",
        help="keep a temporary state directory instead of removing it on exit",
    )
    return parser.parse_args(argv)


def main(argv):
    args = parse_args(argv)
    if args.cycles is not None and args.cycles < 0:
        die("--cycles must be a non-negative integer")
    # Validate durations before creating any state directory.
    for flag, value in (("--interval", args.interval), ("--duration", args.duration)):
        if value is not None:
            try:
                parse_duration_seconds(value, flag)
            except HarnessError as exc:
                die(str(exc))

    try:
        bin_path = resolve_binary()
    except HarnessError as exc:
        die(str(exc))

    temp_state = False
    state_dir = None
    campaign = None
    try:
        if args.state_dir:
            state_dir = os.path.abspath(os.path.expanduser(args.state_dir))
        else:
            base_tmp = os.environ.get("TMPDIR") or "/tmp"
            state_dir = tempfile.mkdtemp(
                prefix="sandman-sustained-workload.", dir=base_tmp
            )
            temp_state = True

        if args.checkpoint == "-":
            raise HarnessError("--checkpoint must be a file path, not '-'")
        if args.checkpoint:
            checkpoint_path = os.path.abspath(os.path.expanduser(args.checkpoint))
        else:
            checkpoint_path = os.path.join(state_dir, "checkpoint.json")
        if args.report == "-":
            report_path = "-"
        elif args.report:
            report_path = os.path.abspath(os.path.expanduser(args.report))
        elif temp_state:
            # A temporary state directory is removed on exit; emit the report
            # to stdout by default so it is not silently deleted with state.
            report_path = "-"
        else:
            report_path = os.path.join(state_dir, "report.json")
        # Preflight checkpoint presence before creating files under the state
        # directory so invalid resume/new invocations do not leave artifacts.
        if args.resume:
            if not os.path.isfile(checkpoint_path):
                raise HarnessError(f"checkpoint not found: {checkpoint_path}")
        elif os.path.exists(checkpoint_path):
            raise HarnessError(
                f"checkpoint already exists: {checkpoint_path}; "
                "pass --resume to continue it, or choose a new --checkpoint/--state-dir"
            )
        os.makedirs(state_dir, exist_ok=True)
        if report_path != "-":
            os.makedirs(os.path.dirname(report_path) or ".", exist_ok=True)
        os.makedirs(os.path.dirname(checkpoint_path) or ".", exist_ok=True)

        def _handler(signum, _frame):
            raise Terminated(signum)

        previous_handlers = {}
        for sig in (signal.SIGINT, signal.SIGTERM):
            previous_handlers[sig] = signal.getsignal(sig)
            signal.signal(sig, _handler)
        try:
            campaign = Campaign(
                args, bin_path, state_dir, temp_state, checkpoint_path, report_path
            )
            return campaign.run()
        finally:
            if campaign is not None:
                campaign.cleanup()
            else:
                if temp_state and state_dir and not args.keep_state:
                    shutil.rmtree(state_dir, ignore_errors=True)
            for sig, handler in previous_handlers.items():
                signal.signal(sig, handler)
    except HarnessError as exc:
        if campaign is None and temp_state and state_dir and not args.keep_state:
            shutil.rmtree(state_dir, ignore_errors=True)
        die(str(exc))


if __name__ == "__main__":
    try:
        raise SystemExit(main(sys.argv[1:]))
    except HarnessError as exc:
        die(str(exc))
PY
