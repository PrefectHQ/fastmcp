"""A middleware for response caching."""

import base64
import hashlib
import json
from collections.abc import Generator, Mapping, Sequence
from contextlib import contextmanager
from dataclasses import dataclass
from logging import Logger
from typing import TYPE_CHECKING, Any, NotRequired, Self, TypedDict

import mcp_types
import pydantic_core
from key_value.aio.adapters.pydantic import PydanticAdapter
from key_value.aio.protocols.key_value import AsyncKeyValue
from key_value.aio.stores.memory import MemoryStore
from key_value.aio.wrappers.limit_size import LimitSizeWrapper
from key_value.aio.wrappers.statistics import StatisticsWrapper
from key_value.aio.wrappers.statistics.wrapper import (
    KVStoreCollectionStatistics,
)
from pydantic import Field
from typing_extensions import TypeVar, override

from fastmcp.prompts.base import (
    InputRequiredPromptResult,
    Message,
    Prompt,
    PromptResult,
)
from fastmcp.resources.base import (
    InputRequiredResourceResult,
    Resource,
    ResourceContent,
    ResourceResult,
)
from fastmcp.server.context import Context
from fastmcp.server.dependencies import _task_dispatch, get_access_token
from fastmcp.server.middleware.authorization import _requested_version
from fastmcp.server.middleware.middleware import CallNext, Middleware, MiddlewareContext
from fastmcp.server.providers.addressing import parse_hashed_backend_name
from fastmcp.server.transforms.catalog import reading_catalog
from fastmcp.server.transforms.visibility import (
    _visibility_observers,
    get_visibility_rules,
)
from fastmcp.tools.base import (
    InputRequiredToolResult,
    RawStructuredToolResult,
    Tool,
    ToolResult,
)
from fastmcp.utilities.logging import get_logger
from fastmcp.utilities.types import CacheScope, FastMCPBaseModel

if TYPE_CHECKING:
    from fastmcp.server.server import FastMCP

logger: Logger = get_logger(name=__name__)


def _is_continuation_leg(context: MiddlewareContext[Any]) -> bool:
    """Whether this request is answering a previous round's ask (SEP-2322).

    A continuation must bypass the cache entirely. Cache keys are built from the
    component's identity and arguments alone, so a continuation shares its key
    with a fresh call: reading could serve a prior flow's final answer to this
    leg, and writing would serve THIS flow's final answer to a later fresh call,
    which would then never be asked the questions at all.

    Either signal marks a continuation. A state-only round (one that carried
    `request_state` without asking anything) retries with `input_responses`
    still `None`.
    """
    fastmcp_ctx = context.fastmcp_context
    if fastmcp_ctx is None:
        return False
    return (
        fastmcp_ctx.input_responses is not None or fastmcp_ctx.request_state is not None
    )


# A cached answer is only valid while the component that produced it still
# answers the request. Each entry stores the `key` of its producer, and a hit is
# served only if the same lookup the core path makes, with the same visibility,
# session transforms and component auth, still resolves to that key. A disabled
# component, or another version taking over a versionless request, falls
# through to `call_next`. Without a server there is nothing to resolve, so the
# entry is served as before.
_NO_SERVER_PRODUCER = "__no_server__"


async def _tool_producer(
    context: MiddlewareContext[mcp_types.CallToolRequestParams],
) -> tuple[str, str] | None:
    """The key and name of the tool that answers this call."""
    name = context.message.name
    fastmcp_ctx = context.fastmcp_context
    if fastmcp_ctx is None:
        return _NO_SERVER_PRODUCER, name
    server = fastmcp_ctx.fastmcp
    version = _requested_version(context.message.meta)
    tool = await server.get_tool(name, version=version)
    if (
        tool is not None
        and _task_dispatch(tool.task_config.mode, fastmcp_ctx) != "inline"
    ):
        # Let the tasks extension submit the call or report a missing capability.
        return None
    if tool is None and (hashed := parse_hashed_backend_name(name)) is not None:
        digest, local_name = hashed
        tool = await server.get_tool_by_hash(digest, local_name, version=version)
    return (tool.key, tool.name) if tool is not None else None


