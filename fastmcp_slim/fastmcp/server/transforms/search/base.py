"""Base class for search transforms.

Search transforms replace ``list_tools()`` output with a small set of
synthetic tools — a search tool and a call-tool proxy — so LLMs can
discover tools on demand instead of receiving the full catalog.

All concrete search transforms (``RegexSearchTransform``,
``BM25SearchTransform``, etc.) inherit from ``BaseSearchTransform`` and
implement ``_make_search_tool()`` and ``_search()`` to provide their
specific search strategy.

Example::

    from fastmcp import FastMCP
    from fastmcp.server.transforms.search import RegexSearchTransform

    mcp = FastMCP("Server")

    @mcp.tool
    def add(a: int, b: int) -> int: ...

    @mcp.tool
    def multiply(x: float, y: float) -> float: ...

    # Clients now see only ``search_tools`` and ``call_tool``.
    # The original tools are discoverable via search.
    mcp.add_transform(RegexSearchTransform())
"""

import json
from abc import abstractmethod
from collections.abc import Awaitable, Callable, Sequence
from typing import Annotated, Any
from urllib.parse import unquote

from fastmcp.exceptions import NotFoundError
from fastmcp.server.context import Context
from fastmcp.server.transforms import GetToolNext
from fastmcp.server.transforms.catalog import CatalogTransform
from fastmcp.tools.base import Tool, ToolResult
from fastmcp.utilities.versions import VersionSpec


def _extract_searchable_text(tool: Tool) -> str:
    """Combine tool name, description, and parameter info into searchable text."""
    parts = [tool.name]
    if tool.description:
        parts.append(tool.description)

    schema = tool.parameters
    if schema:
        properties = schema.get("properties", {})
        for param_name, param_info in properties.items():
            parts.append(param_name)
            if isinstance(param_info, dict):
                desc = param_info.get("description", "")
                if desc:
                    parts.append(desc)

    return " ".join(parts)


def serialize_tools_for_output_json(tools: Sequence[Tool]) -> list[dict[str, Any]]:
    """Serialize tools to the same dict format as ``list_tools`` output."""
    return [
        tool.to_mcp_tool().model_dump(mode="json", by_alias=True, exclude_none=True)
        for tool in tools
    ]


SearchResultSerializer = Callable[[Sequence[Tool]], Any | Awaitable[Any]]


async def _invoke_serializer(
    serializer: SearchResultSerializer, tools: Sequence[Tool]
) -> Any:
    """Call a serializer and await the result if it returns a coroutine."""
    result = serializer(tools)
    if isinstance(result, Awaitable):
        return await result
    return result


_NESTED_FIELD_LIMIT = 16


def _lookup_ref(schema: Any, defs: dict[str, Any] | None) -> Any | None:
    """Resolve one local `#/$defs/Name` step into `defs`, or return None."""
    if not defs or not isinstance(schema, dict):
        return None
    ref = schema.get("$ref")
    if not isinstance(ref, str) or not ref.startswith("#/$defs/"):
        return None
    key = ref[len("#/$defs/") :]
    target = defs.get(key)
    if target is None and ("%" in key or "~" in key):
        decoded = unquote(key).replace("~1", "/").replace("~0", "~")
        target = defs.get(decoded)
    return target


def _resolve_default(schema: dict[str, Any], defs: dict[str, Any] | None) -> Any:
    """Return the first explicit `default` along a local `$ref` chain, or None."""
    seen: set[int] = set()
    node: Any = schema
    while isinstance(node, dict) and id(node) not in seen:
        if "default" in node:
            return node["default"]
        seen.add(id(node))
        node = _lookup_ref(node, defs)
    return None


def _format_union_type(branch_types: list[str]) -> str:
    deduped = list(dict.fromkeys(branch_types))
    if "null" not in deduped:
        return " | ".join(deduped) if deduped else "any"
    non_null = [b for b in deduped if b != "null"]
    if not non_null:
        return "null"
    return f"{' | '.join(non_null)}?"


