#!/usr/bin/env bash
# Deterministic offline self-test for scripts/compat-matrix.sh.
#
# Generates fake v0.3.30/v0.3.31 release assets (small Python stub binaries)
# and matching pinned fixtures in a temp directory, serves them through
# file:// URLs (no external network), and runs the full harness:
#   - download + .sha256 + pinned fixture verification lifecycle
#   - isolated previous/current daemon and worker startup and teardown
#   - all CLI/daemon, previous/current worker registration, negotiation,
#     placement/execution, drain/cancel/retry rolling upgrade, state/backup
#     upgrade, and current->previous rollback matrix cases, including
#     pass/fail/unsupported outcome recording, timing metrics, and per-step
#     command output capture
#   - cache hit reverification and tampered-asset rejection
#
# Requires bash, curl, sha256sum/shasum, and python3 (for the stub binaries and
# JSON assertions). This self-test never downloads real releases.
set -euo pipefail

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
harness="$repo_root/scripts/compat-matrix.sh"
[ -x "$harness" ] || { echo "compat-matrix-test: missing $harness" >&2; exit 1; }
command -v python3 >/dev/null 2>&1 || { echo "compat-matrix-test: python3 is required" >&2; exit 1; }
for tool in curl awk sed grep tr wc; do
  command -v "$tool" >/dev/null 2>&1 || { echo "compat-matrix-test: missing $tool" >&2; exit 1; }
done

# Fast deterministic release-discovery, scenario-selection, verified-
# combinations report, release-staging, workflow-config, and extracted
# compatibility-library seam self-tests run before the full lifecycle matrix
# so regressions fail immediately.
"$repo_root/scripts/compat-matrix-lib-test.sh"
"$repo_root/scripts/compat-matrix-lib-components-test.sh"
"$repo_root/scripts/compat-matrix-select-test.sh"
"$repo_root/scripts/compat-verified-combinations-test.sh"

work=$(mktemp -d "${TMPDIR:-/tmp}/sandman-compat-test.XXXXXX")
trap 'rm -rf "$work"' EXIT
rel="$work/releases"
fix="$work/fixtures"
mkdir -p "$rel/v0.3.30" "$rel/v0.3.31" "$fix"

cat > "$work/fake-sandman.py" <<'PY'
#!/usr/bin/env python3
import base64
import hashlib
import io
import json
import os
import re
import signal
import sys
import tarfile
import tempfile
import time
import threading
import urllib.error
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

m = re.search(r'/(v\d+\.\d+\.\d+)/', os.path.realpath(sys.argv[0]))
VERSION = m.group(1)[1:] if m else "0.0.0"

def vt(v):
    try:
        return tuple(int(x) for x in v.split('.'))
    except Exception:
        return (0, 0, 0)

SUPPORTS_OVERRIDE = vt(VERSION) >= (0, 3, 31)
DAEMON_CAPS = [
    "streamInputs", "inputCache", "execStream", "serviceStream",
    "hostCacheReport", "hostDrain", "workerToken", "backupSchedules",
    "workerDrain", "backfillChunking",
]
KNOWN_WORKER_CAPS = [
    "streamInputs", "inputCache", "execStream", "serviceStream",
    "hostCacheReport", "hostDrain", "workerToken",
]
WORKER_CAPS = [
    "streamInputs", "inputCache", "execStream", "serviceStream",
    "hostCacheReport", "workerToken",
]
TERMINAL = {"success", "failure", "killed", "skipped"}
METADATA_FAMILIES = {
    "artifacts": 1, "audit": 1, "backfills": 2, "dedup": 1, "deliveries": 1,
    "health": 1, "indexes": 1, "jobs": 1, "journal": 1, "logs": 1,
    "peers": 1, "pipelines": 1, "recovery": 1, "registry": 1,
    "replay-dedup": 1, "secrets": 1, "spout": 1, "store": 1,
    "transactions": 1, "triggers": 2,
}

def die(msg, rc=1):
    sys.stderr.write("sandman: " + msg + "\n")
    sys.exit(rc)

def parse_global(argv):
    addr = "127.0.0.1:4242"
    if len(argv) >= 2 and argv[0] in ("-addr", "--addr"):
        addr = argv[1]
        argv = argv[2:]
    return addr, argv

def http_call(addr, method, path, body=None, headers=None):
    url = "http://" + addr + path
    raw = isinstance(body, (bytes, bytearray))
    data = bytes(body) if raw else (json.dumps(body).encode() if body is not None else None)
    hdrs = {"Content-Type": "application/octet-stream" if raw else "application/json"}
    if headers:
        hdrs.update(headers)
    req = urllib.request.Request(url, data=data, method=method, headers=hdrs)
    try:
        with urllib.request.urlopen(req, timeout=15) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()
    except Exception as e:
        return 0, str(e).encode()

def http_json(addr, method, path, body=None, verb="request"):
    status, data = http_call(addr, method, path, body)
    if status == 0:
        die("%s: %s (daemon not reachable at %s — is it running?)" % (verb, data.decode(errors="replace"), addr), 1)
    if status >= 400:
        msg = data.decode(errors="replace").strip()
        try:
            obj = json.loads(msg)
            if isinstance(obj, dict) and obj.get("error"):
                msg = obj["error"]
        except Exception:
            pass
        if status == 404:
            die("%s: %s (404)" % (verb, msg), 1)
        die("%s: %s (%d)" % (verb, msg, status), 1)
    if not data:
        return {}
    return json.loads(data.decode())

def now_rfc():
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())

def load_state(state_dir):
    path = os.path.join(state_dir, "compat-state.json")
    if os.path.exists(path):
        try:
            with open(path) as f:
                st = json.load(f)
        except Exception:
            st = {}
    else:
        st = {}
    st.setdefault("repos", {})
    st.setdefault("commits", {})
    st.setdefault("tags", {})
    st.setdefault("secrets", {})
    st.setdefault("pipelines", {})
    st.setdefault("jobs", [])
    st.setdefault("counter", 0)
    st.setdefault("jobseq", 0)
    return st

def save_state(state_dir, state):
    os.makedirs(state_dir, exist_ok=True)
    path = os.path.join(state_dir, "compat-state.json")
    tmp = path + ".tmp"
    with open(tmp, "w") as f:
        json.dump(state, f, indent=2, sort_keys=True)
    os.replace(tmp, path)

def init_metadata(state_dir):
    mdir = os.path.join(state_dir, "metadata")
    path = os.path.join(mdir, "versions.json")
    if os.path.exists(path):
        try:
            with open(path) as f:
                doc = json.load(f)
        except Exception as e:
            sys.stderr.write("sandmand: metadata migration: corrupt registry: %s\n" % e)
            sys.exit(1)
        for fam, info in (doc.get("families") or {}).items():
            try:
                ver = int(info.get("version", 0))
            except Exception:
                ver = 0
            supported = METADATA_FAMILIES.get(fam, 0)
            if fam not in METADATA_FAMILIES or ver > supported:
                sys.stderr.write('sandmand: metadata migration: metadata written by a newer sandman release: metadata family "%s" version %d is newer than supported version %d\n' % (fam, ver, supported))
                sys.exit(1)
        return
    os.makedirs(mdir, exist_ok=True)
    families = {}
    for fam, ver in METADATA_FAMILIES.items():
        families[fam] = {"version": ver, "lastMigration": fam + "-v%d-baseline" % ver, "migratedAt": now_rfc()}
    doc = {"format": "sandman-metadata", "formatVersion": 1, "updatedAt": now_rfc(), "families": families}
    tmp = path + ".tmp"
    with open(tmp, "w") as f:
        json.dump(doc, f, indent=2, sort_keys=True)
    os.replace(tmp, path)

def parse_version(v):
    v = (v or "").lstrip("v")
    parts = v.split(".")
    try:
        nums = [int(x) for x in parts[:3] if x != ""]
    except Exception:
        return None
    if not nums:
        return None
    while len(nums) < 3:
        nums.append(0)
    return tuple(nums)

# ---- daemon ---------------------------------------------------------------

