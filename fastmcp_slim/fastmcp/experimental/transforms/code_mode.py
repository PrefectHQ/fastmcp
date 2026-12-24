import asyncio
import importlib
import json
import sys
from collections.abc import Awaitable, Callable, Sequence
from contextvars import ContextVar
from typing import TYPE_CHECKING, Annotated, Any, Literal, Protocol

if TYPE_CHECKING:
    from pydantic_monty import ResourceLimits


import anyio
from mcp_types import TextContent
from pydantic import Field
from pydantic import ValidationError as PydanticValidationError

from fastmcp.exceptions import (
    NotFoundError,
    PromptError,
    ResourceError,
    ToolError,
    ValidationError,
)
from fastmcp.prompts.base import InputRequiredPromptResult, PromptResult
from fastmcp.resources.base import InputRequiredResourceResult, ResourceResult
from fastmcp.server.context import Context
from fastmcp.server.transforms import GetToolNext
from fastmcp.server.transforms.catalog import CatalogTransform
from fastmcp.server.transforms.search.base import (
    serialize_tools_for_output_json,
    serialize_tools_for_output_markdown,
)
from fastmcp.tools.base import InputRequiredToolResult, Tool, ToolResult
from fastmcp.utilities.async_utils import is_coroutine_function
from fastmcp.utilities.versions import VersionSpec

# ---------------------------------------------------------------------------
# Type aliases
# ---------------------------------------------------------------------------

GetToolCatalog = Callable[[Context], Awaitable[Sequence[Tool]]]
"""Async callable that returns the auth-filtered tool catalog."""

SearchFn = Callable[[Sequence[Tool], str], Awaitable[Sequence[Tool]]]
"""Async callable that searches a tool sequence by query string."""

DiscoveryToolFactory = Callable[[GetToolCatalog], Tool]
"""Factory that receives catalog access and returns a synthetic Tool."""


# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------


def _ensure_async(fn: Callable[..., Any]) -> Callable[..., Any]:
    if is_coroutine_function(fn):
        return fn

    async def wrapper(*args: Any, **kwargs: Any) -> Any:
        return fn(*args, **kwargs)

    return wrapper


_VALIDATION_ERROR_MARKERS = (
    "validation error for",
    "unexpected keyword argument",
    "missing required argument",
)


def _legible_call_error(
    tool_name: str, tool: Tool, error: dict[str, Any] | str | Exception
) -> str:
    """Rewrite a failed call's error for the model that wrote the code.

    A failed `call_tool` raises so the failure interrupts the chain instead of
    flowing onward as a return value. Validation failures get the tool's
    parameter list appended — the error names what was wrong, the schema names
    what would be right — and always speak in the name the caller used, not
    the backend's internal identity.
    """
    validation = isinstance(error, ValidationError)
    if validation and isinstance(error.__cause__, PydanticValidationError):
        text = "; ".join(
            f"{'.'.join(str(part) for part in item['loc']) or 'arguments'}: {item['msg']}"
            for item in error.__cause__.errors(include_url=False)
        )
    else:
        text = json.dumps(error) if isinstance(error, dict) else str(error)
    message = f"call_tool({tool_name!r}) failed: {text}"
    if validation or any(
        marker in text.lower() for marker in _VALIDATION_ERROR_MARKERS
    ):
        properties = (tool.parameters or {}).get("properties")
        if isinstance(properties, dict) and properties:
            required = set((tool.parameters or {}).get("required") or [])
            params = ", ".join(
                name + ("*" if name in required else "") for name in properties
            )
            message += f"\nValid parameters for {tool_name} (* = required): {params}"
    return message


def _error_detail(result: ToolResult) -> dict[str, Any] | str:
    """What an `is_error` result tells the model: text, else structured, else generic.

    Non-text blocks are never stringified; an image's base64 payload would
    swamp the model's context without explaining the failure.
    """
    text = "\n".join(
        item.text
        for item in result.content
        if isinstance(item, TextContent) and item.text
    )
    if text:
        return text
    if result.structured_content is not None:
        return result.structured_content
    return "tool returned an error"