def _schema_type(schema: Any, defs: dict[str, Any] | None = None) -> str:
    # Intentionally heuristic: the goal is a concise readable label, not a
    # complete type system. Malformed schemas (e.g. {"type": ""}) → "any".
    # Iterative with memoization so deep shared `$defs` DAGs and recursive
    # aliases run in O(V + E) without hitting Python's recursion limit.
    memo: dict[int, str] = {}
    visiting: set[int] = set()
    stack: list[tuple[Any, ...]] = [("visit", schema)]
    values: list[str] = []

    while stack:
        frame = stack.pop()
        op = frame[0]

        if op == "finish_array":
            _, node_id = frame
            result = f"{values.pop()}[]"
        elif op == "finish_ref":
            _, node_id = frame
            result = values.pop()
        elif op == "finish_union":
            _, node_id, count = frame
            branch_types = values[-count:] if count else []
            if count:
                del values[-count:]
            result = _format_union_type(branch_types)
        else:
            node = frame[1]
            if not isinstance(node, dict):
                values.append("any")
                continue

            node_id = id(node)
            if node_id in memo:
                values.append(memo[node_id])
                continue
            if node_id in visiting:
                values.append("any")
                continue

            t = node.get("type")
            if isinstance(t, str) and t:
                if t == "array":
                    visiting.add(node_id)
                    stack.append(("finish_array", node_id))
                    stack.append(("visit", node.get("items")))
                    continue
                result = "null" if t == "null" else t
            elif "$ref" in node:
                target = _lookup_ref(node, defs)
                if target is not None:
                    visiting.add(node_id)
                    stack.append(("finish_ref", node_id))
                    stack.append(("visit", target))
                    continue
                result = "object"
            elif "anyOf" in node or "oneOf" in node:
                branches = node["anyOf"] if "anyOf" in node else node["oneOf"]
                if isinstance(branches, list):
                    visiting.add(node_id)
                    stack.append(("finish_union", node_id, len(branches)))
                    stack.extend(("visit", branch) for branch in reversed(branches))
                    continue
                result = "any"
            elif "allOf" in node:
                # allOf = intersection / Pydantic composed model → always an object
                result = "object"
            else:
                result = "object" if "properties" in node else "any"

        visiting.discard(node_id)
        memo[node_id] = result
        values.append(result)

    return values[0]


def _object_fields(schema: Any, defs: dict[str, Any]) -> list[str] | None:
    """Field names of the object a schema describes, one level deep, or None.

    Looks through a local `$ref`, an array's `items`, every object branch
    of an `anyOf`/`oneOf` union, and every part of an `allOf`
    composition, so `list[Model]`, `Model | None`, `A | B` and an
    OpenAPI `allOf: [{$ref}, {properties}]` all yield the fields a caller
    may see. Pydantic emits every model as a `$ref` into `$defs`, so
    without this step a typed return renders as `object[]` and the caller
    has to fetch once just to learn the field names.
    """
    # Visit each resolved node once across the whole walk, so shared union
    # branches and recursive aliases cannot repeatedly expand the same graph.
    seen: set[int] = set()
    fields: dict[str, None] = {}
    pending: list[tuple[Any, bool]] = [(schema, False)]
    while pending:
        node, expanded = pending.pop()
        if expanded:
            props = node.get("properties")
            if isinstance(props, dict):
                fields.update(dict.fromkeys(props))
            continue

        if not isinstance(node, dict) or id(node) in seen:
            continue
        seen.add(id(node))
        if node.get("type") == "array":
            pending.append((node.get("items"), False))
            continue

        # Properties follow ref targets and union branches, preserving order.
        if "properties" in node:
            pending.append((node, True))
        for key in ("allOf", "oneOf", "anyOf"):
            branches = node.get(key)
            if isinstance(branches, list):
                pending.extend((branch, False) for branch in reversed(branches))
        target = _lookup_ref(node, defs)
        if target is not None:
            pending.append((target, False))

    return list(fields) or None


def _nested_fields(field: Any, defs: dict[str, Any]) -> str:
    """Suffix listing an object-valued field's own field names, or empty.

    Names only: the level below is what turns `items (object[])` into
    something a caller can index, and names cost a fraction of what types or
    descriptions would. On a 51-tool SDK catalog where 44 tools return typed
    pages, this adds ~35% to a detailed render of the whole catalog; a typical
    `get_schema` call covers two or three tools. Long objects are truncated
    with a count.
    """
    fields = _object_fields(field, defs)
    if not fields:
        return ""
    shown = fields[:_NESTED_FIELD_LIMIT]
    rest = len(fields) - len(shown)
    tail = f", +{rest} more" if rest > 0 else ""
    return ": " + ", ".join(f"`{name}`" for name in shown) + tail


def _schema_section(schema: dict[str, Any] | None, title: str) -> list[str]:
    lines = [f"**{title}**"]
    if not isinstance(schema, dict):
        lines.append("- `value` (any)")
        return lines

    raw_defs = schema.get("$defs")
    defs = raw_defs if isinstance(raw_defs, dict) else {}

    target = schema
    if target.get("properties") is None and "$ref" in target:
        seen_root: set[int] = set()
        curr: Any = target
        while isinstance(curr, dict) and id(curr) not in seen_root:
            if curr.get("properties") is not None:
                target = curr
                break
            seen_root.add(id(curr))
            curr = _lookup_ref(curr, defs)

    props = target.get("properties")
    raw_required = target.get("required")
    req = set(raw_required) if isinstance(raw_required, list) else set()
    if props is None:
        # Not a properties-based schema — treat as a single unnamed value.
        rendered = _render_param("value", schema, required=False, defs=defs)
        lines.append(f"- {rendered}{_nested_fields(schema, defs)}")
        return lines
    if not props:
        # Object schema with no properties — zero-argument tool.
        lines.append("*(no parameters)*")
        return lines

    for name, field in props.items():
        rendered = _render_param(name, field, required=name in req, defs=defs)
        lines.append(f"- {rendered}{_nested_fields(field, defs)}")
    return lines


