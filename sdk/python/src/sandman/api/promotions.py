"""Dataset promotion plan, apply, rollback, inspect, and discovery namespace."""

from __future__ import annotations

import uuid
from typing import Any

from ..errors import (
    BadRequestError,
    InvalidArgumentError,
    QualityGateError,
    UnsupportedFeatureError,
)
from ..models.common import encode_path_segment
from ..models.promotions import (
    PromotionAction,
    PromotionApplyRequest,
    PromotionList,
    PromotionPlan,
    PromotionPlanRequest,
    PromotionRecord,
    PromotionRollbackRequest,
)


def _segment(value: str, label: str) -> str:
    if not isinstance(value, str) or value == "":
        raise InvalidArgumentError(f"{label} must be a non-empty string")
    return encode_path_segment(value, label=label)


def _validate_key(value: Any, label: str = "idempotency_key") -> str | None:
    if value is None:
        return None
    if not isinstance(value, str) or value.strip() == "":
        raise InvalidArgumentError(f"{label} must be a non-empty string or None")
    return value


class PromotionsAPI:
    """client.promotions namespace."""

    def __init__(self, client: Any) -> None:
        self._client = client

    def _plan_request(self, request: PromotionPlanRequest) -> dict[str, Any]:
        if not isinstance(request, PromotionPlanRequest):
            raise InvalidArgumentError("request must be a PromotionPlanRequest")
        return request.to_json()

    def plan(
        self,
        request: PromotionPlanRequest,
        *,
        timeout: float | None = None,
    ) -> PromotionPlan:
        endpoint = "/api/v1/promotions/plan"
        try:
            doc = self._client._json(
                "POST",
                endpoint,
                json_body=self._plan_request(request),
                timeout=timeout,
                endpoint="promotions.plan",
            )
        except UnsupportedFeatureError as exc:
            raise UnsupportedFeatureError(
                str(exc) or "dataset promotion is not supported by this daemon",
                feature="dataset_promotion",
                endpoint=endpoint,
                status=exc.status,
                details=exc.details,
            ) from exc
        return PromotionPlan._from_json(doc)

    def _apply_body(
        self,
        plan_or_request: PromotionPlan | PromotionApplyRequest | PromotionRollbackRequest,
        idempotency_key: str | None,
    ) -> tuple[dict[str, Any], str]:
        explicit = _validate_key(idempotency_key)
        existing: str | None = None
        if isinstance(plan_or_request, PromotionPlan):
            plan = plan_or_request
            if plan.action == PromotionAction.ROLLBACK:
                request = PromotionRollbackRequest(
                    destination=plan.destination.ref,
                    expected_destination_head=plan.expected_destination_head,
                    promotion_id=plan.rollback_of,
                    expected_plan_hash=plan.plan_hash,
                    validation_policy=plan.validation_policy,
                    allow_empty=plan.allow_empty,
                )
            else:
                request = PromotionApplyRequest(
                    action=PromotionAction.PROMOTE,
                    source=plan.source.ref,
                    destination=plan.destination.ref,
                    expected_destination_head=plan.expected_destination_head,
                    expected_source_commit=plan.source.commit or None,
                    expected_plan_hash=plan.plan_hash,
                    validation_policy=plan.validation_policy,
                    allow_empty=plan.allow_empty,
                )
            body = request.to_json()
        elif isinstance(plan_or_request, PromotionApplyRequest):
            body = plan_or_request.to_json()
            existing = _validate_key(plan_or_request.idempotency_key)
        elif isinstance(plan_or_request, PromotionRollbackRequest):
            body = plan_or_request.to_json()
            body["action"] = PromotionAction.ROLLBACK
        else:
            raise InvalidArgumentError(
                "plan_or_request must be a PromotionPlan, PromotionApplyRequest, "
                "or PromotionRollbackRequest"
            )
        if explicit is not None and existing is not None and explicit != existing:
            raise InvalidArgumentError(
                "idempotency_key differs from request.idempotency_key"
            )
        key = explicit or existing or str(uuid.uuid4())
        body["idempotencyKey"] = key
        return body, key

    def _post_record(
        self,
        body: dict[str, Any],
        *,
        endpoint: str,
        timeout: float | None,
    ) -> PromotionRecord:
        try:
            doc = self._client._json(
                "POST",
                "/api/v1/promotions",
                json_body=body,
                timeout=timeout,
                endpoint=endpoint,
            )
        except UnsupportedFeatureError as exc:
            raise UnsupportedFeatureError(
                str(exc) or "dataset promotion is not supported by this daemon",
                feature="dataset_promotion",
                endpoint="/api/v1/promotions",
                status=exc.status,
                details=exc.details,
            ) from exc
        except BadRequestError as exc:
            details = exc.details if isinstance(exc.details, dict) else {}
            code = details.get("code")
            if exc.status == 422 and code in (
                "validation_failed",
                "validation_unavailable",
            ):
                raise QualityGateError(
                    exc.message,
                    report=details,
                    status=exc.status,
                    details=details,
                ) from exc
            raise
        return PromotionRecord._from_json(doc)

    def apply(
        self,
        plan_or_request: PromotionPlan | PromotionApplyRequest,
        *,
        idempotency_key: str | None = None,
        timeout: float | None = None,
    ) -> PromotionRecord:
        body, _ = self._apply_body(plan_or_request, idempotency_key)
        if body.get("action") == PromotionAction.ROLLBACK and "promotionId" not in body:
            raise InvalidArgumentError(
                "rollback requires promotion_id (or apply a rollback plan)"
            )
        return self._post_record(
            body,
            endpoint="promotions.apply",
            timeout=timeout,
        )

    def rollback(
        self,
        request: PromotionRollbackRequest,
        *,
        idempotency_key: str | None = None,
        timeout: float | None = None,
    ) -> PromotionRecord:
        if not isinstance(request, PromotionRollbackRequest):
            raise InvalidArgumentError("request must be a PromotionRollbackRequest")
        body, _ = self._apply_body(request, idempotency_key)
        return self._post_record(
            body,
            endpoint="promotions.rollback",
            timeout=timeout,
        )

    def get(
        self,
        idempotency_key: str,
        *,
        timeout: float | None = None,
    ) -> PromotionRecord:
        segment = _segment(idempotency_key, "idempotency_key")
        try:
            doc = self._client._json(
                "GET",
                f"/api/v1/promotions/by-key/{segment}",
                timeout=timeout,
                endpoint="promotions.byKey",
            )
        except UnsupportedFeatureError as exc:
            raise UnsupportedFeatureError(
                str(exc) or "promotion lookup by idempotency key is not supported",
                feature="dataset_promotion_idempotency_lookup",
                endpoint="/api/v1/promotions/by-key/{key}",
                status=exc.status,
                details=exc.details,
            ) from exc
        return PromotionRecord._from_json(doc)

    def inspect(
        self,
        promotion_id: str,
        *,
        timeout: float | None = None,
    ) -> PromotionRecord:
        segment = _segment(promotion_id, "promotion id")
        doc = self._client._json(
            "GET",
            f"/api/v1/promotions/{segment}",
            timeout=timeout,
            endpoint="promotions.inspect",
        )
        return PromotionRecord._from_json(doc)

    def list(
        self,
        *,
        destination: str | None = None,
        status: str | None = None,
        limit: int | None = None,
        timeout: float | None = None,
    ) -> PromotionList:
        query: list[tuple[str, Any]] = []
        if destination is not None:
            if not isinstance(destination, str) or destination == "":
                raise InvalidArgumentError("destination must be a non-empty string or None")
            query.append(("destination", destination))
        if status is not None:
            if not isinstance(status, str) or status == "":
                raise InvalidArgumentError("status must be a non-empty string or None")
            query.append(("status", status))
        if limit is not None:
            if isinstance(limit, bool) or not isinstance(limit, int) or not (1 <= limit <= 200):
                raise InvalidArgumentError("limit must be an integer between 1 and 200")
            query.append(("limit", str(limit)))
        doc = self._client._json(
            "GET",
            "/api/v1/promotions",
            query=query or None,
            timeout=timeout,
            endpoint="promotions.list",
        )
        return PromotionList._from_json(doc)