async def _resource_producer(
    context: MiddlewareContext[mcp_types.ReadResourceRequestParams],
) -> str | None:
    fastmcp_ctx = context.fastmcp_context
    if fastmcp_ctx is None:
        return _NO_SERVER_PRODUCER
    server = fastmcp_ctx.fastmcp
    uri = str(context.message.uri)
    version = _requested_version(context.message.meta)
    resource, exists = await server._lookup_resource(uri, version=version)
    if resource is not None:
        return resource.key
    # A hidden concrete resource shadows templates for its URI, as in
    # `FastMCP.read_resource`.
    if exists:
        return None
    template = await server.get_resource_template(uri, version=version)
    return template.key if template is not None else None


async def _prompt_producer(
    context: MiddlewareContext[mcp_types.GetPromptRequestParams],
) -> str | None:
    fastmcp_ctx = context.fastmcp_context
    if fastmcp_ctx is None:
        return _NO_SERVER_PRODUCER
    version = _requested_version(context.message.meta)
    prompt = await fastmcp_ctx.fastmcp.get_prompt(context.message.name, version)
    return prompt.key if prompt is not None else None


def _same_producer(cached: str | None, current: str | None) -> bool:
    """Whether a cache entry was produced by the component now answering.

    Entries written before producers were recorded have none, so they miss.
    """
    return current is not None and cached == current


# Constants
ONE_HOUR_IN_SECONDS = 3600
FIVE_MINUTES_IN_SECONDS = 300

ONE_MB_IN_BYTES = 1024 * 1024

ANONYMOUS_AUTH_KEY = "__anonymous__"
DEFAULT_VERSION_CACHE_KEY = "__default__"

BaseModelT = TypeVar("BaseModelT", bound=FastMCPBaseModel)


def _to_base_model(value: FastMCPBaseModel, model_type: type[BaseModelT]) -> BaseModelT:
    """Validate a component's public base fields without serializing its subclass."""
    field_values = {
        name: getattr(value, name)
        for name, field in model_type.model_fields.items()
        if not field.exclude
    }
    return model_type.model_validate(field_values)


class CacheableResourceContent(FastMCPBaseModel):
    """A wrapper for ResourceContent that can be cached."""

    content: str | bytes
    mime_type: str | None = None
    meta: dict[str, Any] | None = None
    uri: str | None = None
    is_binary: bool = False


class CacheableResourceResult(FastMCPBaseModel):
    """A wrapper for ResourceResult that can be cached."""

    contents: list[CacheableResourceContent]
    meta: dict[str, Any] | None = None
    ttl_ms: int | None = None
    cache_scope: CacheScope | None = None
    producer: str | None = None

    def get_size(self) -> int:
        return len(self.model_dump_json())

    @classmethod
    def wrap(cls, value: ResourceResult, producer: str | None = None) -> Self:
        return cls(
            contents=[
                CacheableResourceContent(
                    # JSON cannot distinguish bytes from text. Encode binary
                    # content and retain its type independently of the MIME type.
                    content=base64.b64encode(item.content).decode("ascii")
                    if isinstance(item.content, bytes)
                    else item.content,
                    mime_type=item.mime_type,
                    meta=item.meta,
                    uri=item.uri,
                    is_binary=isinstance(item.content, bytes),
                )
                for item in value.contents
            ],
            meta=value.meta,
            ttl_ms=value.ttl_ms,
            cache_scope=value.cache_scope,
            producer=producer,
        )

    def unwrap(self) -> ResourceResult:
        return ResourceResult(
            contents=[
                ResourceContent(
                    content=base64.b64decode(item.content)
                    if item.is_binary
                    else item.content,
                    mime_type=item.mime_type,
                    uri=item.uri,
                    meta=item.meta,
                )
                for item in self.contents
            ],
            meta=self.meta,
            ttl_ms=self.ttl_ms,
            cache_scope=self.cache_scope,
        )


