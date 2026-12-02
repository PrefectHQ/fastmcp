"""One event type a server offers, declared as a Pydantic model.

Experimental: this API may change in any release without a deprecation period.

The model's fields are the payload schema and its docstring the description.
Its `filters` name payload fields a subscription may match by equality, which
any delivery tier can apply from configuration. Its optional
`for_subscription` method takes further subscription arguments as keyword
parameters and decides, per subscription and per event, what that
subscription receives: the event as is, a changed copy, or nothing. Events
are either appended to an `EventLog` (by a source the extension runs, or by
`EventsExtension.emit`) that poll and push read from, or read by a reader
registered with `EventsExtension.reader` from an upstream's own history.
"""

from __future__ import annotations

import copy
import inspect
import uuid
from collections.abc import Callable, Sequence
from dataclasses import replace
from datetime import UTC, datetime, timedelta
from typing import Annotated, Any, Literal, Optional, get_type_hints

import anyio
import pydantic_core
from mcp.shared.exceptions import MCPError
from mcp.shared.inbound import find_invalid_x_mcp_header
from mcp_types import INVALID_PARAMS
from pydantic import BaseModel, Field, ValidationError, validate_call

from fastmcp.tools.function_parsing import ParsedFunction
from fastmcp.utilities.async_utils import (
    call_sync_fn_in_threadpool,
    is_coroutine_function,
)
from fastmcp.utilities.json_schema import compress_schema
from fastmcp_events.extension import (
    Event,
    EventBatch,
    EventPoll,
    EventReader,
)
from fastmcp_events.log import EventLog
from fastmcp_events.models import EventType

# How many logged events one poll reads at a time while it filters.
_READ_CHUNK = 500


