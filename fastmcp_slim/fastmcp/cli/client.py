"""Client-side CLI commands for querying and invoking MCP servers."""

import difflib
import hashlib
import json
import math
import shlex
import sys
import warnings
from pathlib import Path
from typing import Annotated, Any, Literal
from urllib.parse import urlsplit, urlunsplit

import cyclopts
import mcp_types
from cryptography.fernet import Fernet
from key_value.aio.stores.filetree import (
    FileTreeStore,
    FileTreeV1CollectionSanitizationStrategy,
    FileTreeV1KeySanitizationStrategy,
)
from key_value.aio.wrappers.encryption import FernetEncryptionWrapper
from rich.console import Console
from rich.markup import escape as escape_rich_markup

from fastmcp import settings
from fastmcp.cli.discovery import DiscoveredServer, discover_servers, resolve_name
from fastmcp.client.auth.oauth import OAuth
from fastmcp.client.client import CallToolResult, Client
from fastmcp.client.elicitation import ElicitResult
from fastmcp.client.mixins.tools import _wrapped_result_schema
from fastmcp.client.transports.base import ClientTransport
from fastmcp.client.transports.http import StreamableHttpTransport
from fastmcp.client.transports.sse import SSETransport
from fastmcp.client.transports.stdio import NodeStdioTransport, StdioTransport
from fastmcp.skills.client import SkillsClientExtension
from fastmcp.skills.models import MCPSkill
from fastmcp.utilities.json_schema import (
    _MAX_ROOT_REF_HOPS,
    _CannotInline,
    _resolve_local_ref,
    dereference_refs,
)
from fastmcp.utilities.logging import get_logger

logger = get_logger("cli.client")
console = Console()

_MEMORY_TOKEN_WARNING = r"Using in-memory token storage\b"


# ---------------------------------------------------------------------------
# Server spec resolution
# ---------------------------------------------------------------------------

_JSON_SCHEMA_TYPE_MAP: dict[str, str] = {
    "string": "str",
    "integer": "int",
    "number": "float",
    "boolean": "bool",
    "array": "list",
    "object": "dict",
    "null": "None",
}


def _fastmcp_executable() -> str:
    """Return the ``fastmcp`` entry point installed alongside this interpreter.

    Falls back to a PATH lookup when no sibling exists, e.g. when the
    interpreter is not inside a venv that installed the console script.
    """
    for name in ("fastmcp", "fastmcp.exe"):
        sibling = Path(sys.executable).with_name(name)
        if sibling.is_file():
            return str(sibling)
    return "fastmcp"


def _split_file_object(spec: str) -> tuple[str, str] | None:
    """Split ``file.py:object`` into its path and object name.

    Splitting at the last colon keeps a Windows drive colon in the path.
    """
    file_part, sep, obj = spec.rpartition(":")
    if sep and obj.isidentifier() and file_part.endswith(".py"):
        return file_part, obj
    return None


def resolve_server_spec(
    server_spec: str | None,
    *,
    command: str | None = None,
    transport: str | None = None,
) -> str | dict[str, Any] | ClientTransport:
    """Turn CLI inputs into something ``Client()`` accepts.

    Exactly one of ``server_spec`` or ``command`` should be provided.

    Resolution order for ``server_spec``:
    1. URLs (``http://``, ``https://``) — passed through as-is unless an
       explicit transport is selected. In that case, the selected transport
       is constructed directly; SSE URLs are rewritten to end with ``/sse``
       while preserving their query and fragment.
    2. Existing file paths, strings ending in ``.py``/``.js``/``.json``, or
       ``file.py:object`` naming the server object in a Python file.
    3. Anything else — name-based resolution via ``resolve_name``.

    When ``command`` is provided, the string is shell-split into a
    ``StdioTransport(command, args)``.
    """

    if command is not None and server_spec is not None:
        console.print(
            "[bold red]Error:[/bold red] Cannot use both a server spec and --command"
        )
        sys.exit(1)

    if command is not None:
        return _build_stdio_from_command(command)

    if server_spec is None:
        console.print(
            "[bold red]Error:[/bold red] Provide a server spec or use --command"
        )
        sys.exit(1)

    assert isinstance(server_spec, str)
    spec: str = server_spec

    # 1. URL
    if spec.startswith(("http://", "https://")):
        if transport == "sse":
            parsed = urlsplit(spec)
            path = parsed.path
            if not path.rstrip("/").endswith("/sse"):
                path = f"{path.rstrip('/')}/sse"
            spec = urlunsplit(parsed._replace(path=path))
            return SSETransport(spec)
        if transport == "http":
            return StreamableHttpTransport(spec)
        return spec

    # 2. File path (must be a file, not a directory), or ``file.py:object``.
    if file_object := _split_file_object(spec):
        file_part, obj = file_object
        return StdioTransport(
            command=_fastmcp_executable(),
            args=["run", f"{Path(file_part).resolve()}:{obj}", "--no-banner"],
        )

    path = Path(spec)
    is_file = path.is_file() or (
        not path.is_dir() and spec.endswith((".py", ".js", ".json"))
    )

    if is_file:
        if spec.endswith(".json"):
            return _resolve_json_spec(path)
        if spec.endswith(".py"):
            # Run via `fastmcp run` so scripts don't need mcp.run()
            resolved_path = path.resolve()
            return StdioTransport(
                command=_fastmcp_executable(),
                args=["run", str(resolved_path), "--no-banner"],
            )
        return NodeStdioTransport(script_path=path.resolve())

    # 3. Name-based resolution (bare name or source:name)
    try:
        with warnings.catch_warnings():
            warnings.filterwarnings(
                "ignore",
                message=_MEMORY_TOKEN_WARNING,
                category=UserWarning,
                module=r"fastmcp\.client\.",
            )
            return resolve_name(spec)
    except ValueError as exc:
        console.print(f"[bold red]Error:[/bold red] {escape_rich_markup(str(exc))}")
        sys.exit(1)


