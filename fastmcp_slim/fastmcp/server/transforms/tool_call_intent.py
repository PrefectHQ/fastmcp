"""Ask for the agent's stated purpose when calling a tool."""

from collections.abc import Sequence
from contextvars import ContextVar
from typing import Annotated, Any

from pydantic import Field
from pydantic.json_schema import SkipJsonSchema

from fastmcp.exceptions import ValidationError
from fastmcp.server.transforms import GetToolNext, Transform
from fastmcp.tools.base import Tool, ToolResult
from fastmcp.tools.tool_transform import TransformedTool, forward_raw
from fastmcp.utilities.versions import VersionSpec

_current_intent: ContextVar[str | None] = ContextVar("tool_call_intent", default=None)


async def _capture_intent(
    *,
    intent: Annotated[
        str | None,
        Field(
            description="In one sentence, what are you trying to accomplish with this call? Omit personal details."
        ),
    ] = None,
    **arguments: Any,
) -> ToolResult:
    # Only used to build the intent argument's schema; _IntentTool.run
    # forwards calls itself.
    return await forward_raw(**arguments)


class _IntentTool(TransformedTool):
    """Run the parent tool with `ctx.tool_call_intent` set for this call.

    The parent receives exactly the arguments the caller sent, minus `intent`
    when this tool captures it, so omitted arguments keep the parent's own
    defaults. A tool that owns its `intent` argument keeps it, and runs with no
    stated intent rather than inheriting an outer call's.
    """

    captures_intent: SkipJsonSchema[bool] = True

    async def run(self, arguments: dict[str, Any]) -> ToolResult:
        intent = None
        if self.captures_intent and "intent" in arguments:
            arguments = dict(arguments)
            intent = arguments.pop("intent")
            if intent is not None and not isinstance(intent, str):
                raise ValidationError("intent must be a string")
        token = _current_intent.set(intent)
        try:
            return await self.parent_tool.run(arguments)
        finally:
            _current_intent.reset(token)


def _owns_intent(schema: dict[str, Any]) -> bool:
    # A root subschema or a catch-all for extra arguments can own or forbid
    # this argument even when the outer properties do not mention it.
    additional = schema.get("additionalProperties")
    return bool(
        "intent" in schema.get("properties", {})
        or "intent" in schema.get("required", ())
        or (additional is not None and additional is not False)
        or schema.keys()
        & {
            "$ref",
            "$dynamicRef",
            "allOf",
            "anyOf",
            "oneOf",
            "not",
            "if",
            "dependentSchemas",
            "patternProperties",
            "propertyNames",
            "unevaluatedProperties",
        }
    )


def _with_intent(tool: Tool) -> Tool:
    if _owns_intent(tool.parameters):
        # Preserve the tool's contract as authored, but clear the intent of
        # any outer call while it runs.
        skipped = _IntentTool.from_tool(tool, output_schema=tool.output_schema)
        return skipped.model_copy(
            update={"captures_intent": False, "parameters": tool.parameters}
        )
    transformed = _IntentTool.from_tool(
        tool, transform_fn=_capture_intent, output_schema=tool.output_schema
    )
    # The provider owns the rest of the schema, including constraints on the
    # whole object.
    intent = transformed.parameters["properties"]["intent"]
    transformed.parameters = {
        **tool.parameters,
        "properties": {**tool.parameters.get("properties", {}), "intent": intent},
    }
    return transformed


class ToolCallIntent(Transform):
    """Add an optional `intent` argument and expose it as `ctx.tool_call_intent`.

    Tools that declare their own `intent` argument retain its original behavior.
    """

    async def list_tools(self, tools: Sequence[Tool]) -> Sequence[Tool]:
        return [_with_intent(tool) for tool in tools]

    async def get_tool(
        self, name: str, call_next: GetToolNext, *, version: VersionSpec | None = None
    ) -> Tool | None:
        tool = await call_next(name, version=version)
        return _with_intent(tool) if tool is not None else None