class CacheableToolResult(FastMCPBaseModel):
    content: list[mcp_types.ContentBlock]
    structured_content: Any
    meta: dict[str, Any] | None
    is_error: bool = False
    raw_structured_content: bool = False
    producer: str | None = None

    @classmethod
    def wrap(cls, value: ToolResult, producer: str | None = None) -> Self:
        return cls(
            content=value.content,
            structured_content=value.structured_content,
            meta=value.meta,
            is_error=value.is_error,
            raw_structured_content=isinstance(value, RawStructuredToolResult),
            producer=producer,
        )

    def unwrap(self) -> ToolResult:
        result_type = (
            RawStructuredToolResult if self.raw_structured_content else ToolResult
        )
        result = result_type(
            content=self.content,
            structured_content=self.structured_content,
            meta=self.meta,
            is_error=self.is_error,
        )
        return result


class CacheableMessage(FastMCPBaseModel):
    """A wrapper for Message that can be cached."""

    role: str
    content: (
        mcp_types.TextContent
        | mcp_types.ImageContent
        | mcp_types.AudioContent
        | mcp_types.ResourceLink
        | mcp_types.EmbeddedResource
    )


class CacheablePromptResult(FastMCPBaseModel):
    """A wrapper for PromptResult that can be cached."""

    messages: list[CacheableMessage]
    description: str | None = None
    meta: dict[str, Any] | None = None
    producer: str | None = None

    def get_size(self) -> int:
        return len(self.model_dump_json())

    @classmethod
    def wrap(cls, value: PromptResult, producer: str | None = None) -> Self:
        return cls(
            messages=[
                CacheableMessage(role=m.role, content=m.content) for m in value.messages
            ],
            description=value.description,
            meta=value.meta,
            producer=producer,
        )

    def unwrap(self) -> PromptResult:
        return PromptResult(
            messages=[
                Message(content=m.content, role=m.role)  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]
                for m in self.messages
            ],
            description=self.description,
            meta=self.meta,
        )


class SharedMethodSettings(TypedDict):
    """Shared config for a cache method."""

    ttl: NotRequired[int]
    enabled: NotRequired[bool]


class ListToolsSettings(SharedMethodSettings):
    """Configuration options for Tool-related caching."""


class ListResourcesSettings(SharedMethodSettings):
    """Configuration options for Resource-related caching."""


class ListPromptsSettings(SharedMethodSettings):
    """Configuration options for Prompt-related caching."""


class CallToolSettings(SharedMethodSettings):
    """Configuration options for Tool-related caching."""

    included_tools: NotRequired[list[str]]
    excluded_tools: NotRequired[list[str]]


class ReadResourceSettings(SharedMethodSettings):
    """Configuration options for Resource-related caching."""


class GetPromptSettings(SharedMethodSettings):
    """Configuration options for Prompt-related caching."""


class ResponseCachingStatistics(FastMCPBaseModel):
    list_tools: KVStoreCollectionStatistics | None = Field(default=None)
    list_resources: KVStoreCollectionStatistics | None = Field(default=None)
    list_prompts: KVStoreCollectionStatistics | None = Field(default=None)
    read_resource: KVStoreCollectionStatistics | None = Field(default=None)
    get_prompt: KVStoreCollectionStatistics | None = Field(default=None)
    call_tool: KVStoreCollectionStatistics | None = Field(default=None)


