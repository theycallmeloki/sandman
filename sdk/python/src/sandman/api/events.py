"""Durable event bus namespace: cursor reads, replay iterator, SSE, subscriptions."""

from __future__ import annotations

import json
import time
from typing import Any, Callable, Iterator, Mapping, Sequence

from ..errors import InvalidArgumentError, ProtocolError, SandmanError
from ..models.common import encode_path_segment
from ..models.events import (
    EventDelivery,
    EventDeliveryList,
    EventEnvelope,
    EventFilter,
    EventLogInfo,
    EventPage,
    EventRetryPolicy,
    EventSubscription,
    EventSubscriptionList,
    EventTypeRegistry,
)

MAX_EVENT_LIMIT = 1000
DEFAULT_EVENT_LIMIT = 100


def _segment(value: str, label: str) -> str:
    if not isinstance(value, str) or value.strip() == "":
        raise InvalidArgumentError(f"{label} must be a non-empty string")
    return encode_path_segment(value, label=label)


def _validate_limit(limit: Any, label: str = "limit") -> int | None:
    if limit is None:
        return None
    if isinstance(limit, bool) or not isinstance(limit, int) or limit < 1 or limit > MAX_EVENT_LIMIT:
        raise InvalidArgumentError(f"{label} must be an integer 1..{MAX_EVENT_LIMIT}")
    return limit


def _validate_positive_int(value: Any, label: str) -> int:
    if isinstance(value, bool) or not isinstance(value, int) or value <= 0:
        raise InvalidArgumentError(f"{label} must be a positive integer")
    return value


def _build_filter(
    filter: EventFilter | None,
    types: Sequence[str] | str | None,
    subjects: Sequence[str] | str | None,
    repos: Sequence[str] | str | None,
    pipelines: Sequence[str] | str | None,
) -> EventFilter:
    individual = (types, subjects, repos, pipelines)
    if filter is not None:
        if not isinstance(filter, EventFilter):
            raise InvalidArgumentError("filter must be an EventFilter or None")
        if any(value is not None for value in individual):
            raise InvalidArgumentError(
                "pass filter or individual filter fields, not both"
            )
        return filter
    return EventFilter(
        types=types if types is not None else (),
        subjects=subjects if subjects is not None else (),
        repos=repos if repos is not None else (),
        pipelines=pipelines if pipelines is not None else (),
    )


def _query_items(
    *,
    cursor: str | None = None,
    from_: str | None = None,
    filter: EventFilter | None = None,
    workspace: str | None = None,
    environment: str | None = None,
    limit: int | None = None,
) -> list[tuple[str, str]]:
    items: list[tuple[str, str]] = []
    if cursor:
        if not isinstance(cursor, str):
            raise InvalidArgumentError("cursor must be a string or None")
        items.append(("cursor", cursor))
    if from_:
        if not isinstance(from_, str):
            raise InvalidArgumentError("from_ must be a string or None")
        items.append(("from", from_))
    if filter is not None:
        items.extend(filter.to_query())
    if workspace:
        items.append(("workspace", str(workspace)))
    if environment:
        items.append(("environment", str(environment)))
    if limit is not None:
        items.append(("limit", str(limit)))
    return items


def _iter_sse_frames(chunks: Any) -> Iterator[tuple[str | None, str | None, str]]:
    """Parse text/event-stream chunks into (id, event, data) frames."""

    buffer = bytearray()

    def parse_block(block: bytes) -> tuple[str | None, str | None, str] | None:
        event_id: str | None = None
        event_name: str | None = None
        data: list[str] = []
        for raw_line in block.split(b"\n"):
            line = raw_line.rstrip(b"\r").decode("utf-8", errors="strict")
            if line == "" or line.startswith(":"):
                continue
            field, sep, value = line.partition(":")
            if sep and value.startswith(" "):
                value = value[1:]
            if field == "id":
                event_id = value
            elif field == "event":
                event_name = value
            elif field == "data":
                data.append(value)
        if not data:
            return None
        return event_id, event_name, "\n".join(data)

    for chunk in chunks:
        if not chunk:
            continue
        buffer.extend(chunk)
        while True:
            index = buffer.find(b"\n\n")
            crlf_index = buffer.find(b"\r\n\r\n")
            if index < 0 and crlf_index < 0:
                break
            if index < 0 or (crlf_index >= 0 and crlf_index < index):
                cut = crlf_index
                sep_len = 4
            else:
                cut = index
                sep_len = 2
            block = bytes(buffer[:cut])
            del buffer[: cut + sep_len]
            parsed = parse_block(block)
            if parsed is not None:
                yield parsed
    if buffer.strip():
        parsed = parse_block(bytes(buffer))
        if parsed is not None:
            yield parsed


