"""Durable event bus models (ADR 0012, schemaVersion 1).

Covers event envelopes, opaque cursor pages, subscription resources,
delivery records, log diagnostics, and the event type registry.
"""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime
from typing import Any, Iterable, Iterator, Mapping, Sequence

from ..errors import InvalidArgumentError, ProtocolError
from .common import (
    EVENT_SCHEMA_VERSION,
    check_schema_version,
    decode_bool,
    decode_int,
    decode_object_list,
    decode_optional_int,
    decode_optional_str,
    decode_str_tuple,
    decode_timestamp,
    expect_mapping,
)


def _int_field(doc: Mapping[str, Any], key: str, *, default: int = 0) -> int:
    return decode_int(doc.get(key), default)


def _str_list(value: Any) -> tuple[str, ...]:
    if value is None:
        return ()
    if isinstance(value, (list, tuple)):
        return tuple(str(item) for item in value)
    raise ProtocolError(f"expected a list of strings, got {type(value).__name__}")


@dataclass(frozen=True)
class EventSubject:
    kind: str
    id: str
    repo: str | None = None
    branch: str | None = None
    commit: str | None = None
    pipeline: str | None = None
    job_id: str | None = None
    path: str | None = None

    @classmethod
    def _from_json(cls, value: Any) -> "EventSubject":
        doc = expect_mapping(value, "event subject")
        return cls(
            kind=str(doc.get("kind", "")),
            id=str(doc.get("id", "")),
            repo=decode_optional_str(doc.get("repo")),
            branch=decode_optional_str(doc.get("branch")),
            commit=decode_optional_str(doc.get("commit")),
            pipeline=decode_optional_str(doc.get("pipeline")),
            job_id=decode_optional_str(doc.get("jobId")),
            path=decode_optional_str(doc.get("path")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"kind": self.kind, "id": self.id}
        for key, value in (
            ("repo", self.repo),
            ("branch", self.branch),
            ("commit", self.commit),
            ("pipeline", self.pipeline),
            ("jobId", self.job_id),
            ("path", self.path),
        ):
            if value:
                out[key] = value
        return out


@dataclass(frozen=True)
class EventActor:
    kind: str
    id: str | None = None
    principal: str | None = None

    @classmethod
    def _from_json(cls, value: Any) -> "EventActor":
        doc = expect_mapping(value, "event actor")
        return cls(
            kind=str(doc.get("kind", "")),
            id=decode_optional_str(doc.get("id")),
            principal=decode_optional_str(doc.get("principal")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"kind": self.kind}
        if self.id:
            out["id"] = self.id
        if self.principal:
            out["principal"] = self.principal
        return out


@dataclass(frozen=True)
class EventLink:
    rel: str
    href: str

    @classmethod
    def _from_json(cls, value: Any) -> "EventLink":
        doc = expect_mapping(value, "event link")
        return cls(rel=str(doc.get("rel", "")), href=str(doc.get("href", "")))

    def to_json(self) -> dict[str, str]:
        return {"rel": self.rel, "href": self.href}


@dataclass(frozen=True)
class EventEnvelope:
    """One durable structured event envelope (schemaVersion 1)."""

    schema_version: int
    id: str
    seq: int
    type: str
    type_version: int
    occurred_at: datetime | None
    recorded_at: datetime | None
    subject: EventSubject
    data: Mapping[str, Any]
    workspace: str | None = None
    environment: str | None = None
    actor: EventActor | None = None
    correlation_id: str | None = None
    causation_id: str | None = None
    links: tuple[EventLink, ...] = ()

    @classmethod
    def _from_json(cls, value: Any) -> "EventEnvelope":
        doc = expect_mapping(value, "event envelope")
        check_schema_version(doc, "event_envelope")
        actor_raw = doc.get("actor")
        links = tuple(EventLink._from_json(item) for item in decode_object_list(doc.get("links"), "event links"))
        data = doc.get("data")
        if data is None:
            data_map: dict[str, Any] = {}
        elif isinstance(data, Mapping):
            data_map = dict(data)
        else:
            raise ProtocolError("event data must be a JSON object")
        return cls(
            schema_version=_int_field(doc, "schemaVersion", default=EVENT_SCHEMA_VERSION),
            id=str(doc.get("id", "")),
            seq=_int_field(doc, "seq"),
            type=str(doc.get("type", "")),
            type_version=_int_field(doc, "typeVersion", default=1),
            occurred_at=decode_timestamp(doc.get("occurredAt")),
            recorded_at=decode_timestamp(doc.get("recordedAt")),
            subject=EventSubject._from_json(doc.get("subject")),
            data=data_map,
            workspace=decode_optional_str(doc.get("workspace")),
            environment=decode_optional_str(doc.get("environment")),
            actor=EventActor._from_json(actor_raw) if actor_raw is not None else None,
            correlation_id=decode_optional_str(doc.get("correlationId")),
            causation_id=decode_optional_str(doc.get("causationId")),
            links=links,
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {
            "schemaVersion": self.schema_version,
            "id": self.id,
            "seq": self.seq,
            "type": self.type,
            "typeVersion": self.type_version,
            "occurredAt": self.occurred_at.isoformat().replace("+00:00", "Z") if self.occurred_at else "",
            "recordedAt": self.recorded_at.isoformat().replace("+00:00", "Z") if self.recorded_at else "",
            "subject": self.subject.to_json(),
            "data": dict(self.data),
        }
        if self.workspace:
            out["workspace"] = self.workspace
        if self.environment:
            out["environment"] = self.environment
        if self.actor is not None:
            out["actor"] = self.actor.to_json()
        if self.correlation_id:
            out["correlationId"] = self.correlation_id
        if self.causation_id:
            out["causationId"] = self.causation_id
        if self.links:
            out["links"] = [link.to_json() for link in self.links]
        return out


def _norm_str_tuple(value: Any, label: str) -> tuple[str, ...]:
    if value is None:
        return ()
    if isinstance(value, str):
        return (value,)
    if isinstance(value, (list, tuple, set, frozenset)):
        out: list[str] = []
        for item in value:
            if not isinstance(item, str) or item.strip() == "":
                raise InvalidArgumentError(f"{label} entries must be non-empty strings")
            out.append(item.strip())
        return tuple(out)
    raise InvalidArgumentError(f"{label} must be a string or sequence of strings")


@dataclass
class EventFilter:
    types: tuple[str, ...] = ()
    subjects: tuple[str, ...] = ()
    repos: tuple[str, ...] = ()
    pipelines: tuple[str, ...] = ()

    def __post_init__(self) -> None:
        self.types = _norm_str_tuple(self.types, "filter types")
        self.subjects = _norm_str_tuple(self.subjects, "filter subjects")
        self.repos = _norm_str_tuple(self.repos, "filter repos")
        self.pipelines = _norm_str_tuple(self.pipelines, "filter pipelines")

    @classmethod
    def _from_json(cls, value: Any) -> "EventFilter":
        if value is None:
            return cls()
        doc = expect_mapping(value, "event filter")
        return cls(
            types=decode_str_tuple(doc.get("types")),
            subjects=decode_str_tuple(doc.get("subjects")),
            repos=decode_str_tuple(doc.get("repos")),
            pipelines=decode_str_tuple(doc.get("pipelines")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.types:
            out["types"] = list(self.types)
        if self.subjects:
            out["subjects"] = list(self.subjects)
        if self.repos:
            out["repos"] = list(self.repos)
        if self.pipelines:
            out["pipelines"] = list(self.pipelines)
        return out

    def to_query(self) -> list[tuple[str, str]]:
        items: list[tuple[str, str]] = []
        if self.types:
            items.append(("types", ",".join(self.types)))
        if self.subjects:
            items.append(("subjects", ",".join(self.subjects)))
        if self.repos:
            items.append(("repos", ",".join(self.repos)))
        if self.pipelines:
            items.append(("pipelines", ",".join(self.pipelines)))
        return items


@dataclass
class EventDeliveryConfig:
    mode: str = "pull"
    url: str | None = None
    secret_ref: str | None = None
    timeout: str | None = None
    ordering: str | None = None
    max_parallelism: int | None = None
    batch_size: int | None = None

    def __post_init__(self) -> None:
        if not isinstance(self.mode, str) or self.mode.strip() == "":
            raise InvalidArgumentError("delivery mode must be a non-empty string")

    @classmethod
    def _from_json(cls, value: Any) -> "EventDeliveryConfig":
        doc = expect_mapping(value, "event delivery config")
        return cls(
            mode=str(doc.get("mode", "pull")),
            url=decode_optional_str(doc.get("url")),
            secret_ref=decode_optional_str(doc.get("secretRef")),
            timeout=decode_optional_str(doc.get("timeout")),
            ordering=decode_optional_str(doc.get("ordering")),
            max_parallelism=decode_optional_int(doc.get("maxParallelism")),
            batch_size=decode_optional_int(doc.get("batchSize")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {"mode": self.mode}
        for key, value in (
            ("url", self.url),
            ("secretRef", self.secret_ref),
            ("timeout", self.timeout),
            ("ordering", self.ordering),
        ):
            if value:
                out[key] = value
        if self.max_parallelism is not None:
            out["maxParallelism"] = self.max_parallelism
        if self.batch_size is not None:
            out["batchSize"] = self.batch_size
        return out


@dataclass
class EventRetryPolicy:
    max_attempts: int | None = None
    initial_backoff: str | None = None
    max_backoff: str | None = None
    retry_on_status: tuple[str, ...] = ()

    def __post_init__(self) -> None:
        if self.max_attempts is not None:
            if isinstance(self.max_attempts, bool) or not isinstance(self.max_attempts, int) or self.max_attempts < 1 or self.max_attempts > 20:
                raise InvalidArgumentError("retry max_attempts must be 1..20")
        self.retry_on_status = _norm_str_tuple(self.retry_on_status, "retry_on_status")

    @classmethod
    def _from_json(cls, value: Any) -> "EventRetryPolicy":
        if value is None:
            return cls()
        doc = expect_mapping(value, "event retry policy")
        return cls(
            max_attempts=decode_optional_int(doc.get("maxAttempts")),
            initial_backoff=decode_optional_str(doc.get("initialBackoff")),
            max_backoff=decode_optional_str(doc.get("maxBackoff")),
            retry_on_status=decode_str_tuple(doc.get("retryOnStatus")),
        )

    def to_json(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        if self.max_attempts is not None:
            out["maxAttempts"] = self.max_attempts
        if self.initial_backoff:
            out["initialBackoff"] = self.initial_backoff
        if self.max_backoff:
            out["maxBackoff"] = self.max_backoff
        if self.retry_on_status:
            out["retryOnStatus"] = list(self.retry_on_status)
        return out


@dataclass(frozen=True)
class EventDeliveryCounts:
    pending: int = 0
    delivering: int = 0
    delivered: int = 0
    dead: int = 0
    skipped: int = 0

    @classmethod
    def _from_json(cls, value: Any) -> "EventDeliveryCounts":
        if value is None:
            return cls()
        doc = expect_mapping(value, "delivery counts")
        return cls(
            pending=_int_field(doc, "pending"),
            delivering=_int_field(doc, "delivering"),
            delivered=_int_field(doc, "delivered"),
            dead=_int_field(doc, "dead"),
            skipped=_int_field(doc, "skipped"),
        )

    def to_json(self) -> dict[str, int]:
        out = {
            "pending": self.pending,
            "delivering": self.delivering,
            "delivered": self.delivered,
            "dead": self.dead,
        }
        if self.skipped:
            out["skipped"] = self.skipped
        return out


@dataclass
class EventSubscription:
    """Event subscription resource; also used as the create/update request."""

    schema_version: int = EVENT_SCHEMA_VERSION
    id: str = ""
    name: str | None = None
    description: str | None = None
    enabled: bool = True
    workspace: str | None = None
    environment: str | None = None
    filter: EventFilter = field(default_factory=EventFilter)
    delivery: EventDeliveryConfig = field(default_factory=EventDeliveryConfig)
    retry: EventRetryPolicy = field(default_factory=EventRetryPolicy)
    retention_protect: bool | None = None
    acknowledged_cursor: str | None = None
    state: str | None = None
    reason: str | None = None
    oldest_available_seq: int | None = None
    oldest_available_cursor: str | None = None
    created_at: datetime | None = None
    updated_at: datetime | None = None
    delivery_counts: EventDeliveryCounts | None = None
    from_: str | None = None
    cursor: str | None = None
    idempotency_key: str | None = None

    def __post_init__(self) -> None:
        if self.filter is None:
            self.filter = EventFilter()
        elif isinstance(self.filter, Mapping):
            self.filter = EventFilter._from_json(self.filter)
        if self.delivery is None:
            self.delivery = EventDeliveryConfig()
        elif isinstance(self.delivery, Mapping):
            self.delivery = EventDeliveryConfig._from_json(self.delivery)
        if self.retry is None:
            self.retry = EventRetryPolicy()
        elif isinstance(self.retry, Mapping):
            self.retry = EventRetryPolicy._from_json(self.retry)
        if isinstance(self.schema_version, bool) or not isinstance(self.schema_version, int):
            raise InvalidArgumentError("schema_version must be an integer")
        if self.schema_version == 0:
            self.schema_version = EVENT_SCHEMA_VERSION
        if self.schema_version != EVENT_SCHEMA_VERSION:
            raise InvalidArgumentError(
                f"unsupported event subscription schema_version {self.schema_version}"
            )
        if not isinstance(self.enabled, bool):
            raise InvalidArgumentError("enabled must be a boolean")

    @classmethod
    def _from_json(cls, value: Any) -> "EventSubscription":
        doc = expect_mapping(value, "event subscription")
        check_schema_version(doc, "event_subscription")
        counts = doc.get("deliveryCounts")
        return cls(
            schema_version=_int_field(doc, "schemaVersion", default=EVENT_SCHEMA_VERSION),
            id=str(doc.get("id", "")),
            name=decode_optional_str(doc.get("name")),
            description=decode_optional_str(doc.get("description")),
            enabled=decode_bool(doc.get("enabled"), True),
            workspace=decode_optional_str(doc.get("workspace")),
            environment=decode_optional_str(doc.get("environment")),
            filter=EventFilter._from_json(doc.get("filter")),
            delivery=EventDeliveryConfig._from_json(doc.get("delivery")),
            retry=EventRetryPolicy._from_json(doc.get("retry")),
            retention_protect=(
                decode_bool(doc.get("retentionProtect"))
                if doc.get("retentionProtect") is not None
                else None
            ),
            acknowledged_cursor=decode_optional_str(doc.get("acknowledgedCursor")),
            state=decode_optional_str(doc.get("state")),
            reason=decode_optional_str(doc.get("reason")),
            oldest_available_seq=decode_optional_int(doc.get("oldestAvailableSeq")),
            oldest_available_cursor=decode_optional_str(doc.get("oldestAvailableCursor")),
            created_at=decode_timestamp(doc.get("createdAt")),
            updated_at=decode_timestamp(doc.get("updatedAt")),
            delivery_counts=(
                EventDeliveryCounts._from_json(counts)
                if counts is not None
                else None
            ),
        )

    def to_request_json(self) -> dict[str, Any]:
        body: dict[str, Any] = {
            "schemaVersion": self.schema_version,
            "enabled": self.enabled,
            "filter": self.filter.to_json(),
            "delivery": self.delivery.to_json(),
        }
        if self.name:
            body["name"] = self.name
        if self.description:
            body["description"] = self.description
        if self.workspace:
            body["workspace"] = self.workspace
        if self.environment:
            body["environment"] = self.environment
        retry = self.retry.to_json()
        if retry:
            body["retry"] = retry
        if self.retention_protect is not None:
            body["retentionProtect"] = self.retention_protect
        if self.from_:
            body["from"] = self.from_
        if self.cursor:
            body["cursor"] = self.cursor
        if self.idempotency_key:
            body["idempotencyKey"] = self.idempotency_key
        return body

    def to_json(self) -> dict[str, Any]:
        out = self.to_request_json()
        if self.id:
            out["id"] = self.id
        if self.acknowledged_cursor:
            out["acknowledgedCursor"] = self.acknowledged_cursor
        if self.state:
            out["state"] = self.state
        if self.reason:
            out["reason"] = self.reason
        if self.oldest_available_seq is not None:
            out["oldestAvailableSeq"] = self.oldest_available_seq
        if self.oldest_available_cursor:
            out["oldestAvailableCursor"] = self.oldest_available_cursor
        if self.created_at is not None:
            out["createdAt"] = self.created_at.isoformat().replace("+00:00", "Z")
        if self.updated_at is not None:
            out["updatedAt"] = self.updated_at.isoformat().replace("+00:00", "Z")
        if self.delivery_counts is not None:
            out["deliveryCounts"] = self.delivery_counts.to_json()
        return out


@dataclass(frozen=True)
class EventSubscriptionList:
    schema_version: int
    subscriptions: tuple[EventSubscription, ...]

    @classmethod
    def _from_json(cls, value: Any) -> "EventSubscriptionList":
        doc = expect_mapping(value, "event subscription list")
        check_schema_version(doc, "event_subscription")
        return cls(
            schema_version=_int_field(doc, "schemaVersion", default=EVENT_SCHEMA_VERSION),
            subscriptions=tuple(
                EventSubscription._from_json(item)
                for item in decode_object_list(doc.get("subscriptions"), "subscriptions")
            ),
        )

    def __iter__(self) -> Iterator[EventSubscription]:
        return iter(self.subscriptions)

    def __len__(self) -> int:
        return len(self.subscriptions)

    def __getitem__(self, index: int) -> EventSubscription:
        return self.subscriptions[index]


@dataclass(frozen=True)
class EventRetention:
    oldest_seq: int
    head_seq: int
    oldest_recorded_at: datetime | None
    oldest_available_cursor: str | None = None

    @classmethod
    def _from_json(cls, value: Any) -> "EventRetention":
        doc = expect_mapping(value, "event retention state")
        return cls(
            oldest_seq=_int_field(doc, "oldestSeq"),
            head_seq=_int_field(doc, "headSeq"),
            oldest_recorded_at=decode_timestamp(doc.get("oldestRecordedAt")),
            oldest_available_cursor=decode_optional_str(doc.get("oldestAvailableCursor")),
        )


@dataclass(frozen=True)
class EventPage:
    schema_version: int
    log_id: str
    epoch: int
    head_seq: int
    events: tuple[EventEnvelope, ...]
    next_cursor: str
    has_more: bool
    retention: EventRetention
    truncated_replay: bool = False

    @classmethod
    def _from_json(cls, value: Any) -> "EventPage":
        doc = expect_mapping(value, "event page")
        check_schema_version(doc, "event_page")
        return cls(
            schema_version=_int_field(doc, "schemaVersion", default=EVENT_SCHEMA_VERSION),
            log_id=str(doc.get("logId", "")),
            epoch=_int_field(doc, "epoch", default=1),
            head_seq=_int_field(doc, "headSeq"),
            events=tuple(
                EventEnvelope._from_json(item)
                for item in decode_object_list(doc.get("events"), "events")
            ),
            next_cursor=str(doc.get("nextCursor", "")),
            has_more=decode_bool(doc.get("hasMore"), False),
            retention=EventRetention._from_json(doc.get("retention")),
            truncated_replay=decode_bool(doc.get("truncatedReplay"), False),
        )


@dataclass(frozen=True)
class EventDelivery:
    schema_version: int
    subscription_id: str
    event_id: str
    seq: int
    attempt: int
    state: str
    created_at: datetime | None
    updated_at: datetime | None
    idempotency_key: str | None = None
    next_attempt_at: datetime | None = None
    lease_owner: str | None = None
    lease_expires_at: datetime | None = None
    last_status: int | None = None
    last_error: str | None = None
    delivered_at: datetime | None = None

    @classmethod
    def _from_json(cls, value: Any) -> "EventDelivery":
        doc = expect_mapping(value, "event delivery")
        check_schema_version(doc, "event_delivery")
        return cls(
            schema_version=_int_field(doc, "schemaVersion", default=EVENT_SCHEMA_VERSION),
            subscription_id=str(doc.get("subscriptionId", "")),
            event_id=str(doc.get("eventId", "")),
            seq=_int_field(doc, "seq"),
            attempt=_int_field(doc, "attempt"),
            state=str(doc.get("state", "pending")),
            created_at=decode_timestamp(doc.get("createdAt")),
            updated_at=decode_timestamp(doc.get("updatedAt")),
            idempotency_key=decode_optional_str(doc.get("idempotencyKey")),
            next_attempt_at=decode_timestamp(doc.get("nextAttemptAt")),
            lease_owner=decode_optional_str(doc.get("leaseOwner")),
            lease_expires_at=decode_timestamp(doc.get("leaseExpiresAt")),
            last_status=decode_optional_int(doc.get("lastStatus")),
            last_error=decode_optional_str(doc.get("lastError")),
            delivered_at=decode_timestamp(doc.get("deliveredAt")),
        )


@dataclass(frozen=True)
class EventDeliveryList:
    schema_version: int
    subscription_id: str
    deliveries: tuple[EventDelivery, ...]
    counts: EventDeliveryCounts
    truncated: bool = False

    @classmethod
    def _from_json(cls, value: Any) -> "EventDeliveryList":
        doc = expect_mapping(value, "event delivery list")
        check_schema_version(doc, "event_delivery")
        return cls(
            schema_version=_int_field(doc, "schemaVersion", default=EVENT_SCHEMA_VERSION),
            subscription_id=str(doc.get("subscriptionId", "")),
            deliveries=tuple(
                EventDelivery._from_json(item)
                for item in decode_object_list(doc.get("deliveries"), "deliveries")
            ),
            counts=EventDeliveryCounts._from_json(doc.get("counts")),
            truncated=decode_bool(doc.get("truncated"), False),
        )

    def __iter__(self) -> Iterator[EventDelivery]:
        return iter(self.deliveries)

    def __len__(self) -> int:
        return len(self.deliveries)


@dataclass(frozen=True)
class EventRetentionPolicy:
    max_age: str
    max_bytes: int
    max_events: int
    protect_unacked: bool
    max_protected_age: str
    delivery_retention: str

    @classmethod
    def _from_json(cls, value: Any) -> "EventRetentionPolicy":
        doc = expect_mapping(value, "event retention policy")
        return cls(
            max_age=str(doc.get("maxAge", "")),
            max_bytes=_int_field(doc, "maxBytes"),
            max_events=_int_field(doc, "maxEvents"),
            protect_unacked=decode_bool(doc.get("protectUnacked"), True),
            max_protected_age=str(doc.get("maxProtectedAge", "")),
            delivery_retention=str(doc.get("deliveryRetention", "")),
        )


@dataclass(frozen=True)
class EventLogInfo:
    schema_version: int
    log_id: str
    epoch: int
    head_seq: int
    oldest_seq: int
    oldest_recorded_at: datetime | None
    segment_count: int
    log_bytes: int
    retention_policy: EventRetentionPolicy
    delivery_counts: EventDeliveryCounts
    subscription_count: int
    expired_subscriptions: int

    @classmethod
    def _from_json(cls, value: Any) -> "EventLogInfo":
        doc = expect_mapping(value, "event log info")
        check_schema_version(doc, "event_log")
        return cls(
            schema_version=_int_field(doc, "schemaVersion", default=EVENT_SCHEMA_VERSION),
            log_id=str(doc.get("logId", "")),
            epoch=_int_field(doc, "epoch", default=1),
            head_seq=_int_field(doc, "headSeq"),
            oldest_seq=_int_field(doc, "oldestSeq"),
            oldest_recorded_at=decode_timestamp(doc.get("oldestRecordedAt")),
            segment_count=_int_field(doc, "segmentCount"),
            log_bytes=_int_field(doc, "logBytes"),
            retention_policy=EventRetentionPolicy._from_json(doc.get("retentionPolicy")),
            delivery_counts=EventDeliveryCounts._from_json(doc.get("deliveryCounts")),
            subscription_count=_int_field(doc, "subscriptionCount"),
            expired_subscriptions=_int_field(doc, "expiredSubscriptions"),
        )


@dataclass(frozen=True)
class EventTypeDescriptor:
    type: str
    type_version: int
    subject_kinds: tuple[str, ...] = ()
    fields: tuple[str, ...] = ()
    payload_schema: Mapping[str, Any] | None = None

    @classmethod
    def _from_json(cls, value: Any) -> "EventTypeDescriptor":
        doc = expect_mapping(value, "event type descriptor")
        schema = doc.get("payloadSchema")
        return cls(
            type=str(doc.get("type", "")),
            type_version=_int_field(doc, "typeVersion", default=1),
            subject_kinds=decode_str_tuple(doc.get("subjectKinds")),
            fields=decode_str_tuple(doc.get("fields")),
            payload_schema=dict(schema) if isinstance(schema, Mapping) else None,
        )


@dataclass(frozen=True)
class EventTypeRegistry:
    schema_version: int
    types: tuple[EventTypeDescriptor, ...]

    @classmethod
    def _from_json(cls, value: Any) -> "EventTypeRegistry":
        doc = expect_mapping(value, "event type registry")
        check_schema_version(doc, "event_types")
        return cls(
            schema_version=_int_field(doc, "schemaVersion", default=EVENT_SCHEMA_VERSION),
            types=tuple(
                EventTypeDescriptor._from_json(item)
                for item in decode_object_list(doc.get("types"), "event types")
            ),
        )