class ResponseCachingMiddleware(Middleware):
    """The response caching middleware offers a simple way to cache responses to mcp methods. The Middleware implements TTL-based caching
    but cache implementations may offer additional features like LRU eviction, size limits, and more.

    When items are retrieved from the cache they will no longer be the original objects, but rather no-op objects
    this means that response caching may not be compatible with other middleware that expects original subclasses.

    Notes:
    - Caches `tools/call`, `resources/read`, `prompts/get`, `tools/list`, `resources/list`, and `prompts/list` requests.
    - Cache keys are derived from the method name, requested component version,
      arguments, and the caller's access token. Entries are partitioned per-token
      so that responses filtered by per-component authorization (e.g.
      `auth=require_scopes(...)`) cannot leak across users with different
      permissions. Unauthenticated callers (including STDIO) share a single
      anonymous partition.
    """

    def __init__(
        self,
        cache_storage: AsyncKeyValue | None = None,
        list_tools_settings: ListToolsSettings | None = None,
        list_resources_settings: ListResourcesSettings | None = None,
        list_prompts_settings: ListPromptsSettings | None = None,
        read_resource_settings: ReadResourceSettings | None = None,
        get_prompt_settings: GetPromptSettings | None = None,
        call_tool_settings: CallToolSettings | None = None,
        max_item_size: int = ONE_MB_IN_BYTES,
    ):
        """Initialize the response caching middleware.

        Args:
            cache_storage: The cache backend to use. If None, an in-memory cache is used.
            list_tools_settings: The settings for the list tools method. If None, the default settings are used (5 minute TTL).
            list_resources_settings: The settings for the list resources method. If None, the default settings are used (5 minute TTL).
            list_prompts_settings: The settings for the list prompts method. If None, the default settings are used (5 minute TTL).
            read_resource_settings: The settings for the read resource method. If None, the default settings are used (1 hour TTL).
            get_prompt_settings: The settings for the get prompt method. If None, the default settings are used (1 hour TTL).
            call_tool_settings: The settings for the call tool method. If None, the default settings are used (1 hour TTL).
            max_item_size: The maximum size of items eligible for caching. Defaults to 1MB.
        """

        self._backend: AsyncKeyValue = cache_storage or MemoryStore()

        # When the size limit is exceeded, the put will silently fail
        self._size_limiter: LimitSizeWrapper = LimitSizeWrapper(
            key_value=self._backend, max_size=max_item_size, raise_on_too_large=False
        )
        self._stats: StatisticsWrapper = StatisticsWrapper(key_value=self._size_limiter)

        self._list_tools_settings: ListToolsSettings = (
            list_tools_settings or ListToolsSettings()
        )
        self._list_resources_settings: ListResourcesSettings = (
            list_resources_settings or ListResourcesSettings()
        )
        self._list_prompts_settings: ListPromptsSettings = (
            list_prompts_settings or ListPromptsSettings()
        )

        self._read_resource_settings: ReadResourceSettings = (
            read_resource_settings or ReadResourceSettings()
        )
        self._get_prompt_settings: GetPromptSettings = (
            get_prompt_settings or GetPromptSettings()
        )
        self._call_tool_settings: CallToolSettings = (
            call_tool_settings or CallToolSettings()
        )

        self._list_tools_cache: PydanticAdapter[list[Tool]] = PydanticAdapter(
            key_value=self._stats,
            pydantic_model=list[Tool],
            default_collection="tools/list",
        )

        self._list_resources_cache: PydanticAdapter[list[Resource]] = PydanticAdapter(
            key_value=self._stats,
            pydantic_model=list[Resource],
            default_collection="resources/list",
        )

        self._list_prompts_cache: PydanticAdapter[list[Prompt]] = PydanticAdapter(
            key_value=self._stats,
            pydantic_model=list[Prompt],
            default_collection="prompts/list",
        )

        self._read_resource_cache: PydanticAdapter[CacheableResourceResult] = (
            PydanticAdapter(
                key_value=self._stats,
                pydantic_model=CacheableResourceResult,
                default_collection="resources/read",
            )
        )

        self._get_prompt_cache: PydanticAdapter[CacheablePromptResult] = (
            PydanticAdapter(
                key_value=self._stats,
                pydantic_model=CacheablePromptResult,
                default_collection="prompts/get",
            )
        )

        self._call_tool_cache: PydanticAdapter[CacheableToolResult] = PydanticAdapter(
            key_value=self._stats,
            pydantic_model=CacheableToolResult,
            default_collection="tools/call",
        )

    @override
    async def on_list_tools(
        self,
        context: MiddlewareContext[mcp_types.ListToolsRequest],
        call_next: CallNext[mcp_types.ListToolsRequest, Sequence[Tool]],
    ) -> Sequence[Tool]:
        """List tools from the cache, if caching is enabled, and the result is in the cache. Otherwise,
        call the next middleware and store the result in the cache if caching is enabled."""
        if self._list_tools_settings.get("enabled") is False or reading_catalog.get():
            return await call_next(context)

        snapshot = await _list_snapshot(context)
        if snapshot is None:
            return await call_next(context)
        cache_key = snapshot.key

        # an empty list is a cached result, not a miss: `get` returns None when the key is
        # absent, so testing truthiness would re-list on every request for any caller whose
        # filtered view is empty
        cached_value = await self._list_tools_cache.get(key=cache_key)
        if cached_value is not None:
            return cached_value

        with snapshot.observe():
            tools: Sequence[Tool] = await call_next(context)
        if snapshot.changed:
            return tools

        # Turn any subclass of Tool into a Tool
        cacheable_tools = [_to_base_model(tool, Tool) for tool in tools]

        await self._list_tools_cache.put(
            key=cache_key,
            value=cacheable_tools,
            ttl=self._list_tools_settings.get("ttl", FIVE_MINUTES_IN_SECONDS),
        )

        return cacheable_tools

    @override
    async def on_list_resources(
        self,
        context: MiddlewareContext[mcp_types.ListResourcesRequest],
        call_next: CallNext[mcp_types.ListResourcesRequest, Sequence[Resource]],
    ) -> Sequence[Resource]:
        """List resources from the cache, if caching is enabled, and the result is in the cache. Otherwise,
        call the next middleware and store the result in the cache if caching is enabled."""
        if (
            self._list_resources_settings.get("enabled") is False
            or reading_catalog.get()
        ):
            return await call_next(context)

        snapshot = await _list_snapshot(context)
        if snapshot is None:
            return await call_next(context)
        cache_key = snapshot.key

        # an empty list is a cached result, not a miss (see on_list_tools)
        cached_value = await self._list_resources_cache.get(key=cache_key)
        if cached_value is not None:
            return cached_value

        with snapshot.observe():
            resources: Sequence[Resource] = await call_next(context)
        if snapshot.changed:
            return resources

        # Turn any subclass of Resource into a Resource
        cacheable_resources = [
            _to_base_model(resource, Resource) for resource in resources
        ]

        await self._list_resources_cache.put(
            key=cache_key,
            value=cacheable_resources,
            ttl=self._list_resources_settings.get("ttl", FIVE_MINUTES_IN_SECONDS),
        )

        return cacheable_resources

    @override
    async def on_list_prompts(
        self,
        context: MiddlewareContext[mcp_types.ListPromptsRequest],
        call_next: CallNext[mcp_types.ListPromptsRequest, Sequence[Prompt]],
    ) -> Sequence[Prompt]:
        """List prompts from the cache, if caching is enabled, and the result is in the cache. Otherwise,
        call the next middleware and store the result in the cache if caching is enabled."""
        if self._list_prompts_settings.get("enabled") is False or reading_catalog.get():
            return await call_next(context)

        snapshot = await _list_snapshot(context)
        if snapshot is None:
            return await call_next(context)
        cache_key = snapshot.key

        # an empty list is a cached result, not a miss (see on_list_tools)
        cached_value = await self._list_prompts_cache.get(key=cache_key)
        if cached_value is not None:
            return cached_value

        with snapshot.observe():
            prompts: Sequence[Prompt] = await call_next(context)
        if snapshot.changed:
            return prompts

        # Turn any subclass of Prompt into a Prompt
        cacheable_prompts = [_to_base_model(prompt, Prompt) for prompt in prompts]

        await self._list_prompts_cache.put(
            key=cache_key,
            value=cacheable_prompts,
            ttl=self._list_prompts_settings.get("ttl", FIVE_MINUTES_IN_SECONDS),
        )

        return cacheable_prompts

    @override
    async def on_call_tool(
        self,
        context: MiddlewareContext[mcp_types.CallToolRequestParams],
        call_next: CallNext[mcp_types.CallToolRequestParams, ToolResult],
    ) -> ToolResult:
        """Call a tool from the cache, if caching is enabled, and the result is in the cache. Otherwise,
        call the next middleware and store the result in the cache if caching is enabled."""
        called_name = context.message.name
        is_hashed = parse_hashed_backend_name(called_name) is not None
        if (
            self._call_tool_settings.get("enabled") is False
            or not (is_hashed or self._matches_tool_cache_settings(called_name))
            or _is_continuation_leg(context)
        ):
            return await call_next(context)

        resolved = await _tool_producer(context)
        if resolved is None:
            return await call_next(context)
        producer, listed_name = resolved

        # App interfaces call tools by hashed name; the settings name them as
        # the server lists them.
        if not self._matches_tool_cache_settings(called_name, listed_name):
            return await call_next(context)

        cache_key: str = _make_call_tool_cache_key(
            msg=context.message,
            auth_key=_get_auth_partition_key(),
            modern_protocol=(
                context.fastmcp_context is not None
                and context.fastmcp_context._is_modern_protocol()
            ),
        )

        cached_value = await self._call_tool_cache.get(key=cache_key)
        if cached_value is not None and _same_producer(cached_value.producer, producer):
            return cached_value.unwrap()

        tool_result: ToolResult = await call_next(context)

        # Never cache a multi-round-trip ask (SEP-2322). An
        # InputRequiredToolResult is a request for client input on this leg, not
        # a stable answer; caching it would replay a stale question to later
        # callers and bypass the tool's own per-round logic. Return it straight
        # through without storing.
        if isinstance(tool_result, InputRequiredToolResult):
            return tool_result

        # A task-augmented call returns a CreateTaskResult (the tasks extension)
        # up through this middleware — an acknowledgement that the work was
        # enqueued, not a cacheable answer, and without a ToolResult's
        # content/structured_content. Pass any non-ToolResult straight through
        # rather than crash wrapping it (the crash would fire after the task is
        # already enqueued, so a client retry could duplicate side effects).
        if not isinstance(tool_result, ToolResult):
            return tool_result

        # Never cache an error result. A tool that reports failure by returning
        # is_error=True is describing this attempt, not a stable answer — the
        # upstream 503 or bad gateway it is reporting is exactly the kind of
        # thing that clears on retry. Caching it would pin the failure in place
        # for the full TTL and stop the tool from ever being retried.
        if tool_result.is_error:
            return tool_result

        cacheable_tool_result: CacheableToolResult = CacheableToolResult.wrap(
            value=tool_result, producer=producer
        )

        await self._call_tool_cache.put(
            key=cache_key,
            value=cacheable_tool_result,
            ttl=self._call_tool_settings.get("ttl", ONE_HOUR_IN_SECONDS),
        )

        return cacheable_tool_result.unwrap()

    @override
    async def on_read_resource(
        self,
        context: MiddlewareContext[mcp_types.ReadResourceRequestParams],
        call_next: CallNext[mcp_types.ReadResourceRequestParams, ResourceResult],
    ) -> ResourceResult:
        """Read a resource from the cache, if caching is enabled, and the result is in the cache. Otherwise,
        call the next middleware and store the result in the cache if caching is enabled."""
        if self._read_resource_settings.get("enabled") is False:
            return await call_next(context)

        if _is_continuation_leg(context):
            return await call_next(context)

        if (
            context.fastmcp_context is not None
            and context.fastmcp_context.fastmcp._requires_live_resource(
                str(context.message.uri)
            )
        ):
            return await call_next(context)

        cache_key: str = _make_read_resource_cache_key(
            msg=context.message, auth_key=_get_auth_partition_key()
        )
        producer = await _resource_producer(context)
        cached_value = await self._read_resource_cache.get(key=cache_key)
        if cached_value is not None and _same_producer(cached_value.producer, producer):
            return cached_value.unwrap()

        value: ResourceResult = await call_next(context)

        # Never cache a multi-round-trip ask (SEP-2322). An
        # InputRequiredResourceResult is a request for client input on this leg,
        # not a stable answer, and it carries no contents — wrapping it would
        # cache an empty read and the client would never see the question.
        if isinstance(value, InputRequiredResourceResult):
            return value

        cached_value = CacheableResourceResult.wrap(value, producer=producer)

        await self._read_resource_cache.put(
            key=cache_key,
            value=cached_value,
            ttl=self._read_resource_settings.get("ttl", ONE_HOUR_IN_SECONDS),
        )

        return cached_value.unwrap()

    @override
    async def on_get_prompt(
        self,
        context: MiddlewareContext[mcp_types.GetPromptRequestParams],
        call_next: CallNext[mcp_types.GetPromptRequestParams, PromptResult],
    ) -> PromptResult:
        """Get a prompt from the cache, if caching is enabled, and the result is in the cache. Otherwise,
        call the next middleware and store the result in the cache if caching is enabled."""
        if self._get_prompt_settings.get("enabled") is False:
            return await call_next(context)

        if _is_continuation_leg(context):
            return await call_next(context)

        cache_key: str = _make_get_prompt_cache_key(
            msg=context.message, auth_key=_get_auth_partition_key()
        )

        producer = await _prompt_producer(context)
        cached_value = await self._get_prompt_cache.get(key=cache_key)
        if cached_value is not None and _same_producer(cached_value.producer, producer):
            return cached_value.unwrap()

        value: PromptResult = await call_next(context)

        # Never cache a multi-round-trip ask (SEP-2322). An
        # InputRequiredPromptResult is a request for client input on this leg,
        # not a stable answer, and it carries no messages — wrapping it would
        # cache an empty prompt and the client would never see the question.
        if isinstance(value, InputRequiredPromptResult):
            return value

        cached_value = CacheablePromptResult.wrap(value, producer=producer)

        await self._get_prompt_cache.put(
            key=cache_key,
            value=cached_value,
            ttl=self._get_prompt_settings.get("ttl", ONE_HOUR_IN_SECONDS),
        )

        return cached_value.unwrap()

    def _matches_tool_cache_settings(
        self, tool_name: str, listed_name: str | None = None
    ) -> bool:
        """Check if the tool matches the cache settings for tool calls.

        `listed_name` is the name the server lists the tool under, when the
        call used another one.
        """
        names = {tool_name, listed_name}

        if included_tools := self._call_tool_settings.get("included_tools"):
            if names.isdisjoint(included_tools):
                return False

        if excluded_tools := self._call_tool_settings.get("excluded_tools"):
            if not names.isdisjoint(excluded_tools):
                return False

        return True

    def statistics(self) -> ResponseCachingStatistics:
        """Get the statistics for the cache."""
        return ResponseCachingStatistics(
            list_tools=self._stats.statistics.collections.get("tools/list"),
            list_resources=self._stats.statistics.collections.get("resources/list"),
            list_prompts=self._stats.statistics.collections.get("prompts/list"),
            read_resource=self._stats.statistics.collections.get("resources/read"),
            get_prompt=self._stats.statistics.collections.get("prompts/get"),
            call_tool=self._stats.statistics.collections.get("tools/call"),
        )