def _build_stdio_from_command(command_str: str) -> StdioTransport:
    """Shell-split a command string into a ``StdioTransport``."""
    try:
        parts = shlex.split(command_str)
    except ValueError as exc:
        console.print(
            f"[bold red]Error:[/bold red] Invalid command: {escape_rich_markup(str(exc))}"
        )
        sys.exit(1)

    if not parts:
        console.print("[bold red]Error:[/bold red] Empty --command")
        sys.exit(1)

    return StdioTransport(command=parts[0], args=parts[1:])


def _resolve_json_spec(path: Path) -> str | dict[str, Any]:
    """Disambiguate a ``.json`` server spec."""

    if not path.exists():
        console.print(
            f"[bold red]Error:[/bold red] File not found: [cyan]{escape_rich_markup(str(path))}[/cyan]"
        )
        sys.exit(1)

    try:
        data = json.loads(path.read_text(encoding="utf-8-sig"))
    except json.JSONDecodeError as exc:
        console.print(
            f"[bold red]Error:[/bold red] Invalid JSON in {escape_rich_markup(str(path))}: {exc}"
        )
        sys.exit(1)

    if isinstance(data, dict) and "mcpServers" in data:
        return data

    # Likely a fastmcp.json (MCPServerConfig) — not directly usable as a client target.
    console.print(
        f"[bold red]Error:[/bold red] [cyan]{escape_rich_markup(str(path))}[/cyan] is a FastMCP server config, not an MCPConfig.\n"
        f"Start the server first, then query it:\n\n"
        f"  fastmcp run {escape_rich_markup(str(path))}\n"
        f"  fastmcp list http://localhost:8000/mcp\n"
    )
    sys.exit(1)


def _is_http_target(resolved: str | dict[str, Any] | ClientTransport) -> bool:
    """Return True if the resolved target will use an HTTP-based transport.

    MCPConfig dicts are excluded because ``MCPConfigTransport`` manages
    individual server transports internally and does not support top-level auth.
    """
    if isinstance(resolved, str):
        return resolved.startswith(("http://", "https://"))
    return isinstance(resolved, (StreamableHttpTransport, SSETransport))


async def _terminal_elicitation_handler(
    message: str,
    response_type: type[Any] | None,
    params: Any,
    context: Any,
) -> ElicitResult[dict[str, Any]]:
    """Prompt the user on the terminal for elicitation responses.

    Prints the server's message and prompts for each field in the schema.
    The user can type 'decline' or 'cancel' instead of a value to abort.
    """
    from mcp_types import ElicitRequestFormParams

    console.print(
        f"\n[bold yellow]Server asks:[/bold yellow] {_sanitize_untrusted_text(message)}"
    )

    if not isinstance(params, ElicitRequestFormParams):
        answer = console.input(
            "[dim](press Enter to accept, or type 'decline'):[/dim] "
        )
        if answer.strip().lower() == "decline":
            return ElicitResult(action="decline")
        if answer.strip().lower() == "cancel":
            return ElicitResult(action="cancel")
        return ElicitResult(action="accept", content={})

    schema = params.requested_schema
    properties = schema.get("properties", {})
    required = set(schema.get("required", []))

    if not properties:
        answer = console.input(
            "[dim](press Enter to accept, or type 'decline'):[/dim] "
        )
        if answer.strip().lower() == "decline":
            return ElicitResult(action="decline")
        if answer.strip().lower() == "cancel":
            return ElicitResult(action="cancel")
        return ElicitResult(action="accept", content={})

    result: dict[str, Any] = {}
    for field_name, field_schema in properties.items():
        type_hint = _sanitize_untrusted_text(str(field_schema.get("type", "string")))
        req_marker = " [red]*[/red]" if field_name in required else ""
        prompt_text = (
            f"  [cyan]{_sanitize_untrusted_text(field_name)}[/cyan] "
            f"({type_hint}){req_marker}: "
        )

        raw = console.input(prompt_text)
        if raw.strip().lower() == "decline":
            return ElicitResult(action="decline")
        if raw.strip().lower() == "cancel":
            return ElicitResult(action="cancel")

        if raw == "" and field_name not in required:
            continue

        result[field_name] = coerce_value(raw, field_schema)
        _reject_nonfinite(result[field_name], field_name)

    return ElicitResult(action="accept", content=result)


