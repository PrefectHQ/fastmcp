"""OpenAPIProvider for creating MCP components from OpenAPI specifications."""

from __future__ import annotations

import warnings
from collections import Counter
from collections.abc import AsyncGenerator, Sequence
from contextlib import asynccontextmanager
from typing import Any, Literal, cast

import httpx2
from jsonschema_path import SchemaPath

from fastmcp._warnings import FastMCPDeprecationWarning
from fastmcp.prompts import Prompt
from fastmcp.resources import Resource, ResourceTemplate
from fastmcp.server.providers.base import Provider
from fastmcp.server.providers.openapi.components import (
    ForwardClientHeaders,
    OpenAPIResource,
    OpenAPIResourceTemplate,
    OpenAPITool,
    _extract_mime_type_from_route,
    _slugify,
)
from fastmcp.server.providers.openapi.routing import (
    DEFAULT_ROUTE_MAPPINGS,
    ComponentFn,
    MCPType,
    RouteMap,
    RouteMapFn,
    _determine_route_type,
)
from fastmcp.tools.base import Tool
from fastmcp.utilities.components import FastMCPComponent
from fastmcp.utilities.logging import get_logger
from fastmcp.utilities.openapi import (
    HTTPRoute,
    extract_output_schema_from_responses,
    parse_openapi_to_http_routes,
)
from fastmcp.utilities.openapi.director import RequestDirector
from fastmcp.utilities.versions import VersionSpec, version_sort_key

__all__ = [
    "OpenAPIProvider",
]

logger = get_logger(__name__)

DEFAULT_TIMEOUT: float = 30.0


def _is_legacy_httpx_client(client: object) -> bool:
    """Detect a legacy httpx client without importing the legacy package."""
    return any(
        cls.__module__.partition(".")[0] == "httpx" and cls.__name__ == "AsyncClient"
        for cls in type(client).__mro__
    )