class EventRegistration:
    """One event type: its model, and the log or reader its events come from."""

    def __init__(
        self,
        name: str,
        model: type[BaseModel],
        log: EventLog,
        *,
        description: str | None = None,
        meta: dict[str, Any] | None = None,
        filters: Sequence[str] = (),
    ) -> None:
        if not (isinstance(model, type) and issubclass(model, BaseModel)):
            raise TypeError("events.event() decorates a Pydantic model")
        self.name = name
        self.model = model
        self.log = log
        self.description = description or inspect.getdoc(model)
        self.meta = meta
        self.input_schema: dict[str, Any] | None = None
        self.payload_schema = compress_schema(
            model.model_json_schema(mode="serialization"), prune_titles=True
        )
        self.reader: EventReader | None = None
        # Argument name -> the payload key it must equal, for each filter.
        self.filters: dict[str, str] = {}
        self._hook: Callable[..., Any] | None = None
        self._arguments: Callable[..., dict[str, Any]]
        parameters: list[inspect.Parameter] = []
        for field_name in filters:
            field = model.model_fields.get(field_name)
            if field is None:
                raise ValueError(
                    f"Event {name!r} filters on {field_name!r}, "
                    f"which is not a field of {model.__name__}"
                )
            if field_name in self.filters:
                raise ValueError(f"Event {name!r} filters on {field_name!r} twice")
            self.filters[field_name] = (
                field.serialization_alias or field.alias or field_name
            )
            description = f"Only events whose {field_name} equals this"
            optional: Any = Optional[field.annotation]  # noqa: UP045  # ty: ignore[invalid-type-form]
            parameters.append(
                inspect.Parameter(
                    field_name,
                    inspect.Parameter.KEYWORD_ONLY,
                    default=None,
                    annotation=Annotated[optional, Field(description=description)],
                )
            )
        hook = inspect.getattr_static(model, "for_subscription", None)
        if hook is not None:
            if not inspect.isfunction(hook):
                raise TypeError(
                    f"{model.__name__}.for_subscription must be a plain instance method"
                )
            if inspect.iscoroutinefunction(hook):
                raise TypeError(f"{model.__name__}.for_subscription must not be async")
            for parameter in _hook_parameters(hook, model):
                if parameter.name in self.filters:
                    raise ValueError(
                        f"{model.__name__}.for_subscription takes {parameter.name!r}, "
                        f"which event {name!r} already filters on"
                    )
                parameters.append(parameter)
            self._hook = hook
        if parameters:
            signature_of = _parameters_only(parameters, hook)
            self.input_schema = ParsedFunction.from_function(signature_of).input_schema
            reason = find_invalid_x_mcp_header(self.input_schema)
            if reason is not None:
                raise ValueError(
                    f"Event {name!r} has an invalid x-mcp-header: {reason}"
                )
            self._arguments = validate_call(signature_of)

    def descriptor(self, *, push: bool, webhook: bool) -> EventType:
        delivery: list[Literal["poll", "push", "webhook"]] = ["poll"]
        if push:
            delivery.append("push")
        if webhook:
            delivery.append("webhook")
        return EventType(
            name=self.name,
            description=self.description,
            delivery=delivery,
            input_schema=self.input_schema,
            payload_schema=self.payload_schema,
            meta=self._descriptor_meta(),
        )

    def _descriptor_meta(self) -> dict[str, Any] | None:
        """The listing's `_meta`, naming the filters for a tier that can't run code."""
        if not self.filters:
            return self.meta
        meta = dict(self.meta or {})
        fastmcp_meta = dict(meta.get("fastmcp") or {})
        fastmcp_meta["filters"] = dict(self.filters)
        meta["fastmcp"] = fastmcp_meta
        return meta

    async def emit(
        self,
        payload: BaseModel,
        *,
        event_id: str | None,
        timestamp: datetime | None,
        meta: dict[str, Any] | None,
    ) -> None:
        event = Event(
            data=payload.model_dump(mode="json", by_alias=True),
            # Generated once here, so every poll and stream sees the same ID.
            event_id=event_id or uuid.uuid4().hex,
            timestamp=timestamp or datetime.now(UTC),
            meta=meta,
        )
        await self.log.append(self.name, event)

    async def wait(self, cursor: str | None, timeout: float) -> bool:
        """Wait up to `timeout` seconds for an emit after `cursor`."""
        if self.reader is not None:
            # Nothing is emitted into a reader's type: wait out the interval.
            await anyio.sleep(timeout)
            return False
        return await self.log.wait(self.name, cursor, timeout)

    def arguments(self, arguments: dict[str, Any]) -> dict[str, Any]:
        """A subscription's arguments, validated and coerced for the hook."""
        if self.input_schema is None:
            if arguments:
                raise MCPError(
                    code=INVALID_PARAMS,
                    message=f"{self.name} takes no arguments, got "
                    + ", ".join(sorted(arguments)),
                )
            return {}
        try:
            return self._arguments(**arguments)
        except ValidationError as error:
            first = error.errors()[0]
            where = ".".join(str(part) for part in first["loc"])
            raise MCPError(
                code=INVALID_PARAMS,
                message=f"Invalid arguments for {self.name}: "
                + (f"{where}: {first['msg']}" if where else first["msg"]),
            ) from None

    def deliver(
        self, event: Event, arguments: dict[str, Any], *, validate: bool
    ) -> Event | None:
        """What a subscription with these validated arguments receives of `event`.

        An emitted event was dumped from the model, so it is only rebuilt when
        there is a hook to run; a reader's event is always checked against it.
        """
        if self._hook is None and not validate and not self._filtering(arguments):
            return event
        # Filters compare the payload as emitted, so they run before the hook
        # and see what any other delivery tier applying them would see.
        for argument, key in self.filters.items():
            wanted = arguments.get(argument)
            if wanted is not None and event.data.get(key) != _json(wanted):
                return None
        # A fresh instance from a copy of the data on every call: the hook
        # sees the event as it came, and a change it makes, even deep inside
        # a nested value, reaches only this subscription.
        instance = self.model.model_validate(copy.deepcopy(event.data))
        if self._hook is None:
            result = instance
        else:
            hook_arguments = {
                k: v for k, v in arguments.items() if k not in self.filters
            }
            result = self._hook(instance, **hook_arguments)
        if result is None:
            return None
        if not isinstance(result, self.model):
            raise TypeError(
                f"{self.model.__name__}.for_subscription must return a "
                f"{self.model.__name__} or None, not {type(result).__name__}"
            )
        return replace(event, data=result.model_dump(mode="json", by_alias=True))

    def _filtering(self, arguments: dict[str, Any]) -> bool:
        return any(arguments.get(argument) is not None for argument in self.filters)

    async def poll(self, poll: EventPoll) -> EventBatch:
        # Checked on the first poll too, which reads nothing.
        arguments = self.arguments(poll.arguments)
        if self.reader is not None:
            return await self._from_reader(poll, arguments)
        if poll.cursor is None:
            return EventBatch(cursor=await self.log.head(self.name))
        floor = None
        if poll.max_age_ms is not None:
            floor = datetime.now(UTC) - timedelta(milliseconds=poll.max_age_ms)
        limit = poll.max_events
        events: list[Event] = []
        cursor, truncated = poll.cursor, False
        while True:
            read = await self.log.read(self.name, cursor, count=_READ_CHUNK)
            truncated = truncated or read.truncated
            before = read.start
            for after, event in read.entries:
                if limit is not None and len(events) >= limit:
                    # Resume at the first event this batch did not look at.
                    return EventBatch(
                        events=events, cursor=before, has_more=True, truncated=truncated
                    )
                before = after
                if floor is not None and event.timestamp and event.timestamp < floor:
                    truncated = True
                    continue
                delivered = self.deliver(event, arguments, validate=False)
                if delivered is not None:
                    events.append(delivered)
            cursor = read.cursor
            if not read.more:
                return EventBatch(events=events, cursor=cursor, truncated=truncated)

    async def _from_reader(
        self, poll: EventPoll, arguments: dict[str, Any]
    ) -> EventBatch:
        assert self.reader is not None
        if is_coroutine_function(self.reader):
            batch = self.reader(replace(poll, arguments=arguments))
        else:
            # Like sync tools, a sync reader runs off the event loop so that
            # blocking I/O in it does not stall every other request.
            batch = await call_sync_fn_in_threadpool(
                self.reader, replace(poll, arguments=arguments)
            )
        if inspect.isawaitable(batch):
            batch = await batch
        delivered = [
            self.deliver(event, arguments, validate=True) for event in batch.events
        ]
        return replace(batch, events=[e for e in delivered if e is not None])


