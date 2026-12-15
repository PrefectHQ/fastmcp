"""Hydration of ``Client.call_tool(...).data`` from the server's output schema.

The client rebuilds Python types from the output schema, so every ``format``
and positional item schema the server emits has to survive that round trip.
"""

import importlib.util
from datetime import date, datetime, time, timedelta
from typing import Any
from uuid import UUID

import pytest
from pydantic import BaseModel, ConfigDict, Field

from fastmcp import Client, FastMCP
from fastmcp.tools import Tool, ToolResult


class Reading(BaseModel):
    ts: datetime
    day: date
    at: time
    dur: timedelta
    ident: UUID


class Counters(BaseModel):
    model_config = ConfigDict(extra="allow")
    __pydantic_extra__: dict[str, int] = Field(init=False)  # ty:ignore[incompatible-mutable-override]
    name: str


class CounterCollection(BaseModel):
    counters: list[Counters]


@pytest.mark.parametrize("explicit_type", [True, False])
@pytest.mark.parametrize("extra_schema", [True, {}])
async def test_unconstrained_extras_survive_tool_result_hydration(
    explicit_type: bool, extra_schema: bool | dict[str, Any]
) -> None:
    mcp = FastMCP()
    details_schema: dict[str, Any] = {
        "properties": {"name": {"type": "string"}},
        "required": ["name"],
        "additionalProperties": extra_schema,
    }
    if explicit_type:
        details_schema["type"] = "object"
    payload = {"details": {"name": "cache", "extra": {"hits": 12, "ready": True}}}

    @mcp.tool(
        output_schema={
            "type": "object",
            "properties": {"details": details_schema},
            "required": ["details"],
        }
    )
    def counters() -> ToolResult:
        return ToolResult(content=[], structured_content=payload)

    async with Client(mcp) as client:
        result = await client.call_tool("counters")

    assert result.structured_content == payload
    assert result.data.details.name == "cache"
    assert result.data.details.extra == {"hits": 12, "ready": True}
    assert type(result.data.details.extra["hits"]) is int
    assert type(result.data.details.extra["ready"]) is bool


@pytest.mark.parametrize("shape", ["model", "list", "nested"])
async def test_typed_extra_fields_survive_tool_result_hydration(shape: str) -> None:
    mcp = FastMCP()
    counters = Counters(name="cache", hits=12, misses=3)

    @mcp.tool
    def model_result() -> Counters:
        return counters

    @mcp.tool
    def list_result() -> list[Counters]:
        return [counters]

    @mcp.tool
    def nested_result() -> CounterCollection:
        return CounterCollection(counters=[counters])

    async with Client(mcp) as client:
        result = await client.call_tool(f"{shape}_result")

    data = result.data
    if shape == "list":
        data = data[0]
    elif shape == "nested":
        data = data.counters[0]

    assert data.name == "cache"
    assert data.hits == 12
    assert type(data.hits) is int
    assert data.misses == 3


class Item(BaseModel):
    name: str
    when: date


class TreeNode(BaseModel):
    value: int
    children: list["TreeNode"] = []


