from __future__ import annotations

import json
import unittest
from typing import Any

from sandman import (
    BadRequestError,
    EventDeliveryConfig,
    EventFilter,
    EventRetryPolicy,
    EventSubscription,
    InvalidArgumentError,
    Sandman,
)

try:
    from tests.helpers import FakeServer
except ImportError:  # pragma: no cover
    from helpers import FakeServer


def _event(seq: int, typ: str = "job.failure", subject_id: str = "job-1") -> dict[str, Any]:
    digest = f"{seq:032x}"
    return {
        "schemaVersion": 1,
        "id": f"evt-{digest}",
        "seq": seq,
        "type": typ,
        "typeVersion": 1,
        "occurredAt": "2026-12-21T00:00:00Z",
        "recordedAt": "2026-12-21T00:00:01Z",
        "subject": {"kind": "job", "id": subject_id, "pipeline": "pipe", "jobId": subject_id},
        "data": {"jobId": subject_id, "pipeline": "pipe", "state": "failure", "reason": "boom"},
    }


def _page(events: list[dict[str, Any]], *, next_cursor: str, has_more: bool, head: int = 2) -> dict[str, Any]:
    return {
        "schemaVersion": 1,
        "logId": "log-1234",
        "epoch": 1,
        "headSeq": head,
        "events": events,
        "nextCursor": next_cursor,
        "hasMore": has_more,
        "retention": {
            "oldestSeq": 1,
            "headSeq": head,
            "oldestRecordedAt": "2026-12-21T00:00:00Z",
            "oldestAvailableCursor": "sme1_b2xkAAA",
        },
    }


def _subscription(
    sid: str = "sub-jobs-abcd1234",
    *,
    state: str = "active",
    enabled: bool = True,
) -> dict[str, Any]:
    return {
        "schemaVersion": 1,
        "id": sid,
        "name": "jobs-watch",
        "enabled": enabled,
        "filter": {"types": ["job.*"]},
        "delivery": {"mode": "pull", "ordering": "ordered", "batchSize": 100},
        "retry": {
            "maxAttempts": 8,
            "initialBackoff": "1s",
            "maxBackoff": "5m",
        },
        "retentionProtect": True,
        "acknowledgedCursor": "sme1_Y3Vyc29yLTE",
        "state": state,
        "createdAt": "2026-12-21T00:00:00Z",
        "updatedAt": "2026-12-21T00:00:01Z",
        "deliveryCounts": {"pending": 1, "delivering": 0, "delivered": 2, "dead": 0},
    }