def _get_arguments_str(arguments: dict[str, Any] | None) -> str:
    """Get a canonical string representation of the arguments."""

    if arguments is None:
        return "null"

    try:
        return json.dumps(
            pydantic_core.to_jsonable_python(arguments, fallback=str),
            ensure_ascii=False,
            separators=(",", ":"),
            sort_keys=True,
            default=str,
        )

    except TypeError:
        return repr(arguments)


def _hash_cache_key(value: str) -> str:
    """Build a fixed-length SHA-256 cache key from request-derived input."""

    return hashlib.sha256(value.encode()).hexdigest()


def _get_auth_partition_key() -> str:
    """Return a stable, hashed identifier for the current access token and
    what it grants.

    Cache entries are partitioned by access token so that responses filtered
    by per-component authorization (e.g. `auth=require_scopes(...)`) are not
    leaked across users with different permissions. The token's client, scopes
    and claims are part of the key too: a verifier that re-checks the token on
    every request, such as introspection, can return fewer scopes for the same
    token string, and a response cached under the old ones must not be served.
    Unauthenticated callers (including STDIO) share a single anonymous partition.
    """

    token = get_access_token()
    if token is None:
        return ANONYMOUS_AUTH_KEY
    grant = [token.token, token.client_id, sorted(token.scopes), token.claims]
    return _hash_cache_key(json.dumps(grant, sort_keys=True, default=str))