def _build_client(
    resolved: str | dict[str, Any] | ClientTransport,
    *,
    timeout: float | None = None,
    auth: str | None = None,
    skills: bool = False,
    events: bool = False,
) -> Client:
    """Build a ``Client`` from a resolved server spec.

    Preserves configured non-OAuth auth and applies the CLI's OAuth token storage
    to HTTP targets that use OAuth. The caller can pass ``--auth none`` to disable
    transport auth. ``skills=True`` opts the client into the Skills extension,
    ``events=True`` into Events.

    ``auth=None`` means "not specified" (use default), ``auth="none"``
    means "explicitly disabled".
    """
    if auth == "none":
        effective_auth: str | OAuth | None = None
        if isinstance(resolved, (StreamableHttpTransport, SSETransport)):
            resolved._set_auth(None)
    elif auth is not None:
        effective_auth = auth
    elif (
        isinstance(resolved, (StreamableHttpTransport, SSETransport))
        and resolved.auth is not None
        and not isinstance(resolved.auth, OAuth)
    ):
        effective_auth = None
    elif _is_http_target(resolved):
        effective_auth = "oauth"
    else:
        effective_auth = None

    if effective_auth == "oauth" and _is_http_target(resolved):
        token_storage = None
        encryption_key = settings.oauth_encryption_key
        if encryption_key and encryption_key.get_secret_value():
            key = encryption_key.get_secret_value().encode()
            try:
                fernet = Fernet(key)
            except ValueError:
                raise ValueError(
                    "FASTMCP_OAUTH_ENCRYPTION_KEY must be a valid Fernet key."
                ) from None
            key_fingerprint = hashlib.sha256(key).hexdigest()[:12]
            storage_dir = settings.home / "cli-oauth" / key_fingerprint
            storage_dir.mkdir(parents=True, exist_ok=True)
            token_storage = FernetEncryptionWrapper(
                key_value=FileTreeStore(
                    data_directory=storage_dir,
                    key_sanitization_strategy=FileTreeV1KeySanitizationStrategy(
                        storage_dir
                    ),
                    collection_sanitization_strategy=FileTreeV1CollectionSanitizationStrategy(
                        storage_dir
                    ),
                ),
                fernet=fernet,
                raise_on_decryption_error=False,
            )
        effective_auth = OAuth(token_storage=token_storage)

    with warnings.catch_warnings():
        warnings.filterwarnings(
            "ignore",
            message=_MEMORY_TOKEN_WARNING,
            category=UserWarning,
            module=r"fastmcp\.client\.",
        )
        return Client(
            resolved,
            timeout=timeout,
            auth=effective_auth,
            elicitation_handler=_terminal_elicitation_handler,
            extensions=_client_extensions(skills=skills, events=events),
        )


def _client_extensions(*, skills: bool, events: bool) -> list[Any] | None:
    extensions: list[Any] = []
    if skills:
        extensions.append(SkillsClientExtension())
    if events:
        from fastmcp_events import EventsClientExtension

        extensions.append(EventsClientExtension())
    return extensions or None


# ---------------------------------------------------------------------------
# Argument coercion
# ---------------------------------------------------------------------------


def _unwrap_nullable(schema: dict[str, Any]) -> dict[str, Any] | bool:
    """Reduce an optional schema (``X | None``) to the schema for ``X``."""

    if "anyOf" in schema:
        non_null = [
            s
            for s in schema["anyOf"]
            if s is not False and (s is True or s.get("type") != "null")
        ]
        if len(non_null) == 1:
            return non_null[0]

    schema_type = schema.get("type")
    if isinstance(schema_type, list):
        non_null_types = [t for t in schema_type if t != "null"]
        if len(non_null_types) == 1:
            return {**schema, "type": non_null_types[0]}

    return schema


def _union_branches(schema: dict[str, Any]) -> list[dict[str, Any] | bool] | None:
    """Return the ``anyOf``/``oneOf`` branches of a union schema, if any."""

    branches = schema.get("anyOf", schema.get("oneOf"))
    return branches if isinstance(branches, list) else None


def _schema_allows_null(schema: dict[str, Any] | bool) -> bool:
    """Return True if the schema permits a null/None value."""

    if isinstance(schema, bool):
        return schema
    branches = _union_branches(schema)
    if branches is not None:
        return any(_schema_allows_null(s) for s in branches)

    schema_type = schema.get("type")
    if isinstance(schema_type, list):
        return "null" in schema_type
    return schema_type == "null"


def _schema_may_be_string(schema: dict[str, Any] | bool) -> bool:
    """Return True if a non-null value matching ``schema`` could be a string.

    Branches without a ``type`` (a ``$ref``, an enum, an unconstrained schema)
    are treated as possibly strings so the raw CLI input is preserved.
    """

    if isinstance(schema, bool):
        return schema
    branches = _union_branches(schema)
    if branches is not None:
        return any(_schema_may_be_string(s) for s in branches)

    schema_type = schema.get("type")
    if schema_type is None:
        return True
    if isinstance(schema_type, list):
        return "string" in schema_type
    return schema_type == "string"


def _resolve_local_refs(
    schema: dict[str, Any], root_schema: dict[str, Any], depth: int = 0
) -> dict[str, Any]:
    """Resolve a local ``$ref`` at the top of *schema*, and in its
    ``anyOf``/``oneOf`` branches, against *root_schema*.

    Any pointer into the input schema works (``#/$defs/Node``,
    ``#/properties/x``, ``#``), alias chains are followed up to the same hop
    limit the schema utilities use, and keywords beside a ``$ref`` take
    precedence over its target's. A reference that can't be resolved is left
    as it is.
    """

    for _ in range(_MAX_ROOT_REF_HOPS):
        ref = schema.get("$ref")
        if not isinstance(ref, str) or not ref.startswith("#"):
            break
        try:
            target = _resolve_local_ref(root_schema, ref)
        except _CannotInline:
            return schema
        if not isinstance(target, dict):
            return schema
        siblings = {key: value for key, value in schema.items() if key != "$ref"}
        schema = {**target, **siblings}

    if depth < _MAX_ROOT_REF_HOPS:
        for key in ("anyOf", "oneOf"):
            branches = schema.get(key)
            if isinstance(branches, list):
                schema = {
                    **schema,
                    key: [
                        _resolve_local_refs(branch, root_schema, depth + 1)
                        if isinstance(branch, dict)
                        else branch
                        for branch in branches
                    ],
                }
    return schema


