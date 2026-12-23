"""Resolve declarative input in the existing uncalled-for frame.

A round is scoped to one invocation. Only values explicitly produced by input
providers and the questions still awaiting answers cross the wire, inside
FastMCP's existing sealed requestState. Never merge client kwargs into these.
"""

from __future__ import annotations

import inspect
from collections.abc import Callable, Generator
from contextlib import contextmanager
from contextvars import ContextVar
from dataclasses import dataclass
from functools import lru_cache, wraps
from typing import TYPE_CHECKING, Any, Literal, Never, get_origin, get_type_hints
from urllib.parse import urlsplit
from uuid import uuid4

import mcp_types as mcp
from mcp.server.elicitation import (
    AcceptedUrlElicitation,
    CancelledElicitation,
    DeclinedElicitation,
)
from mcp_types.version import is_version_at_least
from pydantic import BaseModel, Field, TypeAdapter, ValidationError
from uncalled_for import CallArgument, get_dependency_parameters
from uncalled_for.resolution import _Depends

from fastmcp.exceptions import ToolError
from fastmcp.server.elicitation import ScalarElicitationType, parse_elicit_response_type

if TYPE_CHECKING:
    from fastmcp.server.context import Context

_active: ContextVar[Round] = ContextVar("elicitation_round")
_CONFIRM = "$confirm"


class _Pending(Exception):
    """A dependency needs an answer. Other branches may still be ready."""


class InputRequired(Exception):
    """Return an intermediate result without entering the tool body."""

    def __init__(self, result: mcp.InputRequiredResult) -> None:
        self.result = result


def _fixed_question() -> None:
    """A static question has no upstream dependencies."""


def _resolver(fn: Callable[..., Any]) -> Callable[..., Any]:
    # Depends enters a synchronous factory's result if it is an async context
    # manager. A returned Elicit is a question, not a second dependency to enter.
    @wraps(fn)
    async def call(**kwargs: Any) -> Any:
        result = fn(**kwargs)
        return await result if inspect.isawaitable(result) else result

    return call


class InputProvider(_Depends[Any]):
    """A Depends node that can satisfy itself before entering its factory.

    Subclassing the same provider FastMCP uses for Depends lets uncalled-for
    discover CallArgument references inside resolvers and cache shared factories.
    """

    def __init__(
        self,
        kind: Literal["form", "url", "snapshot"],
        question: str | Callable[..., Any],
        *,
        response_type: Any = None,
        url: str | None = None,
    ) -> None:
        if callable(question) and kind != "snapshot":
            # Required parameters name arguments of the enclosing tool.
            dependencies = get_dependency_parameters(question)
            bindings = {
                name: CallArgument(name)
                for name, param in inspect.signature(question).parameters.items()
                if param.default is inspect.Parameter.empty and name not in dependencies
            }
            super().__init__(_resolver(question), **bindings)
        else:
            super().__init__(question if callable(question) else _fixed_question)
        self.kind = kind
        self.question = question
        self.response_type = response_type
        self.url = url

    async def __aenter__(self) -> Any:
        current = _active.get(None)
        if current is None or self not in current.slots:
            raise ToolError(
                "Declarative elicitation requires a foreground function tool"
            )
        return await current.resolve(self)

    async def compute(self) -> Any:
        if isinstance(self.question, str):
            return self
        return await super().__aenter__()


@dataclass(frozen=True)
class Slot:
    key: str
    adapter: TypeAdapter[Any]
    annotation: Any