def run_daemon(argv):
    state_dir = "/tmp/sandman-fake-state"
    host = "127.0.0.1"
    port = 4242
    name = "compat"
    i = 0
    while i < len(argv):
        a = argv[i]
        if a in ("-state", "-port", "-bind", "-name", "-runner", "-job-retention",
                 "-job-view-retention", "-shutdown-policy", "-shutdown-timeout",
                 "-auth-user", "-auth-password", "-auth-password-file", "-context-pack"):
            if i + 1 >= len(argv):
                die("daemon: flag %s needs a value" % a, 2)
            val = argv[i + 1]
            if a == "-state":
                state_dir = val
            elif a == "-port":
                port = int(val)
            elif a == "-bind":
                host = val
            elif a == "-name":
                name = val
            i += 2
        elif a == "-no-mdns":
            i += 1
        elif a in ("-h", "--help"):
            print("Usage of daemon: fake")
            return
        else:
            die("daemon: unknown flag: %s" % a, 2)
    os.makedirs(state_dir, exist_ok=True)
    init_metadata(state_dir)
    state = load_state(state_dir)
    lock = threading.RLock()
    hosts = {}
    drains = {}
    leases = {}
    job_hosts = {}
    job_timers = {}
    tick = [0]

    def next_id():
        state["counter"] += 1
        return "%016x" % state["counter"]

    def new_commit(repo, branch, files=None, finished=False):
        cid = next_id()
        rec = {"id": cid, "repo": repo, "branch": branch, "files": files or {}, "finished": finished}
        state["commits"][cid] = rec
        state["repos"].setdefault(repo, {"name": repo, "branches": {}, "commits": []})
        state["repos"][repo]["commits"].append(cid)
        return rec

    def branch_head(repo, branch):
        r = state["repos"].get(repo)
        if not r:
            return None
        return r["branches"].get(branch)

    def repo_json(repo):
        r = state["repos"][repo]
        size = 0
        for b, head in r["branches"].items():
            rec = state["commits"].get(head)
            if rec:
                for v in rec["files"].values():
                    try:
                        size += len(base64.b64decode(v))
                    except Exception:
                        size += len(v)
        return {"name": repo, "sizeBytes": size, "branches": sorted(r["branches"].keys())}

    def send_json(h, code, obj):
        body = json.dumps(obj, separators=(",", ":")).encode()
        h.send_response(code)
        h.send_header("Content-Type", "application/json")
        h.send_header("Content-Length", str(len(body)))
        h.end_headers()
        h.wfile.write(body)

    def send_raw(h, code, body, ctype="application/octet-stream"):
        h.send_response(code)
        h.send_header("Content-Type", ctype)
        h.send_header("Content-Length", str(len(body)))
        h.end_headers()
        h.wfile.write(body)

    def host_view(hrec):
        view = {
            "name": hrec["name"], "addr": hrec["addr"],
            "labels": list(hrec.get("labels", [])), "gpus": hrec.get("gpus", []),
            "seen": hrec.get("seen", now_rfc()),
            "streamInputs": bool(hrec.get("streamInputs", False)),
            "compatible": bool(hrec.get("compatible", True)),
        }
        if hrec.get("version"):
            view["version"] = hrec["version"]
        if hrec.get("protocol"):
            view["protocol"] = hrec["protocol"]
        if hrec.get("capabilities"):
            view["capabilities"] = list(hrec["capabilities"])
        if hrec.get("legacyProtocol"):
            view["legacyProtocol"] = True
        if hrec.get("compatibilityWarning"):
            view["compatibilityWarning"] = hrec["compatibilityWarning"]
        st = drains.get(hrec["name"])
        if st:
            view["drained"] = True
            if st.get("reason"):
                view["drainReason"] = st["reason"]
            if st.get("policy"):
                view["drainCancelPolicy"] = st["policy"]
            if st.get("cancelledJobs"):
                view["drainCancelledJobs"] = list(st["cancelledJobs"])
        return view

    def leases_for(hostname):
        out = []
        for jid, hname in leases.items():
            if hname != hostname:
                continue
            job = next((j for j in state["jobs"] if j.get("id") == jid), None)
            out.append({"jobId": jid, "pipeline": job.get("pipeline", "") if job else "", "acquiredAt": job.get("started", now_rfc()) if job else now_rfc()})
        return out

    def drain_host_status(hostname):
        hrec = hosts.get(hostname)
        st = drains.get(hostname)
        lse = leases_for(hostname)
        drained = bool(st or (hrec and hrec.get("drained")))
        in_flight = len(set(l["jobId"] for l in lse if l.get("jobId")))
        lease_count = len(lse)
        state_val = "active"
        if drained:
            state_val = "draining" if (in_flight > 0 or lease_count > 0) else "drained"
        out = {
            "name": hostname, "registered": hrec is not None,
            "live": hrec is not None, "drained": drained, "state": state_val,
            "labels": list(hrec.get("labels", [])) if hrec else [],
            "gpuCount": len(hrec.get("gpus", [])) if hrec else 0,
            "inFlight": in_flight, "leaseCount": lease_count, "leases": lse,
            "waitingJobs": 0, "schedulable": bool(hrec is not None and not drained),
        }
        if st:
            if st.get("drainedAt"):
                out["drainedAt"] = st["drainedAt"]
            if st.get("reason"):
                out["reason"] = st["reason"]
            if st.get("timeout"):
                out["timeout"] = st["timeout"]
            if st.get("policy"):
                out["cancelPolicy"] = st["policy"]
            if st.get("cancelledAt"):
                out["cancelledAt"] = st["cancelledAt"]
            if st.get("cancelledJobs"):
                out["cancelledJobs"] = list(st["cancelledJobs"])
        return out

    def drain_status_doc():
        names = sorted(set(hosts.keys()) | set(drains.keys()) | set(leases.values()))
        hlist = [drain_host_status(n) for n in names]
        return {
            "schemaVersion": 1, "generatedAt": now_rfc(),
            "registeredHosts": len(hosts),
            "drainedHosts": sum(1 for h in hlist if h["drained"]),
            "drainingHosts": sum(1 for h in hlist if h["state"] == "draining"),
            "inFlightJobs": len(set(leases.keys())),
            "leaseCount": len(leases),
            "queue": {"queued": 0, "unplaced": 0, "waitingOnDrained": 0, "jobs": []},
            "hosts": hlist,
        }

    def input_head(spec):
        inp = spec.get("input") or {}
        repo = inp.get("repo") or inp.get("name") or ""
        branch = inp.get("branch") or "master"
        if repo in state["repos"]:
            return state["repos"][repo]["branches"].get(branch)
        return None

    def find_job(jid):
        for j in state["jobs"]:
            if j.get("id") == jid:
                return j
        return None

    def complete_job_locked(job, spec):
        if job.get("state") != "running":
            return
        jid = job["id"]
        head = (job.get("inputCommits") or [None])[0]
        out_repo = job["pipeline"]
        inp = spec.get("input") or {}
        in_repo = inp.get("repo") or inp.get("name") or ""
        branch = inp.get("branch") or "master"
        if head is None:
            head = branch_head(in_repo, branch) if in_repo else None
        files = {}
        if head and head in state["commits"]:
            files = dict(state["commits"][head]["files"])
        out_branch = spec.get("outputBranch") or "master"
        rec = new_commit(out_repo, out_branch, files=files, finished=True)
        state["repos"][out_repo]["branches"][out_branch] = rec["id"]
        job["state"] = "success"
        job["outputCommit"] = rec["id"]
        job["finished"] = now_rfc()
        job["processed"] = 1 if files else 0
        for k in list(leases):
            if k == jid:
                del leases[k]

    def job_complete_cb(jid, spec):
        with lock:
            job = find_job(jid)
            if not job or job.get("state") != "running":
                return
            complete_job_locked(job, spec)
            save_state(state_dir, state)

    def create_job_locked(spec, head=None, explicit_run=False):
        state["jobseq"] = int(state.get("jobseq", 0)) + 1
        jid = "job-%016x" % state["jobseq"]
        if head is None:
            head = input_head(spec)
        placement = spec.get("placement") or ""
        chosen = None
        if placement:
            for hname in sorted(hosts):
                hrec = hosts[hname]
                if placement in hrec.get("labels", []) and hname not in drains:
                    chosen = hname
                    break
        tr = spec.get("transform") or {}
        cmd = tr.get("cmd") or []
        cmdstr = " ".join(cmd) if isinstance(cmd, list) else str(cmd)
        slow = None
        sm = re.search(r'sleep\s+([0-9]+)', cmdstr)
        if sm:
            n = int(sm.group(1))
            slow = 5.0 if n >= 10 else min(float(n), 1.0)
        job = {
            "id": jid, "pipeline": spec.get("name", ""), "state": "running",
            "started": now_rfc(), "processed": 0,
        }
        if head:
            job["inputCommits"] = [head]
        state["jobs"].append(job)
        if chosen:
            job_hosts[jid] = chosen
        if slow is not None:
            job["state"] = "running"
            if chosen:
                leases[jid] = chosen
            timer = threading.Timer(slow, job_complete_cb, args=(jid, dict(spec)))
            timer.daemon = True
            job_timers[jid] = timer
            timer.start()
        else:
            complete_job_locked(job, spec)
        return job

    def cancel_jobs_on_host(hostname):
        cancelled = []
        for jid, hname in list(leases.items()):
            if hname != hostname:
                continue
            job = find_job(jid)
            if not job or job.get("state") in TERMINAL:
                continue
            job["state"] = "killed"
            job["reason"] = "job cancelled"
            job["finished"] = now_rfc()
            cancelled.append(jid)
            leases.pop(jid, None)
            tmr = job_timers.pop(jid, None)
            if tmr:
                tmr.cancel()
        return sorted(cancelled)

    def build_backup_bytes():
        entries = []
        buf = io.BytesIO()
        with tarfile.open(fileobj=buf, mode="w:gz") as tar:
            def add_bytes(rel, data):
                info = tarfile.TarInfo(rel)
                info.size = len(data)
                info.mtime = int(time.time())
                tar.addfile(info, io.BytesIO(data))
                entries.append({"path": rel, "size": len(data), "sha256": hashlib.sha256(data).hexdigest()})
            add_bytes("compat-state.json", json.dumps(state, indent=2, sort_keys=True).encode())
            vpath = os.path.join(state_dir, "metadata", "versions.json")
            if os.path.exists(vpath):
                add_bytes("metadata/versions.json", open(vpath, "rb").read())
            manifest = {
                "format": "sandman-backup", "version": 1,
                "created_at": now_rfc(),
                "state": list(METADATA_FAMILIES.keys()),
                "excluded": ["secrets", "jobs/*/secrets"],
                "entries": entries + [{"path": "manifest.json", "size": 0, "sha256": ""}],
            }
            add_bytes("manifest.json", json.dumps(manifest, indent=2, sort_keys=True).encode())
        return buf.getvalue()

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            return
        def body(self):
            n = int(self.headers.get("Content-Length", "0") or "0")
            return self.rfile.read(n) if n else b""
        def do_GET(self): self.dispatch("GET")
        def do_POST(self): self.dispatch("POST")
        def do_PUT(self): self.dispatch("PUT")
        def do_DELETE(self): self.dispatch("DELETE")

        def dispatch(self, method):
            u = urllib.parse.urlparse(self.path)
            parts = [urllib.parse.unquote(p) for p in u.path.split("/") if p]
            body = self.body() if method in ("POST", "PUT") else b""
            with lock:
                self.route(method, parts, body)
                save_state(state_dir, state)

        def route(self, method, parts, body):
            if len(parts) >= 3 and parts[0] == "api" and parts[1] == "v1":
                sub = parts[2:]
            else:
                return send_json(self, 404, {"error": "not found"})
            if method == "GET" and sub == ["version"]:
                return send_json(self, 200, {"version": VERSION})
            if method == "GET" and sub == ["capabilities"]:
                return send_json(self, 200, {
                    "schemaVersion": 1, "daemonVersion": VERSION, "protocol": 1,
                    "minWorkerProtocol": 1, "maxWorkerProtocol": 1,
                    "capabilities": DAEMON_CAPS,
                    "knownWorkerCapabilities": KNOWN_WORKER_CAPS,
                    "supportedProtocolVersions": [1],
                })
            if sub == ["hosts"] and method == "POST":
                try:
                    req = json.loads(body.decode() or "{}")
                except Exception:
                    return send_json(self, 400, {"error": "invalid request body"})
                hname = req.get("name") or ""
                if not hname:
                    return send_json(self, 400, {"error": "host name is required"})
                protocol = req.get("protocol")
                version = req.get("version") or ""
                caps = req.get("capabilities") or []
                legacy = False
                warning = ""
                if protocol is None:
                    protocol = 0
                if not isinstance(protocol, int) or protocol < 0 or protocol > 1:
                    return send_json(self, 426, {"error": "incompatible worker protocol: worker protocol %s is not supported by daemon protocol 1 (supported 1..1)" % protocol})
                if protocol == 0:
                    legacy = True
                    warning = "legacy worker protocol: registration omitted protocol/version/capabilities; supported with legacy inline input and no streaming/drain features advertised"
                else:
                    if version:
                        wv = parse_version(version)
                        dv = parse_version(VERSION)
                        if wv and dv and wv[0] != dv[0]:
                            return send_json(self, 426, {"error": "incompatible worker protocol: worker version %r has major %d, daemon version %r has major %d; upgrade the peer to a compatible major version" % (version, wv[0], VERSION, dv[0])})
                        if version != VERSION:
                            warning = 'worker version "%s" differs from daemon version "%s" (protocol 1 negotiated; capabilities are additive)' % (version, VERSION)
                    else:
                        warning = "worker protocol negotiated, but worker build version was omitted; version skew cannot be checked"
                hrec = {
                    "name": hname, "addr": req.get("addr") or "",
                    "labels": req.get("labels") or [], "gpus": req.get("gpus") or [],
                    "seen": now_rfc(),
                    "streamInputs": bool(req.get("streamInputs", False) or "streamInputs" in caps),
                    "version": version, "protocol": protocol, "capabilities": caps,
                    "legacyProtocol": legacy, "compatibilityWarning": warning,
                    "compatible": True,
                }
                hosts[hname] = hrec
                return send_json(self, 200, host_view(hrec))
            if sub == ["hosts"] and method == "GET":
                return send_json(self, 200, [host_view(hosts[n]) for n in sorted(hosts)])
            if sub == ["hosts", "drain"] and method == "GET":
                return send_json(self, 200, drain_status_doc())
            if len(sub) == 3 and sub[0] == "hosts" and sub[2] == "drain" and method == "POST":
                hname = sub[1]
                try:
                    req = json.loads(body.decode() or "{}")
                except Exception:
                    return send_json(self, 400, {"error": "invalid drain request body", "code": "worker_drain_invalid_request"})
                policy = req.get("cancelPolicy") or ""
                timeout = req.get("timeout") or ""
                cancel = bool(req.get("cancel", False))
                if cancel:
                    policy = "cancel"
                if not policy:
                    policy = "cancel" if timeout and timeout not in ("0s", "0") else "wait"
                st = drains.get(hname) or {}
                st["drainedAt"] = st.get("drainedAt") or now_rfc()
                st["policy"] = policy
                st["timeout"] = timeout if timeout else ""
                st["reason"] = req.get("reason") or ""
                drained = False
                immediate = policy == "cancel" and (cancel or not timeout or timeout in ("0s", "0"))
                if immediate and not st.get("cancelledAt"):
                    cancelled = cancel_jobs_on_host(hname)
                    st["cancelledAt"] = now_rfc()
                    st["cancelledJobs"] = cancelled
                    if drains.get(hname):
                        # append to prior cancellation history when re-draining
                        old = drains[hname].get("cancelledJobs") or []
                        merged = sorted(set(list(old) + cancelled))
                        st["cancelledJobs"] = merged
                drains[hname] = st
                return send_json(self, 200, {"schemaVersion": 1, "action": "drain", "host": drain_host_status(hname)})
            if len(sub) == 3 and sub[0] == "hosts" and sub[2] == "undrain" and method == "POST":
                hname = sub[1]
                drains.pop(hname, None)
                if hname not in hosts:
                    return send_json(self, 404, {"error": "host %r is not registered and has no drain state" % hname, "code": "worker_drain_host_not_found"})
                return send_json(self, 200, {"schemaVersion": 1, "action": "undrain", "host": drain_host_status(hname)})
            if len(sub) == 2 and sub[0] == "hosts" and method == "DELETE":
                hname = sub[1]
                hosts.pop(hname, None)
                return send_json(self, 200, {})
            if sub == ["pipelines"] and method == "POST":
                try:
                    spec = json.loads(body.decode() or "{}")
                except Exception:
                    return send_json(self, 400, {"error": "invalid pipeline request body"})
                pname = spec.get("name") or ""
                if not pname:
                    return send_json(self, 400, {"error": "pipeline must specify a name"})
                if spec.get("transform") is None:
                    return send_json(self, 400, {"error": "pipeline must specify a transform"})
                inp = spec.get("input") or {}
                in_repo = inp.get("repo") or ""
                if in_repo and in_repo not in state["repos"]:
                    return send_json(self, 404, {"error": 'input repo "%s" not found' % in_repo})
                state["pipelines"][pname] = spec
                head = input_head(spec)
                if head:
                    create_job_locked(spec, head)
                return send_json(self, 200, {})
            if sub == ["pipelines"] and method == "GET":
                return send_json(self, 200, [{"name": n, "state": "running", "version": 1} for n in sorted(state["pipelines"])])
            if len(sub) == 2 and sub[0] == "pipelines" and method == "GET":
                pname = sub[1]
                if pname not in state["pipelines"]:
                    return send_json(self, 404, {"error": 'pipeline "%s" not found' % pname})
                return send_json(self, 200, state["pipelines"][pname])
            if len(sub) == 3 and sub[0] == "pipelines" and sub[2] == "run" and method == "POST":
                pname = sub[1]
                spec = state["pipelines"].get(pname)
                if not spec:
                    return send_json(self, 404, {"error": 'pipeline "%s" not found' % pname})
                head = input_head(spec)
                if not head:
                    return send_json(self, 400, {"error": "pipeline has no input revision to run"})
                job = create_job_locked(spec, head, explicit_run=True)
                return send_json(self, 200, job)
            if sub == ["jobs"] and method == "GET":
                return send_json(self, 200, state["jobs"])
            if len(sub) == 2 and sub[0] == "jobs" and method == "GET":
                jid = sub[1]
                job = find_job(jid)
                if not job:
                    return send_json(self, 404, {"error": 'job "%s" not found: specify a Job or an OutputCommit' % jid})
                return send_json(self, 200, job)
            if len(sub) == 3 and sub[0] == "jobs" and sub[2] in ("cancel", "stop") and method == "POST":
                jid = sub[1]
                job = find_job(jid)
                if not job:
                    return send_json(self, 404, {"error": 'job "%s" not found' % jid})
                if job.get("state") not in TERMINAL:
                    job["state"] = "killed"
                    job["reason"] = "job cancelled"
                    job["finished"] = now_rfc()
                    leases.pop(jid, None)
                return send_json(self, 200, {"ok": True})
            if len(sub) == 3 and sub[0] == "explain" and sub[1] == "placement" and method == "GET":
                jid = sub[2]
                job = find_job(jid)
                if not job:
                    return send_json(self, 404, {"error": 'job "%s" not found' % jid, "code": "placement_job_not_found", "jobId": jid})
                chosen = job_hosts.get(jid)
                mode = "worker" if chosen else "local_default"
                return send_json(self, 200, {
                    "schemaVersion": 1, "jobId": jid, "pipeline": job.get("pipeline", ""),
                    "jobState": job.get("state", ""),
                    "worker": chosen or name,
                    "workerKind": "worker" if chosen else "daemon",
                    "placementDecision": {"schemaVersion": 1, "mode": mode, "chosen": {"host": chosen or name}},
                })
            if sub == ["repos"] and method == "POST":
                try:
                    rname = json.loads(body.decode())["name"]
                except Exception:
                    return send_json(self, 400, {"error": "invalid request"})
                if rname in state["repos"]:
                    return send_json(self, 409, {"error": "repo %r already exists" % rname})
                state["repos"][rname] = {"name": rname, "branches": {}, "commits": []}
                return send_json(self, 200, {"name": rname})
            if sub == ["repos"] and method == "GET":
                return send_json(self, 200, [repo_json(n) for n in sorted(state["repos"])])
            if len(sub) == 2 and sub[0] == "repos" and method == "GET":
                rname = sub[1]
                if rname not in state["repos"]:
                    return send_json(self, 404, {"error": 'repo "%s" not found' % rname})
                return send_json(self, 200, repo_json(rname))
            if len(sub) == 3 and sub[0] == "repos" and sub[2] == "commits" and method == "POST":
                repo = sub[1]
                if repo not in state["repos"]:
                    return send_json(self, 404, {"error": 'repo "%s" not found' % repo})
                branch = json.loads(body.decode()).get("branch") or "master"
                rec = new_commit(repo, branch)
                return send_json(self, 200, rec)
            if len(sub) == 3 and sub[0] == "repos" and sub[2] == "branches" and method == "GET":
                repo = sub[1]
                if repo not in state["repos"]:
                    return send_json(self, 404, {"error": 'repo "%s" not found' % repo})
                r = state["repos"][repo]
                return send_json(self, 200, {"branches": [{"name": b, "head": h} for b, h in sorted(r["branches"].items())]})
            if len(sub) == 5 and sub[0] == "repos" and sub[2] == "branches" and sub[4] == "head" and method == "GET":
                repo, branch = sub[1], sub[3]
                head = branch_head(repo, branch)
                if head is None:
                    return send_json(self, 404, {"error": 'branch "%s" not found in repo "%s"' % (branch, repo)})
                return send_json(self, 200, {"id": head})
            if len(sub) == 4 and sub[0] == "repos" and sub[2] == "branches" and method == "POST":
                repo, branch = sub[1], sub[3]
                if repo not in state["repos"]:
                    return send_json(self, 404, {"error": 'repo "%s" not found' % repo})
                try:
                    obj = json.loads(body.decode())
                    head = obj.get("head") or obj.get("commit")
                except Exception:
                    head = None
                if not head or head not in state["commits"]:
                    return send_json(self, 400, {"error": "branch head is required"})
                state["repos"][repo]["branches"][branch] = head
                return send_json(self, 200, {"repo": repo, "branch": branch, "head": head})
            if len(sub) == 3 and sub[0] == "commits" and sub[2] == "finish" and method == "POST":
                cid = sub[1]
                rec = state["commits"].get(cid)
                if not rec:
                    return send_json(self, 404, {"error": 'commit "%s" not found' % cid})
                rec["finished"] = True
                state["repos"][rec["repo"]]["branches"][rec["branch"]] = cid
                return send_json(self, 200, {"id": cid, "repo": rec["repo"], "branch": rec["branch"], "finished": True})
            if len(sub) >= 4 and sub[0] == "commits" and sub[2] == "files":
                cid = sub[1]
                path = "/".join(sub[3:])
                rec = state["commits"].get(cid)
                if not rec:
                    return send_json(self, 404, {"error": 'commit "%s" not found' % cid})
                if method == "PUT":
                    rec["files"][path] = base64.b64encode(body).decode()
                    return send_json(self, 200, {})
                if method == "GET":
                    if path not in rec["files"]:
                        return send_json(self, 404, {"error": 'file "%s" not found' % path})
                    try:
                        raw = base64.b64decode(rec["files"][path])
                    except Exception:
                        raw = rec["files"][path].encode()
                    return send_raw(self, 200, raw)
            if len(sub) == 2 and sub[0] == "tags":
                tname = sub[1]
                if method == "PUT":
                    state["tags"][tname] = base64.b64encode(body).decode()
                    return send_json(self, 200, {})
                if method == "GET":
                    if tname not in state["tags"]:
                        return send_json(self, 404, {"error": 'tag "%s" not found' % tname})
                    try:
                        raw = base64.b64decode(state["tags"][tname])
                    except Exception:
                        raw = state["tags"][tname].encode()
                    return send_raw(self, 200, raw)
            if sub == ["tags"] and method == "GET":
                return send_json(self, 200, [{"name": n, "ref": hashlib.sha256(str(v).encode()).hexdigest()} for n, v in sorted(state["tags"].items())])
            if sub == ["secrets"] and method == "POST":
                try:
                    obj = json.loads(body.decode())
                    sname = obj["name"]
                except Exception:
                    return send_json(self, 400, {"error": "invalid secret request"})
                state["secrets"][sname] = obj
                return send_json(self, 200, {"name": sname})
            if sub == ["secrets"] and method == "GET":
                return send_json(self, 200, [{"name": n, "type": "Opaque"} for n in sorted(state["secrets"])])
            if sub == ["promotions", "plan"] and method == "POST":
                try:
                    req = json.loads(body.decode())
                except Exception:
                    return send_json(self, 400, {"error": "invalid request body"})
                if "override" in req and not SUPPORTS_OVERRIDE:
                    return send_json(self, 400, {"error": 'invalid request body: json: unknown field "override"'})
                return self.promotion_plan(req)
            if sub == ["promotions"] and method == "POST":
                try:
                    req = json.loads(body.decode())
                except Exception:
                    return send_json(self, 400, {"error": "invalid request body"})
                if "override" in req and not SUPPORTS_OVERRIDE:
                    return send_json(self, 400, {"error": 'invalid request body: json: unknown field "override"'})
                return self.promotion_apply(req)
            if sub == ["backup"] and method == "GET":
                return send_raw(self, 200, build_backup_bytes(), "application/gzip")
            return send_json(self, 404, {"error": "not found"})

        def promotion_plan(self, req):
            source = req.get("source", "")
            dest = req.get("destination", "")
            if "@" not in source or "@" not in dest:
                return send_json(self, 400, {"error": "invalid promotion ref"})
            srepo, sbranch = source.split("@", 1)
            drepo, dbranch = dest.split("@", 1)
            if srepo not in state["repos"]:
                return send_json(self, 404, {"error": 'source repo "%s" not found' % srepo})
            if drepo not in state["repos"]:
                return send_json(self, 404, {"error": 'destination repo "%s" not found' % drepo})
            shead = branch_head(srepo, sbranch)
            if shead is None:
                return send_json(self, 404, {"error": 'source branch "%s" not found in repo "%s"' % (sbranch, srepo)})
            dhead = branch_head(drepo, dbranch)
            if dhead is None:
                return send_json(self, 404, {"error": 'destination branch "%s" not found in repo "%s"' % (dbranch, drepo)})
            plan_hash = hashlib.sha256(("%s->%s:%s->%s" % (source, dest, shead, dhead)).encode()).hexdigest()
            return send_json(self, 200, {
                "schemaVersion": 1, "action": "promote", "applyable": True, "blocking": [],
                "expectedDestinationHead": dhead, "planHash": plan_hash,
                "source": {"ref": source, "repo": srepo, "branch": sbranch, "commit": shead},
                "destination": {"ref": dest, "repo": drepo, "branch": dbranch, "openCommits": []},
                "producerJobs": [],
                "diff": {"totalChanges": 1, "files": [{"path": "feature.txt", "change": "added"}]},
            })

        def promotion_apply(self, req):
            source = req.get("source", "")
            dest = req.get("destination", "")
            if "@" not in source or "@" not in dest:
                return send_json(self, 400, {"error": "invalid promotion ref"})
            srepo, sbranch = source.split("@", 1)
            drepo, dbranch = dest.split("@", 1)
            shead = branch_head(srepo, sbranch)
            dhead = branch_head(drepo, dbranch)
            if shead is None:
                return send_json(self, 404, {"error": 'source branch "%s" not found in repo "%s"' % (sbranch, srepo)})
            if dhead is None:
                return send_json(self, 404, {"error": 'destination branch "%s" not found in repo "%s"' % (dbranch, drepo)})
            if req.get("expectedDestinationHead") != dhead:
                return send_json(self, 409, {"error": "destination head changed"})
            state["repos"][drepo]["branches"][dbranch] = shead
            plan_hash = hashlib.sha256(("%s->%s:%s->%s" % (source, dest, shead, dhead)).encode()).hexdigest()
            return send_json(self, 200, {
                "schemaVersion": 1, "action": "promote",
                "destination": {"repo": drepo, "branch": dbranch, "priorHead": dhead, "resultingHead": shead},
                "planHash": plan_hash,
            })

    class Server(ThreadingHTTPServer):
        allow_reuse_address = True
        daemon_threads = True

    sys.stderr.write('sandmand "%s" on %s:%d docker=fake\n' % (name, host, port))
    srv = Server((host, port), Handler)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        srv.server_close()