@dataclass
class _ListSnapshot:
    key: str
    rules: dict[int, list[dict[str, Any]]]
    changed: bool = False

    def _check(self, context: Context, rules: list[dict[str, Any]]) -> None:
        if self.rules.get(id(context.fastmcp)) != rules:
            self.changed = True

    @contextmanager
    def observe(self) -> Generator[None, None, None]:
        token = _visibility_observers.set((*_visibility_observers.get(), self._check))
        try:
            yield
        finally:
            _visibility_observers.reset(token)


async def _list_snapshot(context: MiddlewareContext[Any]) -> _ListSnapshot | None:
    """Return the cache key for a list request, or None if it can't be cached.

    A list also depends on the caller's session visibility rules, both on this
    server and on every server mounted below it, which keeps rules of its own.
    If any rules can't be read, the list bypasses the cache, so that the normal
    path decides whether a failing mount is skipped or raises.
    """
    auth_key = _get_auth_partition_key()
    if context.fastmcp_context is None:
        return _ListSnapshot(auth_key, {})

    rules: dict[int, list[dict[str, Any]]] = {}
    pending: list[FastMCP] = [context.fastmcp_context.fastmcp]
    while pending:
        server = pending.pop()
        if id(server) in rules:
            continue
        # Rules are read through the server's own context, as its list methods do.
        try:
            async with Context(fastmcp=server) as server_context:
                rules[id(server)] = await get_visibility_rules(server_context)
        except Exception:
            logger.warning(
                "Not caching this list: could not read session visibility rules of %r",
                server.name,
                exc_info=True,
            )
            return None
        for provider in server.providers:
            pending.extend(provider._served_servers())

    key = auth_key
    if any(rules.values()):
        key = _hash_cache_key(
            f"{auth_key}:{json.dumps(list(rules.values()), sort_keys=True)}"
        )
    return _ListSnapshot(key, rules)


