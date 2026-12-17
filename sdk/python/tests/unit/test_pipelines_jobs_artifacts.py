from __future__ import annotations

import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest

from sandman import (
    ArtifactAvailability,
    ArtifactDeclaration,
    ArtifactFetch,
    BadRequestError,
    ChunkSpec,
    ConflictError,
    ContextRequires,
    DatumFile,
    DatumInfo,
    DatumPage,
    Egress,
    GitInput,
    Input,
    IntegrityError,
    InvalidArgumentError,
    Job,
    JobArtifacts,
    JobArtifactsPage,
    JobPage,
    JobQuery,
    JobState,
    LogQuery,
    LogResult,
    LogStream,
    MAX_BUFFERED_BYTES,
    NotFoundError,
    OperationTimeoutError,
    PipelineSpec,
    PipelineInfo,
    PipelineState,
    ProtocolError,
    ResourceLimits,
    ResourceRequests,
    Parallelism,
    Sandman,
    SecretMount,
    Service,
    Spout,
    Transform,
    Trigger,
    UnsupportedSchemaVersionError,
    UnsupportedFeatureError,
    UsageError,
    ValidationError,
)

try:
    from tests.fake_sandman import FakeSandmanBackend
    from tests.helpers import FakeServer
except ImportError:  # pragma: no cover
    from fake_sandman import FakeSandmanBackend
    from helpers import FakeServer


class _Boom(Exception):
    pass


def _add_job(
    backend: FakeSandmanBackend,
    job_id: str,
    *,
    pipeline: str = "p",
    state: str = "success",
    output_commit: str = "",
    input_commits: tuple[str, ...] = (),
) -> dict:
    doc = {
        "id": job_id,
        "pipeline": pipeline,
        "state": state,
        "inputCommits": list(input_commits),
        "outputCommit": output_commit,
        "started": "2026-12-17T00:00:00Z",
        "finished": "2026-12-17T00:00:01Z",
        "imageDigest": None,
    }
    backend.jobs[job_id] = doc
    return doc