# ---- worker ---------------------------------------------------------------

def run_worker(argv):
    wname = ""
    control = ""
    port = 0
    advertise = ""
    labels = []
    i = 0
    value_flags = ("-name", "-control", "-port", "-advertise", "-shutdown-grace",
                   "-cache-dir", "-cache-max-age", "-cache-max-bytes", "-auth-user",
                   "-auth-password", "-auth-password-file")
    while i < len(argv):
        a = argv[i]
        if a == "-label":
            if i + 1 < len(argv):
                labels.append(argv[i + 1])
            i += 2
        elif a in value_flags:
            if i + 1 >= len(argv):
                die("worker: flag %s needs a value" % a, 2)
            val = argv[i + 1]
            if a == "-name":
                wname = val
            elif a == "-control":
                control = val
            elif a == "-port":
                port = int(val)
            elif a == "-advertise":
                advertise = val
            i += 2
        elif a in ("-h", "--help"):
            print("Usage of worker: fake")
            return
        else:
            die("worker: unknown flag: %s" % a, 2)
    if not wname:
        wname = "worker"
    if not control:
        die("worker: control plane required", 2)
    control = control.rstrip("/")
    addr = advertise or ("127.0.0.1:%d" % port)
    host_only = control
    if host_only.startswith("http://"):
        host_only = host_only[len("http://"):]
    elif host_only.startswith("https://"):
        host_only = host_only[len("https://"):]
    stop = threading.Event()
    def handle_sig(signum, frame):
        stop.set()
    signal.signal(signal.SIGTERM, handle_sig)
    signal.signal(signal.SIGINT, handle_sig)
    body = {
        "name": wname, "addr": addr, "labels": labels, "gpus": [],
        "streamInputs": True, "version": VERSION, "protocol": 1,
        "capabilities": WORKER_CAPS,
    }
    registered = False
    while not stop.is_set():
        status, data = http_call(host_only, "POST", "/api/v1/hosts", body)
        if status == 200:
            if not registered:
                sys.stderr.write("sandman worker %s: exec endpoint %s, labels %s\n" % (wname, addr, labels))
                registered = True
            break
        msg = data.decode(errors="replace").strip()
        sys.stderr.write("sandman worker %s: register: status %d: %s\n" % (wname, status, msg))
        if status == 0:
            stop.wait(0.5)
        else:
            stop.wait(0.5)
    while not stop.wait(0.5):
        pass
    http_call(host_only, "DELETE", "/api/v1/hosts/%s" % urllib.parse.quote(wname))
    sys.stderr.write("sandman worker %s: deregistered from control plane\n" % wname)
    sys.exit(0)