def _unwrap_tool_result(result: ToolResult) -> dict[str, Any] | str:
    """Convert a ToolResult for use in the sandbox.

    - Output schema present → structured_content dict (matches the schema)
    - Otherwise → concatenated text content as a string
    """
    if result.structured_content is not None:
        return result.structured_content

    parts: list[str] = []
    for content in result.content:
        if isinstance(content, TextContent):
            parts.append(content.text)
        else:
            parts.append(str(content))
    return "\n".join(parts)


def _resource_text(uri: str, result: ResourceResult) -> str:
    """Join a resource's text contents; binary contents can't become a string."""
    parts: list[str] = []
    for item in result.contents:
        if isinstance(item.content, bytes):
            raise ToolError(
                f"read_resource({uri!r}) returned binary content "
                f"({item.mime_type or 'unknown type'}), which execute() can't "
                "return as a string."
            )
        parts.append(item.content)
    return "\n".join(parts)


def _prompt_text(name: str, result: PromptResult) -> str:
    """Render a prompt's messages as `role: text` blocks, one per message."""
    parts: list[str] = []
    for message in result.messages:
        if not isinstance(message.content, TextContent):
            raise ToolError(
                f"get_prompt({name!r}) returned {message.content.type} content, "
                "which execute() can't return as a string."
            )
        parts.append(f"{message.role}: {message.content.text}")
    return "\n\n".join(parts)


# ---------------------------------------------------------------------------
# Sandbox providers
# ---------------------------------------------------------------------------


class SandboxProvider(Protocol):
    """Interface for executing LLM-generated Python code in a sandbox.

    WARNING: The ``code`` parameter passed to ``run`` contains untrusted,
    LLM-generated Python.  Implementations MUST execute it in an isolated
    sandbox — never with plain ``exec()``.  Use ``MontySandboxProvider``
    (backed by ``pydantic-monty``) for production workloads.
    """

    async def run(
        self,
        code: str,
        *,
        inputs: dict[str, Any] | None = None,
        external_functions: dict[str, Callable[..., Any]] | None = None,
    ) -> Any: ...


class _UnsetType:
    """Sentinel distinguishing "argument omitted" from an explicit value."""

    def __repr__(self) -> str:
        return "UNSET"


_UNSET = _UnsetType()


_DEFAULT_LIMITS: "ResourceLimits" = {
    "max_feed_duration_secs": 30.0,
    "max_memory": 100_000_000,  # 100 MB
}
"""Baseline limits applied when ``MontySandboxProvider`` is constructed
without an explicit ``limits`` argument. Pass ``limits=None`` to disable
configurable time, memory, and GC limits, or a dict to override."""