class TestStructuredResultHydration:
    @pytest.mark.parametrize("title", ["Node", "Order Item (v2)"])
    async def test_typed_extras_survive_titled_recursive_results(self, title: str):
        mcp = FastMCP()
        schema = {
            "type": "object",
            "title": title,
            "properties": {
                "day": {"type": "string", "format": "date"},
                "children": {"type": "array", "items": {"$ref": "#"}},
            },
            "required": ["day"],
            "additionalProperties": {"type": "integer"},
        }
        payload = {
            "day": "2026-10-17",
            "hits": 12,
            "children": [{"day": "2026-10-18", "misses": 3}],
        }

        @mcp.tool(output_schema=schema)
        def recursive_counters() -> ToolResult:
            return ToolResult(content=[], structured_content=payload)

        async with Client(mcp) as client:
            result = await client.call_tool("recursive_counters")

        assert result.structured_content == payload
        assert result.data.day == date(2026, 10, 17)
        assert result.data.hits == 12
        assert type(result.data.hits) is int
        child = result.data.children[0]
        assert isinstance(child, type(result.data))
        assert child.day == date(2026, 10, 18)
        assert child.misses == 3
        assert type(child.misses) is int

    async def test_invalid_typed_extra_is_rejected_before_hydration(self):
        mcp = FastMCP()
        payload = {"name": "cache", "hits": "many"}

        @mcp.tool(output_schema=Counters.model_json_schema())
        def invalid_counters() -> ToolResult:
            return ToolResult(content=[], structured_content=payload)

        async with Client(mcp) as client:
            with pytest.raises(
                RuntimeError,
                match="Invalid structured content returned by tool invalid_counters",
            ):
                await client.call_tool("invalid_counters")

    @pytest.mark.parametrize(
        ("field_schema", "value", "expected"),
        [
            ({"enum": [1, True]}, 1.0, 1),
            ({"enum": [True, 1]}, 1.0, 1),
            ({"enum": [1, True]}, 1, 1),
            ({"enum": [1, True]}, True, True),
            ({"enum": [0, False]}, 0.0, 0),
            ({"enum": [False, 0]}, 0.0, 0),
            ({"enum": [0, False]}, False, False),
            ({"enum": [1.0, True]}, 1, 1.0),
            ({"enum": [True, 1.0]}, 1, 1.0),
            ({"const": 1}, 1.0, 1),
            ({"const": 1.0}, 1, 1.0),
            ({"anyOf": [{"const": 1}, {}]}, True, True),
            ({"anyOf": [{"const": {}}, {"const": 1}]}, 1, 1),
            ({"anyOf": [{"const": []}, {"const": 1}]}, [], []),
        ],
    )
    async def test_const_enum_results_preserve_json_value_types(
        self, field_schema: dict[str, Any], value: Any, expected: Any
    ) -> None:
        mcp = FastMCP()

        @mcp.tool(
            output_schema={
                "type": "object",
                "properties": {"value": field_schema},
                "required": ["value"],
            }
        )
        def constrained_result() -> dict[str, Any]:
            return {"value": value}

        async with Client(mcp) as client:
            result = await client.call_tool("constrained_result")

        assert result.structured_content == {"value": value}
        assert type(result.structured_content["value"]) is type(value)
        assert result.data.value == expected
        assert type(result.data.value) is type(expected)

    async def test_annotated_scalar_formats_arrive_as_python_types(self):
        mcp = FastMCP()

        @mcp.tool
        def read() -> Reading:
            return Reading(
                ts=datetime(2024, 1, 1, 12),
                day=date(2024, 1, 1),
                at=time(1, 2),
                dur=timedelta(days=1),
                ident=UUID(int=7),
            )

        async with Client(mcp) as client:
            data = (await client.call_tool("read")).data

        assert data.ts == datetime(2024, 1, 1, 12)
        assert data.day == date(2024, 1, 1)
        assert data.at == time(1, 2)
        assert data.dur == timedelta(days=1)
        assert data.ident == UUID(int=7)

    async def test_bytes_arrive_as_bytes(self):
        class Blob(BaseModel):
            data: bytes
            label: str

        mcp = FastMCP()

        @mcp.tool
        def blob() -> Blob:
            return Blob(data=b"\x00\x01\xc3\xa9t\xc3\xa9", label="x")

        async with Client(mcp) as client:
            result = await client.call_tool("blob")

        assert result.structured_content == {
            "data": "\x00\x01\u00e9t\u00e9",
            "label": "x",
        }
        assert result.data.data == b"\x00\x01\xc3\xa9t\xc3\xa9"
        assert result.data.label == "x"

    async def test_fixed_length_tuple_result_keeps_positions(self):
        mcp = FastMCP()

        @mcp.tool
        def first_seen() -> tuple[date, int]:
            return (date(2026, 8, 27), 3)

        async with Client(mcp) as client:
            data = (await client.call_tool("first_seen")).data

        assert data == (date(2026, 8, 27), 3)

    async def test_formats_hydrate_inside_collections(self):
        mcp = FastMCP()

        @mcp.tool
        def recent() -> dict[str, list[date]]:
            return {"days": [date(2026, 8, 27), date(2026, 8, 28)]}

        async with Client(mcp) as client:
            data = (await client.call_tool("recent")).data

        assert data["days"] == [date(2026, 8, 27), date(2026, 8, 28)]


