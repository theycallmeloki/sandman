#!/usr/bin/env bash
# Deterministic offline self-test for scripts/compat-matrix.sh.
#
# Generates fake v0.3.30/v0.3.31 release assets (small Python stub binaries)
# and matching pinned fixtures in a temp directory, serves them through
# file:// URLs (no external network), and runs the full harness:
#   - download + .sha256 + pinned fixture verification lifecycle
#   - isolated previous/current daemon startup and teardown
#   - all previous-CLI -> current-daemon and current-CLI -> previous-daemon
#     matrix cases, including pass/fail/unsupported outcome recording and
#     per-step command output capture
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
import sys
import tarfile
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

def die(msg, rc=1):
    sys.stderr.write("sandman: " + msg + "\n")
    sys.exit(rc)

def parse_global(argv):
    addr = "127.0.0.1:4242"
    if len(argv) >= 2 and argv[0] in ("-addr", "--addr"):
        addr = argv[1]
        argv = argv[2:]
    return addr, argv

def http_call(addr, method, path, body=None):
    url = "http://" + addr + path
    raw = isinstance(body, (bytes, bytearray))
    data = bytes(body) if raw else (json.dumps(body).encode() if body is not None else None)
    headers = {"Content-Type": "application/octet-stream" if raw else "application/json"}
    req = urllib.request.Request(url, data=data, method=method, headers=headers)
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

# ---- daemon ---------------------------------------------------------------

def run_daemon(argv):
    state_dir = "/tmp/sandman-fake-state"
    host = "127.0.0.1"
    port = 4242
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
            i += 2
        elif a == "-no-mdns":
            i += 1
        elif a in ("-h", "--help"):
            print("Usage of daemon: fake")
            return
        else:
            die("daemon: unknown flag: %s" % a, 2)
    os.makedirs(state_dir, exist_ok=True)
    state = {"repos": {}, "commits": {}, "tags": {}, "secrets": {}, "counter": 0}
    lock = threading.Lock()

    def new_commit(repo, branch, finished=False):
        state["counter"] += 1
        cid = "%016x" % state["counter"]
        rec = {"id": cid, "repo": repo, "branch": branch, "files": {}, "finished": finished}
        state["commits"][cid] = rec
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
                size += sum(len(v) for v in rec["files"].values())
        return {"name": repo, "sizeBytes": size, "branches": sorted(r["branches"].keys())}

    def send_json(h, code, obj):
        body = json.dumps(obj).encode()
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
            if sub == ["repos"] and method == "POST":
                try:
                    name = json.loads(body.decode())["name"]
                except Exception:
                    return send_json(self, 400, {"error": "invalid request"})
                if name in state["repos"]:
                    return send_json(self, 409, {"error": "repo %r already exists" % name})
                state["repos"][name] = {"name": name, "branches": {}, "commits": []}
                return send_json(self, 200, {"name": name})
            if sub == ["repos"] and method == "GET":
                return send_json(self, 200, [repo_json(n) for n in sorted(state["repos"])])
            if len(sub) == 2 and sub[0] == "repos" and method == "GET":
                name = sub[1]
                if name not in state["repos"]:
                    return send_json(self, 404, {"error": 'repo "%s" not found' % name})
                return send_json(self, 200, repo_json(name))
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
                    head = json.loads(body.decode()).get("head") or json.loads(body.decode()).get("commit")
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
                    rec["files"][path] = body
                    return send_json(self, 200, {})
                if method == "GET":
                    if path not in rec["files"]:
                        return send_json(self, 404, {"error": 'file "%s" not found' % path})
                    return send_raw(self, 200, rec["files"][path])
            if len(sub) == 2 and sub[0] == "tags":
                name = sub[1]
                if method == "PUT":
                    state["tags"][name] = body
                    return send_json(self, 200, {})
                if method == "GET":
                    if name not in state["tags"]:
                        return send_json(self, 404, {"error": 'tag "%s" not found' % name})
                    return send_raw(self, 200, state["tags"][name])
            if sub == ["tags"] and method == "GET":
                return send_json(self, 200, [{"name": n, "ref": hashlib.sha256(v).hexdigest()} for n, v in sorted(state["tags"].items())])
            if sub == ["secrets"] and method == "POST":
                try:
                    obj = json.loads(body.decode())
                    name = obj["name"]
                except Exception:
                    return send_json(self, 400, {"error": "invalid secret request"})
                state["secrets"][name] = obj
                return send_json(self, 200, {"name": name})
            if sub == ["secrets"] and method == "GET":
                return send_json(self, 200, [{"name": n, "type": "Opaque"} for n in sorted(state["secrets"])])
            if sub == ["jobs"] and method == "GET":
                return send_json(self, 200, [])
            if len(sub) == 2 and sub[0] == "jobs" and method == "GET":
                jid = sub[1]
                return send_json(self, 404, {"error": 'job "%s" not found: specify a Job or an OutputCommit' % jid})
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
                return send_raw(self, 200, build_backup(), "application/gzip")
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
                "schemaVersion": 1,
                "action": "promote",
                "applyable": True,
                "blocking": [],
                "expectedDestinationHead": dhead,
                "planHash": plan_hash,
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
                "schemaVersion": 1,
                "action": "promote",
                "destination": {
                    "repo": drepo, "branch": dbranch,
                    "priorHead": dhead, "resultingHead": shead,
                },
                "planHash": plan_hash,
            })

    class Server(ThreadingHTTPServer):
        allow_reuse_address = True
        daemon_threads = True

    srv = Server((host, port), Handler)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        srv.server_close()