class MontySandboxProvider:
    """Sandbox provider backed by `pydantic-monty`.

    Args:
        limits: Resource limits for sandbox execution. Supported keys:
            `max_feed_duration_secs` (float), `max_turn_duration_secs` (float),
            `max_memory` (int),
            `max_recursion_depth` (int), and `gc_interval` (int).
            Time, memory, and GC limits are optional; omit a key to disable
            it. Recursion depth defaults to Monty's standard maximum of 1,000.
            Duration limits measure sandbox execution time, excluding time
            waiting on host callbacks. The feed limit covers the whole execution;
            the turn limit resets after each host round trip.
            Unsupported keys raise `ValueError` rather than being silently
            ignored.

            When the argument is omitted entirely, a conservative baseline
            is applied (``max_feed_duration_secs=30``, ``max_memory=100 MB``) so
            the out-of-box configuration is not unbounded. Pass
            ``limits=None`` to disable configurable time, memory, and GC
            limits, or a dict to set your own. Monty's standard recursion
            limit still applies.
    """

    def __init__(
        self,
        *,
        limits: "ResourceLimits | None | _UnsetType" = _UNSET,
    ) -> None:
        # Copy the baseline so each provider owns its dict — `limits` is a
        # mutable public attribute, and sharing the module-level object would
        # let one provider's edits leak into every other default provider.
        self.limits: ResourceLimits | None = (
            _DEFAULT_LIMITS.copy() if isinstance(limits, _UnsetType) else limits
        )

    async def run(
        self,
        code: str,
        *,
        inputs: dict[str, Any] | None = None,
        external_functions: dict[str, Callable[..., Any]] | None = None,
    ) -> Any:
        try:
            pydantic_monty = importlib.import_module("pydantic_monty")
        except ModuleNotFoundError as exc:
            raise ImportError(
                "CodeMode requires pydantic-monty for the Monty sandbox provider. "
                "Install it with `fastmcp[code-mode]` or pass a custom SandboxProvider."
            ) from exc

        if self.limits is not None:
            supported_limits = pydantic_monty.ResourceLimits.__annotations__.keys()
            unsupported_limits = self.limits.keys() - supported_limits
            if unsupported_limits:
                unsupported = ", ".join(repr(key) for key in sorted(unsupported_limits))
                supported = ", ".join(sorted(supported_limits))
                raise ValueError(
                    f"Unsupported Monty resource limits: {unsupported}. "
                    f"Supported limits: {supported}."
                )

        # Monty currently leaves Python callbacks running when a sandbox exits:
        # https://github.com/pydantic/monty/issues/821
        # Keep their tasks alive and join them before leaving this execution.
        pending: set[asyncio.Task[Any]] = set()
        finished = False

        def track(fn: Callable[..., Any]) -> Callable[..., Any]:
            async_fn = _ensure_async(fn)

            async def wrapped(*args: Any, **kwargs: Any) -> Any:
                # A callback queued by the native bridge may start after exit.
                if finished:
                    raise asyncio.CancelledError
                task = asyncio.current_task()
                assert task is not None
                pending.add(task)
                try:
                    return await async_fn(*args, **kwargs)
                finally:
                    pending.discard(task)

            return wrapped

        inputs = inputs or {}
        async_functions = {
            key: track(value) for key, value in (external_functions or {}).items()
        }

        future = asyncio.ensure_future(
            self._run_monty(
                pydantic_monty,
                code=code,
                inputs=inputs or None,
                external_functions=async_functions or None,
            )
        )
        try:
            return await future
        except asyncio.CancelledError:
            # Awaiting alone does not stop the sandbox worker when the
            # surrounding task is cancelled (e.g. an HTTP client disconnects
            # mid-execution). Explicitly cancel so the Monty runtime tears the
            # worker down instead of leaving it running to completion.
            future.cancel()
            raise
        finally:
            finished = True
            tasks = tuple(pending)
            for task in tasks:
                task.cancel()
            # Preserve async finally blocks even under AnyIO request cancellation.
            with anyio.CancelScope(shield=True):
                await asyncio.gather(*tasks, return_exceptions=True)

    async def _run_monty(
        self,
        pydantic_monty: Any,
        *,
        code: str,
        inputs: dict[str, Any] | None,
        external_functions: dict[str, Callable[..., Any]] | None,
    ) -> Any:
        """Run code in an isolated sandbox session.

        Isolated so the cancellation handling in `run()` can be exercised
        without a live `pydantic-monty` runtime.
        """
        async with (
            pydantic_monty.AsyncMonty() as pool,
            pool.checkout(limits=self.limits) as session,
        ):
            return await session.feed_run(
                code,
                inputs=inputs,
                external_lookup=external_functions,
            )


# ---------------------------------------------------------------------------
# Built-in discovery tools
# ---------------------------------------------------------------------------


ToolDetailLevel = Literal["brief", "detailed", "full"]
"""Detail level for discovery tool output.

- ``"brief"``: tool names and one-line descriptions
- ``"detailed"``: compact markdown with parameter names, types, literal values, defaults, and required markers
- ``"full"``: complete JSON schema
"""