# ---- CLI ------------------------------------------------------------------

def split_ref(ref, verb):
    if "@" not in ref or ":" not in ref.split("@", 1)[1]:
        die("%s: invalid ref %r" % (verb, ref), 2)
    repo, rest = ref.split("@", 1)
    rev, path = rest.split(":", 1)
    return repo, rev, path

def resolve_commit(addr, repo, rev, create=False):
    if re.fullmatch(r"[0-9a-f]{16}", rev):
        return rev
    if create:
        rec = http_json(addr, "POST", "/api/v1/repos/%s/commits" % urllib.parse.quote(repo), {"branch": rev}, "commit start")
        return rec["id"]
    head = http_json(addr, "GET", "/api/v1/repos/%s/branches/%s/head" % (urllib.parse.quote(repo), urllib.parse.quote(rev)), None, "file get")
    return head["id"]

def parse_promote_flags(argv, verb):
    source = None
    opts = {}
    i = 0
    value_flags = ("--to", "--expect-head", "--idempotency-key", "--validation-policy",
                   "--max-diff-files", "--override-actor", "--override-reason")
    while i < len(argv):
        a = argv[i]
        if a == "--json":
            opts["json"] = True; i += 1
        elif a in ("--help", "-h"):
            opts["help"] = True; i += 1
        elif a in value_flags:
            if a in ("--override-actor", "--override-reason") and not SUPPORTS_OVERRIDE:
                die("unknown flag: %s" % a, 2)
            if i + 1 >= len(argv):
                die("%s: flag %s needs a value" % (verb, a), 2)
            opts[a] = argv[i + 1]; i += 2
        elif a.startswith("-"):
            die("unknown flag: %s" % a, 2)
        else:
            if source is not None:
                die("%s: unexpected argument %s" % (verb, a), 2)
            source = a; i += 1
    return source, opts

