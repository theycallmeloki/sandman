from __future__ import annotations

from datetime import datetime, timedelta, timezone
import json
import unittest

from sandman import (
    APIError,
    AuthenticationError,
    BadRequestError,
    Branch,
    Commit,
    CommitChange,
    CommitConflict,
    CommitConflictError,
    CommitDiff,
    CommitStateError,
    ConfigurationError,
    ConflictError,
    CriticalError,
    DaemonUnreachableError,
    FileFetch,
    FileInfo,
    FlushResult,
    IntegrityError,
    InsecureTransportError,
    InvalidArgumentError,
    Job,
    JobProgress,
    JobState,
    MissingOptionalDependencyError,
    NotFoundError,
    OperationFailedError,
    OperationTimeoutError,
    PipelineState,
    ProtocolError,
    QualityGateError,
    RateLimitError,
    Repo,
    SandmanError,
    ServerError,
    TransportTimeoutError,
    UnsupportedFeatureError,
    UnsupportedSchemaVersionError,
    UsageError,
    ValidationError,
    VersionInfo,
)
from sandman import RebaseRequest, RecoverRequest
from sandman.errors import error_from_http, parse_retry_after, redact_text
from sandman.models.common import (
    check_schema_version,
    decode_timestamp,
    encode_file_path,
    encode_timestamp,
    validate_file_path,
)


class ErrorHierarchyTests(unittest.TestCase):
    def test_hierarchy_matches_contract(self) -> None:
        self.assertTrue(issubclass(UsageError, SandmanError))
        self.assertTrue(issubclass(InvalidArgumentError, UsageError))
        self.assertTrue(issubclass(CommitStateError, UsageError))
        self.assertTrue(issubclass(ConfigurationError, UsageError))
        self.assertTrue(issubclass(InsecureTransportError, ConfigurationError))
        self.assertTrue(issubclass(MissingOptionalDependencyError, ConfigurationError))
        self.assertTrue(issubclass(ValidationError, SandmanError))
        self.assertTrue(issubclass(AuthenticationError, SandmanError))
        self.assertTrue(issubclass(NotFoundError, SandmanError))
        self.assertTrue(issubclass(UnsupportedFeatureError, SandmanError))
        self.assertTrue(issubclass(APIError, SandmanError))
        self.assertTrue(issubclass(BadRequestError, APIError))
        self.assertTrue(issubclass(ConflictError, APIError))
        self.assertTrue(issubclass(CommitConflictError, ConflictError))
        self.assertTrue(issubclass(RateLimitError, APIError))
        self.assertTrue(issubclass(ServerError, APIError))
        self.assertTrue(issubclass(DaemonUnreachableError, SandmanError))
        self.assertTrue(issubclass(TransportTimeoutError, DaemonUnreachableError))
        self.assertTrue(issubclass(OperationFailedError, SandmanError))
        self.assertTrue(issubclass(IntegrityError, OperationFailedError))
        self.assertTrue(issubclass(QualityGateError, OperationFailedError))
        self.assertTrue(issubclass(OperationTimeoutError, OperationFailedError))
        self.assertTrue(issubclass(ProtocolError, OperationFailedError))
        self.assertTrue(issubclass(UnsupportedSchemaVersionError, ProtocolError))
        self.assertTrue(issubclass(CriticalError, SandmanError))

    def test_envelope_shape_and_optional_status(self) -> None:
        self.assertEqual(
            UsageError("bad flags").to_error_envelope(),
            {
                "schemaVersion": 1,
                "error": {"code": "usage_error", "message": "bad flags", "exitCode": 2},
            },
        )
        self.assertEqual(
            NotFoundError("missing repo", status=404).to_error_envelope(),
            {
                "schemaVersion": 1,
                "error": {
                    "code": "not_found",
                    "message": "missing repo",
                    "exitCode": 1,
                    "status": 404,
                },
            },
        )
        self.assertEqual(
            ValidationError("invalid").to_error_envelope()["error"]["code"],
            "validation_failed",
        )
        self.assertEqual(
            CriticalError("critical").to_error_envelope()["error"]["exitCode"], 2
        )
        self.assertEqual(
            AuthenticationError(
                "unauthorized", status=401, www_authenticate='Basic realm="sandman"'
            ).www_authenticate,
            'Basic realm="sandman"',
        )
        conflict = ConflictError(
            "stale branch head",
            status=409,
            repo="r",
            branch="master",
            expected_head="p",
            actual_head="h",
        )
        self.assertEqual(conflict.repo, "r")
        self.assertEqual(conflict.branch, "master")
        self.assertEqual(conflict.expected_head, "p")
        self.assertEqual(conflict.actual_head, "h")
        self.assertEqual(conflict.to_error_envelope()["error"]["status"], 409)
        integrity = IntegrityError(
            "bad digest",
            expected_digest="aa",
            actual_digest="bb",
            expected_size=10,
            actual_size=9,
        )
        self.assertEqual(integrity.expected_digest, "aa")
        self.assertEqual(integrity.actual_size, 9)
        self.assertEqual(integrity.code, "operation_failed")
        timeout = OperationTimeoutError("late", jobs=(1, 2))
        self.assertEqual(timeout.jobs, (1, 2))
        version_error = UnsupportedSchemaVersionError(
            document="health", version=99, supported=(1,)
        )
        self.assertEqual(version_error.version, 99)
        self.assertEqual(version_error.document, "health")

    def test_unsupported_feature_code_variants(self) -> None:
        local = UnsupportedFeatureError(feature="resumable")
        self.assertEqual(local.code, "usage_error")
        self.assertEqual(local.exit_code, 2)
        self.assertEqual(local.feature, "resumable")
        absent = UnsupportedFeatureError(
            "no such endpoint", feature="plan", endpoint="/api/v1/x", status=404
        )
        self.assertEqual(absent.code, "not_found")
        self.assertEqual(absent.exit_code, 1)
        self.assertEqual(absent.status, 404)
        self.assertEqual(absent.endpoint, "/api/v1/x")
        rejected = UnsupportedFeatureError("not enabled", status=400)
        self.assertEqual(rejected.code, "api_error")
        self.assertEqual(rejected.exit_code, 1)