def coerce_value(
    raw: str, schema: dict[str, Any] | bool, root_schema: dict[str, Any] | None = None
) -> Any:
    """Coerce a string CLI value according to a JSON-Schema type hint.

    *root_schema* is the tool's input schema, which local ``$ref``s in
    *schema* (such as ``#/$defs/Node``) are resolved against.
    """

    if schema is True:
        return raw
    if schema is False:
        raise ValueError("This schema does not accept any value")

    # A local ``$ref`` (a model parameter, kept as a reference for recursive
    # models) has no ``type`` of its own. Resolve it, and any union branches
    # that are references, before anything below looks at the types.
    if root_schema is not None:
        schema = _resolve_local_refs(schema, root_schema)

    # ``null`` means None for nullable schemas, unless the value could also be
    # the literal string "null" (e.g. ``str | None``); use --input-json there.
    if (
        raw == "null"
        and _schema_allows_null(schema)
        and not _schema_may_be_string(schema)
    ):
        return None

    unwrapped = _unwrap_nullable(schema)
    if unwrapped is True:
        return raw
    if unwrapped is False:
        raise ValueError("This schema does not accept any value")

    # Unions with several non-null branches (``int | list[int]``, a
    # discriminated ``Cat | Dog``) have no top-level type, and a ``type`` list
    # such as ``["array", "object"]`` with no ``anyOf``/``oneOf`` beside it is
    # the same union. When no branch can be a string, decode raw arrays and
    # objects as JSON; anything else is passed through for the server to
    # validate.
    branches = _union_branches(unwrapped)
    if (branches is not None and "type" not in unwrapped) or (
        branches is None and isinstance(unwrapped.get("type"), list)
    ):
        if not _schema_may_be_string(unwrapped) and raw[:1] in ("[", "{"):
            try:
                return json.loads(raw)
            except json.JSONDecodeError:
                pass
        return raw

    schema_type = unwrapped.get("type", "string")

    if schema_type == "integer":
        try:
            return int(raw)
        except ValueError:
            raise ValueError(f"Expected integer, got {raw!r}") from None

    if schema_type == "number":
        try:
            return float(raw)
        except ValueError:
            raise ValueError(f"Expected number, got {raw!r}") from None

    if schema_type == "boolean":
        if raw.lower() in ("true", "1", "yes"):
            return True
        if raw.lower() in ("false", "0", "no"):
            return False
        raise ValueError(f"Expected boolean, got {raw!r}")

    if schema_type in ("array", "object"):
        try:
            return json.loads(raw)
        except json.JSONDecodeError:
            raise ValueError(f"Expected JSON {schema_type}, got {raw!r}") from None

    # Default: treat as string
    return raw


def _reject_nonfinite(value: Any, name: str) -> None:
    """Reject NaN/Infinity CLI inputs.

    JSON cannot represent them, and the JSON-RPC layer serializes a non-finite
    float to null, so the server would silently receive None instead of the
    value that was typed. Mirrors the tool-result guard in tools/base.py.
    """
    if isinstance(value, float) and not math.isfinite(value):
        raise ValueError(f"JSON cannot represent {value!r}")
    if isinstance(value, dict):
        for key, item in value.items():
            _reject_nonfinite(item, f"{name}.{key}")
    elif isinstance(value, list | tuple):
        for index, item in enumerate(value):
            _reject_nonfinite(item, f"{name}[{index}]")


def parse_tool_arguments(
    raw_args: tuple[str, ...],
    input_json: str | None,
    input_schema: dict[str, Any],
) -> dict[str, Any]:
    """Build a tool-call argument dict from CLI inputs.

    A single JSON object argument is treated as the full argument dict.
    ``--input-json`` provides the base dict; ``key=value`` pairs override.
    Values are coerced using the tool's ``inputSchema``.
    """

    # A single positional arg that looks like JSON → treat as input-json
    if (
        len(raw_args) == 1
        and raw_args[0].lstrip().startswith("{")
        and input_json is None
    ):
        input_json = raw_args[0]
        raw_args = ()

    result: dict[str, Any] = {}

    if input_json is not None:
        try:
            parsed = json.loads(input_json)
        except json.JSONDecodeError as exc:
            console.print(f"[bold red]Error:[/bold red] Invalid --input-json: {exc}")
            sys.exit(1)
        if not isinstance(parsed, dict):
            console.print(
                "[bold red]Error:[/bold red] --input-json must be a JSON object"
            )
            sys.exit(1)
        result.update(parsed)

    properties = input_schema.get("properties", {})

    for arg in raw_args:
        if "=" not in arg:
            console.print(
                f"[bold red]Error:[/bold red] Invalid argument [cyan]{escape_rich_markup(arg)}[/cyan] — expected key=value"
            )
            sys.exit(1)
        key, value = arg.split("=", 1)
        prop_schema = properties.get(key, {})
        try:
            result[key] = coerce_value(value, prop_schema, input_schema)
        except ValueError as exc:
            console.print(
                f"[bold red]Error:[/bold red] Argument [cyan]{escape_rich_markup(key)}[/cyan]: {escape_rich_markup(str(exc))}"
            )
            sys.exit(1)

    for key, value in result.items():
        try:
            _reject_nonfinite(value, key)
        except ValueError as exc:
            console.print(
                f"[bold red]Error:[/bold red] Argument [cyan]{escape_rich_markup(key)}[/cyan]: {escape_rich_markup(str(exc))}"
            )
            sys.exit(1)

    return result


# ---------------------------------------------------------------------------
# Tool signature formatting
# ---------------------------------------------------------------------------


def _json_schema_type_to_str(
    schema: dict[str, Any] | bool, defs: dict[str, Any] | None = None
) -> str:
    """Produce a short Python-style type string from a JSON-Schema fragment."""

    if isinstance(schema, bool):
        return "any"

    # Recursive models keep a local $ref; read the target's type without
    # following refs inside it.
    ref = schema.get("$ref")
    if defs and isinstance(ref, str) and ref.startswith("#/$defs/"):
        return _json_schema_type_to_str(defs.get(ref.removeprefix("#/$defs/"), {}))

    branches = _union_branches(schema)
    if branches:
        parts = [_json_schema_type_to_str(s, defs) for s in branches]
        return " | ".join(parts)

    schema_type = schema.get("type", "any")
    if isinstance(schema_type, list):
        return " | ".join(_JSON_SCHEMA_TYPE_MAP.get(t, t) for t in schema_type)

    return _JSON_SCHEMA_TYPE_MAP.get(schema_type, schema_type)


