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
        match = re.fullmatch(r"/api/v1/jobs/([^/]+)", decoded_path)
        if match and method == "GET":
            job_id = match.group(1)
            with self.lock:
                job = self.jobs.get(job_id)
            if job is None:
                ctx.send_error_json(404, f'job "{job_id}" not found')
                return
            ctx.send_json(200, job)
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
