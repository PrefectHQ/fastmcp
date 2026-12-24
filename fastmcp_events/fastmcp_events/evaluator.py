"""Signed HTTP batches for callers that already have events and subscriptions."""

from __future__ import annotations

from typing import TYPE_CHECKING, Any, Literal

from mcp.shared.exceptions import MCPError
from mcp_types import INTERNAL_ERROR, ErrorData
from pydantic import BaseModel, Field
from starlette.requests import Request
from starlette.responses import Response
from starlette.routing import Route

from fastmcp.server.auth import AccessToken
from fastmcp.utilities.async_utils import call_sync_fn_in_threadpool
from fastmcp.utilities.logging import get_logger
from fastmcp_events.models import EventOccurrence
from fastmcp_events.webhooks import (
    WebhookVerificationError,
    secret_bytes,
    verify_webhook,
)

if TYPE_CHECKING:
    from fastmcp_events.extension import EventsExtension

logger = get_logger(__name__)

_MAX_BYTES = 1024 * 1024
_MAX_EVALUATIONS = 100


class _Identity(AccessToken):
    token: str = ""


class _Subscription(BaseModel):
    id: str
    arguments: dict[str, Any] = Field(default_factory=dict)
    identity: _Identity | None = None


class _Evaluation(BaseModel):
    event: EventOccurrence
    subscriptions: list[_Subscription]


class _Batch(BaseModel):
    evaluations: list[_Evaluation]


class _Deliver(BaseModel):
    id: str
    status: Literal["deliver"] = "deliver"
    data: dict[str, Any]


class _Skip(BaseModel):
    id: str
    status: Literal["skip"] = "skip"


class _Error(BaseModel):
    id: str
    status: Literal["error"] = "error"
    error: ErrorData


class _Results(BaseModel):
    results: list[_Deliver | _Skip | _Error]


def _evaluate(
    events: EventsExtension, event: EventOccurrence, sub: _Subscription
) -> _Deliver | _Skip | _Error:
    try:
        view = events.evaluate(event, sub.arguments, sub.identity)
    except MCPError as error:
        return _Error(id=sub.id, error=error.error)
    except Exception:
        logger.exception("Evaluating %r for a subscription failed", event.name)
        failure = ErrorData(code=INTERNAL_ERROR, message="Evaluation failed")
        return _Error(id=sub.id, error=failure)
    if view is None:
        return _Skip(id=sub.id)
    return _Deliver(id=sub.id, data=view.data)


def evaluator_route(events: EventsExtension, secret: str) -> Route:
    secret_bytes(secret)

    def evaluate_batch(batch: _Batch) -> str:
        results = [
            _evaluate(events, item.event, sub)
            for item in batch.evaluations
            for sub in item.subscriptions
        ]
        return _Results(results=results).model_dump_json()

    async def evaluate(request: Request) -> Response:
        body = bytearray()
        async for chunk in request.stream():
            if len(body) + len(chunk) > _MAX_BYTES:
                return Response(status_code=413)
            body.extend(chunk)

        try:
            payload = verify_webhook(secret, request.headers, bytes(body))
            batch = _Batch.model_validate(payload)
        except WebhookVerificationError:
            return Response(status_code=401)
        except ValueError:
            return Response(status_code=400)
        if (
            sum(len(item.subscriptions) for item in batch.evaluations)
            > _MAX_EVALUATIONS
        ):
            return Response(status_code=413)

        results = await call_sync_fn_in_threadpool(evaluate_batch, batch)
        return Response(results, media_type="application/json")

    return Route(
        "/_events/evaluate", evaluate, methods=["POST"], include_in_schema=False
    )