def _decode_sse_event(data: str) -> EventEnvelope:
    try:
        doc = json.loads(data)
    except ValueError as exc:
        raise ProtocolError("invalid JSON in event stream frame") from exc
    return EventEnvelope._from_json(doc)


class EventsAPI:
    """client.events namespace."""

    def __init__(self, client: Any) -> None:
        self._client = client

    # ---- read / replay cursor APIs ----

    def list(
        self,
        cursor: str | None = None,
        *,
        from_: str | None = None,
        filter: EventFilter | None = None,
        types: Sequence[str] | str | None = None,
        subjects: Sequence[str] | str | None = None,
        repos: Sequence[str] | str | None = None,
        pipelines: Sequence[str] | str | None = None,
        workspace: str | None = None,
        environment: str | None = None,
        limit: int | None = None,
        timeout: float | None = None,
    ) -> EventPage:
        """Read one bounded page from GET /api/v1/events."""

        resolved = _build_filter(filter, types, subjects, repos, pipelines)
        lim = _validate_limit(limit)
        query = _query_items(
            cursor=cursor,
            from_=from_,
            filter=resolved,
            workspace=workspace,
            environment=environment,
            limit=lim,
        )
        doc = self._client._json(
            "GET",
            "/api/v1/events",
            query=query,
            timeout=timeout,
            endpoint="events.list",
        )
        return EventPage._from_json(doc)

    # Common camelCase-ish alias used in ADR prose.
    list_events = list

    def types(self, *, timeout: float | None = None) -> EventTypeRegistry:
        doc = self._client._json(
            "GET",
            "/api/v1/events/types",
            timeout=timeout,
            endpoint="events.types",
        )
        return EventTypeRegistry._from_json(doc)

    def log(self, *, timeout: float | None = None) -> EventLogInfo:
        doc = self._client._json(
            "GET",
            "/api/v1/events/log",
            timeout=timeout,
            endpoint="events.log",
        )
        return EventLogInfo._from_json(doc)

    def iter(
        self,
        cursor: str | None = None,
        *,
        from_: str | None = None,
        filter: EventFilter | None = None,
        types: Sequence[str] | str | None = None,
        subjects: Sequence[str] | str | None = None,
        repos: Sequence[str] | str | None = None,
        pipelines: Sequence[str] | str | None = None,
        workspace: str | None = None,
        environment: str | None = None,
        page_size: int = DEFAULT_EVENT_LIMIT,
        timeout: float | None = None,
    ) -> Iterator[EventEnvelope]:
        """Iterate retained events by cursor until hasMore is false.

        The cursor is exclusive; callers persist ``page.next_cursor`` (via
        ``subscribe``'s checkpoint callback) for resumable consumption.
        """

        resolved = _build_filter(filter, types, subjects, repos, pipelines)
        size = _validate_limit(page_size, "page_size") or DEFAULT_EVENT_LIMIT
        if cursor is not None and not isinstance(cursor, str):
            raise InvalidArgumentError("cursor must be a string or None")
        return self._iter_pages(
            cursor=cursor,
            from_=from_,
            filter=resolved,
            workspace=workspace,
            environment=environment,
            page_size=size,
            timeout=timeout,
        )

    iter_events = iter

    def _iter_pages(
        self,
        *,
        cursor: str | None,
        from_: str | None,
        filter: EventFilter,
        workspace: str | None,
        environment: str | None,
        page_size: int,
        timeout: float | None,
    ) -> Iterator[EventEnvelope]:
        current = cursor
        first_from = from_
        seen: set[str] = set()
        if current:
            seen.add(current)
        while True:
            page = self.list(
                current,
                from_=first_from if current is None else None,
                filter=filter,
                workspace=workspace,
                environment=environment,
                limit=page_size,
                timeout=timeout,
            )
            first_from = None
            for event in page.events:
                yield event
            if not page.has_more:
                return
            if page.next_cursor == current or page.next_cursor in seen:
                return
            current = page.next_cursor
            seen.add(current)

    def subscribe(
        self,
        cursor: str | None = None,
        *,
        from_: str | None = None,
        filter: EventFilter | None = None,
        types: Sequence[str] | str | None = None,
        subjects: Sequence[str] | str | None = None,
        repos: Sequence[str] | str | None = None,
        pipelines: Sequence[str] | str | None = None,
        workspace: str | None = None,
        environment: str | None = None,
        page_size: int = DEFAULT_EVENT_LIMIT,
        follow: bool = False,
        poll_interval: float = 0.25,
        on_checkpoint: Callable[[str], Any] | None = None,
        timeout: float | None = None,
    ) -> Iterator[EventEnvelope]:
        """Return an event iterator wrapping the durable cursor.

        Replays retained events from ``cursor``/``from_``; when ``follow`` is
        true, keeps polling at the head. After each page is yielded,
        ``on_checkpoint(next_cursor)`` is invoked so the application can
        persist its position. Reconnections resume from that cursor with
        at-least-once delivery; callers deduplicate on the deterministic
        event ``id``.
        """

        resolved = _build_filter(filter, types, subjects, repos, pipelines)
        size = _validate_limit(page_size, "page_size") or DEFAULT_EVENT_LIMIT
        if cursor is not None and not isinstance(cursor, str):
            raise InvalidArgumentError("cursor must be a string or None")
        if not isinstance(follow, bool):
            raise InvalidArgumentError("follow must be a boolean")
        if isinstance(poll_interval, bool) or not isinstance(poll_interval, (int, float)) or poll_interval < 0:
            raise InvalidArgumentError("poll_interval must be a non-negative number")
        if on_checkpoint is not None and not callable(on_checkpoint):
            raise InvalidArgumentError("on_checkpoint must be callable or None")
        return self._subscribe_iter(
            cursor=cursor,
            from_=from_,
            filter=resolved,
            workspace=workspace,
            environment=environment,
            page_size=size,
            follow=follow,
            poll_interval=float(poll_interval),
            on_checkpoint=on_checkpoint,
            timeout=timeout,
        )

    def _subscribe_iter(
        self,
        *,
        cursor: str | None,
        from_: str | None,
        filter: EventFilter,
        workspace: str | None,
        environment: str | None,
        page_size: int,
        follow: bool,
        poll_interval: float,
        on_checkpoint: Callable[[str], Any] | None,
        timeout: float | None,
    ) -> Iterator[EventEnvelope]:
        current = cursor
        first_from = from_
        while True:
            page = self.list(
                current,
                from_=first_from if current is None else None,
                filter=filter,
                workspace=workspace,
                environment=environment,
                limit=page_size,
                timeout=timeout,
            )
            first_from = None
            for event in page.events:
                yield event
            next_cursor = page.next_cursor or current
            if on_checkpoint is not None and (page.events or page.has_more):
                on_checkpoint(next_cursor)
            if page.has_more:
                if not page.next_cursor or page.next_cursor == current:
                    return
                current = page.next_cursor
                continue
            current = next_cursor
            if not follow:
                return
            if poll_interval > 0:
                time.sleep(poll_interval)

    # ---- SSE stream ----

    def stream(
        self,
        cursor: str | None = None,
        *,
        from_: str | None = None,
        last_event_id: str | None = None,
        filter: EventFilter | None = None,
        types: Sequence[str] | str | None = None,
        subjects: Sequence[str] | str | None = None,
        repos: Sequence[str] | str | None = None,
        pipelines: Sequence[str] | str | None = None,
        workspace: str | None = None,
        environment: str | None = None,
        reconnect: bool = False,
        max_reconnects: int = 3,
        timeout: float | None = None,
    ) -> Iterator[EventEnvelope]:
        """Iterate events from GET /api/v1/events/stream (SSE).

        SSE is a convenience over the durable log. ``last_event_id`` (or an
        event id from the stream) resumes strictly after that event; explicit
        ``cursor`` resumes from the durable cursor. With ``reconnect=True``
        the iterator reconnects using ``Last-Event-ID`` on stream loss up to
        ``max_reconnects`` times.
        """

        resolved = _build_filter(filter, types, subjects, repos, pipelines)
        if cursor is not None and not isinstance(cursor, str):
            raise InvalidArgumentError("cursor must be a string or None")
        if last_event_id is not None and not isinstance(last_event_id, str):
            raise InvalidArgumentError("last_event_id must be a string or None")
        if not isinstance(reconnect, bool):
            raise InvalidArgumentError("reconnect must be a boolean")
        if isinstance(max_reconnects, bool) or not isinstance(max_reconnects, int) or max_reconnects < 0:
            raise InvalidArgumentError("max_reconnects must be a non-negative integer")
        return self._stream_iter(
            cursor=cursor,
            from_=from_,
            last_event_id=last_event_id,
            filter=resolved,
            workspace=workspace,
            environment=environment,
            reconnect=reconnect,
            max_reconnects=max_reconnects,
            timeout=timeout,
        )

    def _stream_iter(
        self,
        *,
        cursor: str | None,
        from_: str | None,
        last_event_id: str | None,
        filter: EventFilter,
        workspace: str | None,
        environment: str | None,
        reconnect: bool,
        max_reconnects: int,
        timeout: float | None,
    ) -> Iterator[EventEnvelope]:
        last_id = last_event_id
        attempts = max_reconnects + 1 if reconnect else 1
        initial = True
        for attempt in range(attempts):
            query: list[tuple[str, str]] = []
            headers: dict[str, str] = {"Accept": "text/event-stream"}
            if initial:
                query = _query_items(
                    cursor=cursor,
                    from_=from_,
                    filter=filter,
                    workspace=workspace,
                    environment=environment,
                )
            else:
                query = _query_items(
                    filter=filter,
                    workspace=workspace,
                    environment=environment,
                )
            if last_id:
                headers["Last-Event-ID"] = last_id
            initial = False
            stream_handle = None
            failed = False
            try:
                stream_handle = self._client._stream(
                    "GET",
                    "/api/v1/events/stream",
                    query=query,
                    headers=headers,
                    timeout=timeout,
                    endpoint="events.stream",
                )
                for event_id, _event_type, data in _iter_sse_frames(
                    stream_handle.iter_chunks()
                ):
                    envelope = _decode_sse_event(data)
                    if event_id:
                        last_id = event_id
                    elif envelope.id:
                        last_id = envelope.id
                    yield envelope
            except SandmanError:
                if not reconnect or attempt + 1 >= attempts:
                    raise
                failed = True
            finally:
                if stream_handle is not None:
                    try:
                        stream_handle.close()
                    except Exception:
                        pass
            if not reconnect or attempt + 1 >= attempts:
                return
            if failed or attempt < max_reconnects:
                if reconnect and not failed:
                    # Clean server close: reconnect to continue tailing.
                    pass
                time.sleep(min(0.05 * (attempt + 1), 0.5))

    # ---- subscription CRUD / ack / replay / deliveries ----

    def _require_subscription(self, value: Any) -> EventSubscription:
        if not isinstance(value, EventSubscription):
            raise InvalidArgumentError("subscription must be an EventSubscription")
        return value

    def create_subscription(
        self,
        subscription: EventSubscription,
        *,
        idempotency_key: str | None = None,
        timeout: float | None = None,
    ) -> EventSubscription:
        sub = self._require_subscription(subscription)
        if idempotency_key is not None:
            if not isinstance(idempotency_key, str) or idempotency_key.strip() == "":
                raise InvalidArgumentError("idempotency_key must be a non-empty string")
        headers = {"Idempotency-Key": idempotency_key} if idempotency_key else None
        body = sub.to_request_json()
        if idempotency_key:
            body["idempotencyKey"] = idempotency_key
        doc = self._client._json(
            "POST",
            "/api/v1/events/subscriptions",
            json_body=body,
            headers=headers,
            timeout=timeout,
            endpoint="events.subscriptions.create",
        )
        return EventSubscription._from_json(doc)

    def list_subscriptions(
        self,
        *,
        timeout: float | None = None,
    ) -> EventSubscriptionList:
        doc = self._client._json(
            "GET",
            "/api/v1/events/subscriptions",
            timeout=timeout,
            endpoint="events.subscriptions.list",
        )
        return EventSubscriptionList._from_json(doc)

    def get_subscription(
        self,
        subscription_id: str,
        *,
        timeout: float | None = None,
    ) -> EventSubscription:
        sid = _segment(subscription_id, "subscription_id")
        doc = self._client._json(
            "GET",
            f"/api/v1/events/subscriptions/{sid}",
            timeout=timeout,
            endpoint="events.subscriptions.get",
        )
        return EventSubscription._from_json(doc)

    def update_subscription(
        self,
        subscription_id: str,
        subscription: EventSubscription,
        *,
        timeout: float | None = None,
    ) -> EventSubscription:
        sid = _segment(subscription_id, "subscription_id")
        sub = self._require_subscription(subscription)
        doc = self._client._json(
            "PUT",
            f"/api/v1/events/subscriptions/{sid}",
            json_body=sub.to_request_json(),
            timeout=timeout,
            endpoint="events.subscriptions.update",
        )
        return EventSubscription._from_json(doc)

    def delete_subscription(
        self,
        subscription_id: str,
        *,
        timeout: float | None = None,
    ) -> EventSubscription:
        sid = _segment(subscription_id, "subscription_id")
        doc = self._client._json(
            "DELETE",
            f"/api/v1/events/subscriptions/{sid}",
            timeout=timeout,
            endpoint="events.subscriptions.delete",
        )
        if isinstance(doc, Mapping) and "schemaVersion" in doc:
            return EventSubscription._from_json(doc)
        return EventSubscription(id=subscription_id, state="deleted")

    def ack_subscription(
        self,
        subscription_id: str,
        cursor: str,
        *,
        timeout: float | None = None,
    ) -> EventSubscription:
        sid = _segment(subscription_id, "subscription_id")
        if not isinstance(cursor, str) or cursor.strip() == "":
            raise InvalidArgumentError("cursor must be a non-empty string")
        doc = self._client._json(
            "POST",
            f"/api/v1/events/subscriptions/{sid}/ack",
            json_body={"cursor": cursor},
            timeout=timeout,
            endpoint="events.subscriptions.ack",
        )
        return EventSubscription._from_json(doc)

    def replay_subscription(
        self,
        subscription_id: str,
        *,
        cursor: str | None = None,
        seq: int | None = None,
        from_: str | None = None,
        expected_cursor: str | None = None,
        reason: str | None = None,
        actor: str | None = None,
        timeout: float | None = None,
    ) -> EventSubscription:
        sid = _segment(subscription_id, "subscription_id")
        targets = sum(1 for value in (cursor, seq, from_) if value is not None)
        if targets != 1:
            raise InvalidArgumentError("exactly one of cursor, seq, or from_ is required")
        body: dict[str, Any] = {}
        if cursor is not None:
            if not isinstance(cursor, str) or cursor.strip() == "":
                raise InvalidArgumentError("cursor must be a non-empty string")
            body["cursor"] = cursor
        if seq is not None:
            if isinstance(seq, bool) or not isinstance(seq, int) or seq < 0:
                raise InvalidArgumentError("seq must be a non-negative integer")
            body["seq"] = seq
        if from_ is not None:
            if not isinstance(from_, str) or from_.strip() == "":
                raise InvalidArgumentError("from_ must be a non-empty string")
            body["from"] = from_
        if expected_cursor is not None:
            if not isinstance(expected_cursor, str) or expected_cursor.strip() == "":
                raise InvalidArgumentError("expected_cursor must be a non-empty string")
            body["expectedCursor"] = expected_cursor
        if reason is not None:
            body["reason"] = reason
        if actor is not None:
            body["actor"] = actor
        doc = self._client._json(
            "POST",
            f"/api/v1/events/subscriptions/{sid}/replay",
            json_body=body,
            timeout=timeout,
            endpoint="events.subscriptions.replay",
        )
        return EventSubscription._from_json(doc)

    def deliveries(
        self,
        subscription_id: str,
        *,
        limit: int | None = None,
        timeout: float | None = None,
    ) -> EventDeliveryList:
        sid = _segment(subscription_id, "subscription_id")
        lim = _validate_limit(limit)
        query = [("limit", str(lim))] if lim is not None else None
        doc = self._client._json(
            "GET",
            f"/api/v1/events/subscriptions/{sid}/deliveries",
            query=query,
            timeout=timeout,
            endpoint="events.subscriptions.deliveries",
        )
        return EventDeliveryList._from_json(doc)

    list_deliveries = deliveries

    def retry_delivery(
        self,
        subscription_id: str,
        event_id: str,
        *,
        max_attempts: int | None = None,
        timeout: float | None = None,
    ) -> EventDelivery:
        sid = _segment(subscription_id, "subscription_id")
        eid = _segment(event_id, "event_id")
        body: dict[str, Any] | None = None
        if max_attempts is not None:
            if isinstance(max_attempts, bool) or not isinstance(max_attempts, int) or max_attempts < 1 or max_attempts > 20:
                raise InvalidArgumentError("max_attempts must be 1..20")
            body = {"maxAttempts": max_attempts}
        doc = self._client._json(
            "POST",
            f"/api/v1/events/subscriptions/{sid}/deliveries/{eid}/retry",
            json_body=body,
            timeout=timeout,
            endpoint="events.subscriptions.delivery_retry",
        )
        return EventDelivery._from_json(doc)