def _render_tools(tools: Sequence[Tool], detail: ToolDetailLevel) -> str:
    """Render tools at the requested detail level.

    The same detail value produces the same output format regardless of
    which discovery tool calls this, so ``detail="detailed"`` on Search
    gives identical formatting to ``detail="detailed"`` on GetSchemas.
    """
    if not tools:
        if detail == "full":
            return json.dumps([], indent=2)
        return "No tools matched the query."
    if detail == "full":
        return json.dumps(serialize_tools_for_output_json(tools), indent=2)
    if detail == "detailed":
        return serialize_tools_for_output_markdown(tools)
    # brief
    lines: list[str] = []
    for tool in tools:
        desc = f": {tool.description}" if tool.description else ""
        lines.append(f"- {tool.name}{desc}")
    return "\n".join(lines)


class Search:
    """Discovery tool factory that searches the catalog by query.

    Args:
        search_fn: Async callable ``(tools, query) -> matching_tools``.
            Defaults to BM25 ranking.
        name: Name of the synthetic tool exposed to the LLM.
        default_detail: Default detail level for search results.
            ``"brief"`` returns tool names and descriptions only.
            ``"detailed"`` returns compact markdown with parameter schemas.
            ``"full"`` returns complete JSON tool definitions.
        default_limit: Maximum number of results to return.
            The LLM can override this per call.  ``None`` means no limit.
    """

    def __init__(
        self,
        *,
        search_fn: SearchFn | None = None,
        name: str = "search",
        default_detail: ToolDetailLevel | None = None,
        default_limit: int | None = None,
    ) -> None:
        if search_fn is None:
            from fastmcp.server.transforms.search.bm25 import BM25SearchTransform

            # Search applies the per-call limit after ranking all matches.
            _bm25 = BM25SearchTransform(max_results=sys.maxsize)
            search_fn = _bm25._search
        self._search_fn = search_fn
        self._name = name
        self._default_detail: ToolDetailLevel = default_detail or "brief"
        self._default_limit = default_limit

    def __call__(self, get_catalog: GetToolCatalog) -> Tool:
        search_fn = self._search_fn
        default_detail = self._default_detail
        default_limit = self._default_limit

        async def search(
            query: Annotated[str, "Search query to find available tools"],
            tags: Annotated[
                list[str] | None,
                "Filter to tools with any of these tags before searching",
            ] = None,
            detail: Annotated[
                ToolDetailLevel,
                "'brief' for names and descriptions, 'detailed' for parameter schemas as markdown, 'full' for complete JSON schemas",
            ] = default_detail,
            limit: Annotated[
                int | None,
                "Maximum number of results to return",
            ] = default_limit,
            ctx: Context = None,  # type: ignore[assignment]  # ty:ignore[invalid-parameter-default]
        ) -> str:
            """Search for available tools by query.

            Returns matching tools ranked by relevance.
            """
            catalog = await get_catalog(ctx)
            catalog_size = len(catalog)
            tools: Sequence[Tool] = catalog
            if tags:
                tag_set = set(tags)
                has_untagged = "untagged" in tag_set
                real_tags = tag_set - {"untagged"}
                tools = [
                    t
                    for t in tools
                    if (t.tags & real_tags) or (has_untagged and not t.tags)
                ]
            results = await search_fn(tools, query)
            if limit is not None:
                # A limit is a maximum count, not a slice offset: clamp negatives
                # so ``limit=-1`` does not mean "all but the last match".
                results = results[: max(limit, 0)]
            rendered = _render_tools(results, detail)
            if len(results) < catalog_size and detail != "full":
                n = len(results)
                rendered = f"{n} of {catalog_size} tools:\n\n{rendered}"
            return rendered

        return Tool.from_function(fn=search, name=self._name)