class ModelCodecTests(unittest.TestCase):
    def test_pipeline_spec_codec_nested_inputs_and_validation(self) -> None:
        spec = PipelineSpec(
            name="train",
            description="train on raw-data",
            input=Input(
                name="training_files",
                cross=[
                    Input(repo="raw", glob="/*.csv"),
                    Input(repo="labels", glob="/*.json", lazy=True, git=None),
                ],
            ),
            transform=Transform(
                image="python:3.12-slim",
                cmd=["sh", "-c", "python train.py"],
                env={"MODE": "fast"},
                datum_timeout=1.5,
                job_timeout=30,
                resource_requests=ResourceRequests(
                    cpu=2, memory="4G", disk="10G", gpu=1
                ),
                resource_limits=ResourceLimits(cpu=1.5, memory="2G"),
                secrets=[SecretMount(name="api", env_var="API_KEY")],
            ),
            output_branch="master",
            max_queue_size=4,
            standby=True,
            update=False,
            parallelism=Parallelism(constant=2),
            chunk_spec=ChunkSpec(number=3),
            requires=ContextRequires(pack="ctx@main", subject="s1"),
            service=None,
        )
        encoded = spec.to_json()
        self.assertEqual(encoded["name"], "train")
        self.assertEqual(encoded["outputBranch"], "master")
        self.assertEqual(encoded["maxQueueSize"], 4)
        self.assertTrue(encoded["standby"])
        self.assertNotIn("update", encoded)
        self.assertEqual(encoded["transform"]["datumTimeout"], "1.5s")
        self.assertEqual(encoded["transform"]["jobTimeout"], "30s")
        self.assertEqual(
            encoded["transform"]["resourceRequests"],
            {"memory": "4G", "cpu": 2, "disk": "10G", "gpu": 1},
        )
        self.assertEqual(
            encoded["transform"]["resourceLimits"],
            {"memory": "2G", "cpu": 1.5},
        )
        self.assertEqual(
            encoded["transform"]["secrets"],
            [{"name": "api", "envVar": "API_KEY"}],
        )
        self.assertEqual(
            encoded["input"]["cross"][0],
            {"repo": "raw", "glob": "/*.csv"},
        )
        self.assertTrue(encoded["input"]["cross"][1]["lazy"])
        self.assertEqual(encoded["parallelism"], {"constant": 2})
        self.assertEqual(encoded["chunkSpec"], {"number": 3})
        self.assertEqual(
            encoded["requires"],
            {"pack": "ctx@main", "subject": "s1"},
        )

        # ADR-level top-level secrets field is folded into transform.secrets
        # so the strict server Pipeline decoder accepts the document.
        with_secrets = PipelineSpec(
            name="p",
            transform=Transform(cmd=["true"]),
            secrets=[SecretMount(name="s", key="k", env_var="SECRET_K")],
        )
        self.assertEqual(
            with_secrets.to_json()["transform"]["secrets"],
            [{"name": "s", "key": "k", "envVar": "SECRET_K"}],
        )
        with self.assertRaises(ValidationError):
            PipelineSpec(
                name="p",
                transform=Transform(
                    cmd=["true"], secrets=[SecretMount(name="a", env_var="A")]
                ),
                secrets=[SecretMount(name="b", env_var="B")],
            ).to_json()
        with self.assertRaises(ValidationError):
            PipelineSpec(name="p", secrets=[SecretMount(name="a", env_var="A")]).to_json()

        # Dataclass construction rejects unknown keywords (typos).
        with self.assertRaises(TypeError):
            PipelineSpec(name="p", unknown_field=1)  # type: ignore[call-arg]
        with self.assertRaises(ValidationError):
            Transform(cmd=["true"], resource_requests=ResourceRequests(cpu=float("nan"))).to_json()
        with self.assertRaises(ValidationError):
            Transform(cmd="not-a-list").to_json()  # type: ignore[arg-type]
        with self.assertRaises(ValidationError):
            Input(cross="not-a-list").to_json()  # type: ignore[arg-type]

        union = Input(
            name="all",
            union=[Input(name="a", repo="r1", glob="/*"), Input(name="b", repo="r2", glob="/*")],
        )
        self.assertEqual(
            union.to_json(),
            {
                "name": "all",
                "union": [
                    {"name": "a", "repo": "r1", "glob": "/*"},
                    {"name": "b", "repo": "r2", "glob": "/*"},
                ],
            },
        )
        cron = Input(name="tick", cron="@every 1m", overwrite=True, trigger=Trigger(size_bytes=10, branch="b"))
        self.assertEqual(
            cron.to_json(),
            {
                "name": "tick",
                "cron": "@every 1m",
                "overwrite": True,
                "trigger": {"sizeBytes": 10, "branch": "b"},
            },
        )
        git = Input(name="ext", git=GitInput(url="https://example/repo.git", branch="main"))
        self.assertEqual(
            git.to_json(),
            {"name": "ext", "git": {"url": "https://example/repo.git", "branch": "main"}},
        )
        composite = PipelineSpec(
            name="p",
            transform=Transform(cmd=["true"]),
            input=Input(repo="r", glob="/*"),
            spout=Spout(overwrite=True, marker="markers"),
            egress=Egress(url="file:///tmp/out"),
            service=Service(internal_port=8080, external_port=18080, annotations={"a": "b"}),
            framework="",
            quality={"checks": ["nonempty"]},
        )
        doc = composite.to_json()
        self.assertEqual(doc["spout"], {"overwrite": True, "marker": "markers"})
        self.assertEqual(doc["egress"], {"url": "file:///tmp/out"})
        self.assertEqual(
            doc["service"],
            {"internalPort": 8080, "externalPort": 18080, "annotations": {"a": "b"}},
        )
        self.assertEqual(doc["quality"], {"checks": ["nonempty"]})
        self.assertNotIn("framework", doc)

    def test_pipeline_info_decode_ignores_additive_fields_and_roundtrips(self) -> None:
        info = PipelineInfo._from_json(
            {
                "name": "train",
                "state": PipelineState.STOPPED,
                "reason": "paused",
                "description": "desc",
                "stopped": True,
                "version": 3,
                "transform": {"image": "img", "cmd": ["sh"], "resourceLimits": {"cpu": 2}},
                "input": {"repo": "raw", "glob": "/*", "cross": []},
                "maxQueueSize": 5,
                "autoscaling": True,
                "standby": False,
                "outputBranch": "master",
                "reprocess": True,
                "enableStats": True,
                "secrets": [{"name": "s", "envVar": "S"}],
                "placement": "gpu",
                "requires": {"pack": "ctx@main", "subject": "sub"},
                "quality": {"checks": []},
                "jobCounts": {"success": 2, "failure": 1},
                "futureField": {"ignored": True},
            }
        )
        self.assertEqual(info.name, "train")
        self.assertEqual(info.state, "stopped")
        self.assertTrue(info.stopped)
        self.assertEqual(info.version, 3)
        self.assertIsNotNone(info.transform)
        self.assertEqual(info.transform.resource_limits.cpu, 2)
        self.assertEqual(info.input.repo, "raw")
        self.assertEqual(info.secrets, (SecretMount(name="s", env_var="S"),))
        self.assertEqual(info.job_counts, {"success": 2, "failure": 1})
        self.assertEqual(info.requires.subject, "sub")
        roundtrip = PipelineInfo._from_json(info.to_json())
        self.assertEqual(roundtrip.name, info.name)
        self.assertEqual(roundtrip.job_counts, info.job_counts)
        self.assertEqual(roundtrip.transform, info.transform)
        self.assertEqual(roundtrip.requires, info.requires)

    def test_artifact_models_versions_and_path_validation(self) -> None:
        manifest = JobArtifacts._from_json(
            {
                "schemaVersion": 1,
                "jobId": "j1",
                "pipeline": "p",
                "outputCommit": "c1",
                "declarations": [{"paths": ["a.txt"], "source": "out"}],
                "artifacts": [
                    {
                        "path": "a.txt",
                        "size": 3,
                        "digest": "abc",
                        "contentType": "text/plain",
                        "availability": "available",
                        "future": 1,
                    }
                ],
                "capturedAt": "2026-12-17T00:05:00Z",
                "additive": True,
            }
        )
        self.assertEqual(manifest.schema_version, 1)
        self.assertEqual(manifest.job_id, "j1")
        self.assertEqual(manifest.artifacts[0].path, "a.txt")
        self.assertEqual(manifest.artifacts[0].availability, ArtifactAvailability.AVAILABLE)
        self.assertEqual(manifest.captured_at.tzinfo is not None, True)
        with self.assertRaises(UnsupportedSchemaVersionError) as ctx:
            JobArtifacts._from_json({"schemaVersion": 99, "jobId": "j", "artifacts": []})
        self.assertEqual(ctx.exception.version, 99)
        page = JobArtifactsPage._from_json(
            {
                "schemaVersion": 1,
                "jobId": "j1",
                "artifacts": [],
                "total": 5,
                "offset": 2,
                "limit": 2,
                "hasMore": True,
                "nextOffset": 4,
            }
        )
        self.assertEqual(page.total, 5)
        self.assertEqual(page.next_offset, 4)
        self.assertTrue(page.has_more)
        self.assertEqual(page.to_json()["nextOffset"], 4)

        declaration = ArtifactDeclaration(
            paths=["a/b.txt"], directory="reports", source="artifacts"
        )
        self.assertEqual(
            declaration.to_json(),
            {"paths": ["a/b.txt"], "directory": "reports", "source": "artifacts"},
        )
        self.assertEqual(ArtifactDeclaration().to_json(), {})
        for bad in ("", "/abs", "../x", "a//b", "a\\b"):
            with self.subTest(bad=bad):
                with self.assertRaises(InvalidArgumentError):
                    ArtifactDeclaration(paths=[bad]).to_json()
        with self.assertRaises(InvalidArgumentError):
            ArtifactDeclaration(directory="../x").to_json()
        with self.assertRaises(InvalidArgumentError):
            ArtifactDeclaration(source="other").to_json()

        fetch = ArtifactFetch._from_json(
            {
                "path": "a.txt",
                "destination": "/tmp/a.txt",
                "size": 3,
                "digest": "abc",
                "contentType": "text/plain",
                "verified": True,
            }
        )
        self.assertEqual(fetch.destination, "/tmp/a.txt")
        self.assertEqual(fetch.content_type, "text/plain")
        self.assertEqual(ArtifactFetch._from_json(fetch.to_json()), fetch)

    def test_query_and_result_models(self) -> None:
        query = JobQuery(
            pipeline="train",
            states=["success", "failure"],
            input_commits=["c1"],
            limit=25,
            offset=50,
            full=True,
            history=2,
        )
        self.assertEqual(
            query.to_query(),
            [
                ("format", "page"),
                ("pipeline", "train"),
                ("full", "1"),
                ("history", "2"),
                ("inputCommit", "c1"),
                ("state", "success"),
                ("state", "failure"),
                ("limit", "25"),
                ("offset", "50"),
            ],
        )
        for bad in (
            JobQuery(states=["bogus"]),
            JobQuery(states="success"),  # type: ignore[arg-type]
            JobQuery(limit=-1),
            JobQuery(offset=-1),
            JobQuery(cursor="c", offset=1),
            JobQuery(history=-2),
            JobQuery(full="yes"),  # type: ignore[arg-type]
        ):
            with self.subTest(bad=bad):
                with self.assertRaises(InvalidArgumentError):
                    bad.to_query()
        page = JobPage._from_json(
            {
                "jobs": [{"id": "j1", "pipeline": "p", "state": "success", "imageDigest": None}],
                "total": 10,
                "limit": 1,
                "offset": 2,
                "nextCursor": "cur",
                "hasMore": True,
                "future": 1,
            }
        )
        self.assertEqual(page.total, 10)
        self.assertEqual(page.next_cursor, "cur")
        self.assertTrue(page.has_more)
        self.assertEqual(page.jobs[0].id, "j1")

        log_query = LogQuery(
            pipeline="p",
            job_id="j1",
            datum_path="in/a.csv",
            datum="abc",
            since=1.5,
            until=10,
            limit=20,
            offset=2,
            tail=5,
            timeout=3,
        )
        self.assertEqual(
            log_query.to_query(),
            [
                ("pipeline", "p"),
                ("datumPath", "in/a.csv"),
                ("datum", "abc"),
                ("job", "j1"),
                ("since", "1.5s"),
                ("until", "10s"),
                ("limit", "20"),
                ("offset", "2"),
                ("tail", "5"),
                ("timeout", "3s"),
            ],
        )
        self.assertIn(("follow", "1"), LogQuery(job_id="j1").to_query(follow=True))
        with self.assertRaises(InvalidArgumentError):
            LogQuery(job_id="j1", limit=-1).to_query()
        with self.assertRaises(InvalidArgumentError):
            LogQuery(job_id="j1", offset=-1).to_query()
        with self.assertRaises(InvalidArgumentError):
            LogQuery(job_id="j1", tail=0).to_query()
        with self.assertRaises(InvalidArgumentError):
            LogQuery(job="j1", job_id="j2").to_query()
        result = LogResult._from_json(
            {"lines": ["a", "b"], "extra": 1}, truncated=True, reason="limit"
        )
        self.assertEqual(result.lines, ("a", "b"))
        self.assertTrue(result.truncated)
        self.assertEqual(result.reason, "limit")
        self.assertEqual(
            LogResult._from_json({"lines": None}).lines,
            (),
        )
        with self.assertRaises(ProtocolError):
            LogResult._from_json({"lines": ["ok", 2]})

        datum = DatumInfo._from_json(
            {
                "id": "d1",
                "state": "success",
                "inputHash": "h",
                "inputFiles": [{"name": "in", "path": "a", "hash": "hh", "size": 2}],
                "outputFiles": [{"name": "out", "path": "b"}],
                "outputCommit": "c",
                "tries": 1,
                "processTime": 0.5,
                "started": "2026-12-17T00:00:00Z",
                "worker": 2,
            }
        )
        self.assertEqual(datum.input_files[0].path, "a")
        self.assertEqual(datum.tries, 1)
        self.assertEqual(datum.worker, 2)
        datum_page = DatumPage._from_json(
            {"datums": [datum.to_json()], "totalPages": 2, "page": 1}
        )
        self.assertEqual(datum_page.total_pages, 2)
        self.assertEqual(datum_page.datums[0].state, "success")
        self.assertEqual(DatumFile._from_json({"name": "n", "path": "p"}).to_json(), {"name": "n", "path": "p"})