def print_help_promote_plan():
    print("sandman promote plan <source> --to <destination> [flags]")
    print("Flags:")
    print("      --to string                  destination ref (repo@branch, or bare branch in the source repo)")
    print("      --validation-policy string   validation policy: require or advisory")
    print("      --allow-empty                explicitly allow an empty source revision")
    print("      --json                       emit the stable promotion plan JSON document")
    if SUPPORTS_OVERRIDE:
        print("      --override-actor string      explicit audited actor for exceptional promotion override")
        print("      --override-reason string     explicit audited reason for exceptional promotion override")

def cli_promote(args, addr):
    if not args:
        die("usage: sandman promote <plan|apply|...>", 2)
    verb = args[0]
    rest = args[1:]
    if verb == "plan":
        source, opts = parse_promote_flags(rest, "promote plan")
        if opts.get("help"):
            print_help_promote_plan()
            return
        if not source or not opts.get("--to"):
            die("promote plan: --to <destination> is required", 2)
        body = {"action": "promote", "source": source, "destination": opts["--to"], "validationPolicy": "require"}
        if SUPPORTS_OVERRIDE and ("--override-actor" in opts or "--override-reason" in opts):
            actor = opts.get("--override-actor", "")
            reason = opts.get("--override-reason", "")
            if actor and reason:
                body["override"] = {"actor": actor, "reason": reason}
            else:
                die("promote plan: both --override-actor and --override-reason are required", 2)
        status, data = http_call(addr, "POST", "/api/v1/promotions/plan", body)
        if status == 0:
            die("promote plan: %s" % data.decode(errors="replace"), 1)
        if status >= 400:
            msg = data.decode(errors="replace").strip()
            try:
                obj = json.loads(msg)
                msg = obj.get("error", msg)
            except Exception:
                pass
            die("promote plan: %s" % msg, 1)
        plan = json.loads(data.decode())
        if opts.get("json"):
            print(json.dumps(plan, indent=2, sort_keys=True))
        else:
            print("promotion plan: promote (dry-run, applyable=%s)" % str(plan.get("applyable", False)).lower())
            print("plan hash: %s" % plan.get("planHash", ""))
            print("expected head: %s" % plan.get("expectedDestinationHead", ""))
        if not plan.get("applyable", False):
            sys.stderr.write("sandman: promotion plan is not applyable\n")
            sys.exit(1)
        return
    if verb == "apply":
        source, opts = parse_promote_flags(rest, "promote apply")
        if opts.get("help"):
            print("sandman promote apply <source> --to <destination> --expect-head <commit> [flags]")
            return
        if not source or not opts.get("--to") or not opts.get("--expect-head"):
            die("promote apply: --to and --expect-head are required", 2)
        key = opts.get("--idempotency-key") or "0123456789abcdef0123456789abcdef"
        body = {"action": "promote", "source": source, "destination": opts["--to"],
                "expectedDestinationHead": opts["--expect-head"], "idempotencyKey": key}
        if SUPPORTS_OVERRIDE and ("--override-actor" in opts or "--override-reason" in opts):
            actor = opts.get("--override-actor", "")
            reason = opts.get("--override-reason", "")
            if actor and reason:
                body["override"] = {"actor": actor, "reason": reason}
            else:
                die("promote apply: both --override-actor and --override-reason are required", 2)
        status, data = http_call(addr, "POST", "/api/v1/promotions", body)
        if status == 0:
            die("promote apply: %s" % data.decode(errors="replace"), 1)
        if status >= 400:
            msg = data.decode(errors="replace").strip()
            try:
                obj = json.loads(msg)
                msg = obj.get("error", msg)
            except Exception:
                pass
            die("promote apply: %s" % msg, 1)
        rec = json.loads(data.decode())
        if opts.get("json"):
            print(json.dumps(rec, indent=2, sort_keys=True))
        else:
            print("promotion applied: %s" % rec.get("planHash", ""))
        return
    die("unknown promote verb: %s" % verb, 2)

def extract_archive(path, target):
    os.makedirs(target, exist_ok=True)
    count = 0
    total = 0
    with tarfile.open(path, "r:gz") as tar:
        for member in tar.getmembers():
            if not member.isfile():
                continue
            name = member.name
            if name.startswith("/") or ".." in name.split("/"):
                raise ValueError("unsafe archive path")
            data = tar.extractfile(member).read()
            dest = os.path.join(target, name)
            os.makedirs(os.path.dirname(dest), exist_ok=True)
            with open(dest, "wb") as f:
                f.write(data)
            count += 1
            total += len(data)
    return count, total

def parse_dur_seconds(s, default):
    if not s:
        return default
    m = re.fullmatch(r'([0-9]+(?:\.[0-9]+)?)(ms|s|m|h)?', str(s).strip())
    if not m:
        return default
    n = float(m.group(1))
    unit = m.group(2) or "s"
    return n * {"ms": 0.001, "s": 1.0, "m": 60.0, "h": 3600.0}[unit]

def cli_backup(args, addr):
    if args and args[0] == "verify":
        if len(args) != 2:
            die("usage: sandman backup verify <archive>", 2)
        path = args[1]
        try:
            with tarfile.open(path, "r:gz") as tar:
                f = tar.extractfile("manifest.json")
                if f is None:
                    raise ValueError("missing manifest.json")
                m = json.loads(f.read().decode())
            if m.get("format") != "sandman-backup" or m.get("version") != 1:
                raise ValueError("unexpected manifest format")
            print("verified %s: sandman-backup v1, %d entries, 0 bytes, created %s" % (path, len(m.get("entries", [])), m.get("createdAt", "")))
            return
        except Exception as e:
            die("backup verify: %s: %s" % (path, e), 1)
    if args and args[0] == "restore-drill":
        if len(args) < 2:
            die("usage: sandman backup restore-drill <archive> [flags]", 2)
        path = args[1]
        as_json = "--json" in args
        target = None
        keep = "--keep" in args
        deep = "--deep" in args
        if "--target" in args:
            idx = args.index("--target")
            if idx + 1 < len(args):
                target = args[idx + 1]
        try:
            created = ""
            fcount = 0
            total = 0
            with tarfile.open(path, "r:gz") as tar:
                f = tar.extractfile("manifest.json")
                if f is None:
                    raise ValueError("missing manifest.json")
                m = json.loads(f.read().decode())
            if m.get("format") != "sandman-backup" or m.get("version") != 1:
                raise ValueError("unexpected manifest format")
            created = m.get("created_at", "")
            own_target = target is None
            if own_target:
                target = tempfile.mkdtemp(prefix="sandman-restore-drill-")
                keep = keep
            fcount, total = extract_archive(path, target)
            res = {
                "schemaVersion": 1,
                "archive": os.path.basename(path),
                "createdAt": created,
                "durationMs": 0,
                "fileCount": fcount,
                "kept": bool(keep),
                "manifestFormat": "sandman-backup",
                "manifestVersion": 1,
                "recordsChecked": 1,
                "restoredFiles": fcount,
                "semanticChecked": bool(deep or True),
                "stateInventoryOk": True,
                "status": "success",
                "target": target,
                "totalBytes": total,
            }
            if as_json:
                print(json.dumps(res, indent=2, sort_keys=True))
            else:
                print("restore drill: success (%s v1)" % res["manifestFormat"])
            return
        except Exception as e:
            die("backup restore-drill: %s" % e, 1)
    dest = args[0] if args else "sandman-backup.tar.gz"
    status, data = http_call(addr, "GET", "/api/v1/backup")
    if status == 0 or status >= 400:
        die("backup: %s" % data.decode(errors="replace"), 1)
    with open(dest, "wb") as f:
        f.write(data)
    print("backed up control-plane state to %s" % dest)
    print("restore: stop the daemon, extract the archive into the state dir, start the daemon")

def read_pipeline_spec(path):
    if path == "-":
        return json.load(sys.stdin)
    with open(path) as f:
        return json.load(f)

def cli_pipeline(args, addr):
    if not args:
        die("usage: sandman pipeline ...", 2)
    sub = args[0]
    rest = args[1:]
    if sub in ("create", "update"):
        spec_path = "-"
        if "-f" in rest:
            idx = rest.index("-f")
            if idx + 1 < len(rest):
                spec_path = rest[idx + 1]
        try:
            spec = read_pipeline_spec(spec_path)
        except Exception as e:
            die("pipeline %s: spec: %s" % (sub, e), 1)
        if sub == "update":
            spec["update"] = True
        status, data = http_call(addr, "POST", "/api/v1/pipelines", spec)
        if status == 0:
            die("pipeline %s: %s" % (sub, data.decode(errors="replace")), 1)
        if status >= 400:
            msg = data.decode(errors="replace").strip()
            try:
                msg = json.loads(msg).get("error", msg)
            except Exception:
                pass
            die("pipeline %s: %s" % (sub, msg), 1)
        print("%s pipeline %s" % ("updated" if sub == "update" else "created", spec.get("name", "")))
        return
    if sub == "run":
        if not rest:
            die("pipeline run: name required", 2)
        pname = rest[0]
        wait = "--wait" in rest or "-w" in rest
        status, data = http_call(addr, "POST", "/api/v1/pipelines/%s/run" % urllib.parse.quote(pname), {})
        if status == 0:
            die("pipeline run: %s" % data.decode(errors="replace"), 1)
        if status >= 400:
            msg = data.decode(errors="replace").strip()
            try:
                msg = json.loads(msg).get("error", msg)
            except Exception:
                pass
            die("pipeline run: %s" % msg, 1)
        job = json.loads(data.decode())
        jid = job["id"]
        state = job.get("state", "")
        if not wait:
            print(jid)
            return
        print("job %s started, waiting for it to settle..." % jid)
        while state not in TERMINAL:
            time.sleep(0.2)
            status, data = http_call(addr, "GET", "/api/v1/jobs/%s" % urllib.parse.quote(jid))
            if status != 200:
                die("pipeline run: job %s not found" % jid, 1)
            state = json.loads(data.decode()).get("state", "")
        print("job %s: %s" % (jid, state))
        if state != "success":
            sys.exit(1)
        return
    if sub == "list":
        ps = http_json(addr, "GET", "/api/v1/pipelines", None, "pipeline list")
        if "--json" in rest:
            print(json.dumps(ps, indent=2, sort_keys=True))
        else:
            print("NAME STATE VERSION")
            for p in ps:
                print("%s %s %s" % (p["name"], p.get("state", ""), p.get("version", 1)))
        return
    die("unknown pipeline verb: %s" % sub, 2)