@lru_cache(maxsize=5000)
def input_slots(fn: Callable[..., Any]) -> dict[InputProvider, Slot]:
    """Assign stable paths to input providers, including nested dependencies."""
    slots: dict[InputProvider, Slot] = {}
    seen: set[int] = set()
    snapshots: dict[Callable[..., Any], str] = {}

    def visit(owner: Callable[..., Any], prefix: str, bindings: dict[str, Any]) -> None:
        if id(owner) in seen:
            return
        seen.add(id(owner))
        deps = {**get_dependency_parameters(owner), **bindings}
        for name, dep in deps.items():
            if not isinstance(dep, _Depends):
                continue
            key = prefix + name
            if isinstance(dep, InputProvider):
                if dep.kind == "snapshot":
                    # A diamond can reach the same snapshot via different paths.
                    key = snapshots.setdefault(dep.factory, key)
                elif dep in slots:
                    raise TypeError("Declare a separate Elicit for each parameter")
                annotation = get_type_hints(owner).get(name, Any)
                annotated = get_type_hints(owner, include_extras=True).get(name, Any)
                slots[dep] = Slot(key, TypeAdapter(annotated), annotation)
            visit(dep.factory, key + ".", dep.bindings)

    visit(fn, "", {})
    return slots


class _Question(BaseModel):
    request: mcp.ElicitRequest
    unwrap: bool = False


class _State(BaseModel):
    tool: str
    version: Literal[1] = 1
    values: dict[str, str] = Field(default_factory=dict)
    pending: dict[str, _Question] = Field(default_factory=dict)


class Round:
    def __init__(
        self,
        ctx: Context,
        slots: dict[InputProvider, Slot],
        tool: str,
        fn: Callable[..., Any],
    ) -> None:
        self.fn = fn
        self.ctx = ctx
        self.slots = slots
        self.modern = ctx._is_modern_protocol()
        self.values: dict[InputProvider, Any] = {}
        self.requests: dict[str, _Question] = {}
        self.state = _State(tool=tool)
        if ctx.request_state is not None:
            try:
                self.state = _State.model_validate_json(ctx.request_state)
                if self.state.tool != tool:
                    raise ToolError("Elicitation belongs to another tool version")
            except ValidationError as exc:
                raise ToolError("Invalid elicitation state") from exc
        self.answers = ctx.input_responses or {}

    async def prepare(self) -> None:
        """Visit independent questions even when a sibling is blocked."""
        for provider in self.slots:
            if provider.kind == "snapshot":
                continue
            try:
                await self.resolve(provider)
            except _Pending:
                continue
        if self.requests:
            self.suspend()

    def suspend(self) -> Never:
        self.state.pending = self.requests
        raise InputRequired(
            mcp.InputRequiredResult(
                input_requests={k: q.request for k, q in self.requests.items()},
                request_state=self.state.model_dump_json(
                    by_alias=True, exclude_none=True
                ),
            )
        )

    async def resolve(self, provider: InputProvider) -> Any:
        if provider in self.values:
            return self.values[provider]
        slot = self.slots[provider]
        key = slot.key
        if key in self.requests:
            raise _Pending
        if key in self.state.values:
            value = slot.adapter.validate_json(self.state.values[key])
        else:
            request = self.state.pending.get(key)
            if request is not None:
                value = await self.ask(key, request)
            else:
                value = await provider.compute()
                if isinstance(value, InputProvider):
                    value = await self.ask(key, _request(value, slot.annotation))
            value = slot.adapter.validate_python(value)
            if self.modern:
                self.state.values[key] = slot.adapter.dump_json(
                    value, by_alias=True, round_trip=True
                ).decode()
        self.values[provider] = value
        return value

    async def ask(self, key: str, request: _Question) -> Any:
        params = request.request.params
        session = self.ctx.session
        caps = session.client_capabilities
        modes = caps.elicitation if caps else None
        if (
            self.modern
            and self.state.pending.get(key) == request
            and key in self.answers
        ):
            answer = self.answers[key]
            if not isinstance(answer, mcp.ElicitResult):
                raise ToolError("Invalid elicitation response")
        else:
            channel = self.modern or session.can_send_request
            if isinstance(params, mcp.ElicitRequestURLParams):
                if not (
                    channel
                    and modes
                    and modes.url is not None
                    and is_version_at_least(session.protocol_version, "2025-11-25")
                ):
                    return None
            elif (
                not channel
                or modes is None
                or (modes.form is None and modes.url is not None)
            ):
                raise ToolError("Client does not support form elicitation")
            if self.modern:
                self.requests[key] = request
                raise _Pending
            if isinstance(params, mcp.ElicitRequestURLParams):
                answer = await session.elicit_url(
                    message=params.message,
                    url=params.url,
                    elicitation_id=str(uuid4()),
                    related_request_id=self.ctx.request_id,
                )
            else:
                answer = await session.elicit(
                    message=params.message,
                    requested_schema=params.requested_schema,
                    related_request_id=self.ctx.request_id,
                )
        if isinstance(params, mcp.ElicitRequestURLParams):
            return {
                "accept": AcceptedUrlElicitation,
                "decline": DeclinedElicitation,
                "cancel": CancelledElicitation,
            }[answer.action]()
        if answer.action != "accept":
            raise ToolError(
                "Elicitation declined"
                if answer.action == "decline"
                else "Elicitation cancelled"
            )
        return _validate_answer(params, answer, unwrap=request.unwrap)

    async def confirm(
        self, prompt: str | Callable[..., Any], arguments: dict[str, Any]
    ) -> None:
        if isinstance(prompt, str):
            message = prompt.format_map(arguments)
        else:
            kwargs = {
                name: arguments[name] for name in inspect.signature(prompt).parameters
            }
            message = prompt(**kwargs)
            if inspect.isawaitable(message):
                message = await message
        if message is None:
            if _CONFIRM in self.state.pending:
                raise ToolError("Confirmation changed while awaiting input")
            return
        request = _request(InputProvider("form", message, response_type=bool), bool)
        try:
            accepted = await self.ask(_CONFIRM, request)
        except _Pending:
            self.suspend()
        if accepted is not True:
            raise ToolError("Confirmation refused")


