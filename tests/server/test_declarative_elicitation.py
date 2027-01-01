"""Declarative user input, from dependency discovery to the MCP wire."""

from typing import Annotated, Any

import mcp_types as mcp
import pytest
from pydantic import BaseModel

from fastmcp import Client, FastMCP
from fastmcp.client.elicitation import ElicitResult
from fastmcp.dependencies import CallArgument, Depends
from fastmcp.elicitation import (
    Elicit,
    ElicitURL,
    Snapshot,
    UrlElicitationResult,
    confirm,
)
from fastmcp.exceptions import ToolError
from fastmcp.utilities.tests import run_server_async


class Airports(BaseModel):
    origin: str
    destination: str


class Quote(BaseModel):
    flight: str
    price: int


async def accept(
    message: str, response_type: Any, params: Any, ctx: Any
) -> ElicitResult:
    return ElicitResult(action="accept", content={"value": True})


@pytest.mark.parametrize("mode", ["legacy", "2026-07-28"])
@pytest.mark.parametrize("has_nearby", [True, False])
async def test_flight_quote_survives_confirmation(mode, has_nearby: bool) -> None:
    server = FastMCP("Flights")
    events: list[str] = []

    def route(pair: Airports = Elicit("Airports?")) -> str:
        events.append("lookup")
        return f"{pair.origin}-{pair.destination}"

    def nearby(route: str = Snapshot(route)) -> Any:
        if not has_nearby:
            return False
        return Elicit(f"Include nearby airports for {route}?", bool)

    async def search(
        route: str = Snapshot(route),
        nearby: bool = Elicit(nearby),
        seats: int = CallArgument(),
    ) -> Quote:
        events.append(f"search {route} nearby={nearby}")
        return Quote(flight="123", price=seats * 100)

    @server.tool
    @confirm("Book {quote.flight} for {quote.price}?")
    async def book(quote: Quote = Snapshot(search)) -> str:
        events.append("book")
        return quote.flight

    async def handler(message, response_type, params, ctx):
        events.append(message)
        if message == "Airports?":
            return {"origin": "JFK", "destination": "LAX"}
        return {"value": True}

    async with Client(server, mode=mode, elicitation_handler=handler) as client:
        tool = (await client.list_tools())[0]
        assert set(tool.input_schema["properties"]) == {"seats"}
        result = await client.call_tool("book", {"seats": 2})

    assert result.data == "123"
    assert events == [
        "Airports?",
        "lookup",
        *(["Include nearby airports for JFK-LAX?"] if has_nearby else []),
        f"search JFK-LAX nearby={has_nearby}",
        "Book 123 for 200?",
        "book",
    ]


async def test_independent_resolvers_batch_and_skip_shared_lookup_on_retry() -> None:
    server = FastMCP()
    calls: list[str] = []

    def search(city: str = CallArgument()) -> list[str]:
        calls.append(city)
        return ["A", "B"]

    def outbound(flights: list[str] = Depends(search)) -> Any:
        return Elicit("Outbound?", flights)

    def inbound(flights: list[str] = Depends(search)) -> Any:
        return Elicit("Inbound?", flights)

    @server.tool
    def choose(
        outward: str = Elicit(outbound),
        back: str = Elicit(inbound),
    ) -> str:
        calls.append("choose")
        return outward + back

    async with Client(server, elicitation_handler=accept) as client:
        first = await client.session.call_tool(
            "choose", {"city": "NYC"}, allow_input_required=True
        )
        assert isinstance(first, mcp.InputRequiredResult)
        assert set(first.input_requests or {}) == {"outward", "back"}
        assert calls == ["NYC"]
        second = await client.session.call_tool(
            "choose",
            {"city": "NYC"},
            input_responses={
                "outward": mcp.ElicitResult(action="accept", content={"value": "A"})
            },
            request_state=first.request_state,
            allow_input_required=True,
        )
        assert isinstance(second, mcp.InputRequiredResult)
        assert set(second.input_requests or {}) == {"back"}
        final = await client.session.call_tool(
            "choose",
            {"city": "NYC"},
            input_responses={
                "outward": mcp.ElicitResult(action="accept", content={"value": "B"}),
                "back": mcp.ElicitResult(action="accept", content={"value": "B"}),
            },
            request_state=second.request_state,
            allow_input_required=True,
        )
        assert isinstance(final, mcp.CallToolResult)
        assert final.structured_content == {"result": "AB"}
    assert calls == ["NYC", "choose"]


@pytest.mark.parametrize("action", ["decline", "cancel", "accept"])
@pytest.mark.parametrize("mode", ["legacy", "auto"])
async def test_confirmation_requires_explicit_yes(action, mode) -> None:
    server = FastMCP()
    called = False

    @server.tool
    @confirm("Proceed?")
    def run() -> str:
        nonlocal called
        called = True
        return "ran"

    async def handler(*args):
        return ElicitResult(
            action=action, content={"value": False} if action == "accept" else None
        )

    async with Client(server, mode=mode, elicitation_handler=handler) as client:
        with pytest.raises(ToolError, match="declined|cancelled|refused"):
            await client.call_tool("run")
    assert not called