def format_tool_signature(tool: mcp_types.Tool) -> str:
    """Build ``name(param: type, ...) -> return_type`` from a tool's JSON schemas."""

    params: list[str] = []
    schema = tool.input_schema
    properties = schema.get("properties", {})
    required = set(schema.get("required", []))
    defs = schema.get("$defs")

    for prop_name, prop_schema in properties.items():
        type_str = _json_schema_type_to_str(prop_schema, defs)
        if prop_name in required:
            params.append(f"{prop_name}: {type_str}")
        else:
            default = (
                prop_schema.get("default") if isinstance(prop_schema, dict) else None
            )
            default_repr = repr(default) if default is not None else "..."
            params.append(f"{prop_name}: {type_str} = {default_repr}")

    sig = f"{tool.name}({', '.join(params)})"

    if tool.output_schema:
        # Resolve refs while the root's $defs are in reach, then show the
        # type that non-object returns carry as {"result": ...}.
        output_schema = dereference_refs(tool.output_schema)
        defs = output_schema.get("$defs")
        if output_schema.get("x-fastmcp-wrap-result"):
            output_schema = _wrapped_result_schema(output_schema)
        ret = _json_schema_type_to_str(output_schema, defs)
        sig += f" -> {ret}"

    return sig


# ---------------------------------------------------------------------------
# Output formatting
# ---------------------------------------------------------------------------


def _print_schema(label: str, schema: dict[str, Any]) -> None:
    """Print a JSON schema with a label."""
    properties = schema.get("properties", {})
    if not properties:
        return
    console.print(f"    {label}: {json.dumps(schema)}", style="dim", markup=False)


def _encode_control_chars(value: str) -> str:
    """Encode control chars for terminal-safe output without Rich escaping."""
    return "".join(
        ch
        if ch in {"\n", "\t"} or (0x20 <= ord(ch) < 0x7F) or ord(ch) > 0x9F
        else f"\\x{ord(ch):02x}"
        for ch in value
    )


def _sanitize_untrusted_text(value: str) -> str:
    """Escape rich markup and encode control chars for terminal-safe output."""
    return _encode_control_chars(escape_rich_markup(value))


def _format_call_result_text(result: CallToolResult) -> None:
    """Pretty-print a tool call result to the console."""

    if result.is_error:
        for block in result.content:
            if isinstance(block, mcp_types.TextContent):
                console.print(
                    f"[bold red]Error:[/bold red] {_sanitize_untrusted_text(block.text)}"
                )
            else:
                console.print(
                    f"[bold red]Error:[/bold red] {_sanitize_untrusted_text(str(block))}"
                )
        return

    if result.structured_content is not None:
        console.print_json(json.dumps(result.structured_content))
        return

    for block in result.content:
        if isinstance(block, mcp_types.TextContent):
            console.print(_sanitize_untrusted_text(block.text))
        elif isinstance(block, mcp_types.ImageContent):
            size = len(block.data) * 3 // 4  # rough decoded size
            console.print(f"[dim][Image: {block.mime_type}, ~{size} bytes][/dim]")
        elif isinstance(block, mcp_types.AudioContent):
            size = len(block.data) * 3 // 4
            console.print(f"[dim][Audio: {block.mime_type}, ~{size} bytes][/dim]")
        else:
            console.print(_sanitize_untrusted_text(str(block)))


def _content_block_to_dict(block: mcp_types.ContentBlock) -> dict[str, Any]:
    """Serialize a content block while preserving its MCP JSON fields."""
    return block.model_dump(mode="json", by_alias=True, exclude_none=True)


def _call_result_to_dict(result: CallToolResult) -> dict[str, Any]:
    """Serialize a ``CallToolResult`` to a JSON-safe dict."""

    content_list = [_content_block_to_dict(block) for block in result.content]
    out: dict[str, Any] = {"content": content_list, "is_error": result.is_error}
    if result.structured_content is not None:
        out["structured_content"] = result.structured_content
    return out


def _tools_to_json(tools: list[mcp_types.Tool]) -> list[dict[str, Any]]:
    """Serialize a list of tools to JSON-safe dicts."""

    return [
        {
            "name": t.name,
            "description": t.description,
            "inputSchema": t.input_schema,
            **({"outputSchema": t.output_schema} if t.output_schema else {}),
        }
        for t in tools
    ]


# ---------------------------------------------------------------------------
# Call handlers (tool, resource, prompt)
# ---------------------------------------------------------------------------


async def _handle_tool_call(
    client: Client,
    tool_name: str,
    arguments: tuple[str, ...],
    input_json: str | None,
    json_output: bool,
) -> None:
    """Handle a tool call within an open client session."""
    tools = await client.list_tools()
    tool_map = {t.name: t for t in tools}

    if tool_name not in tool_map:
        close_matches = difflib.get_close_matches(
            tool_name, tool_map.keys(), n=3, cutoff=0.5
        )
        msg = f"Tool [cyan]{escape_rich_markup(tool_name)}[/cyan] not found."
        if close_matches:
            suggestions = ", ".join(
                f"[cyan]{escape_rich_markup(m)}[/cyan]" for m in close_matches
            )
            msg += f" Did you mean: {suggestions}?"
        console.print(f"[bold red]Error:[/bold red] {msg}")
        sys.exit(1)

    tool = tool_map[tool_name]
    parsed_args = parse_tool_arguments(arguments, input_json, tool.input_schema)

    required = set(tool.input_schema.get("required", []))
    provided = set(parsed_args.keys())
    missing = required - provided
    if missing:
        missing_str = ", ".join(
            f"[cyan]{escape_rich_markup(m)}[/cyan]" for m in sorted(missing)
        )
        console.print(
            f"[bold red]Error:[/bold red] Missing required arguments: {missing_str}"
        )
        console.print()
        sig = format_tool_signature(tool)
        console.print(f"  [dim]{_sanitize_untrusted_text(sig)}[/dim]")
        sys.exit(1)

    result = await client.call_tool(tool_name, parsed_args, raise_on_error=False)

    if json_output:
        console.print_json(json.dumps(_call_result_to_dict(result)))
    else:
        _format_call_result_text(result)

    if result.is_error:
        sys.exit(1)