class GetSchemas:
    """Discovery tool factory that returns schemas for tools by name.

    Args:
        name: Name of the synthetic tool exposed to the LLM.
        default_detail: Default detail level for schema results.
            ``"brief"`` returns tool names and descriptions only.
            ``"detailed"`` renders compact markdown with parameter names,
            types, and required markers.
            ``"full"`` returns the complete JSON schema.
    """

    def __init__(
        self,
        *,
        name: str = "get_schema",
        default_detail: ToolDetailLevel | None = None,
    ) -> None:
        self._name = name
        self._default_detail: ToolDetailLevel = default_detail or "detailed"

    def __call__(self, get_catalog: GetToolCatalog) -> Tool:
        default_detail = self._default_detail

        async def get_schema(
            tools: Annotated[
                list[str],
                "List of tool names to get schemas for",
            ],
            detail: Annotated[
                ToolDetailLevel,
                "'brief' for names and descriptions, 'detailed' for parameter schemas as markdown, 'full' for complete JSON schemas",
            ] = default_detail,
            ctx: Context = None,  # type: ignore[assignment]  # ty:ignore[invalid-parameter-default]
        ) -> str:
            """Get parameter schemas for specific tools.

            Use after searching to get the detail needed to call a tool.
            """
            catalog = await get_catalog(ctx)
            catalog_by_name = {t.name: t for t in catalog}
            matched = [catalog_by_name[n] for n in tools if n in catalog_by_name]
            not_found = [n for n in tools if n not in catalog_by_name]

            if not matched and not_found:
                return f"Tools not found: {', '.join(not_found)}"

            if detail == "full":
                data = serialize_tools_for_output_json(matched)
                if not_found:
                    data.append({"not_found": not_found})
                return json.dumps(data, indent=2)

            result = _render_tools(matched, detail)
            if not_found:
                result += f"\n\nTools not found: {', '.join(not_found)}"
            return result

        return Tool.from_function(fn=get_schema, name=self._name)


class GetTags:
    """Discovery tool factory that lists tool tags from the catalog.

    Reads ``tool.tags`` from the catalog and groups tools by tag. Tools
    without tags appear under ``"untagged"``.

    Args:
        name: Name of the synthetic tool exposed to the LLM.
        default_detail: Default detail level.
            ``"brief"`` returns tag names with tool counts.
            ``"full"`` lists all tools under each tag.
    """

    def __init__(
        self,
        *,
        name: str = "tags",
        default_detail: Literal["brief", "full"] | None = None,
    ) -> None:
        self._name = name
        self._default_detail: Literal["brief", "full"] = default_detail or "brief"

    def __call__(self, get_catalog: GetToolCatalog) -> Tool:
        default_detail = self._default_detail

        async def tags(
            detail: Annotated[
                Literal["brief", "full"],
                "Level of detail: 'brief' for tag names and counts, 'full' for tools listed under each tag",
            ] = default_detail,
            ctx: Context = None,  # type: ignore[assignment]  # ty:ignore[invalid-parameter-default]
        ) -> str:
            """List available tool tags.

            Use to browse available tools by tag before searching.
            """
            catalog = await get_catalog(ctx)
            by_tag: dict[str, list[Tool]] = {}
            for tool in catalog:
                if tool.tags:
                    for tag in tool.tags:
                        by_tag.setdefault(tag, []).append(tool)
                else:
                    by_tag.setdefault("untagged", []).append(tool)

            if not by_tag:
                return "No tools available."

            if detail == "brief":
                lines = [
                    f"- {tag} ({len(tools)} tool{'s' if len(tools) != 1 else ''})"
                    for tag, tools in sorted(by_tag.items())
                ]
                return "\n".join(lines)

            blocks: list[str] = []
            for tag, tools in sorted(by_tag.items()):
                lines = [f"### {tag}"]
                for tool in tools:
                    desc = f": {tool.description}" if tool.description else ""
                    lines.append(f"- {tool.name}{desc}")
                blocks.append("\n".join(lines))
            return "\n\n".join(blocks)

        return Tool.from_function(fn=tags, name=self._name)