class EventsSDKTests(unittest.TestCase):
    def _client(self, app, *, stream: bool = False):
        server = FakeServer(app, stream_requests=stream)
        self.addCleanup(server.__exit__, None, None, None)
        server.__enter__()
        client = Sandman(server.addr)
        self.addCleanup(client.close)
        return client, server

    def test_list_iter_subscribe_checkpoint_and_filter_binding(self) -> None:
        requests = []
        e1, e2 = _event(1), _event(2)

        def app(ctx):
            requests.append((ctx.path, dict(ctx.query)))
            self.assertEqual(ctx.path, "/api/v1/events")
            self.assertEqual(ctx.query_one("types"), "job.*")
            if ctx.query_one("cursor") == "sme1_c2":
                ctx.send_json(200, _page([e2], next_cursor="sme1_c3", has_more=False))
            else:
                ctx.send_json(200, _page([e1], next_cursor="sme1_c2", has_more=True))

        client, _ = self._client(app)
        page = client.events.list(from_="beginning", types=["job.*"], limit=1)
        self.assertEqual(page.schema_version, 1)
        self.assertEqual(page.log_id, "log-1234")
        self.assertEqual(page.events[0].id, e1["id"])
        self.assertEqual(page.events[0].seq, 1)
        self.assertEqual(page.events[0].subject.job_id, "job-1")
        self.assertEqual(page.next_cursor, "sme1_c2")
        self.assertTrue(page.has_more)
        # Query params carry from/limit/types.
        path, query = requests[0]
        self.assertEqual(query["from"], ["beginning"])
        self.assertEqual(query["limit"], ["1"])
        self.assertEqual(query["types"], ["job.*"])

        events = list(client.events.iter(from_="beginning", types=["job.*"], page_size=1))
        self.assertEqual([ev.seq for ev in events], [1, 2])

        checkpoints = []
        events = list(
            client.events.subscribe(
                types=["job.*"],
                page_size=1,
                on_checkpoint=checkpoints.append,
            )
        )
        self.assertEqual([ev.seq for ev in events], [1, 2])
        self.assertEqual(checkpoints, ["sme1_c2", "sme1_c3"])
        # Second page used cursor, not from.
        self.assertEqual(requests[-1][1].get("cursor"), ["sme1_c2"])
        self.assertNotIn("from", requests[-1][1])

        # Eager validation.
        with self.assertRaises(InvalidArgumentError):
            client.events.list(limit=1001)
        with self.assertRaises(InvalidArgumentError):
            client.events.subscribe(page_size=0)
        with self.assertRaises(InvalidArgumentError):
            client.events.list(types=["job.*"], filter=EventFilter(types=("job.*",)))

        # Server cursor/filter errors surface as typed errors with details.
        def err_app(ctx):
            ctx.send_error_json(400, "cursor is bound to a different filter", code="invalid_cursor")

        err_client, _ = self._client(err_app)
        with self.assertRaises(BadRequestError) as caught:
            err_client.events.list(cursor="sme1_c2", types=["backup.success"])
        self.assertEqual(caught.exception.status, 400)
        self.assertEqual((caught.exception.details or {}).get("code"), "invalid_cursor")

    def test_stream_sse_and_last_event_id_reconnect(self) -> None:
        e1, e2 = _event(1), _event(2)
        seen_headers = []
        seen_queries = []

        def app(ctx):
            self.assertEqual(ctx.path, "/api/v1/events/stream")
            seen_headers.append(ctx.headers.get("last-event-id"))
            seen_queries.append(ctx.query_one("types"))
            body = []
            if ctx.headers.get("last-event-id") is None:
                body.append(f"id: {e1['id']}\nevent: job.failure\ndata: {json.dumps(e1)}\n\n")
            else:
                self.assertEqual(ctx.headers.get("last-event-id"), e1["id"])
                body.append(": keepalive\n\n")
                body.append(f"id: {e2['id']}\nevent: job.failure\ndata: {json.dumps(e2)}\n\n")
            ctx.send_bytes(
                200,
                "".join(body).encode("utf-8"),
                headers={"Content-Type": "text/event-stream"},
            )

        client, _ = self._client(app)
        events = list(
            client.events.stream(
                from_="beginning",
                types=["job.*"],
                reconnect=True,
                max_reconnects=1,
            )
        )
        self.assertEqual([ev.id for ev in events], [e1["id"], e2["id"]])
        self.assertEqual(seen_headers, [None, e1["id"]])
        self.assertEqual(seen_queries, ["job.*", "job.*"])

    def test_subscription_crud_ack_replay_deliveries(self) -> None:
        captured: list[tuple[str, str, Any, str | None]] = []
        sub = _subscription()
        replay_calls = 0

        def app(ctx):
            nonlocal replay_calls
            method, path = ctx.method, ctx.path
            body = None
            if ctx.read_body() if method in ("POST", "PUT") else b"":
                body = json.loads(ctx.read_body())
            captured.append((method, path, body, ctx.headers.get("idempotency-key")))
            if method == "POST" and path == "/api/v1/events/subscriptions":
                self.assertEqual(body["schemaVersion"], 1)
                self.assertEqual(body["enabled"], True)
                self.assertEqual(body["filter"], {"types": ["job.*"]})
                self.assertEqual(body["delivery"], {"mode": "pull"})
                self.assertEqual(body["retry"]["maxAttempts"], 4)
                self.assertEqual(body["from"], "beginning")
                self.assertNotIn("id", body)
                ctx.send_json(200, sub)
            elif method == "GET" and path == "/api/v1/events/subscriptions":
                ctx.send_json(200, {"schemaVersion": 1, "subscriptions": [sub]})
            elif method == "GET" and path.endswith("/deliveries"):
                self.assertEqual(ctx.query_one("limit"), "10")
                ctx.send_json(
                    200,
                    {
                        "schemaVersion": 1,
                        "subscriptionId": sub["id"],
                        "deliveries": [
                            {
                                "schemaVersion": 1,
                                "subscriptionId": sub["id"],
                                "eventId": "evt-00000000000000000000000000000001",
                                "seq": 1,
                                "attempt": 2,
                                "state": "dead",
                                "lastStatus": 503,
                                "lastError": "redacted",
                                "createdAt": "2026-12-21T00:00:00Z",
                                "updatedAt": "2026-12-21T00:00:01Z",
                            }
                        ],
                        "counts": {"pending": 0, "delivering": 0, "delivered": 0, "dead": 1},
                    },
                )
            elif method == "POST" and path.endswith("/deliveries/evt-00000000000000000000000000000001/retry"):
                ctx.send_json(
                    200,
                    {
                        "schemaVersion": 1,
                        "subscriptionId": sub["id"],
                        "eventId": "evt-00000000000000000000000000000001",
                        "seq": 1,
                        "attempt": 0,
                        "state": "pending",
                        "createdAt": "2026-12-21T00:00:00Z",
                        "updatedAt": "2026-12-21T00:00:02Z",
                    },
                )
            elif method == "GET" and path == f"/api/v1/events/subscriptions/{sub['id']}":
                ctx.send_json(200, sub)
            elif method == "PUT" and path == f"/api/v1/events/subscriptions/{sub['id']}":
                updated = dict(sub)
                updated["enabled"] = body["enabled"]
                ctx.send_json(200, updated)
            elif method == "POST" and path.endswith("/ack"):
                self.assertEqual(body, {"cursor": "sme1_c2"})
                acked = dict(sub)
                acked["acknowledgedCursor"] = "sme1_c2"
                ctx.send_json(200, acked)
            elif method == "POST" and path.endswith("/replay"):
                replay_calls += 1
                self.assertEqual(body["cursor"], "sme1_c1")
                self.assertEqual(body["expectedCursor"], "sme1_c2")
                self.assertEqual(body["actor"], "ops")
                self.assertEqual(body["reason"], "backfill")
                ctx.send_json(200, sub)
            elif method == "DELETE" and path == f"/api/v1/events/subscriptions/{sub['id']}":
                deleted = dict(sub)
                deleted["state"] = "deleted"
                ctx.send_json(200, deleted)
            else:
                ctx.send_error_json(404, "no such endpoint")

        client, _ = self._client(app)
        request = EventSubscription(
            name="jobs-watch",
            filter=EventFilter(types=("job.*",)),
            delivery=EventDeliveryConfig(mode="pull"),
            retry=EventRetryPolicy(max_attempts=4, initial_backoff="100ms", max_backoff="1s"),
            from_="beginning",
        )
        created = client.events.create_subscription(request, idempotency_key="key-1")
        self.assertEqual(created.id, sub["id"])
        self.assertEqual(created.acknowledged_cursor, "sme1_Y3Vyc29yLTE")
        self.assertEqual(created.delivery_counts.pending, 1)
        self.assertEqual(captured[0][3], "key-1")

        listed = client.events.list_subscriptions()
        self.assertEqual(len(listed), 1)
        self.assertEqual(listed[0].id, sub["id"])
        self.assertEqual(listed.subscriptions[0].name, "jobs-watch")

        got = client.events.get_subscription(sub["id"])
        self.assertEqual(got.id, sub["id"])

        request.enabled = False
        updated = client.events.update_subscription(sub["id"], request)
        self.assertFalse(updated.enabled)

        acked = client.events.ack_subscription(sub["id"], "sme1_c2")
        self.assertEqual(acked.acknowledged_cursor, "sme1_c2")

        replayed = client.events.replay_subscription(
            sub["id"],
            cursor="sme1_c1",
            expected_cursor="sme1_c2",
            actor="ops",
            reason="backfill",
        )
        self.assertEqual(replayed.id, sub["id"])
        self.assertEqual(replay_calls, 1)
        with self.assertRaises(InvalidArgumentError):
            client.events.replay_subscription(sub["id"], cursor="a", seq=1)
        with self.assertRaises(InvalidArgumentError):
            client.events.replay_subscription(sub["id"])

        deliveries = client.events.deliveries(sub["id"], limit=10)
        self.assertEqual(len(deliveries), 1)
        self.assertEqual(deliveries.deliveries[0].state, "dead")
        self.assertEqual(deliveries.counts.dead, 1)

        retried = client.events.retry_delivery(
            sub["id"], "evt-00000000000000000000000000000001", max_attempts=3
        )
        self.assertEqual(retried.state, "pending")
        self.assertEqual(retried.attempt, 0)
        retry_call = captured[-1]
        self.assertEqual(retry_call[2], {"maxAttempts": 3})

        deleted = client.events.delete_subscription(sub["id"])
        self.assertEqual(deleted.state, "deleted")

    def test_event_types_and_log(self) -> None:
        def app(ctx):
            if ctx.path == "/api/v1/events/types":
                ctx.send_json(
                    200,
                    {
                        "schemaVersion": 1,
                        "types": [
                            {
                                "type": "job.failure",
                                "typeVersion": 1,
                                "subjectKinds": ["job"],
                                "fields": ["jobId", "pipeline", "state", "reason", "datums"],
                            }
                        ],
                    },
                )
            elif ctx.path == "/api/v1/events/log":
                ctx.send_json(
                    200,
                    {
                        "schemaVersion": 1,
                        "logId": "log-1234",
                        "epoch": 1,
                        "headSeq": 5,
                        "oldestSeq": 1,
                        "oldestRecordedAt": "2026-12-21T00:00:00Z",
                        "segmentCount": 1,
                        "logBytes": 4096,
                        "retentionPolicy": {
                            "maxAge": "168h",
                            "maxBytes": 1073741824,
                            "maxEvents": 0,
                            "protectUnacked": True,
                            "maxProtectedAge": "24h",
                            "deliveryRetention": "168h",
                        },
                        "deliveryCounts": {"pending": 1, "delivering": 0, "delivered": 2, "dead": 1},
                        "subscriptionCount": 1,
                        "expiredSubscriptions": 0,
                    },
                )
            else:
                ctx.send_error_json(404, "no such endpoint")

        client, _ = self._client(app)
        types = client.events.types()
        self.assertEqual(types.schema_version, 1)
        self.assertEqual(types.types[0].type, "job.failure")
        self.assertEqual(types.types[0].subject_kinds, ("job",))
        info = client.events.log()
        self.assertEqual(info.log_id, "log-1234")
        self.assertEqual(info.retention_policy.max_age, "168h")
        self.assertEqual(info.delivery_counts.dead, 1)
        self.assertEqual(info.subscription_count, 1)


if __name__ == "__main__":
    unittest.main()
