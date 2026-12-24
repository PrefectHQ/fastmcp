from typing import Any

import pytest
from fastmcp_events.log import InMemoryEventLog
from mcp.shared.exceptions import MCPError
from pydantic import (
    BaseModel,
    Field,
    RootModel,
    computed_field,
    field_serializer,
    model_serializer,
)

from fastmcp import Client, FastMCP
from fastmcp_events import (
    EventOccurrence,
    EventPoll,
    EventsClientExtension,
    EventsExtension,
    poll_events_mcp,
)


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


class Price(BaseModel):
    amount: int

    @field_serializer("amount")
    def cents(self, dollars: int) -> int:
        return dollars * 100


class Label(BaseModel):
    amount: int

    # No return annotation, so the advertised schema still says integer.
    @field_serializer("amount")
    def dollars(self, amount):
        return f"${amount}"


class FilteredPrice(Price):
    def for_subscription(self) -> "FilteredPrice":
        return self


class FilteredLabel(Label):
    def for_subscription(self) -> "FilteredLabel":
        return self


class FilteredAlias(BaseModel):
    count: int = Field(default=0, serialization_alias="total")

    def for_subscription(self) -> "FilteredAlias":
        return self


class Note(BaseModel):
    body: str
    private: bool = Field(default=False, exclude=True)

    def for_subscription(self) -> "Note | None":
        return None if self.private else self


class Notes(BaseModel):
    notes: list[Note]

    def for_subscription(self) -> "Notes | None":
        return None if any(note.private for note in self.notes) else self


class Reversible(BaseModel):
    tags: set[str]
    internal: str = Field(default="", exclude=True)

    @computed_field
    @property
    def size(self) -> int:
        return len(self.tags)

    def for_subscription(self) -> "Reversible":
        return self


class ConditionalSerializer(BaseModel):
    value: int
    as_object: bool = True

    @model_serializer
    def serialize(self) -> dict[str, int] | list[int]:
        return {"value": self.value} if self.as_object else [self.value]


class HookSerializer(ConditionalSerializer):
    def for_subscription(self, as_object: bool = True) -> "HookSerializer":
        return self.model_copy(update={"as_object": as_object})


class ObjectRootHook(ObjectPayload):
    def for_subscription(self, replace: bool = False) -> "ObjectRootHook":
        return ObjectRootHook({"changed": 2}) if replace else self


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
    [
        (ObjectPayload({"a": 1}), {"a": 1}),
        (ObjectSerializer(value=2), {"wrapped": 2}),
        (Price(amount=5), {"amount": 500}),
        (Label(amount=5), {"amount": "$5"}),
    ],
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

    [event] = result.events
    assert event.data == expected
    assert events.evaluate(event) == event


@pytest.mark.parametrize(
    "payload",
    [
        FilteredPrice(amount=5),
        FilteredLabel(amount=5),
        FilteredAlias(count=1),
        Note(body="hidden", private=True),
        Notes(notes=[Note(body="hidden", private=True)]),
    ],
)
def test_evaluate_rejects_lossy_reconstruction(payload: BaseModel):
    events = EventsExtension()
    events.event("payload.ready")(type(payload))
    occurrence = EventOccurrence(
        name="payload.ready",
        eventId="already-stored",
        timestamp="2026-12-23T12:00:00Z",
        data=payload.model_dump(mode="json", by_alias=True),
    )
    with pytest.raises(ValueError):
        events.evaluate(occurrence)


async def test_evaluator_does_not_change_what_emit_stores():
    log = InMemoryEventLog()
    events = EventsExtension(log=log)
    events.event("payload.ready")(FilteredPrice)
    start = await log.head("payload.ready")
    await events.emit(FilteredPrice(amount=5))
    page = await log.read("payload.ready", start, count=1)
    [(_, event)] = page.entries
    assert event.data == {"amount": 500}


async def test_filtered_events_keep_sets_computed_and_excluded_fields():
    events = EventsExtension()
    events.event("payload.ready")(Reversible)
    server = FastMCP("Events")
    server.add_extension(events)
    tags = {str(number) for number in range(50)}
    async with Client(server, extensions=[EventsClientExtension()]) as client:
        start = await poll_events_mcp(client, "payload.ready")
        await events.emit(Reversible(tags=tags))
        result = await poll_events_mcp(client, "payload.ready", cursor=start.cursor)

    [event] = result.events
    assert set(event.data["tags"]) == tags
    assert event.data["size"] == 50
    assert "internal" not in event.data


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


async def test_poll_rejects_non_object_post_hook_serialization():
    events = EventsExtension()
    events.event("payload.ready")(HookSerializer)
    server = FastMCP("Events")
    server.add_extension(events)
    async with Client(server, extensions=[EventsClientExtension()]) as client:
        start = await poll_events_mcp(client, "payload.ready")
        await events.emit(HookSerializer(value=1), event_id="stored")
        registration = events._registration_for(HookSerializer)
        with pytest.raises(ValueError, match="payload.ready.*JSON object"):
            await registration.poll(
                EventPoll(cursor=start.cursor, arguments={"as_object": False})
            )
        good = await poll_events_mcp(client, "payload.ready", cursor=start.cursor)

    assert [(event.event_id, event.data) for event in good.events] == [
        ("stored", {"value": 1})
    ]


async def test_client_can_replay_the_same_event_after_a_bad_hook_result():
    events = EventsExtension()
    events.event("payload.ready")(HookSerializer)
    server = FastMCP("Events")
    server.add_extension(events)
    async with Client(server, extensions=[EventsClientExtension()]) as client:
        start = await poll_events_mcp(client, "payload.ready")
        await events.emit(HookSerializer(value=1), event_id="stored")
        with pytest.raises(MCPError):
            await poll_events_mcp(
                client, "payload.ready", {"as_object": False}, cursor=start.cursor
            )
        good = await poll_events_mcp(client, "payload.ready", cursor=start.cursor)
        after = await poll_events_mcp(
            client, "payload.ready", {"as_object": False}, cursor=good.cursor
        )

    assert good.events[0].event_id == "stored"
    assert good.events[0].data == {"value": 1}
    assert good.cursor != start.cursor
    assert after.events == []


async def test_object_root_hook_results_remain_supported():
    events = EventsExtension()
    events.event("payload.ready")(ObjectRootHook)
    server = FastMCP("Events")
    server.add_extension(events)
    async with Client(server, extensions=[EventsClientExtension()]) as client:
        start = await poll_events_mcp(client, "payload.ready")
        await events.emit(ObjectRootHook({"original": 1}))
        changed = await poll_events_mcp(
            client, "payload.ready", {"replace": True}, cursor=start.cursor
        )
        original = await poll_events_mcp(client, "payload.ready", cursor=start.cursor)

    assert changed.events[0].data == {"changed": 2}
    assert original.events[0].data == {"original": 1}
