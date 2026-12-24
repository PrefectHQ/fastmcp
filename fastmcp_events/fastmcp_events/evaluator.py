"""Signed HTTP batches for callers that already have events and subscriptions."""

from __future__ import annotations

from typing import TYPE_CHECKING, Literal, TypedDict

from mcp.shared.exceptions import MCPError
from mcp_types import INVALID_PARAMS
from pydantic import BaseModel, Field, JsonValue, SecretStr
from pydantic_settings import BaseSettings, SettingsConfigDict
from starlette.requests import Request
from starlette.responses import JSONResponse, Response
from starlette.routing import Route

from fastmcp.server.auth import AccessToken
from fastmcp.settings import ENV_FILE
from fastmcp.utilities.async_utils import call_sync_fn_in_threadpool
from fastmcp.utilities.logging import get_logger
from fastmcp_events._constants import FORBIDDEN, NOT_FOUND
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


class _EvaluatorSettings(BaseSettings):
    model_config = SettingsConfigDict(
        env_prefix="FASTMCP_EVENTS_EVALUATOR_", env_file=ENV_FILE, extra="ignore"
    )

    enabled: bool = False
    secret: SecretStr | None = None


class _Identity(AccessToken, extra="forbid"):
    token: str = Field(default="", max_length=0, exclude=True, repr=False)


class _Subscription(BaseModel, extra="forbid"):
    id: str = Field(min_length=1)
    arguments: dict[str, JsonValue] = Field(default_factory=dict)
    identity: _Identity | None = None


class _Evaluation(BaseModel, extra="forbid"):
    event: EventOccurrence
    subscriptions: list[_Subscription] = Field(min_length=1)


class _Batch(BaseModel, extra="forbid"):
    evaluations: list[_Evaluation] = Field(min_length=1)


class _Deliver(TypedDict):
    id: str
    status: Literal["deliver"]
    data: dict[str, JsonValue]


class _Skip(TypedDict):
    id: str
    status: Literal["skip"]


class _Error(TypedDict):
    id: str
    status: Literal["error"]
    code: Literal[
        "unknown_event", "invalid_arguments", "forbidden", "evaluation_failed"
    ]


def _failure(event: EventOccurrence, sub: _Subscription, error: Exception) -> _Error:
    # Exception messages and validation errors can contain private payload data.
    logger.warning("Evaluation of %r failed (%s)", event.name, type(error).__name__)
    return {"id": sub.id, "status": "error", "code": "evaluation_failed"}


def _evaluate(
    events: EventsExtension, event: EventOccurrence, sub: _Subscription
) -> _Deliver | _Skip | _Error:
    try:
        view = events.evaluate(event, arguments=sub.arguments, identity=sub.identity)
    except MCPError as error:
        if error.code == NOT_FOUND:
            return {"id": sub.id, "status": "error", "code": "unknown_event"}
        if error.code == INVALID_PARAMS:
            return {"id": sub.id, "status": "error", "code": "invalid_arguments"}
        if error.code == FORBIDDEN:
            return {"id": sub.id, "status": "error", "code": "forbidden"}
        return _failure(event, sub, error)
    except Exception as error:
        # Each subscriber runs user code independently, including its failure path.
        return _failure(event, sub, error)
    if view is None:
        return {"id": sub.id, "status": "skip"}
    return {"id": sub.id, "status": "deliver", "data": view.data}


def _evaluate_batch(events: EventsExtension, batch: _Batch) -> Response:
    pairs = [
        (item.event, sub) for item in batch.evaluations for sub in item.subscriptions
    ]
    if len(pairs) > _MAX_EVALUATIONS:
        return Response(status_code=413)
    if len({sub.id for _, sub in pairs}) != len(pairs):
        return Response(status_code=400)

    results: list[_Deliver | _Skip | _Error] = []
    data_bytes = 0
    for event, sub in pairs:
        result = _evaluate(events, event, sub)
        if result["status"] == "deliver":
            # Stop before accumulating a large copy of the payload for every match.
            try:
                data_bytes += len(JSONResponse(result["data"]).body)
            except (ValueError, TypeError, RecursionError) as error:
                result = _failure(event, sub, error)
            if data_bytes > _MAX_BYTES:
                return Response(status_code=413)
        results.append(result)

    response = JSONResponse({"results": results})
    if len(response.body) > _MAX_BYTES:
        return Response(status_code=413)
    return response


def evaluator_routes(events: EventsExtension) -> list[Route]:
    """Install the evaluator only on explicit opt-in with a dedicated signing key."""
    settings = _EvaluatorSettings()
    if not settings.enabled:
        return []
    if settings.secret is None:
        raise ValueError("Set FASTMCP_EVENTS_EVALUATOR_SECRET to enable evaluation")
    secret = settings.secret.get_secret_value()
    secret_bytes(secret)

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
        except (ValueError, RecursionError):
            return Response(status_code=400)

        return await call_sync_fn_in_threadpool(_evaluate_batch, events, batch)

    return [
        Route("/_events/evaluate", evaluate, methods=["POST"], include_in_schema=False)
    ]
