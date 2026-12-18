from __future__ import annotations

import json
import unittest

from sandman import (
    BackfillPlanRequest,
    BackfillRequest,
    InvalidArgumentError,
    PromotionApplyRequest,
    PromotionPlan,
    PromotionPlanRequest,
    PromotionRollbackRequest,
    QualityGateError,
    ReplayMode,
    Sandman,
    UnsupportedFeatureError,
)

try:
    from tests.helpers import FakeServer
except ImportError:  # pragma: no cover
    from helpers import FakeServer


def _plan_doc() -> dict:
    return {
        "schemaVersion": 1,
        "dryRun": True,
        "action": "promote",
        "planHash": "abc123",
        "validationPolicy": "require",
        "allowEmpty": False,
        "source": {"ref": "src@master", "repo": "src", "branch": "master", "commit": "1111222233334444", "finished": True, "empty": False},
        "destination": {"ref": "dst@master", "repo": "dst", "branch": "master", "openCommits": []},
        "expectedDestinationHead": "aaaabbbbccccdddd",
        "resultRevision": "1111222233334444",
        "noChanges": False,
        "applyable": True,
        "blocking": [],
        "warnings": [],
    }


def _record_doc(record_id: str = "promo-0001", *, status: str = "applied") -> dict:
    return {
        "schemaVersion": 1,
        "id": record_id,
        "action": "promote",
        "status": status,
        "idempotencyKey": "key-1",
        "requestHash": "rh",
        "planHash": "abc123",
        "expectedDestinationHead": "aaaabbbbccccdddd",
        "resultRevision": "1111222233334444",
        "noChanges": False,
        "createdAt": "2026-12-17T00:00:00Z",
        "error": None,
    }


def _backfill_record(state: str = "running") -> dict:
    return {
        "schemaVersion": 2,
        "id": "bf-1",
        "state": state,
        "repo": "src",
        "branches": ["master"],
        "from": "",
        "to": "",
        "failedOnly": False,
        "maxConcurrency": 1,
        "downstreamPolicy": "none",
        "destinationBranch": "backfill",
        "failurePolicy": "continue",
        "createdAt": "2026-12-17T00:00:00Z",
        "cancelRequested": False,
        "items": [],
        "progress": {"total": 0, "pending": 0, "running": 0, "success": 0, "failure": 0, "killed": 0, "skipped": 0, "runningJobs": []},
        "warnings": [],
    }