class ErrorMappingTests(unittest.TestCase):
    def test_status_mapping_and_redaction(self) -> None:
        secret = "SENTINEL_SECRET_PASSWORD"
        body = json.dumps({"error": f"bad password={secret} token=abc123"}).encode()
        err = error_from_http(401, body, headers={"WWW-Authenticate": 'Basic realm="sandman"'}, secrets=[secret])
        self.assertIsInstance(err, AuthenticationError)
        self.assertEqual(err.status, 401)
        self.assertEqual(err.code, "unauthorized")
        self.assertNotIn(secret, err.message)
        self.assertNotIn("abc123", err.message)
        self.assertIn("[REDACTED]", err.message)
        self.assertEqual(err.www_authenticate, 'Basic realm="sandman"')
        self.assertNotIn(secret, json.dumps(err.to_error_envelope()))

        self.assertIsInstance(error_from_http(403, b'{"error":"forbidden"}'), AuthenticationError)
        self.assertIsInstance(error_from_http(400, b'{"error":"bad"}'), BadRequestError)
        self.assertIsInstance(error_from_http(422, b'{"error":"bad"}'), BadRequestError)
        self.assertIsInstance(error_from_http(500, b'{"error":"boom"}'), ServerError)
        self.assertIsInstance(error_from_http(503, b'upstream down'), ServerError)
        self.assertEqual(error_from_http(503, b'upstream down').message, "upstream down")
        self.assertIsInstance(error_from_http(418, b''), APIError)
        self.assertEqual(error_from_http(418, b'').message, "I'm a Teapot")
        self.assertIsInstance(error_from_http(302, b''), ProtocolError)

    def test_not_found_vs_absent_route(self) -> None:
        missing = error_from_http(404, b'{"error":"repo \\"x\\" not found"}')
        self.assertIsInstance(missing, NotFoundError)
        self.assertEqual(missing.status, 404)
        absent = error_from_http(404, b'{"error":"no such endpoint"}', endpoint="/api/v1/new")
        self.assertIsInstance(absent, UnsupportedFeatureError)
        self.assertEqual(absent.code, "not_found")
        self.assertEqual(absent.status, 404)
        self.assertEqual(absent.exit_code, 1)
        self.assertEqual(absent.endpoint, "/api/v1/new")
        non_json = error_from_http(404, b"page not found")
        self.assertIsInstance(non_json, NotFoundError)
        self.assertEqual(non_json.message, "page not found")
        empty = error_from_http(404, b"")
        self.assertEqual(empty.message, "Not Found")

    def test_conflict_and_rate_limit_mapping(self) -> None:
        body = json.dumps(
            {
                "error": "stale branch head",
                "code": "stale_head",
                "repo": "data",
                "branch": "master",
                "expected": "parent1",
                "actual": "head2",
            }
        ).encode()
        conflict = error_from_http(409, body)
        self.assertIsInstance(conflict, ConflictError)
        self.assertEqual(conflict.repo, "data")
        self.assertEqual(conflict.branch, "master")
        self.assertEqual(conflict.expected_head, "parent1")
        self.assertEqual(conflict.actual_head, "head2")
        self.assertEqual(conflict.status, 409)

        rebase_body = json.dumps(
            {
                "error": "rebase conflicts",
                "code": "rebase_conflict",
                "commitId": "c1",
                "repo": "data",
                "branch": "master",
                "parentId": "p1",
                "targetHead": "h2",
                "conflicts": [{"path": "a"}],
                "unresolved": ["a"],
                "resolution": "resolve a",
                "diff": {"commitId": "c1", "repo": "data"},
            }
        ).encode()
        rebase = error_from_http(409, rebase_body)
        self.assertIsInstance(rebase, CommitConflictError)
        self.assertEqual(rebase.commit_id, "c1")
        self.assertEqual(rebase.target_head, "h2")
        self.assertEqual(rebase.unresolved, ["a"])

        rate = error_from_http(429, b'{"error":"slow down"}', headers={"Retry-After": "1.5"})
        self.assertIsInstance(rate, RateLimitError)
        self.assertEqual(rate.retry_after, 1.5)
        self.assertEqual(parse_retry_after("2"), 2.0)
        self.assertIsNone(parse_retry_after("bogus"))

    def test_redact_text_shapes(self) -> None:
        self.assertEqual(
            redact_text("Authorization: Basic dXNlcjpwYXNz password=pw token: tok secret: abc"),
            "Authorization: Basic [REDACTED] password=[REDACTED] token: [REDACTED] secret: [REDACTED]",
        )
        self.assertEqual(redact_text("value SENTINEL here", ["SENTINEL"]), "value [REDACTED] here")


