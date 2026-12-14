"""Namespace transform for prefixing component names."""

from __future__ import annotations

import re
from collections.abc import Sequence
from typing import TYPE_CHECKING, Any

import mcp_types

from fastmcp.server.transforms import (
    GetPromptNext,
    GetResourceNext,
    GetResourceTemplateNext,
    GetToolNext,
    Transform,
)
from fastmcp.tools.base import InputRequiredToolResult, ToolResult
from fastmcp.utilities.versions import VersionSpec

if TYPE_CHECKING:
    from fastmcp.prompts.base import Prompt, PromptResult
    from fastmcp.resources.base import Resource
    from fastmcp.resources.template import ResourceTemplate
    from fastmcp.tools.base import Tool

# Pattern for matching URIs: protocol://path
_URI_PATTERN = re.compile(r"^([^:]+://)(.*?)$")

# Prefab renderer URIs are synthesized on demand instead of being registered as
# resources, so they are never namespaced. A proxied backend synthesizes its own
# renderer, which stays unreachable under a namespace.
_PREFAB_RENDERER_URIS = (
    "ui://prefab/renderer.html",
    "ui://prefab/renderer/",
    "ui://prefab/tool/",
)


class Namespace(Transform):
    """Prefixes component names with a namespace.

    - Tools: name → namespace_name
    - Prompts: name → namespace_name
    - Resources: protocol://path → protocol://namespace/path
    - Resource Templates: same as resources
    - Tool UI resource URIs: same as resources, except Prefab renderers

    Example:
        ```python
        transform = Namespace("math")
        # Tool "add" becomes "math_add"
        # Resource "file://data.txt" becomes "file://math/data.txt"
        ```
    """

    def __init__(self, prefix: str) -> None:
        """Initialize Namespace transform.

        Args:
            prefix: The namespace prefix to apply.
        """
        self._prefix = prefix
        self._name_prefix = f"{prefix}_"

    def __repr__(self) -> str:
        return f"Namespace({self._prefix!r})"

    # -------------------------------------------------------------------------
    # Name transformation helpers
    # -------------------------------------------------------------------------

    def _transform_name(self, name: str) -> str:
        """Apply namespace prefix to a name."""
        return f"{self._name_prefix}{name}"

    def _reverse_name(self, name: str) -> str | None:
        """Remove namespace prefix from a name, or None if no match."""
        if name.startswith(self._name_prefix):
            return name[len(self._name_prefix) :]
        return None

    # -------------------------------------------------------------------------
    # URI transformation helpers
    # -------------------------------------------------------------------------

    def _transform_uri(self, uri: str) -> str:
        """Apply namespace to a URI: protocol://path → protocol://namespace/path."""
        match = _URI_PATTERN.match(uri)
        if match:
            protocol, path = match.groups()
            return f"{protocol}{self._prefix}/{path}"
        return uri

    def _reverse_uri(self, uri: str) -> str | None:
        """Remove namespace from a URI, or None if no match."""
        match = _URI_PATTERN.match(uri)
        if match:
            protocol, path = match.groups()
            prefix = f"{self._prefix}/"
            if path.startswith(prefix):
                return f"{protocol}{path[len(prefix) :]}"
            return None
        # No protocol://path to namespace, so _transform_uri left this URI
        # alone and it is listed unprefixed. Reverse it to itself to match.
        return uri

    def _transform_ui_uri(self, uri: object) -> object:
        """Namespace a tool's reference to a UI resource, if it is one."""
        if (
            isinstance(uri, str)
            and uri.startswith("ui://")
            and not uri.startswith(_PREFAB_RENDERER_URIS)
        ):
            return self._transform_uri(uri)
        return uri

    def _transform_tool(self, tool: Tool, name: str) -> Tool:
        """Project a tool into this namespace."""
        update: dict[str, Any] = {"name": name}
        if tool.meta:
            # Build new dicts: the source tool shares these with the copy.
            meta = dict(tool.meta)
            if "ui/resourceUri" in meta:
                meta["ui/resourceUri"] = self._transform_ui_uri(meta["ui/resourceUri"])
            ui = meta.get("ui")
            if isinstance(ui, dict) and "resourceUri" in ui:
                meta["ui"] = {
                    **ui,
                    "resourceUri": self._transform_ui_uri(ui["resourceUri"]),
                }
            update["meta"] = meta
        return tool.model_copy(update=update)._with_result_transform(
            self._transform_tool_result
        )

    def _transform_tool_result(self, result: ToolResult) -> ToolResult:
        """Project resource links returned by a tool into this namespace."""
        if isinstance(result, InputRequiredToolResult):
            return result

        content = [
            mcp_types.ResourceLink.model_validate(
                {
                    **block.model_dump(mode="python", by_alias=True),
                    "uri": self._transform_uri(str(block.uri)),
                }
            )
            if isinstance(block, mcp_types.ResourceLink)
            else block
            for block in result.content
        ]
        if content == result.content:
            return result

        # Copy rather than rebuild so the result keeps its concrete type (a
        # proxied `RawStructuredToolResult` may carry non-object structured
        # content) and any preserved wire result.
        return result.model_copy(update={"content": content})

    def _transform_prompt_result(self, result: PromptResult) -> PromptResult:
        """Project resource links returned by a prompt into this namespace."""
        messages = [
            message.model_copy(
                update={
                    "content": message.content.model_copy(
                        update={"uri": self._transform_uri(str(message.content.uri))}
                    )
                }
            )
            if isinstance(message.content, mcp_types.ResourceLink)
            else message
            for message in result.messages
        ]
        if messages == result.messages:
            return result
        return result.model_copy(update={"messages": messages})

    # -------------------------------------------------------------------------
    # Tools
    # -------------------------------------------------------------------------

    async def list_tools(self, tools: Sequence[Tool]) -> Sequence[Tool]:
        """Prefix tool names and UI resource URIs with namespace."""
        return [self._transform_tool(t, self._transform_name(t.name)) for t in tools]

    async def get_tool(
        self, name: str, call_next: GetToolNext, *, version: VersionSpec | None = None
    ) -> Tool | None:
        """Get tool by namespaced name."""
        original = self._reverse_name(name)
        if original is None:
            return None
        tool = await call_next(original, version=version)
        if tool:
            return self._transform_tool(tool, name)
        return None

    # -------------------------------------------------------------------------
    # Resources
    # -------------------------------------------------------------------------

    async def list_resources(self, resources: Sequence[Resource]) -> Sequence[Resource]:
        """Add namespace path segment to resource URIs."""
        return [
            r.model_copy(update={"uri": self._transform_uri(str(r.uri))})
            for r in resources
        ]

    async def get_resource(
        self,
        uri: str,
        call_next: GetResourceNext,
        *,
        version: VersionSpec | None = None,
    ) -> Resource | None:
        """Get resource by namespaced URI."""
        original = self._reverse_uri(uri)
        if original is None:
            return None
        resource = await call_next(original, version=version)
        if resource:
            return resource.model_copy(update={"uri": uri})
        return None

    # -------------------------------------------------------------------------
    # Resource Templates
    # -------------------------------------------------------------------------

    async def list_resource_templates(
        self, templates: Sequence[ResourceTemplate]
    ) -> Sequence[ResourceTemplate]:
        """Add namespace path segment to template URIs."""
        return [
            t.model_copy(update={"uri_template": self._transform_uri(t.uri_template)})
            for t in templates
        ]

    async def get_resource_template(
        self,
        uri: str,
        call_next: GetResourceTemplateNext,
        *,
        version: VersionSpec | None = None,
    ) -> ResourceTemplate | None:
        """Get resource template by namespaced URI."""
        original = self._reverse_uri(uri)
        if original is None:
            return None
        template = await call_next(original, version=version)
        if template:
            return template.model_copy(
                update={"uri_template": self._transform_uri(template.uri_template)}
            )
        return None

    # -------------------------------------------------------------------------
    # Prompts
    # -------------------------------------------------------------------------

    async def list_prompts(self, prompts: Sequence[Prompt]) -> Sequence[Prompt]:
        """Prefix prompt names with namespace."""
        return [
            p.model_copy(
                update={"name": self._transform_name(p.name)}
            )._with_result_transform(self._transform_prompt_result)
            for p in prompts
        ]

    async def get_prompt(
        self, name: str, call_next: GetPromptNext, *, version: VersionSpec | None = None
    ) -> Prompt | None:
        """Get prompt by namespaced name."""
        original = self._reverse_name(name)
        if original is None:
            return None
        prompt = await call_next(original, version=version)
        if prompt:
            return prompt.model_copy(update={"name": name})._with_result_transform(
                self._transform_prompt_result
            )
        return None