class TestWrappedResultKeepsDefs:
    """A non-object return is wrapped as `{"result": ...}` and its `$defs`
    stay at the root of the output schema, beside `properties.result`."""

    @pytest.mark.parametrize("dereference_schemas", [True, False])
    async def test_list_of_models_hydrates(self, dereference_schemas: bool):
        mcp = FastMCP(dereference_schemas=dereference_schemas)

        @mcp.tool
        def items() -> list[Item]:
            return [Item(name="a", when=date(2024, 1, 2))]

        async with Client(mcp) as client:
            data = (await client.call_tool("items")).data

        assert isinstance(data, list)
        assert not isinstance(data[0], dict)
        assert data[0].name == "a"
        assert data[0].when == date(2024, 1, 2)

    @pytest.mark.parametrize("dereference_schemas", [True, False])
    async def test_optional_model_hydrates(self, dereference_schemas: bool):
        mcp = FastMCP(dereference_schemas=dereference_schemas)

        @mcp.tool
        def maybe_item() -> Item | None:
            return Item(name="a", when=date(2024, 1, 2))

        async with Client(mcp) as client:
            data = (await client.call_tool("maybe_item")).data

        assert not isinstance(data, dict)
        assert data.name == "a"
        assert data.when == date(2024, 1, 2)

    @pytest.mark.parametrize("dereference_schemas", [True, False])
    async def test_list_of_recursive_models_hydrates(self, dereference_schemas: bool):
        mcp = FastMCP(dereference_schemas=dereference_schemas)

        @mcp.tool
        def trees() -> list[TreeNode]:
            return [TreeNode(value=1, children=[TreeNode(value=2)])]

        async with Client(mcp) as client:
            data = (await client.call_tool("trees")).data

        assert isinstance(data, list)
        assert not isinstance(data[0], dict)
        assert data[0].value == 1
        assert not isinstance(data[0].children[0], dict)
        assert data[0].children[0].value == 2

    async def test_boolean_result_schema_accepts_any_value(self):
        mcp = FastMCP()

        def example() -> str:
            return "example"

        mcp.add_tool(
            Tool.from_function(
                example,
                output_schema={
                    "type": "object",
                    "properties": {"result": True},
                    "required": ["result"],
                    "x-fastmcp-wrap-result": True,
                },
            )
        )

        async with Client(mcp) as client:
            data = (await client.call_tool("example")).data

        assert data == "example"


@pytest.mark.parametrize(
    ("member_schema", "value"),
    [({"type": "boolean"}, 0), ({"type": "integer"}, "5")],
)
async def test_any_of_branch_does_not_coerce_tool_result(
    member_schema: dict[str, Any], value: Any
) -> None:
    # Only the first branch accepts the value; the second would coerce it.
    schema = {
        "type": "object",
        "properties": {
            "value": {
                "anyOf": [
                    {"type": "object", "properties": {"x": {}}},
                    {"type": "object", "properties": {"a": member_schema}},
                ]
            }
        },
    }

    def get_value() -> dict:
        return {"value": {"a": value}}

    mcp = FastMCP()
    mcp.add_tool(Tool.from_function(get_value, output_schema=schema))

    async with Client(mcp) as client:
        result = await client.call_tool("get_value", {})

    assert result.structured_content == {"value": {"a": value}}
    assert result.data.value == {"a": value}
    assert type(result.data.value["a"]) is type(value)


