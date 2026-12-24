"""Signed HTTP batches for callers that already have events and subscriptions."""

from __future__ import annotations

import json
from typing import TYPE_CHECKING, Any

from mcp.shared.exceptions import MCPError
from mcp_types import INVALID_PARAMS
from pydantic import BaseModel, Field, SecretStr
from pydantic_settings import BaseSettings, SettingsConfigDict
from starlette.requests import Request
from starlette.responses import Response
from starlette.routing import Route

from fastmcp.server.auth import AccessToken
from fastmcp.settings import ENV_FILE
from fastmcp_events._constants import FORBIDDEN, NOT_FOUND
from fastmcp_events.models import EventOccurrence
from fastmcp_events.webhooks import (
    WebhookVerificationError,
    secret_bytes,
    verify_webhook,
)

if TYPE_CHECKING:
    from fastmcp_events.extension import EventsExtension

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
    arguments: dict[str, Any] = Field(default_factory=dict)
    identity: _Identity | None = None


class _Evaluation(BaseModel, extra="forbid"):
    event: EventOccurrence
    subscriptions: list[_Subscription] = Field(min_length=1)


class _Batch(BaseModel, extra="forbid"):
    evaluations: list[_Evaluation] = Field(min_length=1)


def _encode_result(
    events: EventsExtension, event: EventOccurrence, sub: _Subscription
) -> bytes:
    try:
        view = events.evaluate(event, sub.arguments, sub.identity)
        if view is None:
            result = {"id": sub.id, "status": "skip"}
        else:
            result = {"id": sub.id, "status": "deliver", "data": view.data}
        return json.dumps(result, allow_nan=False).encode()
    except MCPError as error:
        code = {
            NOT_FOUND: "unknown_event",
            INVALID_PARAMS: "invalid_arguments",
            FORBIDDEN: "forbidden",
        }.get(error.code, "evaluation_failed")
    except Exception:
        # A user hook can raise any exception. Keep its data out of other results.
        code = "evaluation_failed"
    return json.dumps({"id": sub.id, "status": "error", "code": code}).encode()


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

        pairs = [
            (item.event, sub)
            for item in batch.evaluations
            for sub in item.subscriptions
        ]
        if len(pairs) > _MAX_EVALUATIONS:
            return Response(status_code=413)
        if len({sub.id for _, sub in pairs}) != len(pairs):
            return Response(status_code=400)

        # A single large occurrence can be delivered once per subscriber.
        results = bytearray(b'{"results":[')
        for index, (event, sub) in enumerate(pairs):
            if index:
                results.extend(b",")
            results.extend(_encode_result(events, event, sub))
            if len(results) + 2 > _MAX_BYTES:
                return Response(status_code=413)
        results.extend(b"]}")
        return Response(bytes(results), media_type="application/json")

    return [
        Route("/_events/evaluate", evaluate, methods=["POST"], include_in_schema=False)
    ]
