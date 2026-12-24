"""HTTP batches for trusted delivery workers that already authorized subscribers."""

from __future__ import annotations

from typing import TYPE_CHECKING, Any, Literal

from mcp.shared.exceptions import MCPError
from mcp_types import INTERNAL_ERROR, ErrorData
from pydantic import BaseModel, Field, JsonValue, ValidationError
from starlette.requests import Request
from starlette.responses import Response
from starlette.routing import Route

from fastmcp.server.auth import AccessToken
from fastmcp.utilities.async_utils import call_sync_fn_in_threadpool
from fastmcp.utilities.logging import get_logger
from fastmcp_events.models import EventOccurrence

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


class _Deliver(BaseModel, allow_inf_nan=False):
    id: str
    status: Literal["deliver"] = "deliver"
    data: dict[str, JsonValue]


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
        try:
            view = events.evaluate(event, sub.arguments, sub.identity)
        except MCPError as error:
            result = _Error(id=sub.id, error=error.error)
        else:
            result = (
                _Skip(id=sub.id)
                if view is None
                else _Deliver(id=sub.id, data=view.data)
            )
        # A hook can return values that JSON can't encode. Find out here, while
        # the failure still belongs to one subscription.
        result.model_dump_json()
        return result
    except Exception as exc:
        # Both user exceptions and validation errors can include payload data.
        logger.warning("Evaluation of %r failed (%s)", event.name, type(exc).__name__)
        failure = ErrorData(code=INTERNAL_ERROR, message="Evaluation failed")
        return _Error(id=sub.id, error=failure)


def evaluator_route(events: EventsExtension) -> Route:
    """The host must restrict this route to workers trusted to supply identities."""

    def evaluate_all(pairs: list[tuple[EventOccurrence, _Subscription]]) -> str:
        results = [_evaluate(events, event, sub) for event, sub in pairs]
        return _Results(results=results).model_dump_json()

    async def evaluate(request: Request) -> Response:
        body = bytearray()
        async for chunk in request.stream():
            if len(body) + len(chunk) > _MAX_BYTES:
                return Response(status_code=413)
            body.extend(chunk)

        try:
            batch = _Batch.model_validate_json(body)
        except ValidationError:
            return Response(status_code=400)
        pairs = [
            (item.event, sub)
            for item in batch.evaluations
            for sub in item.subscriptions
        ]
        if len(pairs) > _MAX_EVALUATIONS:
            return Response(status_code=413)

        results = await call_sync_fn_in_threadpool(evaluate_all, pairs)
        return Response(results, media_type="application/json")

    return Route(
        "/_events/evaluate", evaluate, methods=["POST"], include_in_schema=False
    )