def cli_host(args, addr):
    if not args:
        die("usage: sandman host ...", 2)
    sub = args[0]
    rest = args[1:]
    if sub == "status":
        doc = http_json(addr, "GET", "/api/v1/hosts/drain", None, "host status")
        if "--json" in rest:
            print(json.dumps(doc, indent=2, sort_keys=True))
        else:
            print("hosts: registered=%d drained=%d inFlight=%d" % (doc.get("registeredHosts", 0), doc.get("drainedHosts", 0), doc.get("inFlightJobs", 0)))
        return
    if sub == "drain":
        if not rest:
            die("host drain: name required", 2)
        hname = rest[0]
        req = {}
        as_json = False
        wait = False
        wait_timeout = "5m"
        i = 1
        while i < len(rest):
            a = rest[i]
            if a == "--cancel":
                req["cancel"] = True; i += 1
            elif a in ("--cancel-policy", "--timeout", "--reason"):
                if i + 1 >= len(rest):
                    die("host drain: flag %s needs a value" % a, 2)
                req[a[2:].replace("-", "_") if a != "--cancel-policy" else "cancelPolicy"] = rest[i + 1]
                if a == "--cancel-policy":
                    req["cancelPolicy"] = rest[i + 1]
                    req.pop("cancel_policy", None)
                i += 2
            elif a == "--wait":
                wait = True; i += 1
            elif a == "--wait-timeout":
                if i + 1 >= len(rest):
                    die("host drain: --wait-timeout needs a value", 2)
                wait_timeout = rest[i + 1]; i += 2
            elif a == "--json":
                as_json = True; i += 1
            elif a in ("-h", "--help"):
                print("Usage: sandman host drain <name> [flags]")
                return
            else:
                die("host drain: unknown flag: %s" % a, 2)
        if req.get("cancel") and req.get("cancelPolicy") == "wait":
            die("host drain: --cancel conflicts with --cancel-policy wait", 2)
        status, data = http_call(addr, "POST", "/api/v1/hosts/%s/drain" % urllib.parse.quote(hname), req)
        if status == 0:
            die("host drain: %s" % data.decode(errors="replace"), 1)
        if status >= 400:
            msg = data.decode(errors="replace").strip()
            try:
                msg = json.loads(msg).get("error", msg)
            except Exception:
                pass
            die("host drain: %s" % msg, 1)
        res = json.loads(data.decode())
        if wait:
            deadline = time.monotonic() + parse_dur_seconds(wait_timeout, 300.0)
            while True:
                st = http_json(addr, "GET", "/api/v1/hosts/drain", None, "host drain wait")
                found = next((h for h in st.get("hosts", []) if h.get("name") == hname), None)
                if found is None or not found.get("registered") or (found.get("inFlight", 0) == 0 and found.get("leaseCount", 0) == 0):
                    if found is not None:
                        res["host"] = found
                    break
                if time.monotonic() > deadline:
                    die("host drain: host %r still has %d in-flight job(s) after %s" % (hname, found.get("inFlight", 0), wait_timeout), 1)
                time.sleep(0.2)
        if as_json:
            print(json.dumps(res, indent=2, sort_keys=True))
        else:
            h = res.get("host", {})
            print("%s host %s: state=%s drained=%s inFlight=%d leases=%d" % (res.get("action", ""), h.get("name", ""), h.get("state", ""), str(h.get("drained", False)).lower(), h.get("inFlight", 0), h.get("leaseCount", 0)))
        return
    if sub == "undrain":
        if not rest:
            die("host undrain: name required", 2)
        hname = rest[0]
        status, data = http_call(addr, "POST", "/api/v1/hosts/%s/undrain" % urllib.parse.quote(hname))
        if status == 0:
            die("host undrain: %s" % data.decode(errors="replace"), 1)
        if status >= 400:
            msg = data.decode(errors="replace").strip()
            try:
                msg = json.loads(msg).get("error", msg)
            except Exception:
                pass
            die("host undrain: %s" % msg, 1)
        res = json.loads(data.decode())
        if "--json" in rest:
            print(json.dumps(res, indent=2, sort_keys=True))
        else:
            print("undrain host %s" % res.get("host", {}).get("name", ""))
        return
    die("unknown host verb: %s" % sub, 2)

def run_cli(argv):
    addr, args = parse_global(argv)
    if not args:
        die("usage: sandman <verb>", 2)
    cmd = args[0]
    rest = args[1:]
    if cmd == "-version":
        print("sandman %s" % VERSION)
        return
    if cmd == "version":
        print("sandman %s" % VERSION)
        status, data = http_call(addr, "GET", "/api/v1/version")
        if status == 0:
            print("daemon: not reachable at %s" % addr)
            return
        print("daemon: %s (%s)" % (json.loads(data.decode()).get("version", "?"), addr))
        return
    if cmd == "capabilities":
        as_json = "--json" in rest
        status, data = http_call(addr, "GET", "/api/v1/capabilities")
        if status == 0 or status >= 400:
            die("capabilities: %s" % data.decode(errors="replace"), 1)
        doc = json.loads(data.decode())
        if as_json:
            print(json.dumps(doc, indent=2, sort_keys=True))
        else:
            print("daemon: version=%s protocol=%s workerProtocolRange=%s..%s schemaVersion=%s" % (
                doc.get("daemonVersion"), doc.get("protocol"), doc.get("minWorkerProtocol"),
                doc.get("maxWorkerProtocol"), doc.get("schemaVersion")))
            print("daemon capabilities: %s" % ", ".join(doc.get("capabilities", [])))
            print("known worker capabilities: %s" % ", ".join(doc.get("knownWorkerCapabilities", [])))
            print("supported worker protocols: %s" % ", ".join(str(x) for x in doc.get("supportedProtocolVersions", [])))
        return
    if cmd == "repo":
        if not rest:
            die("usage: sandman repo ...", 2)
        sub = rest[0]
        if sub == "create":
            rname = rest[1]
            http_json(addr, "POST", "/api/v1/repos", {"name": rname}, "repo create")
            print("created repo %s" % rname)
            return
        if sub == "list":
            repos = http_json(addr, "GET", "/api/v1/repos", None, "repo list")
            if "--json" in rest:
                print(json.dumps(repos, indent=2, sort_keys=True))
            else:
                print("NAME SIZE BRANCHES")
                for r in repos:
                    print("%s %d %s" % (r["name"], r["sizeBytes"], ",".join(r.get("branches", []))))
            return
        if sub == "inspect":
            rname = rest[1]
            repo = http_json(addr, "GET", "/api/v1/repos/%s" % urllib.parse.quote(rname), None, "repo inspect")
            print("name %s" % repo["name"])
            return
        die("unknown repo verb: %s" % sub, 2)
    if cmd == "commit":
        sub = rest[0]
        if sub == "start":
            ref = rest[1]
            if "@" not in ref:
                die("commit start: invalid ref", 2)
            repo, branch = ref.split("@", 1)
            rec = http_json(addr, "POST", "/api/v1/repos/%s/commits" % urllib.parse.quote(repo), {"branch": branch}, "commit start")
            print(rec["id"])
            return
        if sub == "finish":
            cid = rest[1]
            http_json(addr, "POST", "/api/v1/commits/%s/finish" % cid, {}, "commit finish")
            print("finished commit %s" % cid)
            return
        die("unknown commit verb: %s" % sub, 2)
    if cmd == "file":
        sub = rest[0]
        if sub == "put":
            ref, src = rest[1], rest[2]
            repo, rev, path = split_ref(ref, "file put")
            with open(src, "rb") as f:
                data = f.read()
            if re.fullmatch(r"[0-9a-f]{16}", rev):
                cid = rev
            else:
                rec = http_json(addr, "POST", "/api/v1/repos/%s/commits" % urllib.parse.quote(repo), {"branch": rev}, "file put")
                cid = rec["id"]
                status, body = http_call(addr, "PUT", "/api/v1/commits/%s/files/%s" % (cid, urllib.parse.quote(path)), data)
                if status == 0 or status >= 400:
                    die("file put: %s" % body.decode(errors="replace"), 1)
                http_json(addr, "POST", "/api/v1/commits/%s/finish" % cid, {}, "file put")
                print("wrote %s@%s:%s (%d B, commit %s)" % (repo, rev, path, len(data), cid))
                return
            status, body = http_call(addr, "PUT", "/api/v1/commits/%s/files/%s" % (cid, urllib.parse.quote(path)), data)
            if status == 0 or status >= 400:
                die("file put: %s" % body.decode(errors="replace"), 1)
            print("wrote %s@%s:%s (%d B, commit %s)" % (repo, rev, path, len(data), cid))
            return
        if sub == "get":
            ref = rest[1]
            repo, rev, path = split_ref(ref, "file get")
            cid = resolve_commit(addr, repo, rev)
            status, data = http_call(addr, "GET", "/api/v1/commits/%s/files/%s" % (cid, urllib.parse.quote(path)))
            if status == 0 or status >= 400:
                die("file get: %s" % data.decode(errors="replace"), 1)
            sys.stdout.buffer.write(data)
            return
        die("unknown file verb: %s" % sub, 2)
    if cmd == "branch":
        sub = rest[0]
        if sub == "create":
            repo, branch = rest[1], rest[2]
            head = rest[3] if len(rest) > 3 else None
            if not head:
                h = http_json(addr, "GET", "/api/v1/repos/%s/branches/master/head" % urllib.parse.quote(repo), None, "branch create")
                head = h["id"]
            http_json(addr, "POST", "/api/v1/repos/%s/branches/%s" % (urllib.parse.quote(repo), urllib.parse.quote(branch)), {"head": head}, "branch create")
            print("created branch %s@%s" % (repo, branch))
            return
        if sub == "list":
            repo = rest[1]
            doc = http_json(addr, "GET", "/api/v1/repos/%s/branches" % urllib.parse.quote(repo), None, "branch list")
            print("BRANCH HEAD")
            for b in doc.get("branches", []):
                print("%s %s" % (b["name"], b["head"]))
            return
        die("unknown branch verb: %s" % sub, 2)
    if cmd == "tag":
        sub = rest[0]
        if sub == "put":
            tname, src = rest[1], rest[2]
            with open(src, "rb") as f:
                data = f.read()
            status, body = http_call(addr, "PUT", "/api/v1/tags/%s" % urllib.parse.quote(tname), data)
            if status == 0 or status >= 400:
                die("tag put: %s" % body.decode(errors="replace"), 1)
            print("put tag %s (%d bytes)" % (tname, len(data)))
            return
        if sub == "list":
            tags = http_json(addr, "GET", "/api/v1/tags", None, "tag list")
            print("NAME REF")
            for t in tags:
                print("%s %s" % (t["name"], t["ref"]))
            return
        if sub == "get":
            tname = rest[1]
            status, data = http_call(addr, "GET", "/api/v1/tags/%s" % urllib.parse.quote(tname))
            if status == 0 or status >= 400:
                die("tag get: %s" % data.decode(errors="replace"), 1)
            sys.stdout.buffer.write(data)
            return
        die("unknown tag verb: %s" % sub, 2)
    if cmd == "secret":
        sub = rest[0]
        if sub == "create":
            sname, src = rest[1], rest[2]
            with open(src, "rb") as f:
                data = f.read()
            http_json(addr, "POST", "/api/v1/secrets", {"name": sname, "data": base64.b64encode(data).decode()}, "secret create")
            print("created secret %s" % sname)
            return
        if sub == "list":
            secrets = http_json(addr, "GET", "/api/v1/secrets", None, "secret list")
            print("NAME TYPE")
            for s in secrets:
                print("%s %s" % (s["name"], s.get("type", "Opaque")))
            return
        die("unknown secret verb: %s" % sub, 2)
    if cmd == "status":
        ver = http_json(addr, "GET", "/api/v1/version", None, "status").get("version", "?")
        print("daemon    %s @ %s" % (ver, addr))
        print("hosts     0 registered")
        print("pipelines 0 (none)")
        print("jobs      0 (none)")
        return
    if cmd == "ps" or (cmd == "job" and rest and rest[0] == "list"):
        jobs = http_json(addr, "GET", "/api/v1/jobs", None, "job list")
        if "--json" in rest:
            print(json.dumps(jobs, indent=2, sort_keys=True))
        else:
            print("no jobs" if not jobs else "jobs: %d" % len(jobs))
        return
    if cmd == "job" and rest and rest[0] == "inspect":
        jid = rest[1]
        job = http_json(addr, "GET", "/api/v1/jobs/%s" % urllib.parse.quote(jid), None, "job inspect")
        print("id %s" % job.get("id", ""))
        print("state %s" % job.get("state", ""))
        return
    if cmd == "promote":
        cli_promote(rest, addr)
        return
    if cmd == "backup":
        cli_backup(rest, addr)
        return
    if cmd == "pipeline":
        cli_pipeline(rest, addr)
        return
    if cmd == "host":
        cli_host(rest, addr)
        return
    die("unknown command: %s" % cmd, 2)