def _json(value: Any) -> Any:
    """An argument as it compares to a payload value dumped to JSON."""
    return pydantic_core.to_jsonable_python(value)


def _hook_parameters(
    method: Callable[..., Any], model: type[BaseModel]
) -> list[inspect.Parameter]:
    """`method`'s keyword parameters after `self`, annotations resolved."""
    # Resolve string annotations in the method's own module, since the
    # stand-in below lives in this one. The return annotation usually names
    # the model, which the decorator sees before its module does.
    hints = get_type_hints(method, localns={model.__name__: model}, include_extras=True)
    signature = inspect.signature(method)
    return [
        parameter.replace(annotation=hints.get(parameter.name, parameter.annotation))
        for parameter in list(signature.parameters.values())[1:]
    ]


def _parameters_only(
    parameters: list[inspect.Parameter], hook: Callable[..., Any] | None
) -> Callable[..., Any]:
    """A function of `parameters` returning its arguments, for schema parsing."""

    def parameters_only(**kwargs: Any) -> dict[str, Any]:
        return kwargs

    # Filters come first and are keyword-only with defaults; the hook's
    # parameters may be positional-or-keyword, which may not follow them.
    ordered = [
        parameter.replace(kind=inspect.Parameter.KEYWORD_ONLY)
        for parameter in parameters
    ]
    parameters_only.__signature__ = inspect.Signature(ordered)  # ty: ignore[missing-attribute]
    parameters_only.__name__ = getattr(hook, "__name__", "for_subscription")
    parameters_only.__doc__ = getattr(hook, "__doc__", None)
    parameters_only.__annotations__ = {
        parameter.name: parameter.annotation for parameter in parameters
    }
    return parameters_only
