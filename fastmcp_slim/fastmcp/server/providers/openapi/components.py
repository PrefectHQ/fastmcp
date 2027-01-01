"""OpenAPI component classes: Tool, Resource, and ResourceTemplate."""

from __future__ import annotations

import base64
import json
import logging
import re
from collections.abc import Collection, Iterator
from decimal import Decimal, InvalidOperation
from typing import TYPE_CHECKING, Any

import httpx2
from jsonschema import Draft202012Validator
from jsonschema.exceptions import ValidationError as JSONSchemaValidationError
from jsonschema.validators import extend
from mcp_types import (
    AudioContent,
    BlobResourceContents,
    EmbeddedResource,
    ImageContent,
    ToolAnnotations,
)
from pydantic import BaseModel
from pydantic.networks import AnyUrl

from fastmcp.exceptions import ValidationError
from fastmcp.resources import (
    Resource,
    ResourceContent,
    ResourceResult,
    ResourceTemplate,
)
from fastmcp.resources.template import template_param_key
from fastmcp.server.dependencies import get_http_headers
from fastmcp.tools.base import Tool, ToolResult
from fastmcp.tools.function_tool import _strict_input_validation
from fastmcp.utilities.exceptions import is_request_error, is_timeout_error
from fastmcp.utilities.logging import get_logger
from fastmcp.utilities.openapi import HTTPRoute
from fastmcp.utilities.openapi.director import (
    RequestDirector,
    _missing_path_arguments,
    _prepare_parameter_map,
)
from fastmcp.utilities.openapi.schemas import (
    _is_json_media_type,
    _json_body_accepts_extra_properties,
)
from fastmcp.utilities.tasks import TaskConfig

if TYPE_CHECKING:
    from fastmcp.server import Context

_SAFE_HEADERS = frozenset(
    {
        "accept",
        "accept-encoding",
        "accept-language",
        "cache-control",
        "connection",
        "content-length",
        "content-type",
        "host",
        "user-agent",
    }
)


def _redact_headers(headers: httpx2.Headers) -> dict[str, str]:
    return {k: v if k.lower() in _SAFE_HEADERS else "***" for k, v in headers.items()}


ForwardClientHeaders = bool | Collection[str]
"""Which incoming MCP request headers an OpenAPI component forwards.

`True` forwards every header `get_http_headers()` keeps, `False` forwards
none, and a collection forwards only the named headers (case-insensitive).
"""


def _forward_client_headers(
    request: httpx2.Request, forward: ForwardClientHeaders
) -> None:
    """Fill headers the outgoing request does not set from the MCP request.

    MCP transport headers (`mcp-protocol-version`, `mcp-method`, `mcp-name`,
    ...) describe the MCP hop, not the API call, so they are never forwarded.
    """
    if forward is False:
        return
    allowed = None if forward is True else {name.lower() for name in forward}
    for key, value in get_http_headers().items():
        if key.startswith("mcp-"):
            continue
        if allowed is not None and key not in allowed:
            continue
        if key not in request.headers:
            request.headers[key] = value


__all__ = [
    "OpenAPIResource",
    "OpenAPIResourceTemplate",
    "OpenAPITool",
    "_extract_mime_type_from_route",
]

logger = get_logger(__name__)

# Default MIME type when no response content type can be inferred
_DEFAULT_MIME_TYPE = "application/json"
_ERROR_BODY_LIMIT = 1000
_ERROR_BODY_TRUNCATION = "… (truncated)"


def _validate_multiple_of(
    validator: Any, divisor: Any, instance: Any, schema: dict[str, Any]
) -> Iterator[JSONSchemaValidationError]:
    """Validate ``multipleOf`` with exact decimal arithmetic.

    JSON numbers such as 0.29 are decoded as binary floats. Checking their
    remainder directly can reject a value that is an exact decimal multiple,
    for example 0.29 with a divisor of 0.01. Converting each number's shortest
    decimal representation to an integer ratio preserves the JSON-level value
    without relying on the active Decimal precision.
    """
    if not validator.is_type(instance, "number"):
        return

    try:
        value_numerator, value_denominator = Decimal(str(instance)).as_integer_ratio()
        divisor_numerator, divisor_denominator = Decimal(
            str(divisor)
        ).as_integer_ratio()
    except (InvalidOperation, OverflowError, ValueError, ZeroDivisionError):
        # A zero or non-finite divisor is an invalid schema. Report a validation
        # error instead of leaking arithmetic exceptions from request dispatch.
        yield JSONSchemaValidationError(
            f"{instance!r} is not a multiple of {divisor}",
            validator="multipleOf",
            validator_value=divisor,
            instance=instance,
            schema=schema,
        )
        return

    if divisor_numerator == 0 or (value_numerator * divisor_denominator) % (
        value_denominator * divisor_numerator
    ):
        yield JSONSchemaValidationError(
            f"{instance!r} is not a multiple of {divisor}",
            validator="multipleOf",
            validator_value=divisor,
            instance=instance,
            schema=schema,
        )