async def _handle_resource(
    client: Client,
    uri: str,
    json_output: bool,
) -> None:
    """Handle a resource read within an open client session."""
    contents = await client.read_resource(uri)

    if json_output:
        data = []
        for block in contents:
            if isinstance(block, mcp_types.TextResourceContents):
                data.append(
                    {
                        "uri": str(block.uri),
                        "mimeType": block.mime_type,
                        "text": block.text,
                    }
                )
            elif isinstance(block, mcp_types.BlobResourceContents):
                data.append(
                    {
                        "uri": str(block.uri),
                        "mimeType": block.mime_type,
                        "blob": block.blob,
                    }
                )
        console.print_json(json.dumps(data))
        return

    for block in contents:
        if isinstance(block, mcp_types.TextResourceContents):
            console.print(_sanitize_untrusted_text(block.text))
        elif isinstance(block, mcp_types.BlobResourceContents):
            size = len(block.blob) * 3 // 4
            console.print(f"[dim][Blob: {block.mime_type}, ~{size} bytes][/dim]")


async def _handle_prompt(
    client: Client,
    prompt_name: str,
    arguments: tuple[str, ...],
    input_json: str | None,
    json_output: bool,
) -> None:
    """Handle a prompt get within an open client session."""
    # Prompt arguments are always string->string, but we reuse
    # parse_tool_arguments for the key=value / --input-json parsing.
    # Pass an empty schema so values stay as strings.
    parsed_args = parse_tool_arguments(arguments, input_json, {"type": "object"})

    prompts = await client.list_prompts()
    prompt_map = {p.name: p for p in prompts}

    if prompt_name not in prompt_map:
        close_matches = difflib.get_close_matches(
            prompt_name, prompt_map.keys(), n=3, cutoff=0.5
        )
        msg = f"Prompt [cyan]{escape_rich_markup(prompt_name)}[/cyan] not found."
        if close_matches:
            suggestions = ", ".join(
                f"[cyan]{escape_rich_markup(m)}[/cyan]" for m in close_matches
            )
            msg += f" Did you mean: {suggestions}?"
        console.print(f"[bold red]Error:[/bold red] {msg}")
        sys.exit(1)

    result = await client.get_prompt(prompt_name, parsed_args or None)

    if json_output:
        data: dict[str, Any] = {}
        if result.description:
            data["description"] = result.description
        data["messages"] = [
            {
                "role": msg.role,
                "content": _content_block_to_dict(msg.content),
            }
            for msg in result.messages
        ]
        console.print_json(json.dumps(data))
        return

    for msg in result.messages:
        console.print(f"[bold]{_sanitize_untrusted_text(msg.role)}:[/bold]")
        if isinstance(msg.content, mcp_types.TextContent):
            console.print(f"  {_sanitize_untrusted_text(msg.content.text)}")
        elif isinstance(msg.content, mcp_types.ImageContent):
            size = len(msg.content.data) * 3 // 4
            console.print(
                f"  [dim][Image: {msg.content.mime_type}, ~{size} bytes][/dim]"
            )
        else:
            console.print(f"  {_sanitize_untrusted_text(str(msg.content))}")
        console.print()


# ---------------------------------------------------------------------------
# Commands
# ---------------------------------------------------------------------------