def _request(question: InputProvider, annotation: Any) -> _Question:
    if not isinstance(question.question, str):
        raise TypeError("A resolver must return a value or a concrete question")
    if question.kind == "url":
        url = question.url
        if not url:
            raise ValueError("ElicitURL requires a URL")
        parts = urlsplit(url)
        local = parts.hostname in {"localhost", "127.0.0.1", "::1"}
        if (
            not parts.hostname
            or parts.username is not None
            or not (parts.scheme == "https" or (local and parts.scheme == "http"))
        ):
            raise ValueError("ElicitURL requires an HTTPS URL without credentials")
        return _Question(
            request=mcp.ElicitRequest(
                params=mcp.ElicitRequestURLParams(message=question.question, url=url)
            )
        )

    response = annotation if question.response_type is None else question.response_type
    config = parse_elicit_response_type(response)
    return _Question(
        request=mcp.ElicitRequest(
            params=mcp.ElicitRequestFormParams(
                message=question.question,
                requested_schema=config.schema,
            )
        ),
        unwrap=config.is_raw
        or get_origin(config.response_type) is ScalarElicitationType,
    )


def _validate_answer(
    params: mcp.ElicitRequestFormParams, answer: mcp.ElicitResult, *, unwrap: bool
) -> Any:
    from jsonschema.validators import validator_for
    from referencing import Registry

    schema = params.requested_schema
    content = answer.content
    if content is None or not validator_for(schema)(
        schema, registry=Registry()
    ).is_valid(content):
        raise ToolError("Elicitation answer does not match the requested schema")
    if unwrap:
        return content["value"]
    return content


def current_round(fn: Callable[..., Any]) -> Round | None:
    current = _active.get(None)
    if current is not None and current.fn is fn:
        return current
    if hasattr(fn, "__fastmcp_confirm__"):
        raise ToolError("@confirm requires a foreground function tool")
    return None


@contextmanager
def input_round(fn: Callable[..., Any], tool: str) -> Generator[Round | None]:
    """Install a per-call resolver only for functions that declare input."""
    slots = input_slots(fn)
    if not slots and not hasattr(fn, "__fastmcp_confirm__"):
        yield None
        return

    from fastmcp.server.dependencies import get_context

    ctx = get_context()
    if ctx.is_background_task or ctx.request_context is None:
        raise ToolError("Declarative elicitation requires a foreground MCP request")
    current = Round(ctx, slots, tool, fn)
    token = _active.set(current)
    try:
        yield current
    finally:
        _active.reset(token)