def build_backup():
    manifest = {"format": "sandman-backup", "version": 1,
                "createdAt": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                "entries": ["manifest.json"]}
    data = json.dumps(manifest).encode()
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz") as tar:
        info = tarfile.TarInfo("manifest.json")
        info.size = len(data)
        tar.addfile(info, io.BytesIO(data))
    return buf.getvalue()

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
    value_flags = ("--to", "--expect-head", "--idempotency-key", "--validation-policy", "--max-diff-files", "--override-actor", "--override-reason")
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
    dest = args[0] if args else "sandman-backup.tar.gz"
    status, data = http_call(addr, "GET", "/api/v1/backup")
    if status == 0 or status >= 400:
        die("backup: %s" % data.decode(errors="replace"), 1)
    with open(dest, "wb") as f:
        f.write(data)
    print("backed up control-plane state to %s" % dest)
    print("restore: stop the daemon, extract the archive into the state dir, start the daemon")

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
            name = rest[1]
            http_json(addr, "POST", "/api/v1/repos", {"name": name}, "repo create")
            print("created repo %s" % name)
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
            name = rest[1]
            repo = http_json(addr, "GET", "/api/v1/repos/%s" % urllib.parse.quote(name), None, "repo inspect")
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
            name, src = rest[1], rest[2]
            with open(src, "rb") as f:
                data = f.read()
            status, body = http_call(addr, "PUT", "/api/v1/tags/%s" % urllib.parse.quote(name), data)
            if status == 0 or status >= 400:
                die("tag put: %s" % body.decode(errors="replace"), 1)
            print("put tag %s (%d bytes)" % (name, len(data)))
            return
        if sub == "list":
            tags = http_json(addr, "GET", "/api/v1/tags", None, "tag list")
            print("NAME REF")
            for t in tags:
                print("%s %s" % (t["name"], t["ref"]))
            return
        if sub == "get":
            name = rest[1]
            status, data = http_call(addr, "GET", "/api/v1/tags/%s" % urllib.parse.quote(name))
            if status == 0 or status >= 400:
                die("tag get: %s" % data.decode(errors="replace"), 1)
            sys.stdout.buffer.write(data)
            return
        die("unknown tag verb: %s" % sub, 2)
    if cmd == "secret":
        sub = rest[0]
        if sub == "create":
            name, src = rest[1], rest[2]
            with open(src, "rb") as f:
                data = f.read()
            http_json(addr, "POST", "/api/v1/secrets", {"name": name, "data": base64.b64encode(data).decode()}, "secret create")
            print("created secret %s" % name)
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
        if cmd == "ps" and "--json" in rest:
            print(json.dumps(jobs, indent=2, sort_keys=True))
        elif "--json" in rest:
            print(json.dumps(jobs, indent=2, sort_keys=True))
        else:
            print("no jobs")
        return
    if cmd == "job" and rest and rest[0] == "inspect":
        jid = rest[1]
        http_json(addr, "GET", "/api/v1/jobs/%s" % urllib.parse.quote(jid), None, "job inspect")
        return
    if cmd == "promote":
        cli_promote(rest, addr)
        return
    if cmd == "backup":
        cli_backup(rest, addr)
        return
    die("unknown command: %s" % cmd, 2)

def main():
    if len(sys.argv) >= 2 and sys.argv[1] == "daemon":
        run_daemon(sys.argv[2:])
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
assert r["platform"] == "linux-amd64"
assert r["workDirRetained"] is True
assert r["lifecycle"]["isolation"] == {
    "host": "127.0.0.1", "mdnsDisabled": True, "runner": "process",
    "retentionDisabled": True, "stateDirsUnderWorkDir": True,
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
assert len(daemons) == 2, daemons
daemon_by_role = {d["role"]: d for d in daemons}
assert set(daemon_by_role) == {"previous", "current"}
ports = set()
for role, tag, ver in (("previous", "v0.3.30", "0.3.30"), ("current", "v0.3.31", "0.3.31")):
    d = daemon_by_role[role]
    assert d["tag"] == tag and d["status"] == "pass", d
    assert d["versionObserved"] == ver, d
    assert d["host"] == "127.0.0.1"
    assert d["port"] != 4242 and d["port"] not in ports
    ports.add(d["port"])
    assert os.path.abspath(d["stateDir"]).startswith(os.path.abspath(run_dir) + os.sep), d["stateDir"]
    assert os.path.abspath(d["log"]).startswith(os.path.abspath(run_dir) + os.sep), d["log"]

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
    assert c["bead"] in ("sandman-xix", "sandman-ajr"), c
    assert isinstance(c["steps"], list) and len(c["steps"]) >= 1, c
    assert c["detail"], c
    for s in c["steps"]:
        assert s["command"], s
        assert isinstance(s["exitCode"], int), s
        assert isinstance(s["stdout"], str) and isinstance(s["stderr"], str), s
        assert isinstance(s["stdoutTruncated"], bool) and isinstance(s["stderrTruncated"], bool), s
assert set(seen) == set(expected)
fail_case = seen["cur-cli-missing-job-error-prev-daemon"]
assert fail_case["outcome"] == "fail"
assert fail_case["steps"][0]["exitCode"] != 0
assert "(404)" in fail_case["steps"][0]["stderr"]
assert seen["prev-cli-capabilities-current-daemon"]["steps"][0]["stdout"].strip()
assert "daemonVersion" in seen["cur-cli-capabilities-prev-daemon"]["steps"][0]["stdout"]
unsupported_case = seen["prev-cli-override-flags-unavailable"]
assert unsupported_case["outcome"] == "unsupported"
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
