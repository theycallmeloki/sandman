"""In-memory fake Sandman HTTP backend for deterministic client tests."""

from __future__ import annotations

import hashlib
import json
import re
import threading
from typing import Any

try:
    from .helpers import RequestContext
except ImportError:  # pragma: no cover - unittest discovery without package
    from helpers import RequestContext
from urllib.parse import unquote


def _json_body(ctx: RequestContext) -> dict[str, Any]:
    raw = ctx.read_body()
    if not raw:
        return {}
    return json.loads(raw.decode("utf-8"))


def _commit_json(commit: dict[str, Any]) -> dict[str, Any]:
    out: dict[str, Any] = {
        "id": commit["id"],
        "repo": commit["repo"],
        "branch": commit["branch"],
        "started": commit["started"],
        "finished": commit["finished"],
        "empty": commit["empty"],
    }
    if commit["description"]:
        out["description"] = commit["description"]
    if commit["createdAt"]:
        out["createdAt"] = commit["createdAt"]
    if commit["parentId"]:
        out["parentId"] = commit["parentId"]
    return out


class FakeSandmanBackend:
    def __init__(self) -> None:
        self.lock = threading.Lock()
        self.repos: dict[str, dict[str, str]] = {}
        self.commits: dict[str, dict[str, Any]] = {}
        self.counter = 0
        self.fail_delete_commits = False
        self.flush_jobs: list[dict[str, Any]] = []
        self.flush_timed_out = False
        self.jobs: dict[str, dict[str, Any]] = {}
        self.wait_timeout_ids: set[str] = set()
        self.wait_override: tuple[int, dict[str, Any]] | None = None
        self.pipelines: dict[str, dict[str, Any]] = {}
        self.job_counter = 0
        self.run_job_state = "success"
        self.pipeline_missing_error: tuple[int, str] | None = None
        self.log_lines: dict[str, list[str]] = {}
        self.logs_truncated = False
        self.logs_truncated_reason: str | None = None
        self.follow_log_lines: list[str] = []
        self.follow_log_chunks: list[bytes] | None = None
        self.artifact_manifests: dict[str, dict[str, Any]] = {}
        self.artifact_blobs: dict[tuple[str, str], bytes] = {}
        self.datums_by_job: dict[str, list[dict[str, Any]]] = {}

    def __call__(self, ctx: RequestContext) -> None:
        method = ctx.method
        decoded_path = unquote(ctx.path)
        # ---- repos ----
        if method == "POST" and decoded_path == "/api/v1/repos":
            body = _json_body(ctx)
            name = body.get("name", "")
            with self.lock:
                if not isinstance(name, str) or not name:
                    ctx.send_error_json(400, f'invalid repo name "{name}"')
                    return
                if name in self.repos:
                    ctx.send_error_json(400, f'repo "{name}" already exists')
                    return
                self.repos[name] = {}
            ctx.send_json(200, {"name": name})
            return
        if method == "GET" and decoded_path == "/api/v1/repos":
            with self.lock:
                out = [self._repo_json(name) for name in sorted(self.repos)]
            ctx.send_json(200, out)
            return
        match = re.fullmatch(r"/api/v1/repos/([^/]+)", decoded_path)
        if match:
            name = match.group(1)
            if method == "GET":
                with self.lock:
                    if name not in self.repos:
                        ctx.send_error_json(404, f'repo "{name}" not found')
                        return
                    out = self._repo_json(name)
                ctx.send_json(200, out)
                return
            if method == "DELETE":
                with self.lock:
                    if name not in self.repos:
                        ctx.send_error_json(404, f'repo "{name}" not found')
                        return
                    if name == "spec":
                        ctx.send_error_json(400, "the spec repo cannot be deleted")
                        return
                    del self.repos[name]
                ctx.send_json(200, {"ok": "true"})
                return

        # ---- branches ----
        match = re.fullmatch(r"/api/v1/repos/([^/]+)/branches", decoded_path)
        if match and method == "GET":
            name = match.group(1)
            with self.lock:
                if name not in self.repos:
                    ctx.send_error_json(404, f'repo "{name}" not found')
                    return
                out = [
                    {"repo": name, "branch": branch, "head": head}
                    for branch, head in sorted(self.repos[name].items())
                ]
            ctx.send_json(200, out)
            return
        match = re.fullmatch(r"/api/v1/repos/([^/]+)/branches/([^/]+)", decoded_path)
        if match:
            name, branch = match.groups()
            if method == "GET":
                with self.lock:
                    if name not in self.repos or branch not in self.repos[name]:
                        ctx.send_error_json(
                            404, f'branch "{branch}" not found in repo "{name}"'
                        )
                        return
                    out = {"repo": name, "branch": branch, "head": self.repos[name][branch]}
                ctx.send_json(200, out)
                return
            if method == "POST":
                body = _json_body(ctx)
                head = body.get("head", "")
                with self.lock:
                    if name not in self.repos:
                        ctx.send_error_json(404, f'repo "{name}" not found')
                        return
                    if not branch:
                        ctx.send_error_json(400, "branch must specify a name")
                        return
                    src = self.commits.get(head)
                    if src is None or not src["finished"] or src["repo"] != name:
                        ctx.send_error_json(
                            400, f'cannot point branch "{branch}" at commit "{head}"'
                        )
                        return
                    self.repos[name][branch] = head
                ctx.send_json(200, {"ok": "true"})
                return
            if method == "DELETE":
                with self.lock:
                    if name not in self.repos or branch not in self.repos[name]:
                        ctx.send_error_json(
                            404, f'branch "{branch}" not found in repo "{name}"'
                        )
                        return
                    if branch == "master":
                        ctx.send_error_json(400, "cannot delete the default branch")
                        return
                    del self.repos[name][branch]
                ctx.send_json(200, {"ok": "true"})
                return
        match = re.fullmatch(
            r"/api/v1/repos/([^/]+)/branches/([^/]+)/head", decoded_path
        )
        if match and method == "GET":
            name, branch = match.groups()
            with self.lock:
                if name not in self.repos or branch not in self.repos[name]:
                    ctx.send_error_json(
                        404, f'branch "{branch}" not found in repo "{name}"'
                    )
                    return
                commit = self.commits[self.repos[name][branch]]
                out = _commit_json(commit)
            ctx.send_json(200, out)
            return

        # ---- commits ----
        match = re.fullmatch(r"/api/v1/repos/([^/]+)/commits", decoded_path)
        if match and method == "POST":
            repo = match.group(1)
            body = _json_body(ctx)
            branch = body.get("branch") or "master"
            description = body.get("description", "")
            with self.lock:
                self.repos.setdefault(repo, {})
                parent = self.repos[repo].get(branch)
                self.counter += 1
                commit_id = f"{self.counter:016x}"
                files: dict[str, bytes] = {}
                if parent is not None:
                    files = dict(self.commits[parent]["files"])
                commit = {
                    "id": commit_id,
                    "repo": repo,
                    "branch": branch,
                    "description": description,
                    "started": True,
                    "finished": False,
                    "empty": False,
                    "parentId": parent,
                    "createdAt": "2026-12-17T00:00:00Z",
                    "files": files,
                }
                self.commits[commit_id] = commit
                out = _commit_json(commit)
            ctx.send_json(200, out)
            return
        match = re.fullmatch(r"/api/v1/commits/([^/]+)/finish", decoded_path)
        if match and method == "POST":
            commit_id = match.group(1)
            body = _json_body(ctx)
            with self.lock:
                commit = self.commits.get(commit_id)
                if commit is None:
                    ctx.send_error_json(404, f'commit "{commit_id}" not found')
                    return
                if commit["finished"]:
                    ctx.send_error_json(400, f'commit "{commit_id}" already finished')
                    return
                branches = self.repos[commit["repo"]]
                head = branches.get(commit["branch"])
                if head != commit["parentId"]:
                    message = (
                        f"stale branch head for {commit['repo']}@{commit['branch']}: "
                        f"expected {commit['parentId']}, actual {head}"
                    )
                    ctx.send_error_json(
                        409,
                        message,
                        code="stale_head",
                        repo=commit["repo"],
                        branch=commit["branch"],
                        expected=commit["parentId"] or "",
                        actual=head or "",
                    )
                    return
                desc = body.get("description", "")
                if desc:
                    commit["description"] = desc
                commit["empty"] = bool(body.get("empty", False))
                commit["finished"] = True
                branches[commit["branch"]] = commit_id
                out = _commit_json(commit)
            ctx.send_json(200, out)
            return
        match = re.fullmatch(r"/api/v1/commits/([^/]+)/diff", decoded_path)
        if match and method == "GET":
            commit_id = match.group(1)
            with self.lock:
                commit = self.commits.get(commit_id)
                if commit is None:
                    ctx.send_error_json(404, f'commit "{commit_id}" not found')
                    return
                out = {
                    "commitId": commit_id,
                    "repo": commit["repo"],
                    "branch": commit["branch"],
                    "parentId": commit["parentId"] or "",
                    "targetHead": self.repos[commit["repo"]].get(commit["branch"], ""),
                    "headMoved": False,
                    "open": not commit["finished"],
                    "finished": commit["finished"],
                    "dirty": bool(commit["files"]),
                    "clean": True,
                    "changes": [],
                    "conflicts": [],
                    "unresolved": [],
                }
            ctx.send_json(200, out)
            return
        match = re.fullmatch(r"/api/v1/commits/([^/]+)", decoded_path)
        if match:
            commit_id = match.group(1)
            if method == "GET":
                with self.lock:
                    commit = self.commits.get(commit_id)
                    if commit is None:
                        ctx.send_error_json(404, f'commit "{commit_id}" not found')
                        return
                    out = _commit_json(commit)
                ctx.send_json(200, out)
                return
            if method == "DELETE":
                with self.lock:
                    if self.fail_delete_commits:
                        ctx.send_error_json(500, "delete failed")
                        return
                    if commit_id not in self.commits:
                        ctx.send_error_json(404, f'commit "{commit_id}" not found')
                        return
                    del self.commits[commit_id]
                ctx.send_json(200, {"ok": "true"})
                return

        # ---- files ----
        match = re.fullmatch(r"/api/v1/commits/([^/]+)/files", decoded_path)
        if match and method == "GET":
            commit_id = match.group(1)
            glob = ctx.query_one("glob")
            prefix = None
            if glob:
                if "*" not in glob:
                    ctx.send_error_json(
                        400, f'unsupported listing glob "{glob}" (prefix patterns only)'
                    )
                    return
                prefix, rest = glob.split("*", 1)
                if "*" in rest:
                    ctx.send_error_json(
                        400, f'unsupported listing glob "{glob}" (prefix patterns only)'
                    )
                    return
            with self.lock:
                commit = self.commits.get(commit_id)
                if commit is None:
                    ctx.send_error_json(404, f'commit "{commit_id}" not found')
                    return
                items = []
                for path in sorted(commit["files"]):
                    if prefix is not None and not path.startswith(prefix):
                        continue
                    data = commit["files"][path]
                    items.append(
                        {
                            "path": path,
                            "size": len(data),
                            "hash": hashlib.sha256(data).hexdigest(),
                        }
                    )
            ctx.send_json(200, items)
            return

        match = re.fullmatch(r"/api/v1/commits/([^/]+)/files/(.+)", decoded_path)
        if match:
            commit_id, path = match.groups()
            if method == "PUT":
                with self.lock:
                    commit = self.commits.get(commit_id)
                    if commit is None:
                        ctx.send_error_json(404, f'commit "{commit_id}" not found')
                        return
                    if not commit["started"] or commit["finished"]:
                        ctx.send_error_json(
                            400, f'commit "{commit_id}" is not open for writes'
                        )
                        return
                    data = ctx.read_body()
                    if ctx.query_one("append") == "1":
                        commit["files"][path] = commit["files"].get(path, b"") + data
                    else:
                        commit["files"][path] = data
                ctx.send_json(200, {"ok": "true"})
                return
            if method == "POST":
                body = _json_body(ctx)
                src_commit = body.get("srcCommit", "")
                src_path = body.get("srcPath", "")
                overwrite = ctx.query_one("overwrite") == "1"
                with self.lock:
                    dst = self.commits.get(commit_id)
                    if dst is None:
                        ctx.send_error_json(404, f'commit "{commit_id}" not found')
                        return
                    if not dst["started"] or dst["finished"]:
                        ctx.send_error_json(
                            400, f'commit "{commit_id}" is not open for writes'
                        )
                        return
                    src = self.commits.get(src_commit)
                    if src is None:
                        ctx.send_error_json(404, f'commit "{src_commit}" not found')
                        return
                    moves: list[tuple[str, bytes]] = []
                    if src_path in src["files"]:
                        moves.append((path, src["files"][src_path]))
                    else:
                        prefix = src_path.rstrip("/") + "/"
                        for source_path, data in src["files"].items():
                            if source_path.startswith(prefix):
                                moves.append(
                                    (path + "/" + source_path[len(prefix) :], data)
                                )
                    if not moves:
                        ctx.send_error_json(404, f'path "{src_path}" not found')
                        return
                    for dest_path, data in moves:
                        if dest_path in dst["files"] and not overwrite:
                            ctx.send_error_json(
                                400,
                                f'path "{dest_path}" already exists in commit "{commit_id}"',
                            )
                            return
                    for dest_path, data in moves:
                        dst["files"][dest_path] = data
                ctx.send_json(200, {"ok": "true"})
                return
            if method == "DELETE":
                with self.lock:
                    commit = self.commits.get(commit_id)
                    if commit is None:
                        ctx.send_error_json(404, f'commit "{commit_id}" not found')
                        return
                    if not commit["started"] or commit["finished"]:
                        ctx.send_error_json(
                            400, f'commit "{commit_id}" is not open for writes'
                        )
                        return
                    commit["files"].pop(path, None)
                ctx.send_json(200, {"ok": "true"})
                return
            if method == "GET":
                if ctx.query_one("history") == "1":
                    limit_raw = ctx.query_one("limit")
                    try:
                        limit = int(limit_raw) if limit_raw is not None else -1
                    except ValueError:
                        limit = -1
                    with self.lock:
                        start = self.commits.get(commit_id)
                        if start is None:
                            ctx.send_error_json(404, f'commit "{commit_id}" not found')
                            return
                        out = []
                        current = start
                        while current is not None:
                            if path in current["files"]:
                                data = current["files"][path]
                                out.append(
                                    {
                                        "path": path,
                                        "size": len(data),
                                        "hash": hashlib.sha256(data).hexdigest(),
                                    }
                                )
                                if limit >= 0 and len(out) >= limit:
                                    break
                            parent_id = current["parentId"]
                            current = self.commits.get(parent_id) if parent_id else None
                    ctx.send_json(200, out)
                    return
                with self.lock:
                    commit = self.commits.get(commit_id)
                    if commit is None:
                        ctx.send_error_json(404, f'commit "{commit_id}" not found')
                        return
                    if path not in commit["files"]:
                        ctx.send_error_json(404, f'path "{path}" not found')
                        return
                    data = commit["files"][path]
                headers = {"Content-Type": "application/octet-stream"}
                if ctx.query_one("download") == "true":
                    basename = path.rsplit("/", 1)[-1]
                    headers["Content-Disposition"] = (
                        f'attachment; filename="{basename}"'
                    )
                ctx.send_bytes(200, data, headers=headers)
                return

        # ---- jobs / flush ----
        if method == "POST" and decoded_path == "/api/v1/flush":
            with self.lock:
                payload = {
                    "jobs": list(self.flush_jobs),
                    "timedOut": self.flush_timed_out,
                }
            ctx.send_json(200, payload)
            return
        match = re.fullmatch(r"/api/v1/jobs/([^/]+)/wait", decoded_path)
        if match and method == "GET":
            job_id = match.group(1)
            with self.lock:
                override = self.wait_override
                timed_out = job_id in self.wait_timeout_ids
                job = self.jobs.get(job_id)
            if override is not None:
                status, payload = override
                ctx.send_json(status, payload)
                return
            if timed_out:
                ctx.send_error_json(
                    400,
                    f'job "{job_id}" did not settle within 1s (state running)',
                )
                return
            if job is None:
                ctx.send_error_json(404, f'job "{job_id}" not found')
                return
            ctx.send_json(200, job)
            return
        match = re.fullmatch(r"/api/v1/jobs/(?!query$)([^/]+)", decoded_path)
        if match and method == "GET":
            job_id = match.group(1)
            with self.lock:
                job = self.jobs.get(job_id)
            if job is None:
                ctx.send_error_json(404, f'job "{job_id}" not found')
                return
            ctx.send_json(200, job)
            return


        # ---- pipelines ----
        if method == "POST" and decoded_path == "/api/v1/pipelines":
            body = _json_body(ctx)
            name = body.get("name", "")
            if not isinstance(name, str) or not name:
                ctx.send_error_json(400, "pipeline name is required")
                return
            with self.lock:
                existing = self.pipelines.get(name)
                if existing is not None and not body.get("update", False):
                    ctx.send_error_json(400, f'pipeline "{name}" already exists')
                    return
                info: dict[str, Any] = {
                    "name": name,
                    "state": existing["state"] if existing else "running",
                    "stopped": existing.get("stopped", False) if existing else False,
                    "version": (existing.get("version", 1) + 1) if existing else 1,
                    "jobCounts": {},
                }
                for key in (
                    "description",
                    "transform",
                    "input",
                    "parallelism",
                    "chunkSpec",
                    "maxQueueSize",
                    "autoscaling",
                    "standby",
                    "outputBranch",
                    "reprocess",
                    "enableStats",
                    "spout",
                    "service",
                    "egress",
                    "placement",
                    "requires",
                    "quality",
                ):
                    if key in body:
                        info[key] = body[key]
                if isinstance(body.get("transform"), dict) and isinstance(
                    body["transform"].get("secrets"), list
                ):
                    info["secrets"] = body["transform"]["secrets"]
                self.pipelines[name] = info
            tx = ctx.query_one("transaction")
            if tx:
                ctx.send_json(200, {"ok": "true", "transaction": tx})
            else:
                ctx.send_json(200, {"ok": "true"})
            return
        if method == "GET" and decoded_path == "/api/v1/pipelines":
            name_filter = ctx.query_one("name") or ""
            with self.lock:
                infos = []
                for name in sorted(self.pipelines):
                    if name_filter and name != name_filter:
                        continue
                    info = dict(self.pipelines[name])
                    counts: dict[str, int] = {}
                    for job in self.jobs.values():
                        if job.get("pipeline") == name:
                            state = job.get("state", "")
                            counts[state] = counts.get(state, 0) + 1
                    info["jobCounts"] = counts
                    infos.append(info)
            ctx.send_json(200, infos)
            return
        match = re.fullmatch(
            r"/api/v1/pipelines/([^/]+)/(start|stop|trigger|run)", decoded_path
        )
        if match and method == "POST":
            name, action = match.groups()
            with self.lock:
                info = self.pipelines.get(name)
            if info is None:
                ctx.send_error_json(404, f'pipeline "{name}" not found')
                return
            if action == "start":
                with self.lock:
                    info["stopped"] = False
                    info["state"] = "running"
                ctx.send_json(200, {"ok": "true"})
                return
            if action == "stop":
                with self.lock:
                    info["stopped"] = True
                    info["state"] = "paused"
                ctx.send_json(200, {"ok": "true"})
                return
            if action == "trigger":
                ctx.send_json(200, {"ok": "true"})
                return
            body = _json_body(ctx)
            with self.lock:
                self.job_counter += 1
                job_id = f"job-{self.job_counter:04d}"
                state = self.run_job_state
                job = {
                    "id": job_id,
                    "pipeline": name,
                    "state": state,
                    "inputCommits": list(body.get("provenance") or []),
                    "outputCommit": f"out-{job_id}" if state == "success" else "",
                    "started": "2026-12-17T00:00:00Z",
                    "finished": "2026-12-17T00:00:01Z" if state in (
                        "success", "failure", "killed", "skipped"
                    ) else "",
                    "imageDigest": None,
                }
                if body.get("job"):
                    job["manual"] = True
                self.jobs[job_id] = job
            ctx.send_json(200, job)
            return
        match = re.fullmatch(r"/api/v1/pipelines/([^/]+)", decoded_path)
        if match:
            name = match.group(1)
            if method == "GET":
                ancestry = ctx.query_one("ancestry")
                with self.lock:
                    info = self.pipelines.get(name)
                if info is None:
                    ctx.send_error_json(404, f'pipeline "{name}" not found')
                    return
                if ancestry and ancestry != "0":
                    ctx.send_error_json(
                        400, f'pipeline "{name}" has no version at ancestry {ancestry}'
                    )
                    return
                out = dict(info)
                counts: dict[str, int] = {}
                for job in self.jobs.values():
                    if job.get("pipeline") == name:
                        counts[job.get("state", "")] = (
                            counts.get(job.get("state", ""), 0) + 1
                        )
                out["jobCounts"] = counts
                ctx.send_json(200, out)
                return
            if method == "DELETE":
                force = ctx.query_one("force") == "1"
                keep_repo = ctx.query_one("keepRepo") == "1"
                with self.lock:
                    if name in self.pipelines:
                        if not force:
                            for other_name, other in self.pipelines.items():
                                if other_name == name:
                                    continue
                                text = json.dumps(other.get("input") or {})
                                if f'"{name}"' in text:
                                    ctx.send_error_json(
                                        400,
                                        f'pipeline "{name}" has downstream consumers; force required',
                                    )
                                    return
                        del self.pipelines[name]
                        for job_id, job in list(self.jobs.items()):
                            if job.get("pipeline") == name:
                                self.jobs.pop(job_id, None)
                ctx.send_json(200, {"ok": "true"})
                return

        # ---- job artifacts ----
        match = re.fullmatch(r"/api/v1/jobs/([^/]+)/artifacts", decoded_path)
        if match:
            ref = match.group(1)
            with self.lock:
                rec = self._resolve_job_locked(ref)
                if rec is None:
                    ctx.send_error_json(
                        404, f'job "{ref}" not found: specify a Job or an OutputCommit'
                    )
                    return
                job_id = rec["id"]
                if method == "POST":
                    body = _json_body(ctx)
                    paths = body.get("paths") or []
                    directory = body.get("directory") or ""
                    source = body.get("source") or "out"
                    manifest = self._artifact_manifest_locked(rec)
                    declaration: dict[str, Any] = {}
                    if paths:
                        declaration["paths"] = list(paths)
                    if directory:
                        declaration["directory"] = directory
                    declaration["source"] = source
                    if declaration not in manifest["declarations"]:
                        manifest["declarations"].append(declaration)
                    wanted: list[str] = list(paths)
                    if directory:
                        prefix = directory.rstrip("/") + "/"
                        for key_job, key_path in self.artifact_blobs:
                            if key_job == job_id and key_path.startswith(prefix):
                                wanted.append(key_path)
                    existing_paths = {a["path"] for a in manifest["artifacts"]}
                    for rel in wanted:
                        if rel in existing_paths:
                            continue
                        blob = self.artifact_blobs.get((job_id, rel))
                        if blob is None:
                            continue
                        manifest["artifacts"].append(self._artifact_entry(rel, blob))
                        existing_paths.add(rel)
                    manifest["capturedAt"] = "2026-12-17T00:05:00Z"
                    self.artifact_manifests[job_id] = manifest
                    ctx.send_json(200, self._enrich_artifacts_locked(job_id, manifest))
                    return
                if method == "GET":
                    manifest = self._artifact_manifest_locked(rec)
                    enriched = self._enrich_artifacts_locked(job_id, manifest)
                    paged = any(
                        ctx.query_one(key) is not None
                        for key in ("limit", "offset", "page")
                    )
                    if not paged:
                        ctx.send_json(200, enriched)
                        return
                    try:
                        limit = int(ctx.query_one("limit") or "0")
                        offset = int(ctx.query_one("offset") or "0")
                        page_raw = ctx.query_one("page")
                        if ctx.query_one("page") is not None and ctx.query_one("offset") is not None:
                            raise ValueError("artifact pagination accepts page or offset, not both")
                        if page_raw is not None:
                            page_num = int(page_raw)
                            if page_num < 0:
                                raise ValueError("artifact page must be a non-negative integer")
                            if page_num > 0 and limit == 0:
                                raise ValueError("artifact page requires a positive limit")
                            offset = page_num * limit
                        if limit < 0 or offset < 0:
                            raise ValueError("artifact pagination values must not be negative")
                    except ValueError as exc:
                        ctx.send_error_json(400, str(exc))
                        return
                    all_artifacts = enriched["artifacts"]
                    start = min(offset, len(all_artifacts))
                    end = len(all_artifacts)
                    if limit > 0 and start + limit < end:
                        end = start + limit
                    page_out = dict(enriched)
                    page_out["artifacts"] = all_artifacts[start:end]
                    page_out["total"] = len(all_artifacts)
                    page_out["offset"] = offset
                    page_out["limit"] = limit
                    page_out["hasMore"] = end < len(all_artifacts)
                    if page_out["hasMore"]:
                        page_out["nextOffset"] = end
                    ctx.send_json(200, page_out)
                    return
        match = re.fullmatch(r"/api/v1/jobs/([^/]+)/artifacts/(.+)", decoded_path)
        if match and method == "GET":
            ref, rel = match.groups()
            with self.lock:
                rec = self._resolve_job_locked(ref)
                if rec is None:
                    ctx.send_error_json(
                        404, f'job "{ref}" not found: specify a Job or an OutputCommit'
                    )
                    return
                job_id = rec["id"]
                manifest = self._artifact_manifest_locked(rec)
                artifact = next(
                    (a for a in manifest["artifacts"] if a["path"] == rel), None
                )
                if artifact is None:
                    ctx.send_error_json(
                        404, f'artifact "{rel}" not found in job "{job_id}"'
                    )
                    return
                blob = self.artifact_blobs.get((job_id, rel))
                if blob is None:
                    ctx.send_error_json(
                        404, f'artifact "{rel}" content is no longer available'
                    )
                    return
                digest = hashlib.sha256(blob).hexdigest()
                headers = {
                    "Content-Type": artifact.get("contentType") or "application/octet-stream",
                    "X-Sandman-Artifact-Digest": digest,
                }
                if ctx.query_one("download") == "true":
                    basename = rel.rsplit("/", 1)[-1]
                    headers["Content-Disposition"] = f'attachment; filename="{basename}"'
                ctx.send_bytes(200, blob, headers=headers)
            return

        # ---- job datums ----
        match = re.fullmatch(r"/api/v1/jobs/([^/]+)/datums", decoded_path)
        if match and method == "GET":
            job_id = match.group(1)
            with self.lock:
                if job_id not in self.jobs:
                    ctx.send_error_json(404, f'job "{job_id}" not found')
                    return
                datums = list(self.datums_by_job.get(job_id, []))
            try:
                limit = int(ctx.query_one("limit") or "0")
                page_num = int(ctx.query_one("page") or "0")
            except ValueError:
                ctx.send_error_json(400, "invalid datum pagination")
                return
            n = len(datums)
            if limit > 0:
                total_pages = (n + limit - 1) // limit if n else 0
                if page_num >= total_pages:
                    ctx.send_error_json(
                        400, f"page {page_num} out of range: {total_pages} page(s)"
                    )
                    return
                start = page_num * limit
                sliced = datums[start : start + limit]
            else:
                total_pages = 1 if n else 0
                sliced = datums
            ctx.send_json(
                200,
                {"datums": sliced, "totalPages": total_pages, "page": page_num},
            )
            return
        match = re.fullmatch(r"/api/v1/jobs/([^/]+)/datums/([^/]+)/restart", decoded_path)
        if match and method == "POST":
            job_id, datum_id = match.groups()
            with self.lock:
                if job_id not in self.jobs:
                    ctx.send_error_json(404, f'job "{job_id}" not found')
                    return
                found = any(
                    d.get("id") == datum_id
                    for d in self.datums_by_job.get(job_id, [])
                )
            if not found:
                ctx.send_error_json(404, f'datum "{datum_id}" not found')
                return
            ctx.send_json(200, {"ok": "true"})
            return
        match = re.fullmatch(r"/api/v1/jobs/([^/]+)/datums/([^/]+)", decoded_path)
        if match and method == "GET":
            job_id, datum_id = match.groups()
            with self.lock:
                if job_id not in self.jobs:
                    ctx.send_error_json(404, f'job "{job_id}" not found')
                    return
                found = next(
                    (
                        d
                        for d in self.datums_by_job.get(job_id, [])
                        if d.get("id") == datum_id
                    ),
                    None,
                )
            if found is None:
                ctx.send_error_json(404, f'datum "{datum_id}" not found')
                return
            ctx.send_json(200, found)
            return

        # ---- job query/cancel/stop/delete and logs ----
        if method == "GET" and decoded_path == "/api/v1/jobs/query":
            try:
                limit_raw = ctx.query_one("limit")
                limit = int(limit_raw) if limit_raw is not None else 1000
                if limit <= 0:
                    raise ValueError("limit must be a positive integer")
                limit = min(limit, 10000)
                offset_raw = ctx.query_one("offset")
                offset = int(offset_raw) if offset_raw is not None else 0
                if offset < 0:
                    raise ValueError("offset must be a non-negative integer")
                cursor = ctx.query_one("cursor")
                if cursor:
                    offset = int(cursor)
                history_raw = ctx.query_one("history")
                if history_raw is not None:
                    int(history_raw)
            except ValueError as exc:
                ctx.send_error_json(400, str(exc))
                return
            pipeline = ctx.query_one("pipeline")
            output_commit = ctx.query_one("outputCommit")
            states = ctx.query.get("state", [])
            input_commits = ctx.query.get("inputCommit", [])
            with self.lock:
                filtered = []
                for job in self.jobs.values():
                    if pipeline and job.get("pipeline") != pipeline:
                        continue
                    if output_commit and job.get("outputCommit") != output_commit:
                        continue
                    if states and job.get("state") not in states:
                        continue
                    if input_commits:
                        have = set(job.get("inputCommits") or [])
                        if any(commit not in have for commit in input_commits):
                            continue
                    filtered.append(job)
            total = len(filtered)
            page_jobs = filtered[offset : offset + limit]
            has_more = offset + len(page_jobs) < total
            out: dict[str, Any] = {
                "jobs": page_jobs,
                "total": total,
                "limit": limit,
                "offset": offset,
                "hasMore": has_more,
            }
            if has_more:
                out["nextCursor"] = str(offset + len(page_jobs))
            ctx.send_json(200, out)
            return
        match = re.fullmatch(r"/api/v1/jobs/([^/]+)/(cancel|stop)", decoded_path)
        if match and method == "POST":
            job_id = match.group(1)
            with self.lock:
                job = self.jobs.get(job_id)
                if job is None:
                    ctx.send_error_json(404, f'job "{job_id}" not found')
                    return
                if job.get("state") not in (
                    "success",
                    "failure",
                    "killed",
                    "skipped",
                    "crashed",
                ):
                    job["state"] = "killed"
                    job["reason"] = "job cancelled"
                    job["finished"] = "2026-12-17T00:00:02Z"
            ctx.send_json(200, {"ok": "true"})
            return
        if method == "GET" and decoded_path == "/api/v1/logs":
            if ctx.query_one("follow") == "1":
                chunks = self.follow_log_chunks
                if chunks is None:
                    chunks = [
                        (json.dumps({"line": line}) + "\n").encode("utf-8")
                        for line in self.follow_log_lines
                    ]
                ctx.send_chunked(
                    chunks,
                    headers={"Content-Type": "application/x-ndjson"},
                )
                return
            try:
                job_ref = ctx.query_one("job")
                pipeline = ctx.query_one("pipeline")
                datum_path = ctx.query_one("datumPath")
                datum = ctx.query_one("datum")
                if (datum_path or datum) and not job_ref and not pipeline:
                    raise ValueError("a datum filter requires a pipeline or job")
                limit_raw = ctx.query_one("limit")
                limit = None
                if limit_raw is not None:
                    limit = int(limit_raw)
                    if limit < 0:
                        raise ValueError("limit must be a non-negative integer")
                offset_raw = ctx.query_one("offset")
                offset = int(offset_raw) if offset_raw is not None else 0
                if offset < 0:
                    raise ValueError("offset must be a non-negative integer")
                tail_raw = ctx.query_one("tail")
                tail = None
                if tail_raw is not None:
                    tail = int(tail_raw)
                    if tail <= 0:
                        raise ValueError("tail must be a positive integer")
            except ValueError as exc:
                ctx.send_error_json(400, str(exc))
                return
            with self.lock:
                if job_ref:
                    rec = self._resolve_job_locked(job_ref)
                    if rec is None:
                        ctx.send_error_json(404, f'job "{job_ref}" not found')
                        return
                    lines = list(self.log_lines.get(rec["id"], []))
                elif pipeline:
                    lines = []
                    for job in self.jobs.values():
                        if job.get("pipeline") == pipeline:
                            lines.extend(self.log_lines.get(job["id"], []))
                else:
                    lines = []
                    for job_id in sorted(self.log_lines):
                        lines.extend(self.log_lines[job_id])
                if tail is not None:
                    lines = lines[-tail:]
                elif limit is not None:
                    lines = lines[offset : offset + limit]
                elif offset:
                    lines = lines[offset:]
            headers: dict[str, str] = {}
            if self.logs_truncated:
                headers["X-Sandman-Logs-Truncated"] = "true"
                if self.logs_truncated_reason:
                    headers["X-Sandman-Logs-Truncated-Reason"] = (
                        self.logs_truncated_reason
                    )
            ctx.send_json(200, {"lines": lines}, headers=headers or None)
            return
        match = re.fullmatch(r"/api/v1/jobs/([^/]+)", decoded_path)
        if match and method == "DELETE":
            job_id = match.group(1)
            with self.lock:
                if job_id not in self.jobs:
                    ctx.send_error_json(404, f'job "{job_id}" not found')
                    return
                self.jobs.pop(job_id, None)
            ctx.send_json(200, {"ok": "true"})
            return

        # ---- system ----
        if method == "GET" and decoded_path == "/api/v1/version":
            ctx.send_json(200, {"version": "test-daemon-0.3.27"})
            return
        if method == "GET" and decoded_path == "/api/v1/metrics":
            ctx.send_bytes(
                200,
                b"sandman_jobs 0\n",
                headers={"Content-Type": "text/plain; version=0.0.4"},
            )
            return
        if method == "GET" and decoded_path == "/api/v1/dag":
            ctx.send_json(200, {"nodes": [], "edges": []})
            return

        ctx.send_error_json(404, "no such endpoint")

    def _resolve_job_locked(self, ref: str) -> dict[str, Any] | None:
        job = self.jobs.get(ref)
        if job is not None:
            return job
        for candidate in self.jobs.values():
            if candidate.get("outputCommit") == ref:
                return candidate
        return None

    def _artifact_manifest_locked(self, rec: dict[str, Any]) -> dict[str, Any]:
        job_id = rec["id"]
        manifest = self.artifact_manifests.get(job_id)
        if manifest is None:
            manifest = {
                "schemaVersion": 1,
                "jobId": job_id,
                "pipeline": rec.get("pipeline", ""),
                "outputCommit": rec.get("outputCommit", ""),
                "declarations": [],
                "artifacts": [],
            }
            self.artifact_manifests[job_id] = manifest
        return manifest

    def _artifact_entry(self, path: str, data: bytes) -> dict[str, Any]:
        return {
            "path": path,
            "size": len(data),
            "digest": hashlib.sha256(data).hexdigest(),
            "contentType": "text/plain" if path.endswith(".txt") else "application/octet-stream",
            "producer": "test",
        }

    def _enrich_artifacts_locked(
        self, job_id: str, manifest: dict[str, Any]
    ) -> dict[str, Any]:
        out = dict(manifest)
        artifacts = []
        for artifact in manifest.get("artifacts", []):
            item = dict(artifact)
            blob = self.artifact_blobs.get((job_id, artifact["path"]))
            if blob is None:
                item["availability"] = "unavailable"
                item["availabilityReason"] = "content is no longer stored (expired or removed)"
            elif hashlib.sha256(blob).hexdigest() != artifact.get("digest"):
                item["availability"] = "unavailable"
                item["availabilityReason"] = "stored content size does not match the artifact manifest"
            else:
                item["availability"] = "available"
            artifacts.append(item)
        out["artifacts"] = artifacts
        return out

    def _repo_json(self, name: str) -> dict[str, Any]:
        branches = self.repos[name]
        size = 0
        head = branches.get("master")
        if head is not None:
            commit = self.commits.get(head)
            if commit is not None:
                size = sum(len(data) for data in commit["files"].values())
        out: dict[str, Any] = {"name": name, "sizeBytes": size}
        if branches:
            out["branches"] = sorted(branches)
        return out