_OpenAPISchemaValidator = extend(
    Draft202012Validator, validators={"multipleOf": _validate_multiple_of}
)
_openapi_validator_evolve = _OpenAPISchemaValidator.evolve


def _evolve_openapi_validator(validator: Any, **changes: Any) -> Any:
    """Keep the OpenAPI keyword overrides when evolving a 2020-12 schema.

    ``jsonschema`` selects the registered validator for an explicit ``$schema``
    during ``evolve``. That would replace this extended validator with the
    vanilla Draft 2020-12 validator and lose exact decimal ``multipleOf``
    handling. Removing the matching dialect marker from the evolved copy keeps
    the same draft semantics while allowing ``evolve`` to retain this class.
    """
    schema = changes.get("schema", validator.schema)
    if (
        isinstance(schema, dict)
        and schema.get("$schema") == Draft202012Validator.META_SCHEMA["$id"]
    ):
        changes["schema"] = {
            key: value for key, value in schema.items() if key != "$schema"
        }
    return _openapi_validator_evolve(validator, **changes)


_OpenAPISchemaValidator.evolve = _evolve_openapi_validator


def _bounded_error_body(body: str) -> str:
    """Limit upstream error text included in a tool error."""
    if len(body) <= _ERROR_BODY_LIMIT:
        return body
    return body[:_ERROR_BODY_LIMIT] + _ERROR_BODY_TRUNCATION


def _raise_for_status(response: httpx2.Response) -> None:
    """Raise an OpenAPI-formatted error with concise upstream details."""
    if 200 <= response.status_code < 300:
        return

    error_message = f"HTTP error {response.status_code}: {response.reason_phrase}"
    headers = getattr(response, "headers", {})
    if 300 <= response.status_code < 400:
        location = headers.get("location")
        if location:
            error_message += f" - Location: {location}"

    content_type = headers.get("content-type", "").split(";", 1)[0].strip().lower()
    body = getattr(response, "text", "")
    is_html = content_type in {"text/html", "application/xhtml+xml"}
    if body and not is_html:
        try:
            error_data = response.json()
        except (json.JSONDecodeError, ValueError):
            # Some upstreams omit Content-Type, so avoid forwarding obvious HTML.
            if not body.lstrip().lower().startswith(("<!doctype html", "<html")):
                error_message += f" - {_bounded_error_body(body)}"
        else:
            error_message += (
                f" - {_bounded_error_body(json.dumps(error_data, ensure_ascii=False))}"
            )
    raise httpx2.HTTPStatusError(
        error_message, request=response.request, response=response
    )


async def _send_request(
    client: httpx2.AsyncClient,
    request: httpx2.Request,
) -> httpx2.Response:
    """Send a request, preserving native httpx2 transport errors.

    Native `httpx2` transport errors are re-raised unchanged so the server's
    actionable error mapping (for example, timeouts) can recognize them.
    Legacy-httpx clients, still accepted through the deprecation bridge, are
    normalized to `ValueError` with the original error details.
    """
    try:
        return await client.send(request)
    except httpx2.RequestError:
        raise
    except Exception as exc:
        if is_timeout_error(exc):
            raise ValueError(f"HTTP request timed out ({type(exc).__name__})") from exc
        if is_request_error(exc):
            raise ValueError(f"Request error ({type(exc).__name__}): {exc!s}") from exc
        raise