class _FakeClientCase(unittest.TestCase):
    def setUp(self) -> None:
        self.backend = FakeSandmanBackend()
        self.server = FakeServer(self.backend).__enter__()
        self.addCleanup(self.server.__exit__, None, None, None)
        self.client = Sandman(addr=self.server.url)
        self.addCleanup(self.client.close)

    def tearDown(self) -> None:
        self.assertEqual(self.server.errors, [])


class PipelineTests(_FakeClientCase):
    def _spec(self, name: str = "p1", *, update: bool = False) -> PipelineSpec:
        return PipelineSpec(
            name=name,
            description="desc",
            input=Input(name="training_files", repo="raw", glob="/*.csv"),
            transform=Transform(image="img", cmd=["sh", "-c", "true"]),
            update=update,
        )

    def test_pipeline_crud_lifecycle_and_run(self) -> None:
        spec = self._spec()
        self.assertIsNone(self.client.pipelines.create(spec))
        req = self.server.requests[-1]
        self.assertEqual((req.method, req.path), ("POST", "/api/v1/pipelines"))
        self.assertEqual(json.loads(req.body), spec.to_json())

        # transaction query parameter stages the create.
        spec2 = self._spec("p2")
        self.client.pipelines.create(spec2, transaction="tx-9")
        self.assertEqual(self.server.requests[-1].query_one("transaction"), "tx-9")

        pipelines = self.client.pipelines.list()
        self.assertEqual([p.name for p in pipelines], ["p1", "p2"])
        self.assertEqual(pipelines[0].transform.image, "img")
        self.assertEqual(pipelines[0].input.repo, "raw")
        self.assertEqual(pipelines[0].state, "running")

        self.client.pipelines.list(history=2, name="p1", allow_incomplete=True)
        req = self.server.requests[-1]
        self.assertEqual(req.query_one("history"), "2")
        self.assertEqual(req.query_one("name"), "p1")
        self.assertEqual(req.query_one("allowIncomplete"), "1")

        inspected = self.client.pipelines.inspect("p1")
        self.assertEqual(inspected.name, "p1")
        with self.assertRaises(BadRequestError):
            self.client.pipelines.inspect("p1", ancestry=2)
        self.assertEqual(self.server.requests[-1].query_one("ancestry"), "2")

        with self.assertRaises(NotFoundError) as ctx:
            self.client.pipelines.inspect("missing")
        self.assertEqual(ctx.exception.status, 404)

        self.client.pipelines.stop("p1")
        self.assertEqual(self.server.requests[-1].path, "/api/v1/pipelines/p1/stop")
        paused = self.client.pipelines.inspect("p1")
        self.assertTrue(paused.stopped)
        self.assertEqual(paused.state, "paused")
        self.client.pipelines.start("p1")
        self.assertEqual(self.server.requests[-1].path, "/api/v1/pipelines/p1/start")
        self.client.pipelines.trigger("p1")
        self.assertEqual(self.server.requests[-1].path, "/api/v1/pipelines/p1/trigger")

        job = self.client.pipelines.run(
            "p1", provenance=["c1", "c2"], job_id="old-job"
        )
        req = self.server.requests[-1]
        self.assertEqual(req.path, "/api/v1/pipelines/p1/run")
        self.assertEqual(
            json.loads(req.body), {"provenance": ["c1", "c2"], "job": "old-job"}
        )
        self.assertEqual(job.pipeline, "p1")
        self.assertEqual(job.state, JobState.SUCCESS)
        self.assertEqual(job.input_commits, ("c1", "c2"))

        default_run = self.client.pipelines.run("p1")
        self.assertEqual(json.loads(self.server.requests[-1].body), {})
        self.assertTrue(default_run.id)

        # Domain failure remains typed data, not an exception.
        self.backend.run_job_state = "failure"
        failed_job = self.client.pipelines.run("p1")
        self.assertEqual(failed_job.state, JobState.FAILURE)
        self.backend.run_job_state = "success"

        self.client.pipelines.delete("p1", force=True, keep_repo=True)
        req = self.server.requests[-1]
        self.assertEqual(req.method, "DELETE")
        self.assertEqual(req.path, "/api/v1/pipelines/p1")
        self.assertEqual(req.query_one("force"), "1")
        self.assertEqual(req.query_one("keepRepo"), "1")
        with self.assertRaises(NotFoundError):
            self.client.pipelines.inspect("p1")
        with self.assertRaises(NotFoundError):
            self.client.pipelines.run("p1")

    def test_pipeline_validation_and_server_error_mapping(self) -> None:
        before = len(self.server.requests)
        with self.assertRaises(InvalidArgumentError):
            self.client.pipelines.create("not-a-spec")  # type: ignore[arg-type]
        with self.assertRaises(InvalidArgumentError):
            self.client.pipelines.create(self._spec(), transaction="")
        with self.assertRaises(InvalidArgumentError):
            self.client.pipelines.list(history=-2)
        with self.assertRaises(InvalidArgumentError):
            self.client.pipelines.list(allow_incomplete="yes")  # type: ignore[arg-type]
        with self.assertRaises(InvalidArgumentError):
            self.client.pipelines.inspect("p1", ancestry=-1)
        with self.assertRaises(InvalidArgumentError):
            self.client.pipelines.delete("p1", force="yes")  # type: ignore[arg-type]
        with self.assertRaises(InvalidArgumentError):
            self.client.pipelines.run("p1", provenance=[""])
        with self.assertRaises(InvalidArgumentError):
            self.client.pipelines.run("p1", job_id="")
        with self.assertRaises(InvalidArgumentError):
            self.client.pipelines.create(Transform(cmd=["true"]))  # type: ignore[arg-type]
        self.assertEqual(len(self.server.requests), before)

        # Duplicate create is a typed 400 API error with the server message.
        self.client.pipelines.create(self._spec())
        with self.assertRaises(BadRequestError) as ctx:
            self.client.pipelines.create(self._spec())
        self.assertEqual(ctx.exception.status, 400)
        self.assertEqual(ctx.exception.code, "api_error")
        self.assertEqual(ctx.exception.exit_code, 1)
        self.assertIn("already exists", ctx.exception.message)
        self.assertEqual(ctx.exception.to_error_envelope()["error"]["status"], 400)

        # An invalid server spec rejection is also BadRequestError.
        def app(ctx):
            if ctx.method == "POST" and ctx.path == "/api/v1/pipelines":
                ctx.send_error_json(400, "invalid transform: missing cmd")
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(app) as srv:
            client = Sandman(addr=srv.url)
            with self.assertRaises(BadRequestError) as err:
                client.pipelines.create(self._spec())
            self.assertEqual(err.exception.status, 400)
            self.assertIn("missing cmd", err.exception.message)
            client.close()