def main():
    if len(sys.argv) >= 2 and sys.argv[1] == "daemon":
        run_daemon(sys.argv[2:])
        return
    if len(sys.argv) >= 2 and sys.argv[1] == "worker":
        run_worker(sys.argv[2:])
        return
    run_cli(sys.argv[1:])

if __name__ == "__main__":
    main()
PY
chmod +x "$work/fake-sandman.py"

sha_file() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'; else shasum -a 256 "$1" | awk '{print $1}'; fi
}

for ver in 0.3.30 0.3.31; do
  cp "$work/fake-sandman.py" "$rel/v$ver/sandman-linux-amd64"
  chmod +x "$rel/v$ver/sandman-linux-amd64"
  digest=$(sha_file "$rel/v$ver/sandman-linux-amd64")
  printf '%s  sandman-linux-amd64\n' "$digest" > "$rel/v$ver/sandman-linux-amd64.sha256"
  cat > "$fix/release-v$ver.json" <<EOF
{
  "format": "sandman-release-fixture",
  "version": 1,
  "tag": "v$ver",
  "versionNumber": "$ver",
  "commit": "000000000000000000000000000000000000000$ver",
  "releaseUrl": "file://self-test/v$ver",
  "assets": {
    "linux-amd64": {
      "asset": "sandman-linux-amd64",
      "checksumAsset": "sandman-linux-amd64.sha256",
      "sha256": "$digest"
    }
  }
}
EOF
done

mkdir -p "$work/bin"
cat > "$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
# Offline stub: active-job cases are executed by the fake sandman binaries.
exit 0
EOF
chmod +x "$work/bin/docker"
export PATH="$work/bin:$PATH"

run_ok=0
"$harness" \
  --previous v0.3.30 --current v0.3.31 --platform linux-amd64 \
  --release-base-url "file://$rel" \
  --release-fixtures-dir "$fix" \
  --results "$work/results.json" \
  --work-dir "$work/run" \
  --startup-timeout 10 \
  > "$work/harness.log" 2>&1 || run_ok=$?
if [ "$run_ok" -ne 0 ]; then
  echo "compat-matrix-test: harness failed (rc=$run_ok)" >&2
  cat "$work/harness.log" >&2
  [ -f "$work/results.json" ] && cat "$work/results.json" >&2
  exit 1
fi

python3 - "$work/results.json" "$work/run" "$rel" <<'PY'
import json, os, sys
results_path, run_dir, rel_dir = sys.argv[1:4]
r = json.load(open(results_path))
assert r["format"] == "sandman-binary-compatibility-results", r.get("format")
assert r["version"] == 1
assert r["status"] == "pass", r.get("error")
assert r["previous"] == "v0.3.30" and r["current"] == "v0.3.31"
assert r["scenario"] == "fixed-historical-regression-pair"
assert r["selection"]["mode"] == "fixed-baseline"
assert r["supportWindow"] is None
assert r["baseline"] == "fixed-baseline-v0.3.30-v0.3.31"
assert r["platform"] == "linux-amd64"
assert r["workDirRetained"] is True
assert r["activeJobImage"] == "alpine:latest"
assert r["activeJobsAvailable"] is True, r
assert r["lifecycle"]["isolation"] == {
    "host": "127.0.0.1", "mdnsDisabled": True, "runner": "process",
    "retentionDisabled": True, "stateDirsUnderWorkDir": True,
    "workerPortsLoopback": True, "workerLogsUnderWorkDir": True,
}
assets = r["lifecycle"]["assets"]
assert len(assets) == 2, assets
by_role = {a["role"]: a for a in assets}
assert set(by_role) == {"previous", "current"}
for role, tag in (("previous", "v0.3.30"), ("current", "v0.3.31")):
    a = by_role[role]
    assert a["tag"] == tag and a["status"] == "pass", a
    assert a["checksumVerified"] is True and a["fixtureVerified"] is True, a
    assert a["downloaded"] is True and a["cacheHit"] is False, a
    assert a["asset"] == "sandman-linux-amd64"
    assert len(a["sha256"]) == 64 and a["sha256"] == a["fixtureSha256"] == a["computedSha256"] == a["checksumSha256"]

daemons = r["lifecycle"]["daemons"]
assert len(daemons) == 10, [d["role"] for d in daemons]
daemon_by_role = {d["role"]: d for d in daemons}
expected_daemons = {
    "previous": ("v0.3.30", "0.3.30"),
    "current": ("v0.3.31", "0.3.31"),
    "roll-current": ("v0.3.31", "0.3.31"),
    "upgrade-prev": ("v0.3.30", "0.3.30"),
    "upgrade-current": ("v0.3.31", "0.3.31"),
    "upgrade-restored": ("v0.3.31", "0.3.31"),
    "rollback-prev": ("v0.3.30", "0.3.30"),
    "downgrade-seed": ("v0.3.31", "0.3.31"),
    "downgrade-prev": ("v0.3.30", "0.3.30"),
    "current-restored-prev": ("v0.3.30", "0.3.30"),
}
assert set(daemon_by_role) == set(expected_daemons), set(daemon_by_role)
ports = set()
for role, (tag, ver) in expected_daemons.items():
    d = daemon_by_role[role]
    assert d["tag"] == tag and d["status"] == "pass", d
    assert d["versionObserved"] == ver, d
    assert d["host"] == "127.0.0.1"
    assert d["port"] != 4242 and d["port"] not in ports, d
    ports.add(d["port"])
    assert os.path.abspath(d["stateDir"]).startswith(os.path.abspath(run_dir) + os.sep), d["stateDir"]
    assert os.path.abspath(d["log"]).startswith(os.path.abspath(run_dir) + os.sep), d["log"]

workers = r["lifecycle"]["workers"]
assert len(workers) == 7, [w["role"] for w in workers]
worker_by_role = {w["role"]: w for w in workers}
expected_workers = {
    "w-prev-4nk": ("current", "v0.3.30", "0.3.30", "prev-worker"),
    "w-curr-ihj": ("previous", "v0.3.31", "0.3.31", "curr-worker"),
    "w-roll-prev-a": ("roll-current", "v0.3.30", "0.3.30", "roll-prev-a"),
    "w-roll-prev-b": ("roll-current", "v0.3.30", "0.3.30", "roll-prev-b"),
    "w-roll-curr": ("roll-current", "v0.3.31", "0.3.31", "roll-curr"),
    "w-roll-prev-a-v2": ("roll-current", "v0.3.31", "0.3.31", "roll-prev-a-v2"),
    "w-roll-prev-b-v2": ("roll-current", "v0.3.31", "0.3.31", "roll-prev-b-v2"),
}
assert set(worker_by_role) == set(expected_workers), set(worker_by_role)
worker_ports = set(ports)
for role, (daemon_role, tag, ver, name) in expected_workers.items():
    w = worker_by_role[role]
    assert w["daemon"] == daemon_role and w["tag"] == tag, w
    assert w["versionObserved"] == ver and w["name"] == name and w["status"] == "pass", w
    assert w["host"] == "127.0.0.1" and w["port"] not in worker_ports and w["port"] != 4242, w
    worker_ports.add(w["port"])
    assert os.path.abspath(w["log"]).startswith(os.path.abspath(run_dir) + os.sep), w["log"]