def _extract_mime_type_from_route(route: HTTPRoute) -> str:
    """Extract the primary MIME type from an HTTPRoute's response definitions.

    Looks for the first successful response (2xx) and returns its content type.
    Prefers JSON-compatible types when multiple are available.
    Falls back to "application/json" when no response content type is declared.
    """
    if not route.responses:
        return _DEFAULT_MIME_TYPE

    # Priority order for success status codes
    success_codes = ["200", "201", "202", "204"]

    response_info = None
    for status_code in success_codes:
        if status_code in route.responses:
            response_info = route.responses[status_code]
            break

    # If no explicit success codes, try any 2xx response
    if response_info is None:
        for status_code, resp_info in route.responses.items():
            if status_code.startswith("2"):
                response_info = resp_info
                break

    if response_info is None or not response_info.content_schema:
        return _DEFAULT_MIME_TYPE

    # If there's only one content type, use it directly
    content_types = list(response_info.content_schema.keys())
    if len(content_types) == 1:
        return content_types[0]

    # When multiple types exist, prefer JSON-compatible types
    json_compatible_types = [
        "application/json",
        "application/vnd.api+json",
        "application/hal+json",
        "application/ld+json",
        "text/json",
    ]
    for ct in json_compatible_types:
        if ct in response_info.content_schema:
            return ct

    # Fall back to the first available content type
    return content_types[0]


def _slugify(text: str) -> str:
    """Convert text to a URL-friendly slug format.

    Only contains lowercase letters, uppercase letters, numbers, and underscores.
    """
    if not text:
        return ""

    # Replace spaces and common separators with underscores
    slug = re.sub(r"[\s\-\.]+", "_", text)

    # Remove non-alphanumeric characters except underscores
    slug = re.sub(r"[^a-zA-Z0-9_]", "", slug)

    # Remove multiple consecutive underscores
    slug = re.sub(r"_+", "_", slug)

    # Remove leading/trailing underscores
    slug = slug.strip("_")

    return slug