async def list_command(
    server_spec: Annotated[
        str | None,
        cyclopts.Parameter(
            help="Server URL, Python file, MCPConfig JSON, or .js file",
        ),
    ] = None,
    *,
    command: Annotated[
        str | None,
        cyclopts.Parameter(
            "--command",
            help="Stdio command to connect to (e.g. 'npx -y @mcp/server')",
        ),
    ] = None,
    transport: Annotated[
        Literal["http", "sse"] | None,
        cyclopts.Parameter(
            name=["--transport", "-t"],
            help="Force transport type for URL targets (http or sse)",
        ),
    ] = None,
    resources: Annotated[
        bool,
        cyclopts.Parameter("--resources", help="Also list resources"),
    ] = False,
    prompts: Annotated[
        bool,
        cyclopts.Parameter("--prompts", help="Also list prompts"),
    ] = False,
    skills: Annotated[
        bool,
        cyclopts.Parameter("--skills", help="Also list Skills extension entries"),
    ] = False,
    input_schema: Annotated[
        bool,
        cyclopts.Parameter("--input-schema", help="Show full input schemas"),
    ] = False,
    output_schema: Annotated[
        bool,
        cyclopts.Parameter("--output-schema", help="Show full output schemas"),
    ] = False,
    json_output: Annotated[
        bool,
        cyclopts.Parameter("--json", help="Output as JSON"),
    ] = False,
    timeout: Annotated[
        float | None,
        cyclopts.Parameter("--timeout", help="Connection timeout in seconds"),
    ] = None,
    auth: Annotated[
        str | None,
        cyclopts.Parameter(
            "--auth",
            help="Auth method: 'oauth', a bearer token string, or 'none' to disable",
        ),
    ] = None,
) -> None:
    """List tools available on an MCP server.

    Examples:
        fastmcp list http://localhost:8000/mcp
        fastmcp list server.py
        fastmcp list server.py:my_server
        fastmcp list mcp.json --json
        fastmcp list --command 'npx -y @mcp/server' --resources
        fastmcp list server.py --skills
        fastmcp list http://server/mcp --transport sse
    """

    resolved = resolve_server_spec(server_spec, command=command, transport=transport)
    try:
        client = _build_client(resolved, timeout=timeout, auth=auth, skills=skills)
        async with client:
            capabilities = client.server_capabilities
            tools = (
                await client.list_tools()
                if capabilities and capabilities.tools is not None
                else []
            )
            skill_entries: list[MCPSkill] = []
            skills_unavailable: str | None = None
            if skills:
                try:
                    skill_entries = await client.list_skills()
                except RuntimeError as exc:
                    skills_unavailable = str(exc)

            if json_output:
                data: dict[str, Any] = {"tools": _tools_to_json(tools)}
                if resources:
                    res = (
                        await client.list_resources()
                        if capabilities and capabilities.resources is not None
                        else []
                    )
                    data["resources"] = [
                        {
                            "uri": str(r.uri),
                            "name": r.name,
                            "description": r.description,
                            "mimeType": r.mime_type,
                        }
                        for r in res
                    ]
                if prompts:
                    prm = (
                        await client.list_prompts()
                        if capabilities and capabilities.prompts is not None
                        else []
                    )
                    data["prompts"] = [
                        {
                            "name": p.name,
                            "description": p.description,
                            "arguments": [a.model_dump() for a in (p.arguments or [])],
                        }
                        for p in prm
                    ]
                if skills:
                    data["skills"] = [
                        entry.model_dump(mode="json", by_alias=True, exclude_none=True)
                        for entry in skill_entries
                    ]
                console.print_json(json.dumps(data))
                return

            # Text output
            if not tools:
                console.print("[dim]No tools found.[/dim]")
            else:
                console.print(f"[bold]Tools ({len(tools)})[/bold]")
                console.print()
                for tool in tools:
                    sig = format_tool_signature(tool)
                    console.print(f"  [cyan]{_sanitize_untrusted_text(sig)}[/cyan]")
                    if tool.description:
                        console.print(
                            f"    {_sanitize_untrusted_text(tool.description)}"
                        )
                    if input_schema:
                        _print_schema("Input", tool.input_schema)
                    if output_schema and tool.output_schema:
                        _print_schema("Output", tool.output_schema)
                    console.print()

            if resources:
                res = (
                    await client.list_resources()
                    if capabilities and capabilities.resources is not None
                    else []
                )
                console.print(f"[bold]Resources ({len(res)})[/bold]")
                console.print()
                if not res:
                    console.print("  [dim]No resources found.[/dim]")
                for r in res:
                    console.print(
                        f"  [cyan]{_sanitize_untrusted_text(str(r.uri))}[/cyan]"
                    )
                    desc_parts = [r.name or "", r.description or ""]
                    desc = " — ".join(p for p in desc_parts if p)
                    if desc:
                        console.print(f"    {_sanitize_untrusted_text(desc)}")
                console.print()

            if prompts:
                prm = (
                    await client.list_prompts()
                    if capabilities and capabilities.prompts is not None
                    else []
                )
                console.print(f"[bold]Prompts ({len(prm)})[/bold]")
                console.print()
                if not prm:
                    console.print("  [dim]No prompts found.[/dim]")
                for p in prm:
                    args_str = ""
                    if p.arguments:
                        parts = [a.name for a in p.arguments]
                        args_str = f"({', '.join(parts)})"
                    console.print(
                        f"  [cyan]{_sanitize_untrusted_text(p.name + args_str)}[/cyan]"
                    )
                    if p.description:
                        console.print(f"    {_sanitize_untrusted_text(p.description)}")
                console.print()

            if skills:
                console.print(f"[bold]Skills ({len(skill_entries)})[/bold]")
                console.print()
                if skills_unavailable:
                    console.print(
                        f"  {_encode_control_chars(skills_unavailable)}",
                        style="dim",
                        markup=False,
                    )
                elif not skill_entries:
                    console.print("  [dim]No skills found.[/dim]")
                for entry in skill_entries:
                    console.print(
                        f"  [cyan]{_sanitize_untrusted_text(entry.uri)}[/cyan]"
                    )
                    description = entry.frontmatter.description
                    console.print(f"    {_sanitize_untrusted_text(description)}")
                    if isinstance(entry.resources, list):
                        for resource in entry.resources:
                            line = f"{resource.uri} ({resource.size} bytes)"
                            console.print(
                                f"    [dim]{_sanitize_untrusted_text(line)}[/dim]"
                            )
                console.print()

    except Exception as exc:
        console.print(f"[bold red]Error:[/bold red] {escape_rich_markup(str(exc))}")
        sys.exit(1)