@pytest.mark.parametrize(
    ("field_schema", "sent", "hydrated"),
    [
        ({"type": "string", "format": "json"}, '{"k": 1}', {"k": 1}),
        pytest.param(
            {"type": "string", "format": "email"},
            "Ada@EXAMPLE.COM",
            "Ada@example.com",
            marks=pytest.mark.skipif(
                importlib.util.find_spec("email_validator") is None,
                reason="email-validator not installed",
            ),
        ),
    ],
)
async def test_any_of_branch_keeps_format_conversion(
    field_schema: dict[str, Any], sent: str, hydrated: Any
) -> None:
    # The selected branch converts the string on purpose; that is not coercion.
    schema = {
        "type": "object",
        "properties": {
            "value": {
                "anyOf": [
                    {
                        "type": "object",
                        "properties": {
                            "f": field_schema,
                            "day": {"type": "string", "format": "date"},
                        },
                        "required": ["f"],
                    },
                    {
                        "type": "object",
                        "properties": {"n": {"type": "integer"}},
                        "required": ["n"],
                    },
                ]
            }
        },
    }

    def get_value() -> dict:
        return {"value": {"f": sent, "day": "2024-01-02"}}

    mcp = FastMCP()
    mcp.add_tool(Tool.from_function(get_value, output_schema=schema))

    async with Client(mcp) as client:
        result = await client.call_tool("get_value", {})

    assert result.data.value.f == hydrated
    assert result.data.value.day == date(2024, 1, 2)


_EMAIL = pytest.mark.skipif(
    importlib.util.find_spec("email_validator") is None,
    reason="email-validator not installed",
)


@pytest.mark.parametrize(
    ("field_schema", "sent", "hydrated"),
    [
        (
            {
                "type": "object",
                "additionalProperties": {"type": "string", "format": "json"},
            },
            {"k": '{"a": 1}'},
            {"k": {"a": 1}},
        ),
        pytest.param(
            {
                "type": "object",
                "additionalProperties": {"type": "string", "format": "email"},
            },
            {"k": "Ada@EXAMPLE.COM"},
            {"k": "Ada@example.com"},
            marks=_EMAIL,
        ),
        (
            {
                "type": "object",
                "properties": {"name": {"type": "string"}},
                "additionalProperties": {"type": "string", "format": "json"},
            },
            {"name": "x", "k": "[1, 2]"},
            {"name": "x", "k": [1, 2]},
        ),
        (
            {
                "type": "array",
                "prefixItems": [
                    {"type": "string"},
                    {"type": "string", "format": "json"},
                ],
                "minItems": 2,
                "maxItems": 2,
            },
            ["x", '{"a": 1}'],
            ("x", {"a": 1}),
        ),
        (
            {
                "type": "array",
                "prefixItems": [
                    {"type": "string"},
                    {"type": "string", "format": "json"},
                ],
                "items": {"type": "string"},
            },
            ["x", '{"a": 1}'],
            ["x", {"a": 1}],
        ),
    ],
    ids=["dict-json", "dict-email", "typed-extras-json", "tuple-json", "prefix-json"],
)
async def test_any_of_branch_keeps_nested_format_conversion(
    field_schema: dict[str, Any], sent: Any, hydrated: Any
) -> None:
    # Converting formats inside containers are faithful too; the branch with the
    # date field must still hydrate as a typed object.
    schema = {
        "type": "object",
        "properties": {
            "value": {
                "anyOf": [
                    {
                        "type": "object",
                        "properties": {
                            "f": field_schema,
                            "day": {"type": "string", "format": "date"},
                        },
                        "required": ["f"],
                    },
                    {
                        "type": "object",
                        "properties": {"n": {"type": "integer"}},
                        "required": ["n"],
                    },
                ]
            }
        },
    }

    def get_value() -> dict:
        return {"value": {"f": sent, "day": "2024-01-02"}}

    mcp = FastMCP()
    mcp.add_tool(Tool.from_function(get_value, output_schema=schema))

    async with Client(mcp) as client:
        result = await client.call_tool("get_value", {})

    f = result.data.value.f
    assert (f.model_dump() if isinstance(f, BaseModel) else f) == hydrated
    assert result.data.value.day == date(2024, 1, 2)