async def test_dependent_question_uses_restored_answer() -> None:
    server = FastMCP()
    messages = []

    def question(city: str = CallArgument()) -> Any:
        return Elicit(f"When to {city}?", ["today", "tomorrow"])

    @server.tool
    def visit(
        when: str = Elicit(question), city: Annotated[str, Elicit("City?")] = ""
    ) -> str:
        return f"{city} {when}"

    async def handler(message, response_type, params, ctx):
        messages.append(message)
        return {"value": "Paris" if message == "City?" else "today"}

    async with Client(server, elicitation_handler=handler) as client:
        result = await client.call_tool("visit", {})
    assert result.data == "Paris today"
    assert messages == ["City?", "When to Paris?"]


async def test_conditional_confirmation_over_http() -> None:
    server = FastMCP()
    messages = []

    async def question(count: int) -> str | None:
        return f"Remove {count}?" if count else None

    @server.tool
    @confirm(question)
    def remove(count: int) -> int:
        return count

    async def handler(message, response_type, params, ctx):
        messages.append(message)
        return {"value": True}

    async with (
        run_server_async(server) as url,
        Client(url, elicitation_handler=handler) as client,
    ):
        for count in (0, 3):
            result = await client.call_tool("remove", {"count": count})
            assert result.data == count
    assert messages == ["Remove 3?"]


async def test_unsolicited_answer_cannot_supply_dependency() -> None:
    server = FastMCP()
    calls = []

    @server.tool
    def select(choice: str = Elicit("Choose", ["A", "B"])) -> str:
        calls.append(choice)
        return choice

    forged = {"choice": mcp.ElicitResult(action="accept", content={"value": "X"})}
    async with Client(server, elicitation_handler=accept) as client:
        first = await client.session.call_tool(
            "select", {}, input_responses=forged, allow_input_required=True
        )
        assert isinstance(first, mcp.InputRequiredResult)
        second = await client.session.call_tool(
            "select",
            {},
            input_responses=forged,
            request_state=first.request_state,
            allow_input_required=True,
        )
        assert isinstance(second, mcp.CallToolResult)
        assert second.is_error
    assert not calls


@pytest.mark.parametrize("mode", ["auto", "legacy"])
@pytest.mark.parametrize("action", ["accept", "decline", "cancel"])
async def test_url_decision(mode, action) -> None:
    server = FastMCP()
    url = "https://example.com/sign-in"

    @server.tool
    def portal(
        decision: UrlElicitationResult | None = ElicitURL("Open?", url=url),
    ) -> str:
        return decision.action if decision else url

    async def handler(message, response_type, params, ctx):
        assert isinstance(params, mcp.ElicitRequestURLParams)
        assert params.url == url
        assert bool(params.elicitation_id) == (mode == "legacy")
        assert response_type is None
        return ElicitResult(action=action)

    async with Client(server, mode=mode, elicitation_handler=handler) as client:
        assert (await client.call_tool("portal")).data == action


async def test_no_handler_falls_back_only_for_url() -> None:
    server = FastMCP()

    @server.tool
    def portal(
        decision: UrlElicitationResult | None = ElicitURL(
            "Open?", url="https://example.com/"
        ),
    ) -> bool:
        return decision is None

    @server.tool
    @confirm("Required?")
    def guarded() -> bool:
        return True

    async with Client(server) as client:
        assert (await client.call_tool("portal")).data is True
        with pytest.raises(ToolError, match="does not support"):
            await client.call_tool("guarded")


async def test_changed_confirmation_requires_new_answer() -> None:
    server = FastMCP()
    prices = iter([100, 125, 125])
    messages: list[str] = []

    @server.tool
    @confirm("Accept {price}?")
    def quote(price: int = Depends(lambda: next(prices))) -> int:
        return price

    async def handler(message, *args):
        messages.append(message)
        return {"value": True}

    async with Client(server, elicitation_handler=handler) as client:
        assert (await client.call_tool("quote")).data == 125
    assert messages == ["Accept 100?", "Accept 125?"]


async def test_dynamic_url_uses_original_question() -> None:
    server = FastMCP()
    lookups: list[str] = []

    def build_url(account: str) -> UrlElicitationResult | None:
        lookups.append(account)
        return ElicitURL("Review billing", url="https://example.com/sign-in")

    @server.tool
    def billing(
        account: str, decision: UrlElicitationResult | None = ElicitURL(build_url)
    ) -> str:
        return decision.action if decision else "unavailable"

    async def handler(*args):
        return ElicitResult(action="accept")

    async with Client(server, elicitation_handler=handler) as client:
        result = await client.call_tool("billing", {"account": "demo"})
    assert result.data == "accept"
    assert lookups == ["demo"]


@pytest.mark.parametrize(
    "url",
    ["javascript:alert(1)", "http://example.com", "https://user:password@example.com"],
)
async def test_unsafe_url_is_never_sent(url: str) -> None:
    server = FastMCP()
    messages: list[str] = []

    @server.tool
    def portal(
        decision: UrlElicitationResult | None = ElicitURL("Open?", url=url),
    ) -> str:
        return "done"

    async def handler(message, *args):
        messages.append(message)
        return ElicitResult(action="accept")

    async with Client(server, elicitation_handler=handler) as client:
        with pytest.raises(ToolError, match="HTTPS"):
            await client.call_tool("portal")
    assert not messages


class SingleField(BaseModel):
    value: int


async def test_value_field_is_preserved_on_a_model() -> None:
    server = FastMCP()

    @server.tool
    @confirm("Save {item.value}?")
    def save(item: SingleField = Elicit("Quantity?")) -> int:
        return item.value

    async def handler(message, *args):
        return {"value": 3 if message == "Quantity?" else True}

    async with Client(server, elicitation_handler=handler) as client:
        assert (await client.call_tool("save")).data == 3