class OpenAPITool(Tool):
    """Tool implementation for OpenAPI endpoints."""

    task_config: TaskConfig = TaskConfig(mode="forbidden")

    def __init__(
        self,
        client: httpx2.AsyncClient,
        route: HTTPRoute,
        director: RequestDirector,
        name: str,
        description: str,
        parameters: dict[str, Any],
        output_schema: dict[str, Any] | None = None,
        tags: set[str] | None = None,
        annotations: ToolAnnotations | None = None,
        forward_client_headers: ForwardClientHeaders = True,
    ):
        super().__init__(
            name=name,
            description=description,
            parameters=parameters,
            output_schema=output_schema,
            tags=tags or set(),
            annotations=annotations,
        )
        self._client = client
        self._route = route
        self._director = director
        self._forward_client_headers = forward_client_headers

    def __repr__(self) -> str:
        return f"OpenAPITool(name={self.name!r}, method={self._route.method}, path={self._route.path})"

    async def run(self, arguments: dict[str, Any]) -> ToolResult:
        """Execute the HTTP request using RequestDirector."""
        _, parameter_map = _prepare_parameter_map(self._route)
        # The director drops arguments outside its parameter map unless the
        # JSON body accepts extra fields; strict servers reject them instead,
        # using the same key set.
        if _strict_input_validation():
            if not _json_body_accepts_extra_properties(self._route):
                accepted = {*self.parameters.get("properties", {}), *parameter_map}
                if unknown := sorted(arguments.keys() - accepted):
                    raise ValidationError(
                        f"Unknown arguments: {', '.join(unknown)}. "
                        f"Accepted: {', '.join(sorted(accepted)) or 'none'}",
                        log_level=logging.WARNING,
                    )
            # The director dispatches body values verbatim, and the top-level
            # key check above cannot see nested schema constraints, so invalid
            # nested values (wrong type, extra key under
            # ``additionalProperties: false``, missing required property)
            # would otherwise reach the HTTP transport. Validate each body
            # argument against its advertised property schema instead. Refs
            # inside a property schema resolve against the tool schema's
            # ``$defs`` because the validator keeps the full document as its
            # resolution root — the same pattern the director uses for its
            # null-representation check.
            properties = self.parameters.get("properties", {})
            root_validator = _OpenAPISchemaValidator(self.parameters)
            for name in sorted(arguments.keys() & parameter_map.keys()):
                if parameter_map[name].get("location") != "body":
                    continue
                schema = properties.get(name)
                if schema is None:
                    continue
                # A property schema that declares its own ``$id`` is a separate
                # schema resource: refs inside it resolve in the subschema scope,
                # not against the tool schema root. Validate it as its own root
                # document instead of reusing the root resolver.
                validator = (
                    _OpenAPISchemaValidator(schema)
                    if "$id" in schema
                    else root_validator.evolve(schema=schema)
                )
                errors = list(validator.iter_errors(arguments[name]))
                if errors:
                    details = "; ".join(
                        f"{error.json_path}: {error.message}" for error in errors[:3]
                    )
                    raise ValidationError(
                        f"Argument '{name}' does not match its schema: {details}",
                        log_level=logging.WARNING,
                    )
        # Without a path value there is no URL to send. That is the caller's
        # mistake, so report it the way a function tool reports a missing
        # required argument.
        if missing := _missing_path_arguments(self._route, parameter_map, arguments):
            raise ValidationError(
                f"Missing required arguments: {', '.join(missing)}",
                log_level=logging.WARNING,
            )
        # Build the request — errors here are programming/schema issues,
        # not HTTP failures, so we catch them separately.
        try:
            base_url = str(self._client.base_url) or "http://localhost"
            directed_request = self._director.build(
                self._route,
                arguments,
                base_url,
                client_cookies=self._client.cookies,
                client=self._client,
            )

            # Rebuild through the configured client so its default headers are
            # merged with the directed headers taking priority.
            request = self._client.build_request(
                method=directed_request.method,
                url=str(directed_request.url.copy_with(query=None)),
                params=list(directed_request.url.params.multi_items()),
                headers=list(directed_request.headers.raw),
                # read() materializes streaming bodies (multipart files=)
                # that .content would refuse with RequestNotRead; idempotent
                # for plain byte bodies.
                content=directed_request.read(),
            )

            _forward_client_headers(request, self._forward_client_headers)
        except ValidationError:
            raise
        except Exception as e:
            raise ValueError(
                f"Error building request for {self._route.method.upper()} "
                f"{self._route.path}: {type(e).__name__}: {e}"
            ) from e

        # Send the request and process the response. Transport errors from
        # httpx2 are left intact for the server's actionable error mapping.
        logger.debug(
            f"run - sending request; headers: {_redact_headers(request.headers)}"
        )

        response = await _send_request(self._client, request)
        _raise_for_status(response)

        return self._build_result(response)

    def _build_result(self, response: httpx2.Response) -> ToolResult:
        """Convert a successful response into a tool result.

        JSON bodies become structured content. Other bodies are returned as text
        when they are text, and as base64 image, audio, or blob content otherwise.
        """
        wrap_result = bool(
            self.output_schema and self.output_schema.get("x-fastmcp-wrap-result")
        )
        try:
            result = response.json()
        except ValueError:
            # Not JSON: JSONDecodeError, or UnicodeDecodeError for binary bodies.
            pass
        else:
            if not self._is_text_scalar(response, result):
                structured_output, wrapped = self._structure_json(result)
                return ToolResult(
                    structured_content=structured_output,
                    meta={"fastmcp": {"wrap_result": True}} if wrapped else None,
                )

        media_type = _response_media_type(response)
        text = _decode_text_body(response, media_type)
        if text is not None:
            return ToolResult(
                content=text,
                structured_content={"result": text} if wrap_result else None,
            )

        data = base64.b64encode(response.content).decode("ascii")
        mime_type = media_type or "application/octet-stream"
        return ToolResult(
            content=[_binary_content(response, data, mime_type)],
            structured_content={"result": data} if wrap_result else None,
        )

    def _is_text_scalar(self, response: httpx2.Response, result: Any) -> bool:
        """Whether a body that parsed as JSON is really text that looks like it.

        A text body such as `1.10`, `true` or `null` is also a JSON scalar, and
        parsing it changes what the API sent. It stays text when the server
        labels it as text and the operation declares no JSON document. Objects
        and arrays are still parsed, so a JSON body served as `text/plain`
        keeps its structured content.
        """
        if isinstance(result, dict | list) or self.output_schema is not None:
            return False
        media_type = _response_media_type(response)
        return _is_text_media_type(media_type) and not _is_json_media_type(media_type)

    def _structure_json(self, result: Any) -> tuple[dict[str, Any], bool]:
        """Return structured content and whether the client must unwrap it."""
        wrapped = False
        # Handle structured content based on output schema
        if self.output_schema is not None:
            if self.output_schema.get("x-fastmcp-wrap-result"):
                structured_output = {"result": result}
            else:
                structured_output = result
        elif not isinstance(result, dict):
            structured_output = {"result": result}
            wrapped = True
        else:
            structured_output = result

        # Structured content must be a dict for the MCP protocol.
        # Wrap non-dict values that slipped through (e.g. a backend
        # returning an array when the schema declared an object).
        if not isinstance(structured_output, dict):
            structured_output = {"result": structured_output}
        return structured_output, wrapped


# Media types that say nothing about the body; such bodies are checked for text.
_UNTYPED_MEDIA_TYPES = frozenset({"", "application/octet-stream"})