_N_BRANCH = {
    "type": "object",
    "properties": {"n": {"type": "integer"}},
    "required": ["n"],
}


@pytest.mark.parametrize(
    ("arm", "sent", "hydrated"),
    [
        (
            {"type": "array", "items": {"type": "string", "format": "json"}},
            ['{"a": 1}'],
            [{"a": 1}],
        ),
        (
            {
                "type": "object",
                "additionalProperties": {"type": "string", "format": "json"},
            },
            {"k": "[1, 2]"},
            {"k": [1, 2]},
        ),
        (
            {
                "type": "array",
                "prefixItems": [
                    {"type": "string"},
                    {"type": "string", "format": "json"},
                ],
                "items": {"type": "string"},
            },
            ["x", '{"a": 1}'],
            ["x", {"a": 1}],
        ),
    ],
    ids=["array-json", "mapping-json", "prefix-json"],
)
async def test_any_of_arm_keeps_format_conversion_in_container(
    arm: dict[str, Any], sent: Any, hydrated: Any
) -> None:
    # The container is the union arm itself, so the walk starts from its type.
    is_array = arm["type"] == "array"
    open_branch = [{"type": "object", "properties": {"x": {}}}] if is_array else []
    schema = {
        "type": "object",
        "properties": {"value": {"anyOf": [arm, *open_branch, _N_BRANCH]}},
    }

    def get_value(value: Any) -> dict:
        return {"value": value}

    mcp = FastMCP()
    mcp.add_tool(Tool.from_function(get_value, output_schema=schema))

    async with Client(mcp) as client:
        result = await client.call_tool("get_value", {"value": sent})
        control = await client.call_tool("get_value", {"value": {"n": "5"}})

    value = result.data.value
    assert (list(value) if isinstance(value, tuple) else value) == hydrated
    if is_array:
        # The integer branch would coerce "5"; no branch keeps it as sent.
        assert control.data.value == {"n": "5"}


@pytest.mark.parametrize(
    ("arm", "wrap"),
    [
        (
            {
                "type": "array",
                "items": {
                    "anyOf": [
                        {"type": "string", "format": "json"},
                        {"type": "boolean"},
                    ]
                },
            },
            lambda item: [item],
        ),
        (
            {
                "type": "object",
                "additionalProperties": {
                    "anyOf": [
                        {"type": "string", "format": "json"},
                        {"type": "boolean"},
                    ]
                },
            },
            lambda item: {"k": item},
        ),
    ],
    ids=["array", "mapping"],
)
async def test_rejecting_json_arm_does_not_excuse_boolean_coercion(
    arm: dict[str, Any], wrap: Any
) -> None:
    # "True" is not JSON text, so only the boolean arm accepts it, by coercion;
    # "true" is valid JSON text and decodes on purpose.
    schema = {
        "type": "object",
        "properties": {"value": {"anyOf": [arm, _N_BRANCH]}},
    }

    def get_value(value: Any) -> dict:
        return {"value": value}

    mcp = FastMCP()
    mcp.add_tool(Tool.from_function(get_value, output_schema=schema))

    async with Client(mcp) as client:
        rejected = await client.call_tool("get_value", {"value": wrap("True")})
        decoded = await client.call_tool("get_value", {"value": wrap("true")})

    assert rejected.data.value == wrap("True")
    assert decoded.data.value == wrap(True)
