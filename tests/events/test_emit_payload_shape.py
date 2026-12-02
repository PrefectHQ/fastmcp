from typing import Any

import pytest
from pydantic import BaseModel, RootModel, model_serializer

from fastmcp import Client, FastMCP
from fastmcp_events import EventsClientExtension, EventsExtension, poll_events_mcp


class ArrayPayload(RootModel[list[int]]):
    pass


class StringPayload(RootModel[str]):
    pass


class ScalarSerializer(BaseModel):
    value: int

    @model_serializer
    def serialize(self) -> int:
        return self.value


class ObjectPayload(RootModel[dict[str, int]]):
    pass


class ObjectSerializer(BaseModel):
    value: int

    @model_serializer
    def serialize(self) -> dict[str, int]:
        return {"wrapped": self.value}


class ConditionalSerializer(BaseModel):
    value: int
    as_object: bool = True

    @model_serializer
    def serialize(self) -> dict[str, int] | list[int]:
        return {"value": self.value} if self.as_object else [self.value]


@pytest.mark.parametrize(
    "payload", [ArrayPayload([1, 2]), StringPayload("ready"), ScalarSerializer(value=3)]
)
async def test_emit_rejects_non_object_data_before_changing_replay(payload: BaseModel):
    events = EventsExtension()
    events.event("payload.ready")(type(payload))
    server = FastMCP("Events")
    server.add_extension(events)
    async with Client(server, extensions=[EventsClientExtension()]) as client:
        start = await poll_events_mcp(client, "payload.ready")
        with pytest.raises(ValueError, match="payload.ready.*JSON object"):
            await events.emit(payload)
        unchanged = await poll_events_mcp(client, "payload.ready", cursor=start.cursor)

    assert unchanged.events == []
    assert unchanged.cursor == start.cursor


@pytest.mark.parametrize(
    "payload, expected",
    [(ObjectPayload({"a": 1}), {"a": 1}), (ObjectSerializer(value=2), {"wrapped": 2})],
)
async def test_emit_preserves_object_roots_and_serializers(
    payload: BaseModel, expected: dict[str, Any]
):
    events = EventsExtension()
    events.event("payload.ready")(type(payload))
    server = FastMCP("Events")
    server.add_extension(events)
    async with Client(server, extensions=[EventsClientExtension()]) as client:
        start = await poll_events_mcp(client, "payload.ready")
        await events.emit(payload)
        result = await poll_events_mcp(client, "payload.ready", cursor=start.cursor)

    assert [event.data for event in result.events] == [expected]


async def test_failed_conditional_serialization_does_not_poison_later_events():
    events = EventsExtension()
    events.event("payload.ready")(ConditionalSerializer)
    server = FastMCP("Events")
    server.add_extension(events)
    async with Client(server, extensions=[EventsClientExtension()]) as client:
        start = await poll_events_mcp(client, "payload.ready")
        with pytest.raises(ValueError, match="JSON object"):
            await events.emit(ConditionalSerializer(value=1, as_object=False))
        await events.emit(ConditionalSerializer(value=2), event_id="valid")
        result = await poll_events_mcp(client, "payload.ready", cursor=start.cursor)

    assert [(event.event_id, event.data) for event in result.events] == [
        ("valid", {"value": 2})
    ]