class OpenAPIProvider(Provider):
    """Provider that creates MCP components from an OpenAPI specification.

    Components are created eagerly during initialization by parsing the OpenAPI
    spec. Each component makes HTTP calls to the described API endpoints.

    Example:
        ```python
        from fastmcp import FastMCP
        from fastmcp.server.providers.openapi import OpenAPIProvider
        import httpx2

        client = httpx2.AsyncClient(base_url="https://api.example.com")
        provider = OpenAPIProvider(openapi_spec=spec, client=client)

        mcp = FastMCP("API Server")
        mcp.add_provider(provider)
        ```
    """

    def __init__(
        self,
        openapi_spec: dict[str, Any],
        client: httpx2.AsyncClient | None = None,
        *,
        route_maps: list[RouteMap] | None = None,
        route_map_fn: RouteMapFn | None = None,
        mcp_component_fn: ComponentFn | None = None,
        mcp_names: dict[str, str] | None = None,
        tags: set[str] | None = None,
        validate_output: bool = True,
        forward_client_headers: ForwardClientHeaders = True,
        allow_path_slashes: bool = False,
    ):
        """Initialize provider by parsing OpenAPI spec and creating components.

        Args:
            openapi_spec: OpenAPI schema as a dictionary
            client: Optional httpx2 AsyncClient for making HTTP requests.
                If not provided, a default client is created using the first
                server URL from the OpenAPI spec with a 30-second timeout.
                To customize timeout or other settings, pass your own client.
                Legacy httpx clients are temporarily accepted with a deprecation
                warning.
            route_maps: Optional list of RouteMap objects defining route mappings
            route_map_fn: Optional callable for advanced route type mapping
            mcp_component_fn: Optional callable for component customization
            mcp_names: Optional dictionary mapping operationId to component names
            tags: Optional set of tags to add to all components
            validate_output: If True (default), tools use the output schema
                extracted from the OpenAPI spec for response validation. If
                False, a permissive schema is used instead, allowing any
                response structure while still returning structured JSON.
            forward_client_headers: Which headers of the incoming MCP request
                are forwarded to the API when the outgoing request does not
                set them. True (default) forwards all but credential,
                connection and MCP transport headers; False forwards none; a
                collection of names forwards only those.
            allow_path_slashes: Whether path parameter values may contain slashes.
                False (default) rejects them. Many servers decode %2F before
                routing, so a value like "1/admin" could reach an endpoint the
                spec doesn't declare. Set True for APIs that need slashes in path
                values, such as GitLab project paths.
        """
        super().__init__()

        self._owns_client = client is None
        if client is None:
            client = self._create_default_client(openapi_spec)
        elif _is_legacy_httpx_client(client):
            warnings.warn(
                "Passing an httpx.AsyncClient to OpenAPIProvider is deprecated "
                "and will be removed in a future release. Pass an "
                "httpx2.AsyncClient instead.",
                FastMCPDeprecationWarning,
                stacklevel=2,
            )
        self._client = client
        self._mcp_component_fn = mcp_component_fn
        self._validate_output = validate_output
        self._forward_client_headers = forward_client_headers

        # Keep track of names to detect collisions
        self._used_names: dict[str, Counter[str]] = {
            "tool": Counter(),
            "resource": Counter(),
            "resource_template": Counter(),
            "prompt": Counter(),
        }

        # Pre-created component storage
        self._tools: dict[str, OpenAPITool] = {}
        self._resources: dict[str, OpenAPIResource] = {}
        self._templates: dict[str, OpenAPIResourceTemplate] = {}

        # Create openapi-core Spec and RequestDirector
        try:
            self._spec = SchemaPath.from_dict(cast(Any, openapi_spec))
            self._director = RequestDirector(
                self._spec, allow_path_slashes=allow_path_slashes
            )
        except Exception as e:
            logger.exception("Failed to initialize RequestDirector")
            raise ValueError(f"Invalid OpenAPI specification: {e}") from e

        http_routes = parse_openapi_to_http_routes(openapi_spec)

        # Process routes
        route_maps = (route_maps or []) + DEFAULT_ROUTE_MAPPINGS
        for route in http_routes:
            route_map = _determine_route_type(route, route_maps)
            route_type = route_map.mcp_type

            if route_map_fn is not None:
                try:
                    result = route_map_fn(route, route_type)
                    if result is not None:
                        route_type = result
                        logger.debug(
                            f"Route {route.method} {route.path} mapping customized: "
                            f"type={route_type.name}"
                        )
                except Exception as e:
                    logger.warning(
                        f"Error in route_map_fn for {route.method} {route.path}: {e}. "
                        f"Using default values."
                    )

            component_name = self._generate_default_name(route, mcp_names)
            route_tags = set(route.tags) | route_map.mcp_tags | (tags or set())

            if route_type == MCPType.TOOL:
                self._create_openapi_tool(route, component_name, tags=route_tags)
            elif route_type == MCPType.RESOURCE:
                self._create_openapi_resource(route, component_name, tags=route_tags)
            elif route_type == MCPType.RESOURCE_TEMPLATE:
                self._create_openapi_template(route, component_name, tags=route_tags)
            elif route_type == MCPType.EXCLUDE:
                logger.debug(f"Excluding route: {route.method} {route.path}")

        logger.debug(f"Created OpenAPIProvider with {len(http_routes)} routes")

    @classmethod
    def _create_default_client(cls, openapi_spec: dict[str, Any]) -> httpx2.AsyncClient:
        """Create a default httpx client from the OpenAPI spec's server URL."""
        servers = openapi_spec.get("servers", [])
        if not servers or not servers[0].get("url"):
            raise ValueError(
                "No server URL found in OpenAPI spec. Either add a 'servers' "
                "entry to the spec or provide an httpx2.AsyncClient explicitly."
            )
        base_url = servers[0]["url"]
        variables = servers[0].get("variables", {})
        for name, var in variables.items():
            base_url = base_url.replace(f"{{{name}}}", var.get("default", ""))
        return httpx2.AsyncClient(base_url=base_url, timeout=DEFAULT_TIMEOUT)

    @asynccontextmanager
    async def lifespan(self) -> AsyncGenerator[None, None]:
        """Manage the lifecycle of the auto-created httpx client.

        A closed httpx client cannot be reopened, so each lifespan after the
        first gets a fresh default client.
        """
        if not self._owns_client:
            yield
            return
        if self._client.is_closed:
            self._replace_client(
                httpx2.AsyncClient(
                    base_url=self._client.base_url, timeout=self._client.timeout
                )
            )
        async with self._client:
            yield

    def _replace_client(self, client: httpx2.AsyncClient) -> None:
        """Point the provider and its components at a new client."""
        self._client = client
        for component in (
            *self._tools.values(),
            *self._resources.values(),
            *self._templates.values(),
        ):
            component._client = client

    def _generate_default_name(
        self, route: HTTPRoute, mcp_names_map: dict[str, str] | None = None
    ) -> str:
        """Generate a default name from the route."""
        mcp_names_map = mcp_names_map or {}

        if route.operation_id:
            if route.operation_id in mcp_names_map:
                name = mcp_names_map[route.operation_id]
            else:
                name = route.operation_id.split("__")[0]
        else:
            name = route.summary or f"{route.method}_{route.path}"

        name = _slugify(name)
        if not name:
            # Nothing usable survived slugging, e.g. a summary with no ASCII letters
            name = _slugify(f"{route.method}_{route.path}")

        if len(name) > 56:
            name = name[:56]

        return name

    def _get_unique_name(
        self,
        name: str,
        component_type: Literal["tool", "resource", "resource_template", "prompt"],
    ) -> str:
        """Ensure the name is unique by appending numbers if needed."""
        used_names = self._used_names[component_type]
        used_names[name] += 1
        if used_names[name] == 1:
            return name

        # Skip suffixed names that are already taken, such as an operation
        # whose own name is `name_2`, and reserve the one we hand out.
        new_name = f"{name}_{used_names[name]}"
        while new_name in used_names:
            used_names[name] += 1
            new_name = f"{name}_{used_names[name]}"
        used_names[new_name] += 1
        logger.debug(
            f"Name collision: '{name}' exists as {component_type}. Using '{new_name}'."
        )
        return new_name

    def _create_openapi_tool(
        self,
        route: HTTPRoute,
        name: str,
        tags: set[str],
    ) -> None:
        """Create and register an OpenAPITool."""
        combined_schema = route.flat_param_schema
        responses = route.responses
        if not self._validate_output and responses:
            # The parser keeps the primary response first. With validation
            # disabled, retain its existing wrapping behavior (and the
            # schema-free behavior of operations with a bodiless success).
            primary_status = next(iter(responses))
            responses = {
                status: response
                for status, response in responses.items()
                if status == primary_status or not response.content_schema
            }
        output_schema = extract_output_schema_from_responses(
            responses,
            route.response_schemas,
            route.openapi_version,
        )

        if not self._validate_output and output_schema is not None:
            # Use a permissive schema that accepts any object, preserving
            # the wrap-result flag so non-object responses still get wrapped.
            # For wrapped results the permissive schema must keep the wrapper
            # shape: the client unwraps `result` and validates it against
            # properties.result, so a missing entry breaks result.data.
            permissive: dict[str, Any] = {
                "type": "object",
                "additionalProperties": True,
            }
            if output_schema.get("x-fastmcp-wrap-result"):
                permissive["x-fastmcp-wrap-result"] = True
                permissive["properties"] = {"result": {}}
            output_schema = permissive

        tool_name = self._get_unique_name(name, "tool")
        base_description = (
            route.description
            or route.summary
            or f"Executes {route.method} {route.path}"
        )

        tool = OpenAPITool(
            client=self._client,
            route=route,
            director=self._director,
            name=tool_name,
            description=base_description,
            parameters=combined_schema,
            output_schema=output_schema,
            tags=set(route.tags or []) | tags,
            forward_client_headers=self._forward_client_headers,
        )

        if self._mcp_component_fn is not None:
            try:
                self._mcp_component_fn(route, tool)
                logger.debug(f"Tool {tool_name} customized by component_fn")
            except Exception as e:
                logger.warning(f"Error in component_fn for tool {tool_name}: {e}")

        self._tools[tool.name] = tool

    def _create_openapi_resource(
        self,
        route: HTTPRoute,
        name: str,
        tags: set[str],
    ) -> None:
        """Create and register an OpenAPIResource."""
        resource_name = self._get_unique_name(name, "resource")
        resource_uri = f"resource://{resource_name}"
        base_description = (
            route.description or route.summary or f"Represents {route.path}"
        )

        resource = OpenAPIResource(
            client=self._client,
            route=route,
            director=self._director,
            uri=resource_uri,
            name=resource_name,
            description=base_description,
            mime_type=_extract_mime_type_from_route(route),
            tags=set(route.tags or []) | tags,
            forward_client_headers=self._forward_client_headers,
        )
        resource._inferred_mime_type = resource.mime_type

        if self._mcp_component_fn is not None:
            try:
                self._mcp_component_fn(route, resource)
                logger.debug(f"Resource {resource_uri} customized by component_fn")
            except Exception as e:
                logger.warning(
                    f"Error in component_fn for resource {resource_uri}: {e}"
                )

        self._resources[str(resource.uri)] = resource

    def _create_openapi_template(
        self,
        route: HTTPRoute,
        name: str,
        tags: set[str],
    ) -> None:
        """Create and register an OpenAPIResourceTemplate."""
        template_name = self._get_unique_name(name, "resource_template")

        path_params = sorted(p.name for p in route.parameters if p.location == "path")
        uri_template_str = f"resource://{template_name}"
        if path_params:
            uri_template_str += "/" + "/".join(f"{{{p}}}" for p in path_params)

        base_description = (
            route.description or route.summary or f"Template for {route.path}"
        )

        template_params_schema = {
            "type": "object",
            "properties": {
                p.name: {
                    **(p.schema_.copy() if isinstance(p.schema_, dict) else {}),
                    **(
                        {"description": p.description}
                        if p.description
                        and not (
                            isinstance(p.schema_, dict) and "description" in p.schema_
                        )
                        else {}
                    ),
                }
                for p in route.parameters
                if p.location == "path"
            },
            "required": [
                p.name for p in route.parameters if p.location == "path" and p.required
            ],
        }

        template = OpenAPIResourceTemplate(
            client=self._client,
            route=route,
            director=self._director,
            uri_template=uri_template_str,
            name=template_name,
            description=base_description,
            parameters=template_params_schema,
            tags=set(route.tags or []) | tags,
            mime_type=_extract_mime_type_from_route(route),
            forward_client_headers=self._forward_client_headers,
        )
        template._inferred_mime_type = template.mime_type

        if self._mcp_component_fn is not None:
            try:
                self._mcp_component_fn(route, template)
                logger.debug(f"Template {uri_template_str} customized by component_fn")
            except Exception as e:
                logger.warning(
                    f"Error in component_fn for template {uri_template_str}: {e}"
                )

        self._templates[template.uri_template] = template

    # -------------------------------------------------------------------------
    # Provider interface
    # -------------------------------------------------------------------------

    async def _list_tools(self) -> Sequence[Tool]:
        """Return all tools created from the OpenAPI spec."""
        return list(self._tools.values())

    async def _get_tool(
        self, name: str, version: VersionSpec | None = None
    ) -> Tool | None:
        """Get a tool by name."""
        tool = self._tools.get(name)
        if tool is None:
            return None
        if version is not None and not version.matches(tool.version):
            return None
        return tool

    async def _list_resources(self) -> Sequence[Resource]:
        """Return all resources created from the OpenAPI spec."""
        return list(self._resources.values())

    async def _get_resource(
        self, uri: str, version: VersionSpec | None = None
    ) -> Resource | None:
        """Get a resource by URI."""
        resource = self._resources.get(uri)
        if resource is None:
            return None
        if version is not None and not version.matches(resource.version):
            return None
        return resource

    async def _list_resource_templates(self) -> Sequence[ResourceTemplate]:
        """Return all resource templates created from the OpenAPI spec."""
        return list(self._templates.values())

    async def _get_resource_template(
        self, uri: str, version: VersionSpec | None = None
    ) -> ResourceTemplate | None:
        """Get a resource template that matches the given URI."""
        matching = [t for t in self._templates.values() if t.matches(uri) is not None]
        if not matching:
            return None
        if version is not None:
            matching = [t for t in matching if version.matches(t.version)]
        if not matching:
            return None
        return max(matching, key=version_sort_key)

    async def _list_prompts(self) -> Sequence[Prompt]:
        """Return empty list - OpenAPI doesn't create prompts."""
        return []

    async def get_tasks(self) -> Sequence[FastMCPComponent]:
        """Return empty list - OpenAPI components don't support tasks."""
        return []