def _get_component_version_cache_key(msg: mcp_types.RequestParams) -> str:
    """Return a cache partition for the requested component version."""
    if not msg.meta:
        return DEFAULT_VERSION_CACHE_KEY

    fastmcp_meta = msg.meta.get("fastmcp")
    if not isinstance(fastmcp_meta, Mapping):
        return DEFAULT_VERSION_CACHE_KEY

    version = fastmcp_meta.get("version")
    if version is None:
        return DEFAULT_VERSION_CACHE_KEY

    # Encode the selector as a canonical JSON value so strings and range
    # selectors cannot collide and equivalent selectors share a partition.
    return f"__version__:{_get_arguments_str({'version': version})}"


def _make_call_tool_cache_key(
    msg: mcp_types.CallToolRequestParams,
    auth_key: str = ANONYMOUS_AUTH_KEY,
    modern_protocol: bool = False,
) -> str:
    """Make a cache key for a tool call using protocol era, name, version, and arguments."""

    return _hash_cache_key(
        f"{auth_key}:{modern_protocol}:{_get_component_version_cache_key(msg)}:{msg.name}:"
        f"{_get_arguments_str(msg.arguments)}"
    )


def _make_read_resource_cache_key(
    msg: mcp_types.ReadResourceRequestParams, auth_key: str = ANONYMOUS_AUTH_KEY
) -> str:
    """Make a cache key for a resource read using version and URI."""

    return _hash_cache_key(
        f"{auth_key}:{_get_component_version_cache_key(msg)}:{msg.uri}"
    )


def _make_get_prompt_cache_key(
    msg: mcp_types.GetPromptRequestParams, auth_key: str = ANONYMOUS_AUTH_KEY
) -> str:
    """Make a cache key for a prompt get using name, version, and arguments."""

    return _hash_cache_key(
        f"{auth_key}:{_get_component_version_cache_key(msg)}:{msg.name}:"
        f"{_get_arguments_str(msg.arguments)}"
    )