class ListTools:
    """Discovery tool factory that lists all tools in the catalog.

    Args:
        name: Name of the synthetic tool exposed to the LLM.
        default_detail: Default detail level.
            ``"brief"`` returns tool names and one-line descriptions.
            ``"detailed"`` returns compact markdown with parameter schemas.
            ``"full"`` returns the complete JSON schema.
    """

    def __init__(
        self,
        *,
        name: str = "list_tools",
        default_detail: ToolDetailLevel | None = None,
    ) -> None:
        self._name = name
        self._default_detail: ToolDetailLevel = default_detail or "brief"

    def __call__(self, get_catalog: GetToolCatalog) -> Tool:
        default_detail = self._default_detail

        async def list_tools(
            detail: Annotated[
                ToolDetailLevel,
                "'brief' for names and descriptions, 'detailed' for parameter schemas as markdown, 'full' for complete JSON schemas",
            ] = default_detail,
            ctx: Context = None,  # type: ignore[assignment]  # ty:ignore[invalid-parameter-default]
        ) -> str:
            """List all available tools.

            Use to see the full catalog before searching or calling tools.
            """
            catalog = await get_catalog(ctx)
            return _render_tools(catalog, detail)

        return Tool.from_function(fn=list_tools, name=self._name)


# ---------------------------------------------------------------------------
# CodeMode
# ---------------------------------------------------------------------------


def _default_discovery_tools() -> list[DiscoveryToolFactory]:
    return [Search(), GetSchemas()]


_DEFAULT_EXECUTE_DESCRIPTION = (
    "Chain `await call_tool(...)` calls in one Python block; prefer returning the final answer from a single block.\n"
    "Use `return` to produce output.\n"
    "Only `call_tool(tool_name: str, params: dict) -> Any` is available in scope."
)

_SERVER_EXECUTE_DESCRIPTION = (
    "Chain `await call_tool(...)` calls in one Python block; prefer returning the final answer from a single block.\n"
    "Use `return` to produce output.\n"
    "Only these functions are available in scope:\n"
    "- `call_tool(tool_name: str, params: dict) -> Any`\n"
    "- `read_resource(uri: str) -> str` returns the resource's text\n"
    "- `get_prompt(name: str, arguments: dict | None = None) -> str` returns the rendered messages as `role: text` blocks"
)

_EXECUTE_CODE_DESCRIPTION = (
    "Python async code to execute tool calls via call_tool(name, arguments)"
)


def _build_discovery_tools(
    factories: Sequence[DiscoveryToolFactory],
    get_catalog: GetToolCatalog,
    execute_tool_name: str,
) -> list[Tool]:
    """Build discovery tools and reject names that would shadow each other."""
    tools = [factory(get_catalog) for factory in factories]
    names = {t.name for t in tools}
    if execute_tool_name in names:
        raise ValueError(
            f"Discovery tool name '{execute_tool_name}' "
            f"collides with execute_tool_name."
        )
    if len(names) != len(tools):
        raise ValueError("Discovery tools must have unique names.")
    return tools