class JobTests(_FakeClientCase):
    def test_job_query_pagination_and_iter(self) -> None:
        for index in range(4):
            _add_job(self.backend, f"j{index}", state="success")
        _add_job(self.backend, "j4", state="failure")

        page = self.client.jobs.list(
            JobQuery(pipeline="p", states=["success"], limit=2)
        )
        req = self.server.requests[-1]
        self.assertEqual(req.path, "/api/v1/jobs/query")
        self.assertEqual(req.query_one("format"), "page")
        self.assertEqual(req.query_one("pipeline"), "p")
        self.assertEqual(req.query_one("state"), "success")
        self.assertEqual(req.query_one("limit"), "2")
        self.assertEqual(page.total, 4)
        self.assertEqual([job.id for job in page.jobs], ["j0", "j1"])
        self.assertTrue(page.has_more)
        self.assertEqual(page.next_cursor, "2")

        page2 = self.client.jobs.list(JobQuery(pipeline="p", states=["success"], limit=2, offset=2))
        self.assertEqual(self.server.requests[-1].query_one("offset"), "2")
        self.assertEqual([job.id for job in page2.jobs], ["j2", "j3"])
        self.assertFalse(page2.has_more)

        jobs = list(self.client.jobs.iter(JobQuery(pipeline="p"), page_size=2))
        self.assertEqual([job.id for job in jobs], ["j0", "j1", "j2", "j3", "j4"])
        query_requests = [
            r for r in self.server.requests if r.path == "/api/v1/jobs/query"
        ]
        # iter used the server's nextCursor after the first page.
        self.assertEqual(query_requests[-3].query_one("limit"), "2")
        self.assertEqual(query_requests[-2].query_one("cursor"), "2")
        self.assertIsNone(query_requests[-2].query_one("offset"))

        # Offset fallback when a server omits nextCursor.
        def no_cursor_app(ctx):
            if ctx.path == "/api/v1/jobs/query":
                offset = int(ctx.query_one("offset") or "0")
                limit = int(ctx.query_one("limit") or "100")
                all_jobs = [{"id": f"x{i}", "state": "success"} for i in range(3)]
                sliced = all_jobs[offset : offset + limit]
                ctx.send_json(
                    200,
                    {
                        "jobs": sliced,
                        "total": 3,
                        "limit": limit,
                        "offset": offset,
                        "hasMore": offset + len(sliced) < 3,
                    },
                )
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(no_cursor_app) as srv:
            client = Sandman(addr=srv.url)
            got = list(client.jobs.iter(page_size=2))
            self.assertEqual([j.id for j in got], ["x0", "x1", "x2"])
            self.assertEqual([r.query_one("offset") for r in srv.requests], [None, "2"])
            client.close()

    def test_iter_guards_repeated_cursor_and_empty_page(self) -> None:
        calls = {"n": 0}

        def repeated_cursor(ctx):
            if ctx.path == "/api/v1/jobs/query":
                calls["n"] += 1
                ctx.send_json(
                    200,
                    {
                        "jobs": [{"id": "j1", "state": "success"}],
                        "total": 5,
                        "limit": 1,
                        "hasMore": True,
                        "nextCursor": "same",
                    },
                )
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(repeated_cursor) as srv:
            client = Sandman(addr=srv.url)
            got = list(client.jobs.iter(page_size=1))
            self.assertEqual([j.id for j in got], ["j1"])
            self.assertEqual(calls["n"], 2)
            client.close()

        empty_calls = {"n": 0}

        def empty_page(ctx):
            if ctx.path == "/api/v1/jobs/query":
                empty_calls["n"] += 1
                ctx.send_json(
                    200,
                    {
                        "jobs": [],
                        "total": 2,
                        "limit": 1,
                        "hasMore": True,
                        "nextCursor": "next",
                    },
                )
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(empty_page) as srv:
            client = Sandman(addr=srv.url)
            self.assertEqual(list(client.jobs.iter(page_size=1)), [])
            self.assertEqual(empty_calls["n"], 1)
            client.close()

    def test_job_query_validation_before_request(self) -> None:
        before = len(self.server.requests)
        for bad_query in (
            JobQuery(states=["bogus"]),
            JobQuery(limit=-1),
            JobQuery(offset=-1),
            JobQuery(cursor="c", offset=1),
        ):
            with self.subTest(bad_query=bad_query):
                with self.assertRaises(InvalidArgumentError):
                    self.client.jobs.list(bad_query)
                with self.assertRaises(InvalidArgumentError):
                    list(self.client.jobs.iter(bad_query))
        for bad_page_size in (0, -1, True, 1.5):
            with self.subTest(bad_page_size=bad_page_size):
                with self.assertRaises(InvalidArgumentError):
                    self.client.jobs.iter(page_size=bad_page_size)  # type: ignore[arg-type]
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.list("not-a-query")  # type: ignore[arg-type]
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.iter("not-a-query")  # type: ignore[arg-type]
        self.assertEqual(len(self.server.requests), before)

    def test_job_get_wait_cancel_stop_delete_and_errors(self) -> None:
        _add_job(self.backend, "j1", output_commit="out-1", state="running")
        got = self.client.jobs.get("j1")
        self.assertEqual(got.id, "j1")
        self.assertEqual(got.output_commit, "out-1")
        with self.assertRaises(NotFoundError):
            self.client.jobs.get("missing")
        with self.assertRaises(NotFoundError):
            self.client.jobs.cancel("missing")
        with self.assertRaises(NotFoundError):
            self.client.jobs.stop("missing")
        with self.assertRaises(NotFoundError):
            self.client.jobs.delete("missing")

        self.client.jobs.cancel("j1")
        self.assertEqual(self.server.requests[-1].path, "/api/v1/jobs/j1/cancel")
        self.assertEqual(self.client.jobs.get("j1").state, JobState.KILLED)
        self.client.jobs.stop("j1")
        self.assertEqual(self.server.requests[-1].path, "/api/v1/jobs/j1/stop")
        self.client.jobs.delete("j1")
        self.assertEqual(self.server.requests[-1].method, "DELETE")
        with self.assertRaises(NotFoundError):
            self.client.jobs.get("j1")

        # wait timeout classification accepts 400 "timed out" messages too.
        _add_job(self.backend, "slow")
        self.backend.wait_override = (400, {"error": "job timed out after 1s"})
        with self.assertRaises(OperationTimeoutError) as timeout_ctx:
            self.client.jobs.wait("slow", timeout=1.0)
        self.assertEqual(timeout_ctx.exception.code, "operation_failed")
        # Server 409 conflicts map to ConflictError with structured fields.
        self.backend.wait_override = (
            409,
            {
                "error": "stale head",
                "code": "stale_head",
                "repo": "r",
                "branch": "master",
                "expected": "a",
                "actual": "b",
            },
        )
        with self.assertRaises(ConflictError) as conflict_ctx:
            self.client.jobs.wait("slow")
        self.assertEqual(conflict_ctx.exception.status, 409)
        self.assertEqual(conflict_ctx.exception.expected_head, "a")
        self.assertEqual(conflict_ctx.exception.actual_head, "b")
        self.backend.wait_override = None

        def error_app(ctx):
            if ctx.path == "/api/v1/jobs/jcan/cancel":
                ctx.send_error_json(
                    409,
                    "job is already terminal",
                    code="conflict",
                )
                return
            if ctx.path == "/api/v1/jobs/jnf/cancel":
                ctx.send_error_json(404, 'job "jnf" not found')
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(error_app) as srv:
            client = Sandman(addr=srv.url)
            with self.assertRaises(ConflictError) as err:
                client.jobs.cancel("jcan")
            self.assertEqual(err.exception.status, 409)
            with self.assertRaises(NotFoundError):
                client.jobs.cancel("jnf")
            client.close()

    def test_datums_listing_iteration_inspect_and_restart(self) -> None:
        _add_job(self.backend, "jd")
        self.backend.datums_by_job["jd"] = [
            {"id": f"d{i}", "state": "success", "inputFiles": [], "outputFiles": []}
            for i in range(3)
        ]
        page = self.client.jobs.datums("jd", limit=2, page=0)
        self.assertEqual(page.total_pages, 2)
        self.assertEqual([d.id for d in page.datums], ["d0", "d1"])
        self.assertEqual(self.server.requests[-1].query_one("limit"), "2")
        self.assertEqual(
            [d.id for d in self.client.jobs.iter_datums("jd", page_size=2)],
            ["d0", "d1", "d2"],
        )
        datum = self.client.jobs.datum("jd", "d1")
        self.assertEqual(datum.id, "d1")
        self.client.jobs.restart_datum("jd", "d1")
        self.assertTrue(self.server.requests[-1].path.endswith("/datums/d1/restart"))
        with self.assertRaises(NotFoundError):
            self.client.jobs.datum("jd", "missing")
        with self.assertRaises(BadRequestError):
            self.client.jobs.datums("jd", limit=2, page=5)
        before = len(self.server.requests)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.datums("jd", limit=-1)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.iter_datums("jd", page_size=0)
        self.assertEqual(len(self.server.requests), before)