_TEXT_MEDIA_TYPES = frozenset(
    {
        "application/xml",
        "application/yaml",
        "application/x-yaml",
        "application/javascript",
        "application/x-ndjson",
    }
)


def _response_media_type(response: httpx2.Response) -> str:
    return response.headers.get("content-type", "").split(";")[0].strip().lower()


def _is_text_media_type(media_type: str) -> bool:
    """Whether a media type names text content."""
    return (
        media_type.startswith("text/")
        or media_type in _TEXT_MEDIA_TYPES
        or media_type.endswith(("+xml", "+yaml"))
    )


def _decode_text_body(response: httpx2.Response, media_type: str) -> str | None:
    """Return the body as text when it is text, or None when it is binary."""
    if not response.content:
        # An empty body (e.g. 204 labelled application/json) has no bytes to keep.
        return ""
    if _is_text_media_type(media_type):
        try:
            return response.content.decode(response.encoding or "utf-8")
        except (UnicodeDecodeError, LookupError):
            return None
    if media_type in _UNTYPED_MEDIA_TYPES:
        # Files are often served untyped; strict UTF-8 without NUL bytes is text.
        try:
            text = response.content.decode("utf-8")
        except UnicodeDecodeError:
            return None
        return None if "\x00" in text else text
    return None


def _binary_content(
    response: httpx2.Response, data: str, mime_type: str
) -> ImageContent | AudioContent | EmbeddedResource:
    if mime_type.startswith("image/"):
        return ImageContent(type="image", data=data, mime_type=mime_type)
    if mime_type.startswith("audio/"):
        return AudioContent(type="audio", data=data, mime_type=mime_type)
    # Credentials and the query string are dropped: they should not be echoed.
    url = response.request.url.copy_with(
        username=None, password=None, query=None, fragment=None
    )
    uri = str(url)
    return EmbeddedResource(
        type="resource",
        resource=BlobResourceContents(uri=uri, mime_type=mime_type, blob=data),
    )


def _declares_response_media_type(
    route: HTTPRoute, status_code: int, media_type: str
) -> bool:
    """Match a concrete Content-Type against the applicable success response."""
    responses = route.responses
    response = responses.get(str(status_code))
    if response is None:
        response = next(
            (info for code, info in responses.items() if code.lower() == "2xx"),
            responses.get("default"),
        )
    if response is None:
        return False

    # A range in the spec can only match a concrete type/subtype.
    if not re.fullmatch(r"[^\s/*,]+/[^\s/*,]+", media_type):
        return False
    major_type = media_type.partition("/")[0]
    matches = (media_type, f"{major_type}/*", "*/*")
    return any(
        key.partition(";")[0].strip().lower() in matches
        for key in response.content_schema
    )


class _OpenAPIResourceMimeType(BaseModel):
    """Track whether the provider inferred the listing's MIME type."""

    _inferred_mime_type: str | None = None

    def __setattr__(self, name: str, value: Any) -> None:
        super().__setattr__(name, value)
        # A component hook can explicitly pin even the inferred value.
        if name == "mime_type":
            self._inferred_mime_type = None