class CodeMode(CatalogTransform):
    """Transform that collapses all tools into discovery + execute meta-tools.

    Discovery tools are composable via the ``discovery_tools`` parameter.
    Each is a callable that receives catalog access and returns a ``Tool``.
    By default, ``Search`` and ``GetSchemas`` are included for
    progressive disclosure: search finds candidates, get_schema retrieves
    parameter details, and execute runs code.

    The ``execute`` tool is always present and provides a sandboxed Python
    environment with ``call_tool(name, params)``, ``read_resource(uri)`` and
    ``get_prompt(name, arguments)`` in scope. ``max_tool_calls`` counts all
    three.
    """

    def __init__(
        self,
        *,
        sandbox_provider: SandboxProvider | None = None,
        discovery_tools: list[DiscoveryToolFactory] | None = None,
        execute_tool_name: str = "execute",
        execute_description: str | None = None,
        max_tool_calls: int | None = 50,
        wall_clock_timeout_secs: float | None = None,
    ) -> None:
        super().__init__()
        self.execute_tool_name = execute_tool_name
        self.execute_description = execute_description
        self.max_tool_calls = max_tool_calls
        self.wall_clock_timeout_secs = wall_clock_timeout_secs
        self.sandbox_provider = sandbox_provider or MontySandboxProvider()

        self._discovery_factories = (
            discovery_tools
            if discovery_tools is not None
            else _default_discovery_tools()
        )
        self._built_discovery_tools: list[Tool] | None = None
        self._cached_execute_tool: Tool | None = None
        # Collects the meta-tools `get_tool` serves while `_shadowing_meta_tool`
        # resolves a name, so the check follows the server's own lookup path.
        self._meta_tool_hits: ContextVar[list[str] | None] = ContextVar(
            f"_code_mode_meta_tool_hits_{id(self)}", default=None
        )

    def _build_discovery_tools(self) -> list[Tool]:
        if self._built_discovery_tools is None:
            self._built_discovery_tools = _build_discovery_tools(
                self._discovery_factories,
                self.get_tool_catalog,
                self.execute_tool_name,
            )
        return self._built_discovery_tools

    async def transform_tools(self, tools: Sequence[Tool]) -> Sequence[Tool]:
        return [*self._build_discovery_tools(), self._get_execute_tool()]

    async def get_tool(
        self,
        name: str,
        call_next: GetToolNext,
        *,
        version: VersionSpec | None = None,
    ) -> Tool | None:
        meta_tool = self._get_meta_tool(name)
        if meta_tool is not None:
            hits = self._meta_tool_hits.get()
            if hits is not None:
                hits.append(meta_tool.name)
            return meta_tool
        return await call_next(name, version=version)

    def _get_meta_tool(self, name: str) -> Tool | None:
        for tool in self._build_discovery_tools():
            if tool.name == name:
                return tool
        if name == self.execute_tool_name:
            return self._get_execute_tool()
        return None

    async def _shadowing_meta_tool(self, ctx: Context, name: str) -> str | None:
        """Return the meta-tool a server-level call to `name` would reach.

        Catalog names are server-level: transforms added after CodeMode (a
        `Namespace`, say) have already renamed them. Resolving the name through
        the server walks those transforms back down to CodeMode's layer, so a
        backend tool clashes only when CodeMode would actually serve its own
        tool in its place.
        """
        hits: list[str] = []
        token = self._meta_tool_hits.set(hits)
        try:
            await ctx.fastmcp.get_tool(name)
        finally:
            self._meta_tool_hits.reset(token)
        return hits[0] if hits else None

    def _build_execute_description(self) -> str:
        if self.execute_description is not None:
            return self.execute_description
        return _SERVER_EXECUTE_DESCRIPTION

    @staticmethod
    def _find_tool(name: str, tools: Sequence[Tool]) -> Tool | None:
        """Find a tool by name from a pre-fetched list."""
        for tool in tools:
            if tool.name == name:
                return tool
        return None

    def _get_execute_tool(self) -> Tool:
        if self._cached_execute_tool is None:
            self._cached_execute_tool = self._make_execute_tool()
        return self._cached_execute_tool

    def _make_execute_tool(self) -> Tool:
        transform = self
        max_tool_calls = self.max_tool_calls

        async def execute(
            code: Annotated[str, Field(description=_EXECUTE_CODE_DESCRIPTION)],
            ctx: Context = None,  # type: ignore[assignment]  # ty:ignore[invalid-parameter-default]
        ) -> Any:
            """Execute tool calls using Python code."""

            call_count = 0

            def count_call() -> None:
                nonlocal call_count
                if max_tool_calls is not None:
                    call_count += 1
                    if call_count > max_tool_calls:
                        raise ToolError(
                            f"Tool call limit exceeded: at most {max_tool_calls} "
                            "call_tool(), read_resource() and get_prompt() "
                            "invocations are allowed per execute()."
                        )

            async def call_tool(tool_name: str, params: dict[str, Any]) -> Any:
                count_call()

                backend_tools = await transform.get_tool_catalog(ctx)
                tool = transform._find_tool(tool_name, backend_tools)
                if tool is None:
                    raise NotFoundError(f"Unknown tool: {tool_name}")
                meta_name = await transform._shadowing_meta_tool(ctx, tool.name)
                if meta_name is not None:
                    raise ToolError(
                        f"call_tool({tool_name!r}) can't reach the backend tool "
                        f"{tool.name!r}: CodeMode's own {meta_name!r} tool uses "
                        "that name. Rename the backend tool, or give CodeMode's "
                        "tool another name (Search(name=...), "
                        "GetSchemas(name=...), or execute_tool_name=...)."
                    )

                try:
                    result = await ctx.fastmcp.call_tool(tool.name, params)
                except (ToolError, ValidationError) as exc:
                    raise ToolError(_legible_call_error(tool_name, tool, exc)) from exc
                # An input-required leg is not a result the sandbox can
                # use: its content is empty by contract, so unwrapping it
                # would hand the script a fabricated empty success and the
                # client would never be asked. Fail loudly instead; the ask
                # can only be served by calling the tool outside execute().
                if isinstance(result, InputRequiredToolResult):
                    raise ToolError(
                        _legible_call_error(
                            tool_name,
                            tool,
                            "the tool asked the client for input "
                            "(input_required), which execute() cannot carry; "
                            "call the tool directly so the client can answer",
                        )
                    )
                if result.is_error:
                    raise ToolError(
                        _legible_call_error(tool_name, tool, _error_detail(result))
                    )
                return _unwrap_tool_result(result)

            async def read_resource(uri: str) -> str:
                count_call()
                try:
                    result = await ctx.fastmcp.read_resource(str(uri))
                except (NotFoundError, ResourceError, ValidationError) as exc:
                    raise ToolError(f"read_resource({uri!r}) failed: {exc}") from exc
                if isinstance(result, InputRequiredResourceResult):
                    raise ToolError(
                        f"read_resource({uri!r}) asked the client for input, "
                        "which isn't supported inside execute()."
                    )
                if not isinstance(result, ResourceResult):
                    raise ToolError(f"read_resource({uri!r}) returned no contents.")
                return _resource_text(uri, result)

            async def get_prompt(
                name: str, arguments: dict[str, Any] | None = None
            ) -> str:
                count_call()
                try:
                    result = await ctx.fastmcp.render_prompt(name, arguments)
                except (NotFoundError, PromptError, ValidationError) as exc:
                    raise ToolError(f"get_prompt({name!r}) failed: {exc}") from exc
                if isinstance(result, InputRequiredPromptResult):
                    raise ToolError(
                        f"get_prompt({name!r}) asked the client for input, "
                        "which isn't supported inside execute()."
                    )
                if not isinstance(result, PromptResult):
                    raise ToolError(f"get_prompt({name!r}) returned no messages.")
                return _prompt_text(name, result)

            # Sandbox duration limits exclude time spent awaiting host
            # callbacks, so bound the whole execution on the wall clock.
            timeout = transform.wall_clock_timeout_secs
            run = transform.sandbox_provider.run(
                code,
                external_functions={
                    "call_tool": call_tool,
                    "read_resource": read_resource,
                    "get_prompt": get_prompt,
                },
            )
            if timeout is None:
                return await run
            try:
                return await asyncio.wait_for(run, timeout)
            except TimeoutError as exc:
                raise ToolError(
                    f"Execution exceeded the wall-clock limit of {timeout} seconds."
                ) from exc

        return Tool.from_function(
            fn=execute,
            name=self.execute_tool_name,
            description=self._build_execute_description(),
        )


__all__ = [
    "CodeMode",
    "GetSchemas",
    "GetTags",
    "GetToolCatalog",
    "ListTools",
    "MontySandboxProvider",
    "SandboxProvider",
    "Search",
]