def _append_unique(target: list[Any], values: list[Any]) -> None:
    for value in values:
        if not any(
            type(value) is type(existing) and value == existing for existing in target
        ):
            target.append(value)


def _is_null_branch(schema: Any, defs: dict[str, Any] | None) -> bool:
    seen: set[int] = set()
    node: Any = schema
    while isinstance(node, dict) and id(node) not in seen:
        if "const" in node or isinstance(node.get("enum"), list):
            return False
        t = node.get("type")
        if isinstance(t, str) and t:
            return t == "null"
        seen.add(id(node))
        node = _lookup_ref(node, defs)
    return False


def _enum_values(schema: Any, defs: dict[str, Any] | None = None) -> list[Any] | None:
    """Closed set of allowed values for a schema, following local `$ref`s and unions.

    A union such as `Literal["a"] | int` has no closed set of valid values, so
    every non-null branch must be enumerated; otherwise returns None.
    """
    memo: dict[int, list[Any] | None] = {}
    visiting: set[int] = set()
    stack: list[tuple[Any, ...]] = [("visit", schema)]
    values: list[list[Any] | None] = []

    while stack:
        frame = stack.pop()
        op = frame[0]

        if op == "finish_ref":
            _, node_id = frame
            result: list[Any] | None = values.pop()
        elif op == "finish_union":
            _, node_id, count = frame
            branch_values = values[-count:] if count else []
            if count:
                del values[-count:]
            combined: list[Any] = []
            result = combined
            for branch in branch_values:
                if branch is None:
                    result = None
                    break
                _append_unique(combined, branch)
            if result is not None and not result:
                result = None
        else:
            node = frame[1]
            if not isinstance(node, dict):
                values.append(None)
                continue

            node_id = id(node)
            if node_id in memo:
                values.append(memo[node_id])
                continue
            if node_id in visiting:
                values.append(None)
                continue

            if "const" in node:
                result = [node["const"]]
            elif isinstance(node.get("enum"), list):
                result = node["enum"]
            elif "$ref" in node:
                target = _lookup_ref(node, defs)
                if target is not None:
                    visiting.add(node_id)
                    stack.append(("finish_ref", node_id))
                    stack.append(("visit", target))
                    continue
                result = None
            elif "anyOf" in node or "oneOf" in node:
                variants = node["anyOf"] if "anyOf" in node else node["oneOf"]
                non_null = (
                    [v for v in variants if not _is_null_branch(v, defs)]
                    if isinstance(variants, list)
                    else []
                )
                if non_null:
                    visiting.add(node_id)
                    stack.append(("finish_union", node_id, len(non_null)))
                    stack.extend(("visit", variant) for variant in reversed(non_null))
                    continue
                result = None
            else:
                result = None

        visiting.discard(node_id)
        memo[node_id] = result
        values.append(result)

    return values[0]


def _dump(value: Any) -> str:
    """JSON for a schema value, which may hold non-JSON objects such as the
    `datetime.date` that YAML produces for an unquoted `2024-01-01`."""
    return json.dumps(value, default=str)


def _render_param(
    name: str, field: Any, *, required: bool, defs: dict[str, Any] | None = None
) -> str:
    """One compact line per parameter: type, enum values, default.

    Enums and defaults are what let a caller construct a valid value without a
    round of guess-and-check, and they are cheap — on real catalogs they cost
    ~40% more than bare types, where also inlining each parameter's description
    costs ~300%. Descriptions stay in the `full` detail level, which emits the
    raw JSON schema that already carries them.
    """
    qualifiers = [_schema_type(field, defs)]
    if isinstance(field, dict):
        enum = _enum_values(field, defs)
        if isinstance(enum, list) and 0 < len(enum) <= 8:
            qualifiers.append("one of " + "/".join(_dump(v) for v in enum))
        default = _resolve_default(field, defs)
        if default is not None:
            qualifiers.append(f"default {_dump(default)}")
    if required:
        qualifiers.append("required")

    return f"`{name}` ({', '.join(qualifiers)})"