class LogTests(_FakeClientCase):
    def test_logs_query_truncation_and_error_paths(self) -> None:
        _add_job(self.backend, "j1", pipeline="p")
        self.backend.log_lines["j1"] = ["line-1", "line-2", "line-3"]
        result = self.client.jobs.logs(
            LogQuery(job_id="j1", limit=2, offset=1, timeout=3)
        )
        req = self.server.requests[-1]
        self.assertEqual(req.path, "/api/v1/logs")
        self.assertEqual(req.query_one("job"), "j1")
        self.assertEqual(req.query_one("limit"), "2")
        self.assertEqual(req.query_one("offset"), "1")
        self.assertEqual(req.query_one("timeout"), "3s")
        self.assertEqual(result.lines, ("line-2", "line-3"))
        self.assertFalse(result.truncated)

        self.backend.logs_truncated = True
        self.backend.logs_truncated_reason = "limit"
        truncated = self.client.jobs.logs(LogQuery(pipeline="p"))
        self.assertTrue(truncated.truncated)
        self.assertEqual(truncated.reason, "limit")
        self.assertEqual(truncated.lines, ("line-1", "line-2", "line-3"))
        self.assertEqual(self.server.requests[-1].query_one("pipeline"), "p")

        with self.assertRaises(NotFoundError):
            self.client.jobs.logs(LogQuery(job_id="missing"))
        with self.assertRaises(BadRequestError):
            self.client.jobs.logs(LogQuery(datum_path="a.csv"))

        before = len(self.server.requests)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.logs(LogQuery(job_id="j1", limit=-1))
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.logs(LogQuery(job_id="j1", offset=-1))
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.logs(LogQuery(job_id="j1", tail=0))
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.logs("not-a-query")  # type: ignore[arg-type]
        self.assertEqual(len(self.server.requests), before)

        def malformed_json_app(ctx):
            if ctx.path == "/api/v1/logs":
                ctx.send_bytes(200, b"not-json", headers={"Content-Type": "application/json"})
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(malformed_json_app) as srv:
            client = Sandman(addr=srv.url)
            with self.assertRaises(ProtocolError):
                client.jobs.logs()
            client.close()

        def oversized_app(ctx):
            if ctx.path == "/api/v1/logs":
                ctx.send_bytes(
                    200,
                    b"",
                    headers={"Content-Length": str(MAX_BUFFERED_BYTES + 1)},
                )
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(oversized_app) as srv:
            client = Sandman(addr=srv.url)
            with self.assertRaises(UsageError) as err:
                client.jobs.logs()
            self.assertIn("MAX_BUFFERED_BYTES", err.exception.message)
            client.close()

    def test_follow_logs_ndjson_lazy_decode_and_close(self) -> None:
        _add_job(self.backend, "j1", pipeline="p")
        self.backend.follow_log_lines = ["one", "two"]
        with self.client.jobs.follow_logs(LogQuery(job_id="j1")) as stream:
            lines = list(stream)
        self.assertEqual(lines, ["one", "two"])
        req = self.server.requests[-1]
        self.assertEqual(req.path, "/api/v1/logs")
        self.assertEqual(req.query_one("follow"), "1")
        self.assertEqual(req.query_one("job"), "j1")
        self.assertTrue(stream.closed)

        # Split NDJSON records across chunks; blank lines are ignored.
        self.backend.follow_log_chunks = [
            b'{"line":"abc',
            b'def"}\n{"line":',
            b'"second"}\n\n',
            b'{"line":"third"}\n',
        ]
        stream2 = self.client.jobs.follow_logs()
        self.assertEqual(list(stream2), ["abcdef", "second", "third"])
        stream2.close()  # idempotent

        self.backend.follow_log_chunks = [b'{"line":"ok"}\nnot-json\n']
        with self.assertRaises(ProtocolError):
            list(self.client.jobs.follow_logs())

        self.backend.follow_log_chunks = [b'{"nope":"missing-line"}\n']
        with self.assertRaises(ProtocolError):
            list(self.client.jobs.follow_logs())

        class DummyStream:
            def __init__(self) -> None:
                self.closed_calls = 0
                self._chunks = [b'{"line":"first"}\n', b'{"line":"second"}\n']

            def iter_chunks(self, chunk_size=65536):
                yield from self._chunks

            def close(self) -> None:
                self.closed_calls += 1

        dummy = DummyStream()
        log_stream = LogStream(dummy)
        iterator = iter(log_stream)
        self.assertEqual(next(iterator), "first")
        log_stream.close()
        self.assertEqual(dummy.closed_calls, 1)
        log_stream.close()
        self.assertEqual(dummy.closed_calls, 1)
        self.assertTrue(log_stream.closed)
        with self.assertRaises(InvalidArgumentError):
            list(log_stream)

        def follow_error_app(ctx):
            if ctx.path == "/api/v1/logs":
                ctx.send_error_json(404, "no such endpoint")
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(follow_error_app) as srv:
            client = Sandman(addr=srv.url)
            with self.assertRaises(UnsupportedFeatureError) as err:
                client.jobs.follow_logs()
            self.assertEqual(err.exception.status, 404)
            self.assertEqual(err.exception.code, "not_found")
            client.close()