async def call_command(
    server_spec: Annotated[
        str | None,
        cyclopts.Parameter(
            help="Server URL, Python file, MCPConfig JSON, or .js file",
        ),
    ] = None,
    target: Annotated[
        str,
        cyclopts.Parameter(
            help="Tool name, resource URI, or prompt name (with --prompt)",
        ),
    ] = "",
    *arguments: str,
    command: Annotated[
        str | None,
        cyclopts.Parameter(
            "--command",
            help="Stdio command to connect to (e.g. 'npx -y @mcp/server')",
        ),
    ] = None,
    transport: Annotated[
        Literal["http", "sse"] | None,
        cyclopts.Parameter(
            name=["--transport", "-t"],
            help="Force transport type for URL targets (http or sse)",
        ),
    ] = None,
    prompt: Annotated[
        bool,
        cyclopts.Parameter("--prompt", help="Treat target as a prompt name"),
    ] = False,
    input_json: Annotated[
        str | None,
        cyclopts.Parameter(
            "--input-json",
            help="JSON string of arguments (merged with key=value args)",
        ),
    ] = None,
    json_output: Annotated[
        bool,
        cyclopts.Parameter("--json", help="Output raw JSON result"),
    ] = False,
    timeout: Annotated[
        float | None,
        cyclopts.Parameter("--timeout", help="Connection timeout in seconds"),
    ] = None,
    auth: Annotated[
        str | None,
        cyclopts.Parameter(
            "--auth",
            help="Auth method: 'oauth', a bearer token string, or 'none' to disable",
        ),
    ] = None,
) -> None:
    """Call a tool, read a resource, or get a prompt on an MCP server.

    By default the target is treated as a tool name. If the target
    contains ``://`` it is treated as a resource URI. Pass ``--prompt``
    to treat it as a prompt name.

    Arguments are passed as key=value pairs. Use --input-json for complex
    or nested arguments.

    Examples:
        ```
        fastmcp call server.py greet name=World
        fastmcp call server.py:my_server greet name=World
        fastmcp call server.py resource://docs/readme
        fastmcp call server.py analyze --prompt data='[1,2,3]'
        fastmcp call http://server/mcp create --input-json '{"tags": ["a","b"]}'
        ```
    """

    if command is not None and server_spec is not None:
        # With --command there is no server spec, so the positionals bind one
        # slot early: the target lands in `server_spec` and the first key=value
        # argument in `target`. A `target` that is not key=value (or a JSON
        # object) means a server spec was passed as well; leave that to
        # resolve_server_spec to reject.
        if not target or "=" in target or target.lstrip().startswith("{"):
            arguments = (target, *arguments) if target else arguments
            server_spec, target = None, server_spec

    if not target:
        console.print(
            "[bold red]Error:[/bold red] Missing target.\n\n"
            "Usage: fastmcp call <server> <target> [key=value ...]\n\n"
            "  target can be a tool name, a resource URI, or a prompt name (with --prompt).\n\n"
            "Use [cyan]fastmcp list <server>[/cyan] to see available tools."
        )
        sys.exit(1)

    resolved = resolve_server_spec(server_spec, command=command, transport=transport)
    try:
        client = _build_client(resolved, timeout=timeout, auth=auth)
        async with client:
            if prompt:
                await _handle_prompt(client, target, arguments, input_json, json_output)
            elif "://" in target:
                await _handle_resource(client, target, json_output)
            else:
                await _handle_tool_call(
                    client, target, arguments, input_json, json_output
                )

    except Exception as exc:
        console.print(f"[bold red]Error:[/bold red] {escape_rich_markup(str(exc))}")
        sys.exit(1)


async def discover_command(
    *,
    source: Annotated[
        list[str] | None,
        cyclopts.Parameter(
            "--source",
            help="Only show servers from these sources (e.g. claude-code, cursor, gemini)",
        ),
    ] = None,
    json_output: Annotated[
        bool,
        cyclopts.Parameter("--json", help="Output as JSON"),
    ] = False,
) -> None:
    """Discover MCP servers configured in editor and project configs.

    Scans Claude Desktop, Claude Code, Cursor, Gemini CLI, Goose, and
    project-level mcp.json files for MCP server definitions.

    Discovered server names can be used directly with ``fastmcp list``
    and ``fastmcp call`` instead of specifying a URL or file path.

    Examples:
        fastmcp discover
        fastmcp discover --source claude-code
        fastmcp discover --source cursor --source gemini --json
        fastmcp list weather
        fastmcp call cursor:weather get_forecast city=London
    """

    servers = discover_servers()

    if source:
        servers = [s for s in servers if s.source in source]

    if json_output:
        data: list[dict[str, Any]] = [
            {
                "name": s.name,
                "source": s.source,
                "qualified_name": s.qualified_name,
                "transport_summary": s.transport_summary,
                "config_path": str(s.config_path),
            }
            for s in servers
        ]
        console.print_json(json.dumps(data))
        return

    if not servers:
        console.print("[dim]No MCP servers found.[/dim]")
        console.print()
        console.print("Searched:")
        console.print("  • Claude Desktop config")
        console.print("  • ~/.claude.json (Claude Code)")
        console.print("  • .cursor/mcp.json (walked up from cwd)")
        console.print("  • ~/.gemini/settings.json (Gemini CLI)")
        console.print("  • ~/.config/goose/config.yaml (Goose)")
        console.print("  • ./mcp.json")
        return

    from rich.table import Table
    from rich.text import Text

    # Group by source and configuration file.
    by_config: dict[tuple[str, Path], list[DiscoveredServer]] = {}
    for s in servers:
        by_config.setdefault((s.source, s.config_path), []).append(s)

    for (source_name, config_path), group in by_config.items():
        console.print()
        console.print(f"[bold]Source:[/bold]  {escape_rich_markup(source_name)}")
        console.print(
            f"[bold]Config:[/bold]  [dim]{escape_rich_markup(str(config_path))}[/dim]"
        )
        console.print()

        table = Table(
            show_header=True,
            header_style="bold",
            show_edge=False,
            pad_edge=False,
            box=None,
            padding=(0, 2),
        )
        table.add_column("Server", style="cyan")
        table.add_column("Transport", style="dim")

        for s in group:
            table.add_row(
                Text(_encode_control_chars(s.name)),
                Text(_encode_control_chars(s.transport_summary)),
            )

        console.print(table)
        console.print()