class OpenAPIResource(_OpenAPIResourceMimeType, Resource):
    """Resource implementation for OpenAPI endpoints."""

    task_config: TaskConfig = TaskConfig(mode="forbidden")

    def __init__(
        self,
        client: httpx2.AsyncClient,
        route: HTTPRoute,
        director: RequestDirector,
        uri: str,
        name: str,
        description: str,
        mime_type: str = "application/json",
        tags: set[str] | None = None,
        arguments: dict[str, Any] | None = None,
        forward_client_headers: ForwardClientHeaders = True,
    ):
        super().__init__(
            uri=AnyUrl(uri),
            name=name,
            description=description,
            mime_type=mime_type,
            tags=tags or set(),
        )
        self._client = client
        self._route = route
        self._director = director
        self._forward_client_headers = forward_client_headers
        self._arguments = dict(arguments or {})

    def __repr__(self) -> str:
        return f"OpenAPIResource(name={self.name!r}, uri={self.uri!r}, path={self._route.path})"

    async def read(self) -> ResourceResult:
        """Fetch the resource data by making an HTTP request."""
        base_url = str(self._client.base_url) or "http://localhost"
        directed_request = self._director.build(
            self._route,
            self._arguments,
            base_url,
            client_cookies=self._client.cookies,
            client=self._client,
        )
        # Build through the configured client so its defaults are applied.
        request = self._client.build_request(
            method=directed_request.method,
            url=str(directed_request.url.copy_with(query=None)),
            params=list(directed_request.url.params.multi_items()),
            headers=list(directed_request.headers.raw),
            # read() materializes streaming bodies (multipart files=)
            # that .content would refuse with RequestNotRead; idempotent
            # for plain byte bodies.
            content=directed_request.read(),
        )
        _forward_client_headers(request, self._forward_client_headers)

        # Transport errors from httpx2 are left intact for the server's
        # actionable error mapping.
        response = await _send_request(self._client, request)
        _raise_for_status(response)

        content_type = response.headers.get("content-type", "").lower()
        media_type = content_type.split(";")[0].strip()

        # RFC 6839: a "+json" suffix marks a JSON media type
        if media_type == "application/json" or media_type.endswith("+json"):
            # FastAPI can send a JSON content type on an empty 204 response.
            if response.status_code == 204 and not response.content:
                text = ""
            else:
                text = json.dumps(response.json())
            return ResourceResult(
                contents=[ResourceContent(content=text, mime_type=media_type)]
            )

        mime_type = self.mime_type
        if (
            media_type
            and self.mime_type == self._inferred_mime_type
            and media_type != self.mime_type.partition(";")[0].strip().lower()
            and _declares_response_media_type(
                self._route, response.status_code, media_type
            )
        ):
            mime_type = media_type

        if any(ct in content_type for ct in ["text/", "application/xml"]):
            return ResourceResult(
                contents=[ResourceContent(content=response.text, mime_type=mime_type)]
            )
        else:
            # The other types an OpenAPI tool returns as text. Images stay binary,
            # including SVG.
            text = None
            if _is_text_media_type(media_type) and not media_type.startswith("image/"):
                text = _decode_text_body(response, media_type)
            return ResourceResult(
                contents=[
                    ResourceContent(
                        content=response.content if text is None else text,
                        mime_type=mime_type,
                    )
                ]
            )


def _path_argument_name(route: HTTPRoute, parameter_name: str) -> str:
    for argument_name, mapping in route.parameter_map.items():
        if mapping["location"] == "path" and mapping["openapi_name"] == parameter_name:
            return argument_name
    return parameter_name


class OpenAPIResourceTemplate(_OpenAPIResourceMimeType, ResourceTemplate):
    """Resource template implementation for OpenAPI endpoints."""

    task_config: TaskConfig = TaskConfig(mode="forbidden")

    def __init__(
        self,
        client: httpx2.AsyncClient,
        route: HTTPRoute,
        director: RequestDirector,
        uri_template: str,
        name: str,
        description: str,
        parameters: dict[str, Any],
        tags: set[str] | None = None,
        mime_type: str = _DEFAULT_MIME_TYPE,
        forward_client_headers: ForwardClientHeaders = True,
    ):
        super().__init__(
            uri_template=uri_template,
            name=name,
            description=description,
            parameters=parameters,
            tags=tags or set(),
            mime_type=mime_type,
        )
        self._client = client
        self._route = route
        self._director = director
        self._forward_client_headers = forward_client_headers

    def __repr__(self) -> str:
        return f"OpenAPIResourceTemplate(name={self.name!r}, uri_template={self.uri_template!r}, path={self._route.path})"

    async def create_resource(
        self,
        uri: str,
        params: dict[str, Any],
        context: Context | None = None,
    ) -> Resource:
        """Create a resource with the given parameters."""
        uri_parts = [f"{key}={value}" for key, value in params.items()]
        arguments = {}
        for parameter in self._route.parameters:
            if parameter.location != "path":
                continue
            argument_name = _path_argument_name(self._route, parameter.name)
            if parameter.name in params:
                arguments[argument_name] = params[parameter.name]
                continue
            # The matcher keys params by the sanitized group name; try that
            # for parameter names the URI grammar allows but Python does not
            # (e.g. `{$top}` matches as `_top`).
            normalized_name = template_param_key(parameter.name)
            if normalized_name in params:
                arguments[argument_name] = params[normalized_name]

        resource = OpenAPIResource(
            client=self._client,
            route=self._route,
            director=self._director,
            uri=uri,
            name=f"{self.name}-{'-'.join(uri_parts)}",
            description=self.description or f"Resource for {self._route.path}",
            mime_type=self.mime_type,
            tags=set(self._route.tags or []),
            arguments=arguments,
            forward_client_headers=self._forward_client_headers,
        )
        resource._inferred_mime_type = self._inferred_mime_type
        return resource