expected = {
    "prev-cli-version-current-daemon": "pass",
    "prev-cli-capabilities-current-daemon": "pass",
    "prev-cli-repo-commit-file-current-daemon": "pass",
    "prev-cli-tag-secret-current-daemon": "pass",
    "prev-cli-status-ps-current-daemon": "pass",
    "prev-cli-promotion-plan-current-daemon": "pass",
    "prev-cli-backup-verify-current-daemon": "pass",
    "prev-cli-missing-repo-error-current-daemon": "fail",
    "prev-cli-missing-job-error-current-daemon": "fail",
    "prev-cli-override-flags-unavailable": "unsupported",
    "cur-cli-version-prev-daemon": "pass",
    "cur-cli-capabilities-prev-daemon": "pass",
    "cur-cli-repo-commit-file-prev-daemon": "pass",
    "cur-cli-status-ps-prev-daemon": "pass",
    "cur-cli-promotion-plan-legacy-response-prev-daemon": "pass",
    "cur-cli-promotion-apply-prev-daemon": "pass",
    "cur-cli-backup-verify-prev-daemon": "pass",
    "cur-cli-missing-job-error-prev-daemon": "fail",
    "cur-cli-promotion-override-plan-prev-daemon": "fail",
    "cur-cli-promotion-override-apply-prev-daemon": "fail",
    "cur-cli-absent-capabilities-endpoint-prev-daemon": "unsupported",
    "prev-worker-current-daemon-register": "pass",
    "prev-worker-current-daemon-legacy-registration": "pass",
    "prev-worker-current-daemon-placement-execution": "pass",
    "prev-worker-current-daemon-cancel-retry": "pass",
    "cur-worker-prev-daemon-register": "pass",
    "cur-worker-prev-daemon-placement-execution": "pass",
    "cur-worker-prev-daemon-refuse-protocol": "fail",
    "cur-worker-prev-daemon-refuse-major": "fail",
    "mixed-fleet-registration": "pass",
    "rolling-wait-drain-active-job": "pass",
    "rolling-cancel-active-job-retry": "pass",
    "rolling-fleet-convergence": "pass",
    "rolling-job-accounting-no-loss-duplication": "pass",
    "prev-state-current-migrate-start": "pass",
    "prev-state-current-execute": "pass",
    "prev-backup-current-verify-restore-drill": "pass",
    "prev-backup-current-restored-execute": "pass",
    "supported-rollback-pre-upgrade-backup-prev-binary": "pass",
    "current-state-prev-binary-supported-start": "pass",
    "current-state-prev-binary-execute": "pass",
    "current-backup-prev-binary-verify-restore": "pass",
    "current-state-prev-binary-refuses-newer-registry": "fail",
}
case_groups = {
    "sandman-xix": "previous-cli-current-daemon",
    "sandman-ajr": "current-cli-previous-daemon",
    "sandman-4nk": "previous-worker-current-daemon",
    "sandman-ihj": "current-worker-previous-daemon",
    "sandman-837": "mixed-fleet-rolling-upgrade",
    "sandman-z0f": "previous-state-backup-current-daemon",
    "sandman-1hh": "current-state-backup-previous-binary",
}
cases = r["cases"]
assert len(cases) == len(expected), (len(cases), len(expected))
seen = {}
for c in cases:
    assert c["id"] in expected, c["id"]
    assert c["id"] not in seen, c["id"]
    seen[c["id"]] = c
    assert c["expectedOutcome"] == expected[c["id"]], c
    assert c["outcome"] == expected[c["id"]], c
    assert c["matched"] is True, c
    assert c["bead"] in case_groups, c
    assert c["caseGroup"] == case_groups[c["bead"]], c
    assert isinstance(c["steps"], list) and len(c["steps"]) >= 1, c
    assert c["detail"], c
    for s in c["steps"]:
        assert s["command"], s
        assert isinstance(s["exitCode"], int), s
        assert isinstance(s["stdout"], str) and isinstance(s["stderr"], str), s
        assert isinstance(s["stdoutTruncated"], bool) and isinstance(s["stderrTruncated"], bool), s
    if "metrics" in c:
        for k, v in c["metrics"].items():
            assert isinstance(v, int) and v >= 0, (c["id"], k, v)
assert set(seen) == set(expected)

# Explicit refusal cases must show the expected error evidence.
for cid, needle in (
    ("cur-worker-prev-daemon-refuse-protocol", "incompatible worker protocol"),
    ("cur-worker-prev-daemon-refuse-major", "incompatible worker protocol"),
    ("current-state-prev-binary-refuses-newer-registry", "newer sandman release"),
):
    c = seen[cid]
    assert c["outcome"] == "fail" and any(s["exitCode"] != 0 for s in c["steps"]), cid
    blob = "".join(s["stdout"] + s["stderr"] for s in c["steps"])
    assert needle in blob, (cid, needle)

fail_case = seen["cur-cli-missing-job-error-prev-daemon"]
assert fail_case["outcome"] == "fail"
assert fail_case["steps"][0]["exitCode"] != 0
assert "(404)" in fail_case["steps"][0]["stderr"]
assert seen["prev-cli-capabilities-current-daemon"]["steps"][0]["stdout"].strip()
assert "daemonVersion" in seen["cur-cli-capabilities-prev-daemon"]["steps"][0]["stdout"]
unsupported_case = seen["prev-cli-override-flags-unavailable"]
assert unsupported_case["outcome"] == "unsupported"
for cid, keys in (
    ("prev-worker-current-daemon-cancel-retry", ("cancelMs", "retryMs")),
    ("rolling-wait-drain-active-job", ("drainWaitMs", "registerMs", "rerunMs")),
    ("rolling-cancel-active-job-retry", ("cancelMs", "retryMs", "replacementRegisterMs")),
    ("rolling-fleet-convergence", ("convergeMs",)),
):
    m = seen[cid].get("metrics", {})
    for k in keys:
        assert k in m, (cid, k, m)
summary = r["summary"]
assert summary == {
    "total": len(expected),
    "pass": sum(1 for v in expected.values() if v == "pass"),
    "fail": sum(1 for v in expected.values() if v == "fail"),
    "unsupported": sum(1 for v in expected.values() if v == "unsupported"),
    "matched": len(expected),
    "mismatches": 0,
}, summary
# Check archive and case outputs were isolated under run_dir and not live state.
assert os.path.isdir(os.path.join(run_dir, "backups"))
assert os.path.getsize(os.path.join(run_dir, "backups", "prev-cli-current-daemon.tar.gz")) > 0
assert os.path.getsize(os.path.join(run_dir, "backups", "upgrade-prev.tar.gz")) > 0
assert os.path.getsize(os.path.join(run_dir, "backups", "current-pre-downgrade.tar.gz")) > 0
assert os.path.isfile(os.path.join(run_dir, "state", "upgrade-prev", "metadata", "versions.json"))
print("compat-matrix-test: full matrix results validated")

PY

# ---- cache lifecycle and prepare-only ------------------------------------

"$harness" --previous v0.3.30 --current v0.3.31 --platform linux-amd64 \
  --release-base-url "file://$rel" --release-fixtures-dir "$fix" \
  --cache-dir "$work/cache" --prepare-only --results "$work/cache-first.json" \
  > "$work/cache-first.log" 2>&1 || { cat "$work/cache-first.log" >&2; exit 1; }
"$harness" --previous v0.3.30 --current v0.3.31 --platform linux-amd64 \
  --release-base-url "file://$rel" --release-fixtures-dir "$fix" \
  --cache-dir "$work/cache" --prepare-only --results "$work/cache-second.json" \
  > "$work/cache-second.log" 2>&1 || { cat "$work/cache-second.log" >&2; exit 1; }
python3 - "$work/cache-first.json" "$work/cache-second.json" <<'PY'
import json, sys
first, second = [json.load(open(p)) for p in sys.argv[1:3]]
for r in (first, second):
    assert r["status"] == "pass", r.get("error")
    assert r["cases"] == [] and r["summary"]["total"] == 0, r
a1 = {a["role"]: a for a in first["lifecycle"]["assets"]}
a2 = {a["role"]: a for a in second["lifecycle"]["assets"]}
for role in ("previous", "current"):
    assert a1[role]["cacheHit"] is False and a1[role]["downloaded"] is True, a1[role]
    assert a2[role]["cacheHit"] is True and a2[role]["downloaded"] is False, a2[role]
    assert a2[role]["checksumVerified"] is True and a2[role]["fixtureVerified"] is True, a2[role]
print("compat-matrix-test: cache lifecycle validated")
PY

# ---- tampered asset/checksum rejection ------------------------------------

cp -R "$rel" "$work/bad-releases"
# Corrupt the previous binary while leaving the fixture/.sha256 intact: the
# harness computes the digest and must fail before starting any daemon.
printf '\n# tampered\n' >> "$work/bad-releases/v0.3.30/sandman-linux-amd64"
bad_rc=0
"$harness" --previous v0.3.30 --current v0.3.31 --platform linux-amd64 \
  --release-base-url "file://$work/bad-releases" --release-fixtures-dir "$fix" \
  --prepare-only --results "$work/bad-results.json" \
  > "$work/bad.log" 2>&1 || bad_rc=$?
if [ "$bad_rc" -eq 0 ]; then
  echo "compat-matrix-test: tampered asset was not rejected" >&2
  cat "$work/bad.log" >&2
  exit 1
fi
python3 - "$work/bad-results.json" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
assert r["status"] == "fail", r
assert r.get("error"), r
assets = r["lifecycle"]["assets"]
assert len(assets) >= 1, r
a = assets[0]
assert a["role"] == "previous" and a["status"] == "fail", a
assert a["checksumVerified"] is False and a["fixtureVerified"] is False, a
assert "sha256 mismatch" in a.get("error", ""), a
print("compat-matrix-test: tampered asset rejection validated")
PY

echo "compat-matrix-test: OK (full matrix lifecycle/results, cache, tamper rejection)"