class AdvancedAPITests(unittest.TestCase):
    def _client(self, app):
        self.server = FakeServer(app)
        self.addCleanup(self.server.__exit__, None, None, None)
        self.server.__enter__()
        client = Sandman(self.server.addr)
        self.addCleanup(client.close)
        return client

    def test_backfills_plan_execute_status_cancel(self) -> None:
        poll_states = iter(["running", "succeeded"])

        def app(ctx):
            if ctx.path == "/api/v1/backfills/plan":
                self.assertEqual(ctx.method, "POST")
                body = json.loads(ctx.read_body())
                self.assertEqual(body["repo"], "src")
                self.assertEqual(body["destinationBranch"], "backfill")
                ctx.send_json(200, {
                    "schemaVersion": 2,
                    "dryRun": True,
                    "repo": "src",
                    "branches": ["master"],
                    "from": "",
                    "to": "",
                    "failedOnly": False,
                    "maxConcurrency": 1,
                    "downstreamPolicy": "none",
                    "destinationBranch": "backfill",
                    "failurePolicy": "continue",
                    "revisions": [],
                    "skippedRevisions": [],
                    "excludedRevisionCount": 0,
                    "affectedPipelines": [],
                    "plannedJobs": [],
                    "estimatedJobCount": 0,
                    "warnings": [],
                })
            elif ctx.path == "/api/v1/backfills" and ctx.method == "POST":
                ctx.send_json(200, _backfill_record("pending"))
            elif ctx.path == "/api/v1/backfills":
                ctx.send_json(200, [_backfill_record("succeeded")])
            elif ctx.path == "/api/v1/backfills/bf-1" and ctx.method == "GET":
                ctx.send_json(200, _backfill_record(next(poll_states, "running")))
            elif ctx.path == "/api/v1/backfills/bf-1/cancel":
                ctx.send_json(200, _backfill_record("cancelling"))
            elif ctx.path == "/api/v1/backfills/job-bindings":
                self.assertEqual(ctx.query_one("pipeline"), "p")
                ctx.send_json(200, [])
            elif ctx.path == "/api/v1/backfills/pipeline-snapshots/p":
                ctx.send_json(200, {
                    "name": "p",
                    "version": 1,
                    "specCommit": "spec",
                    "imageDigest": None,
                    "pipeline": {},
                    "outputBranch": "master",
                    "sideEffects": {
                        "version": 1,
                        "historical": True,
                        "outputBranchIsolated": True,
                        "egressEnabled": False,
                        "statsEnabled": False,
                        "dedupMode": "isolated",
                        "downstreamEnabled": False,
                        "pipelineStateMutationsEnabled": False,
                    },
                })
            elif ctx.path == "/api/v1/jobs/job-new/wait":
                ctx.send_json(200, {"id": "job-new", "pipeline": "p", "state": "success"})
            else:
                ctx.send_error_json(404, "no such endpoint")

        client = self._client(app)
        req = BackfillRequest(repo="src")
        plan = client.backfills.plan(BackfillPlanRequest(repo="src"))
        self.assertTrue(plan.dry_run)
        self.assertEqual(plan.schema_version, 2)
        rec = client.backfills.execute(req, wait=True)
        self.assertEqual(rec.state, "succeeded")
        self.assertEqual(rec.id, "bf-1")
        self.assertEqual(client.backfills.status("bf-1").state, "running")
        self.assertEqual(client.backfills.cancel("bf-1").state, "cancelling")
        self.assertEqual([r.id for r in client.backfills.list()], ["bf-1"])
        self.assertEqual(client.backfills.job_bindings("p", "abc"), [])
        snap = client.backfills.pipeline_snapshot("p")
        self.assertEqual(snap.name, "p")
        with self.assertRaises(InvalidArgumentError):
            client.backfills.status("")
        self.assertEqual(client.backfills.plan(BackfillPlanRequest(repo="src")).branches, ("master",))

    def test_promotions_plan_apply_rollback_get_list(self) -> None:
        captured = {}
        state = {"apply": 0}

        def app(ctx):
            if ctx.path == "/api/v1/promotions/plan":
                ctx.send_json(200, _plan_doc())
            elif ctx.path == "/api/v1/promotions" and ctx.method == "POST":
                captured["apply"] = json.loads(ctx.read_body())
                state["apply"] += 1
                if captured["apply"].get("destination") == "bad@master":
                    ctx.send_json(422, {"error": "validation failed", "code": "validation_failed", "blocking": []})
                    return
                rec = _record_doc(f"promo-{state['apply']:04d}")
                rec["action"] = captured["apply"].get("action", "promote")
                rec["idempotencyKey"] = captured["apply"]["idempotencyKey"]
                ctx.send_json(200, rec)
            elif ctx.path == "/api/v1/promotions/by-key/key-1":
                ctx.send_json(200, _record_doc())
            elif ctx.path == "/api/v1/promotions/promo-0001":
                ctx.send_json(200, _record_doc())
            elif ctx.path == "/api/v1/promotions":
                self.assertEqual(ctx.query_one("limit"), "10")
                ctx.send_json(200, {"schemaVersion": 1, "promotions": [_record_doc()], "truncated": False})
            else:
                ctx.send_error_json(404, "no such endpoint")

        client = self._client(app)
        plan = client.promotions.plan(PromotionPlanRequest(source="src@master", destination="dst@master"))
        self.assertTrue(plan.applyable)
        applied = client.promotions.apply(plan)
        self.assertEqual(applied.status, "applied")
        self.assertTrue(captured["apply"]["idempotencyKey"])
        self.assertEqual(captured["apply"]["source"], "src@master")
        self.assertEqual(captured["apply"]["expectedPlanHash"], "abc123")
        retried = client.promotions.apply(PromotionApplyRequest(
            source="src@master",
            destination="dst@master",
            expected_destination_head="aaaabbbbccccdddd",
            idempotency_key="fixed-key",
        ), idempotency_key="fixed-key")
        self.assertEqual(captured["apply"]["idempotencyKey"], "fixed-key")
        self.assertEqual(retried.id, "promo-0002")
        with self.assertRaises(InvalidArgumentError):
            client.promotions.apply(PromotionApplyRequest(
                source="src@master",
                destination="dst@master",
                expected_destination_head="aaaabbbbccccdddd",
                idempotency_key="a",
            ), idempotency_key="b")
        with self.assertRaises(QualityGateError):
            client.promotions.apply(PromotionApplyRequest(
                source="src@master",
                destination="bad@master",
                expected_destination_head="aaaabbbbccccdddd",
            ))
        rolled = client.promotions.rollback(PromotionRollbackRequest(
            destination="dst@master",
            expected_destination_head="aaaabbbbccccdddd",
            promotion_id="promo-0001",
        ))
        self.assertEqual(captured["apply"]["action"], "rollback")
        self.assertEqual(rolled.action, "rollback")
        self.assertEqual(client.promotions.get("key-1").id, "promo-0001")
        self.assertEqual(client.promotions.inspect("promo-0001").id, "promo-0001")
        self.assertEqual(len(client.promotions.list(limit=10).promotions), 1)
        with self.assertRaises(InvalidArgumentError):
            client.promotions.list(limit=0)

    def test_promotion_missing_endpoint_maps_unsupported(self) -> None:
        def app(ctx):
            ctx.send_error_json(404, "no such endpoint")

        client = self._client(app)
        with self.assertRaises(UnsupportedFeatureError) as cm:
            client.promotions.plan(PromotionPlanRequest(source="s@master", destination="d@master"))
        self.assertEqual(cm.exception.details.get("feature"), "dataset_promotion")

    def test_quality_reports_and_require_passed(self) -> None:
        failed_report = {
            "schemaVersion": 1,
            "jobId": "job-1",
            "pipeline": "p",
            "outputCommit": "c1",
            "passed": False,
            "quarantined": True,
            "checks": [{"name": "minFiles", "type": "builtin", "builtin": "minFiles", "status": "failed", "passed": False, "duration": "1ms", "durationMs": 1.0}],
        }

        def app(ctx):
            if ctx.path == "/api/v1/jobs/job-1/quality":
                ctx.send_json(200, failed_report)
            elif ctx.path == "/api/v1/jobs/missing/quality":
                ctx.send_error_json(404, "job \"missing\" has no quality report")
            else:
                ctx.send_error_json(404, "no such endpoint")

        client = self._client(app)
        report = client.quality.report("job-1")
        self.assertFalse(report.passed)
        self.assertTrue(report.quarantined)
        self.assertEqual(client.quality.report_for_commit("job-1").job_id, "job-1")
        with self.assertRaises(QualityGateError) as cm:
            client.quality.require_passed("job-1")
        self.assertIsNotNone(cm.exception.report)
        with self.assertRaises(UnsupportedFeatureError):
            client.quality.check("job-1")

    def test_jobs_replay_reproduce_manifest(self) -> None:
        def app(ctx):
            if ctx.path == "/api/v1/jobs/job-1/replay":
                body = json.loads(ctx.read_body())
                self.assertTrue(body["failedOnly"])
                ctx.send_json(200, {
                    "schemaVersion": 1,
                    "jobId": "job-new",
                    "replayOf": "job-1",
                    "mode": ReplayMode.FAILED_ONLY,
                    "deduplicated": False,
                    "replayed": 1,
                    "skipped": 2,
                    "unreplayable": 0,
                })
            elif ctx.path == "/api/v1/jobs/job-new/wait":
                ctx.send_json(200, {"id": "job-new", "pipeline": "p", "state": "success", "outputCommit": "out-new"})
            elif ctx.path == "/api/v1/jobs/job-1/reproduce":
                ctx.send_json(200, {"schemaVersion": 1, "exportedAt": "2026-12-17T00:00:00Z", "manifest": {"schemaVersion": 1}, "missingFields": []})
            elif ctx.path == "/api/v1/jobs/job-1/manifest":
                ctx.send_json(200, {"schemaVersion": 1, "id": "m1", "jobId": "job-1"})
            else:
                ctx.send_error_json(404, "no such endpoint")

        client = self._client(app)
        result = client.jobs.replay("job-1", failed_only=True)
        self.assertEqual(result.job_id, "job-new")
        self.assertEqual(result.mode, "failed-only")
        waited = client.jobs.replay("job-1", failed_only=True, wait=True, timeout=5.0)
        self.assertEqual(waited.state, "success")
        self.assertEqual(waited.output_commit, "out-new")
        export = client.jobs.reproduce("job-1")
        self.assertEqual(export.schema_version, 1)
        manifest = client.jobs.manifest("job-1")
        self.assertEqual(manifest.id, "m1")
        with self.assertRaises(InvalidArgumentError):
            client.jobs.replay("job-1", timeout=0)


if __name__ == "__main__":
    unittest.main()