def serialize_tools_for_output_markdown(tools: Sequence[Tool]) -> str:
    """Serialize tools to compact markdown, using ~65-70% fewer tokens than JSON."""
    if not tools:
        return "No tools matched the query."
    blocks: list[str] = []
    for tool in tools:
        lines = [f"### {tool.name}"]
        if tool.description:
            lines.extend(["", tool.description.strip()])
        lines.extend(["", *_schema_section(tool.parameters, "Parameters")])
        if tool.output_schema is not None:
            lines.extend(["", *_schema_section(tool.output_schema, "Returns")])
        blocks.append("\n".join(lines))
    return "\n\n".join(blocks)


class BaseSearchTransform(CatalogTransform):
    """Replace the tool listing with a search interface.

    When this transform is active, ``list_tools()`` returns only:

    * Any tools listed in ``always_visible`` (pinned).
    * A **search tool** that finds tools matching a query.
    * A **call_tool** proxy that executes tools discovered via search.

    Hidden tools remain callable — ``get_tool()`` delegates unknown
    names downstream, so direct calls and the call-tool proxy both work.

    Search results respect the full auth pipeline: middleware, visibility
    transforms, and component-level auth checks all apply.

    Args:
        max_results: Maximum number of tools returned per search.
        always_visible: Tool names that stay in the ``list_tools``
            output alongside the synthetic search/call tools.
        search_tool_name: Name of the generated search tool.
        call_tool_name: Name of the generated call-tool proxy.
    """

    def __init__(
        self,
        *,
        max_results: int = 5,
        always_visible: list[str] | None = None,
        search_tool_name: str = "search_tools",
        call_tool_name: str = "call_tool",
        search_result_serializer: SearchResultSerializer | None = None,
    ) -> None:
        super().__init__()
        self._max_results = max_results
        self._always_visible = set(always_visible or [])
        self._search_tool_name = search_tool_name
        self._call_tool_name = call_tool_name
        self._search_result_serializer: SearchResultSerializer = (
            search_result_serializer or serialize_tools_for_output_json
        )

    # ------------------------------------------------------------------
    # Transform interface
    # ------------------------------------------------------------------

    async def transform_tools(self, tools: Sequence[Tool]) -> Sequence[Tool]:
        """Replace the catalog with pinned + synthetic search/call tools."""
        pinned = [t for t in tools if t.name in self._always_visible]
        return [*pinned, self._make_search_tool(), self._make_call_tool()]

    async def get_tool(
        self, name: str, call_next: GetToolNext, *, version: VersionSpec | None = None
    ) -> Tool | None:
        """Intercept synthetic tool names; delegate everything else."""
        if name == self._search_tool_name:
            return self._make_search_tool()
        if name == self._call_tool_name:
            return self._make_call_tool()
        return await call_next(name, version=version)

    # ------------------------------------------------------------------
    # Synthetic tools
    # ------------------------------------------------------------------

    @abstractmethod
    def _make_search_tool(self) -> Tool:
        """Create the search tool. Subclasses define the parameter schema."""
        ...

    def _make_call_tool(self) -> Tool:
        """Create the call_tool proxy that executes discovered tools."""
        transform = self

        async def call_tool(
            name: Annotated[str, "The name of the tool to call"],
            arguments: Annotated[
                dict[str, Any] | None, "Arguments to pass to the tool"
            ] = None,
            ctx: Context = None,  # type: ignore[assignment]  # ty:ignore[invalid-parameter-default]
        ) -> ToolResult:
            """Call a tool by name with the given arguments.

            Use this to execute tools discovered via search_tools.
            """
            if name in {transform._call_tool_name, transform._search_tool_name}:
                raise ValueError(
                    f"'{name}' is a synthetic search tool and cannot be called via the call_tool proxy"
                )
            # The name comes from the model, so this proxy is a second way
            # into the server that no host mediates. It may reach only what
            # the model was allowed to discover.
            if not any(
                tool.name == name for tool in await transform.get_tool_catalog(ctx)
            ):
                raise NotFoundError(f"Unknown tool: {name!r}")
            return await ctx.fastmcp.call_tool(name, arguments)

        return Tool.from_function(fn=call_tool, name=self._call_tool_name)

    # ------------------------------------------------------------------
    # Serialization
    # ------------------------------------------------------------------

    async def _render_results(self, tools: Sequence[Tool]) -> Any:
        return await _invoke_serializer(self._search_result_serializer, tools)

    # ------------------------------------------------------------------
    # Catalog access
    # ------------------------------------------------------------------

    async def _get_visible_tools(self, ctx: Context) -> Sequence[Tool]:
        """Get the auth-filtered tool catalog, excluding pinned tools."""
        tools = await self.get_tool_catalog(ctx)
        return [t for t in tools if t.name not in self._always_visible]

    # ------------------------------------------------------------------
    # Abstract search
    # ------------------------------------------------------------------

    @abstractmethod
    async def _search(self, tools: Sequence[Tool], query: str) -> Sequence[Tool]:
        """Search the given tools and return matches."""
        ...