class ArtifactTests(_FakeClientCase):
    def setUp(self) -> None:
        super().setUp()
        _add_job(self.backend, "job-a", pipeline="p", output_commit="out-a")
        self.backend.artifact_blobs[("job-a", "reports/a.txt")] = b"alpha"
        self.backend.artifact_blobs[("job-a", "reports/b.bin")] = b"beta"
        self.backend.artifact_blobs[("job-a", "other.txt")] = b"other"

    def test_declare_list_page_iter_and_availability(self) -> None:
        manifest = self.client.jobs.declare_artifacts(
            "job-a", ArtifactDeclaration(paths=["reports/a.txt"], source="out")
        )
        req = self.server.requests[-1]
        self.assertEqual(req.path, "/api/v1/jobs/job-a/artifacts")
        self.assertEqual(json.loads(req.body), {"paths": ["reports/a.txt"], "source": "out"})
        self.assertEqual(manifest.schema_version, 1)
        self.assertEqual(manifest.job_id, "job-a")
        self.assertEqual(manifest.pipeline, "p")
        self.assertEqual(manifest.artifacts[0].path, "reports/a.txt")
        self.assertEqual(manifest.artifacts[0].size, 5)
        self.assertEqual(
            manifest.artifacts[0].digest, hashlib.sha256(b"alpha").hexdigest()
        )
        self.assertEqual(
            manifest.artifacts[0].availability, ArtifactAvailability.AVAILABLE
        )

        manifest2 = self.client.jobs.declare_artifacts(
            "job-a", ArtifactDeclaration(directory="reports")
        )
        self.assertEqual(
            [a.path for a in manifest2.artifacts], ["reports/a.txt", "reports/b.bin"]
        )

        listed = self.client.jobs.artifacts("job-a")
        self.assertEqual(len(listed.artifacts), 2)
        self.assertEqual(self.server.requests[-1].path, "/api/v1/jobs/job-a/artifacts")

        page = self.client.jobs.artifacts_page("job-a", limit=1, offset=0)
        req = self.server.requests[-1]
        self.assertEqual(req.query_one("limit"), "1")
        self.assertEqual(req.query_one("offset"), "0")
        self.assertEqual(page.total, 2)
        self.assertEqual(page.limit, 1)
        self.assertEqual(page.offset, 0)
        self.assertTrue(page.has_more)
        self.assertEqual(page.next_offset, 1)
        self.assertEqual([a.path for a in page.artifacts], ["reports/a.txt"])
        page2 = self.client.jobs.artifacts_page("job-a", limit=1, offset=1)
        self.assertEqual([a.path for a in page2.artifacts], ["reports/b.bin"])
        self.assertFalse(page2.has_more)
        all_page = self.client.jobs.artifacts_page("job-a", limit=0, offset=0)
        self.assertEqual(len(all_page.artifacts), 2)
        self.assertFalse(all_page.has_more)

        iterated = list(self.client.jobs.iter_artifacts("job-a", page_size=1))
        self.assertEqual(
            [a.path for a in iterated], ["reports/a.txt", "reports/b.bin"]
        )

        # Availability is derived live from the blob store.
        del self.backend.artifact_blobs[("job-a", "reports/b.bin")]
        after = self.client.jobs.artifacts("job-a")
        by_path = {a.path: a for a in after.artifacts}
        self.assertEqual(
            by_path["reports/b.bin"].availability,
            ArtifactAvailability.UNAVAILABLE,
        )
        self.assertIsNotNone(by_path["reports/b.bin"].availability_reason)

    def test_legacy_manifest_served_for_paged_request_is_sliced(self) -> None:
        manifest = {
            "schemaVersion": 1,
            "jobId": "job-a",
            "pipeline": "p",
            "artifacts": [
                {"path": f"f{i}.txt", "size": 1, "digest": "d" * 64}
                for i in range(3)
            ],
        }

        def legacy_app(ctx):
            if ctx.path == "/api/v1/jobs/job-a/artifacts":
                ctx.send_json(200, manifest)
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(legacy_app) as srv:
            client = Sandman(addr=srv.url)
            page = client.jobs.artifacts_page("job-a", limit=2, offset=1)
            self.assertEqual(page.total, 3)
            self.assertEqual(page.offset, 1)
            self.assertEqual(page.limit, 2)
            self.assertEqual([a.path for a in page.artifacts], ["f1.txt", "f2.txt"])
            self.assertFalse(page.has_more)
            client.close()

    def test_iter_artifacts_guard_against_repeated_offset(self) -> None:
        calls = {"n": 0}

        def stuck_app(ctx):
            if ctx.path == "/api/v1/jobs/job-a/artifacts":
                calls["n"] += 1
                ctx.send_json(
                    200,
                    {
                        "schemaVersion": 1,
                        "jobId": "job-a",
                        "artifacts": [
                            {"path": "a.txt", "size": 1, "digest": "d" * 64}
                        ],
                        "total": 2,
                        "offset": 0,
                        "limit": 1,
                        "hasMore": True,
                        "nextOffset": 0,
                    },
                )
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(stuck_app) as srv:
            client = Sandman(addr=srv.url)
            artifacts = list(client.jobs.iter_artifacts("job-a", page_size=1))
            self.assertEqual([a.path for a in artifacts], ["a.txt"])
            self.assertEqual(calls["n"], 1)
            client.close()

    def test_artifact_validation_and_list_errors(self) -> None:
        before = len(self.server.requests)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.declare_artifacts("job-a", {"paths": ["a"]})  # type: ignore[arg-type]
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.declare_artifacts("job-a", ArtifactDeclaration(paths=["../x"]))
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.declare_artifacts("job-a", ArtifactDeclaration(directory="/abs"))
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.artifacts("../job")
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.artifacts(".hidden")
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.artifacts("a/b")
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.artifacts("job-a", timeout=0)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.artifacts_page("job-a", limit=-1)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.artifacts_page("job-a", offset=-1)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.iter_artifacts("job-a", page_size=0)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.artifact_bytes("job-a", "../escape")
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.artifact_bytes("job-a", "")
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.open_artifact("job-a", "a.txt", chunk_size=0)
        with self.assertRaises(InvalidArgumentError):
            self.client.jobs.download_artifact(
                "job-a", "a.txt", "/tmp/x", overwrite="yes"  # type: ignore[arg-type]
            )
        self.assertEqual(len(self.server.requests), before)

        with self.assertRaises(NotFoundError):
            self.client.jobs.artifacts("missing-job")
        with self.assertRaises(NotFoundError):
            self.client.jobs.declare_artifacts("missing-job", ArtifactDeclaration(paths=["a"]))

    def test_artifact_bytes_open_and_download_verification(self) -> None:
        self.client.jobs.declare_artifacts(
            "job-a", ArtifactDeclaration(directory="reports")
        )
        self.assertEqual(
            self.client.jobs.artifact_bytes("job-a", "reports/a.txt"), b"alpha"
        )
        with self.assertRaises(NotFoundError):
            self.client.jobs.artifact_bytes("job-a", "reports/missing.txt")

        with self.client.jobs.open_artifact("job-a", "reports/a.txt", chunk_size=2) as reader:
            self.assertEqual(reader.path, "reports/a.txt")
            self.assertEqual(reader.size, 5)
            self.assertEqual(reader.digest, hashlib.sha256(b"alpha").hexdigest())
            self.assertEqual(list(reader.iter_chunks()), [b"al", b"ph", b"a"])

        with tempfile.TemporaryDirectory() as workdir:
            dest = Path(workdir) / "a.txt"
            fetch = self.client.jobs.download_artifact("job-a", "reports/a.txt", dest)
            self.assertEqual(dest.read_bytes(), b"alpha")
            self.assertEqual(fetch.path, "reports/a.txt")
            self.assertEqual(fetch.destination, str(dest))
            self.assertEqual(fetch.size, 5)
            self.assertEqual(fetch.digest, hashlib.sha256(b"alpha").hexdigest())
            self.assertTrue(fetch.verified)
            self.assertEqual(fetch.content_type, "text/plain")

            before = len(self.server.requests)
            with self.assertRaises(FileExistsError):
                self.client.jobs.download_artifact("job-a", "reports/a.txt", dest)
            self.assertEqual(len(self.server.requests), before)

            fetch2 = self.client.jobs.download_artifact(
                "job-a", "reports/a.txt", dest, overwrite=True
            )
            self.assertEqual(fetch2.digest, fetch.digest)
            self.assertEqual(dest.read_bytes(), b"alpha")

            # Progress callback failure aborts and preserves the previous target.
            with self.assertRaises(_Boom):
                self.client.jobs.download_artifact(
                    "job-a",
                    "reports/a.txt",
                    dest,
                    overwrite=True,
                    progress=lambda _p: (_ for _ in ()).throw(_Boom("abort")),
                )
            self.assertEqual(dest.read_bytes(), b"alpha")
            leftovers = [p.name for p in Path(workdir).iterdir() if p.name.endswith(".tmp")]
            self.assertEqual(leftovers, [])

            # Missing artifact content leaves no target behind.
            del self.backend.artifact_blobs[("job-a", "reports/b.bin")]
            missing = Path(workdir) / "missing.bin"
            with self.assertRaises(NotFoundError):
                self.client.jobs.download_artifact("job-a", "reports/b.bin", missing)
            self.assertFalse(missing.exists())

            # Digest mismatch removes the temp file and raises IntegrityError.
            bad_dir = Path(workdir) / "bad"
            bad_dir.mkdir()
            bad_dest = bad_dir / "report.txt"
            expected = hashlib.sha256(b"original").hexdigest()

            def tampered_app(ctx):
                if ctx.path == "/api/v1/jobs/job-a/artifacts/report.txt":
                    ctx.send_bytes(
                        200,
                        b"tampered",
                        headers={
                            "Content-Type": "text/plain",
                            "X-Sandman-Artifact-Digest": expected,
                        },
                    )
                    return
                ctx.send_error_json(404, "no such endpoint")

            with FakeServer(tampered_app) as srv:
                client = Sandman(addr=srv.url)
                with self.assertRaises(Exception) as err:
                    client.jobs.download_artifact(
                        "job-a", "report.txt", bad_dest
                    )
                self.assertIsInstance(err.exception, IntegrityError)
                self.assertEqual(err.exception.expected_digest, expected)
                self.assertEqual(
                    err.exception.actual_digest,
                    hashlib.sha256(b"tampered").hexdigest(),
                )
                self.assertFalse(bad_dest.exists())
                self.assertEqual(list(bad_dir.iterdir()), [])
                client.close()

    def test_artifact_buffering_cap_and_integrity_errors_for_open_reader(self) -> None:
        huge = MAX_BUFFERED_BYTES + 1

        def huge_app(ctx):
            if ctx.path == "/api/v1/jobs/job-a/artifacts/big.bin":
                ctx.send_bytes(
                    200,
                    b"",
                    headers={
                        "Content-Length": str(huge),
                        "X-Sandman-Artifact-Digest": "0" * 64,
                    },
                )
                return
            ctx.send_error_json(404, "no such endpoint")

        with FakeServer(huge_app) as srv:
            client = Sandman(addr=srv.url)
            with self.assertRaises(UsageError) as err:
                client.jobs.artifact_bytes("job-a", "big.bin")
            self.assertIn("MAX_BUFFERED_BYTES", err.exception.message)
            reader = client.jobs.open_artifact("job-a", "big.bin")
            self.assertEqual(reader.size, huge)
            with self.assertRaises(UsageError):
                reader.read()
            reader.close()
            client.close()


class ExampleTests(_FakeClientCase):
    def test_example_script_runs_against_fake_server(self) -> None:
        example_path = (
            Path(__file__).resolve().parents[2]
            / "examples"
            / "pipelines_jobs_artifacts.py"
        )
        self.assertTrue(example_path.is_file())
        spec = importlib.util.spec_from_file_location("sandman_example", example_path)
        assert spec is not None and spec.loader is not None
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)

        built = module.build_spec("train-example", "raw-data")
        self.assertEqual(built.name, "train-example")
        self.assertEqual(built.to_json()["input"]["repo"], "raw-data")

        terminal, logs, artifacts = module.run_example(
            self.client, wait_timeout=5.0
        )
        self.assertEqual(terminal.state, "success")
        self.assertEqual(logs.lines, ())
        self.assertEqual(artifacts.schema_version, 1)
        self.assertEqual(artifacts.job_id, terminal.id)
        # A second run reuses the repo/pipeline and creates another job.
        terminal2, _, _ = module.run_example(self.client, wait_timeout=5.0)
        self.assertNotEqual(terminal.id, terminal2.id)


if __name__ == "__main__":
    unittest.main()