class ModelCodecTests(unittest.TestCase):
    def test_repo_and_branch_codecs(self) -> None:
        repo = Repo._from_json(
            {"name": "raw", "sizeBytes": 123, "branches": ["master", "dev"], "future": True}
        )
        self.assertEqual(repo.name, "raw")
        self.assertEqual(repo.size_bytes, 123)
        self.assertEqual(repo.branches, ("master", "dev"))
        self.assertEqual(
            repo.to_json(),
            {"name": "raw", "sizeBytes": 123, "branches": ["master", "dev"]},
        )
        empty = Repo._from_json({"name": "empty", "sizeBytes": 0, "branches": None})
        self.assertEqual(empty.branches, ())
        self.assertEqual(empty.to_json(), {"name": "empty", "sizeBytes": 0})
        branch = Branch._from_json({"repo": "raw", "branch": "master", "head": "c1"})
        self.assertEqual(branch, Branch(repo="raw", branch="master", head="c1"))
        self.assertEqual(branch.to_json(), {"repo": "raw", "branch": "master", "head": "c1"})

    def test_commit_codec_timestamps_and_additive_fields(self) -> None:
        doc = {
            "id": "c1",
            "repo": "raw",
            "branch": "master",
            "description": "desc",
            "started": True,
            "createdAt": "2026-12-17T12:34:56.123456789Z",
            "finished": False,
            "parentId": "p0",
            "provenance": ["p0"],
            "unknownFuture": {"x": 1},
        }
        commit = Commit._from_json(doc)
        self.assertEqual(commit.id, "c1")
        self.assertEqual(commit.repo, "raw")
        self.assertTrue(commit.started)
        self.assertFalse(commit.finished)
        self.assertEqual(commit.parent_id, "p0")
        self.assertEqual(commit.provenance, ("p0",))
        self.assertEqual(commit.subvenants, ())
        self.assertEqual(
            commit.created_at,
            datetime(2026, 12, 17, 12, 34, 56, 123456, tzinfo=timezone.utc),
        )
        encoded = commit.to_json()
        self.assertEqual(encoded["createdAt"], "2026-12-17T12:34:56.123456Z")
        self.assertEqual(Commit._from_json(encoded).created_at, commit.created_at)
        minimal = Commit._from_json({"id": "c2", "repo": "r", "started": False, "finished": False})
        self.assertIsNone(minimal.branch)
        self.assertIsNone(minimal.parent_id)
        self.assertEqual(minimal.provenance, ())
        self.assertEqual(minimal.description, "")

    def test_file_info_and_job_codecs(self) -> None:
        info = FileInfo._from_json({"path": "a/b.txt", "size": 5, "hash": "deadbeef", "x": 1})
        self.assertEqual(info.to_json(), {"path": "a/b.txt", "size": 5, "hash": "deadbeef"})
        nohash = FileInfo._from_json({"path": "a", "size": 0})
        self.assertIsNone(nohash.hash)
        job = Job._from_json(
            {
                "id": "j1",
                "pipeline": "p",
                "state": JobState.SUCCESS,
                "reason": "done",
                "inputCommits": ["c0", "c1"],
                "outputCommit": "c2",
                "started": "2026-12-17T00:00:00Z",
                "executionStarted": "2026-12-17T00:00:01.5Z",
                "finished": "2026-12-17T00:00:02Z",
                "image": "python:3.12-slim",
                "imageDigest": None,
                "version": 2,
                "processed": 4,
                "recovered": 1,
                "failed": 0,
                "skipped": 2,
                "progress": {
                    "total": 7,
                    "done": 7,
                    "failed": 0,
                    "running": 0,
                    "queued": 0,
                    "avgProcessTime": 1.2,
                },
                "futureField": "ignored",
            }
        )
        self.assertEqual(job.state, JobState.SUCCESS)
        self.assertEqual(job.input_commits, ("c0", "c1"))
        self.assertIsNone(job.image_digest)
        self.assertEqual(job.version, 2)
        self.assertEqual(job.processed, 4)
        self.assertIsNotNone(job.progress)
        self.assertEqual(job.progress.total, 7)
        self.assertEqual(job.progress.avg_process_time, 1.2)
        encoded = job.to_json()
        self.assertIn("imageDigest", encoded)
        self.assertIsNone(encoded["imageDigest"])
        self.assertEqual(encoded["inputCommits"], ["c0", "c1"])
        self.assertEqual(encoded["progress"]["avgProcessTime"], 1.2)
        with_digest = Job._from_json({"id": "j2", "imageDigest": "sha256:abc"})
        self.assertEqual(with_digest.image_digest, "sha256:abc")
        self.assertEqual(with_digest.input_commits, ())
        self.assertIsNone(with_digest.progress)

        flush = FlushResult._from_json({"jobs": [{"id": "j1", "state": "success"}], "timedOut": False})
        self.assertEqual(len(flush.jobs), 1)
        self.assertFalse(flush.timed_out)
        self.assertEqual(flush.to_json()["jobs"][0]["id"], "j1")
        self.assertEqual(FlushResult._from_json({"jobs": None, "timedOut": True}).jobs, ())

    def test_commit_diff_and_version_info_codecs(self) -> None:
        diff = CommitDiff._from_json(
            {
                "commitId": "c1",
                "repo": "raw",
                "branch": "master",
                "open": True,
                "clean": True,
                "changes": [{"path": "a", "kind": "added", "newHash": "aa"}],
                "conflicts": [
                    {"path": "b", "reason": "type", "resolution": "rename"}
                ],
                "extra": 1,
            }
        )
        self.assertEqual(diff.commit_id, "c1")
        self.assertTrue(diff.clean)
        self.assertEqual(
            diff.changes, (CommitChange(path="a", kind="added", new_hash="aa"),)
        )
        self.assertEqual(
            diff.conflicts[0],
            CommitConflict(path="b", reason="type", resolution="rename"),
        )
        self.assertEqual(
            CommitDiff._from_json(diff.to_json()).to_json(), diff.to_json()
        )
        version = VersionInfo._from_json({"version": "0.3.27", "extra": True})
        self.assertEqual(version.version, "0.3.27")
        self.assertEqual(version.to_json(), {"version": "0.3.27"})

    def test_timestamp_codec_edges(self) -> None:
        self.assertIsNone(decode_timestamp(None))
        self.assertIsNone(decode_timestamp(""))
        self.assertEqual(
            decode_timestamp("2026-12-17T12:34:56+02:00"),
            datetime(2026, 12, 17, 10, 34, 56, tzinfo=timezone.utc),
        )
        self.assertEqual(
            encode_timestamp(datetime(2026, 12, 17, 12, 34, 56, 500000, tzinfo=timezone.utc)),
            "2026-12-17T12:34:56.5Z",
        )
        naive = datetime(2026, 12, 17, 12, 34, 56)
        self.assertEqual(encode_timestamp(naive), "2026-12-17T12:34:56Z")
        with self.assertRaises(ProtocolError):
            decode_timestamp("not-a-time")

    def test_schema_version_checks(self) -> None:
        self.assertEqual(check_schema_version({"schemaVersion": 1}, "health"), 1)
        self.assertEqual(check_schema_version({}, "health", default=1), 1)
        with self.assertRaises(ProtocolError):
            check_schema_version({}, "health")
        with self.assertRaises(UnsupportedSchemaVersionError) as ctx:
            check_schema_version({"schemaVersion": 99}, "health")
        self.assertEqual(ctx.exception.version, 99)
        self.assertEqual(ctx.exception.document, "health")
        with self.assertRaises(ProtocolError):
            check_schema_version({"schemaVersion": True}, "health")
        self.assertEqual(check_schema_version({"schemaVersion": 1}, "backfill_record"), 1)

    def test_path_validation_and_encoding(self) -> None:
        self.assertEqual(validate_file_path("a/b c/ü.txt"), "a/b c/ü.txt")
        self.assertEqual(encode_file_path("a b/c?d#e/f%g"), "a%20b/c%3Fd%23e/f%25g")
        self.assertEqual(encode_file_path("dir/ü.txt"), "dir/%C3%BC.txt")
        for bad in ("", "/a", "a/", "a//b", "a/./b", "a/../b", ".", "..", "a\\b", "a\x00b"):
            with self.subTest(bad=bad):
                with self.assertRaises(UsageError):
                    validate_file_path(bad)
        with self.assertRaises(UsageError):
            encode_file_path("a/../b")

    def test_enums_are_documented_constants(self) -> None:
        self.assertIn("success", JobState.TERMINAL)
        self.assertEqual(PipelineState.STOPPED, "stopped")

    def test_rebase_and_recover_request_codecs(self) -> None:
        rebase = RebaseRequest(onto="master", branch="dev", expected_head="h1")
        self.assertEqual(
            rebase.to_json(),
            {"onto": "master", "branch": "dev", "expectedHead": "h1"},
        )
        self.assertEqual(RebaseRequest().to_json(), {})
        recover = RecoverRequest(description="retry", empty=True, expected_head="h2")
        self.assertEqual(
            recover.to_json(),
            {"description": "retry", "empty": True, "expectedHead": "h2"},
        )
        self.assertEqual(RecoverRequest().to_json(), {})


if __name__ == "__main__":
    unittest.main()
