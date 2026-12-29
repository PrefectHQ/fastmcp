"""Generate a standalone CLI script and agent skill from an MCP server."""

import keyword
import re
import shlex
import sys
import textwrap
from collections import defaultdict
from pathlib import Path
from typing import Annotated, Any
from urllib.parse import urlparse

import cyclopts
import httpx2
import mcp_types
import pydantic_core
from mcp import MCPError
from rich.console import Console

from fastmcp.cli.client import (
    _build_client,
    _fastmcp_executable,
    _split_file_object,
    resolve_server_spec,
)
from fastmcp.cli.discovery import has_env_reference, unexpanded_configs
from fastmcp.client.auth.bearer import BearerAuth
from fastmcp.client.auth.oauth import OAuth
from fastmcp.client.transports.base import ClientTransport
from fastmcp.client.transports.http import StreamableHttpTransport
from fastmcp.client.transports.sse import SSETransport
from fastmcp.client.transports.stdio import StdioTransport
from fastmcp.utilities.logging import get_logger

logger = get_logger("cli.generate")
console = Console()

# ---------------------------------------------------------------------------
# JSON Schema type → Python type string
# ---------------------------------------------------------------------------

_SIMPLE_TYPES = {"string", "integer", "number", "boolean", "null"}


def _is_simple_type(schema: Any) -> bool:
    """Check if a schema represents a simple (non-complex) type."""
    if not isinstance(schema, dict):
        # JSON Schema allows a boolean schema (`true` / `false`).
        return False
    schema_type = schema.get("type")
    if isinstance(schema_type, list):
        # Union of types - simple only if all are simple
        return all(isinstance(t, str) and t in _SIMPLE_TYPES for t in schema_type)
    return isinstance(schema_type, str) and schema_type in _SIMPLE_TYPES


def _is_optional_string(schema: dict[str, Any]) -> bool:
    """Check if a schema is Pydantic's `anyOf` form of `str | None`.

    Such a parameter takes plain text, like a required string. Other unions,
    such as `int | None`, `bool | None` or an optional enum, take JSON.
    """
    branches = schema.get("anyOf")
    if "type" in schema or not isinstance(branches, list) or len(branches) != 2:
        return False
    if branches[0] == {"type": "null"}:
        string_branch = branches[1]
    elif branches[1] == {"type": "null"}:
        string_branch = branches[0]
    else:
        return False
    return (
        isinstance(string_branch, dict)
        and string_branch.get("type") == "string"
        and "enum" not in string_branch
        and "const" not in string_branch
    )


def _tool_properties(schema: dict[str, Any]) -> dict[str, dict[str, Any]]:
    """Return a tool's property schemas, with boolean schemas as ``{}``.

    JSON Schema allows ``true`` for an unconstrained property, which some
    servers advertise for untyped arguments.
    """
    return {
        name: prop if isinstance(prop, dict) else {}
        for name, prop in schema.get("properties", {}).items()
    }


def _is_simple_array(schema: dict[str, Any]) -> tuple[bool, str | None]:
    """Check if schema is an array of simple types.

    Returns (is_simple_array, item_type_str).
    """
    if schema.get("type") != "array":
        return False, None

    items = schema.get("items", {})
    if not isinstance(items, dict) or not _is_simple_type(items):
        return False, None

    # Map JSON Schema type to Python type
    item_type = items.get("type", "string")
    if isinstance(item_type, list):
        return False, None
    type_map = {
        "string": "str",
        "integer": "int",
        "number": "float",
        "boolean": "bool",
    }
    py_type = type_map.get(item_type)
    if py_type is None:
        return False, None
    return True, py_type


def _schema_to_python_type(schema: dict[str, Any]) -> tuple[str, bool]:
    """Convert a JSON Schema to a Python type annotation.

    Returns (type_annotation, needs_json_parsing).
    """
    # Check for simple array first
    is_simple_arr, item_type = _is_simple_array(schema)
    if is_simple_arr:
        return f"list[{item_type}]", False

    # Check for simple type
    if _is_simple_type(schema):
        schema_type = schema.get("type", "string")
        if isinstance(schema_type, list):
            # Union of simple types
            type_map = {
                "string": "str",
                "integer": "int",
                "number": "float",
                "boolean": "bool",
                "null": "None",
            }
            parts = [type_map.get(t, "str") for t in schema_type]
            return " | ".join(parts), False

        type_map = {
            "string": "str",
            "integer": "int",
            "number": "float",
            "boolean": "bool",
            "null": "None",
        }
        return type_map.get(schema_type, "str"), False

    # Complex type - needs JSON parsing
    return "str", True


def _format_schema_for_help(schema: dict[str, Any]) -> str:
    """Format a JSON schema for display in help text."""
    # Pretty print the schema, indented for help text
    schema_str = pydantic_core.to_json(schema, indent=2).decode()
    # Indent each line for help text alignment
    lines = schema_str.split("\n")
    indented = "\n                          ".join(lines)
    return f"JSON Schema: {indented}"


# ---------------------------------------------------------------------------
# Transport serialization
# ---------------------------------------------------------------------------


def _serialize_auth(auth: httpx2.Auth) -> str:
    """Serialize a remote transport's auth to an ``auth=`` argument.

    Covers what a server config can express: a bearer token, or the ``"oauth"``
    flag (which stands for a default OAuth flow). Anything else, such as a custom
    ``httpx2.Auth``, raises ``ValueError`` instead of being dropped silently.
    """
    if type(auth) is OAuth:
        return repr("oauth")
    if isinstance(auth, BearerAuth):
        return repr(auth.token.get_secret_value())
    raise ValueError(
        f"Cannot generate a CLI for a server using {type(auth).__name__} "
        "authentication: it cannot be written as a Python expression."
    )


def _portable_transport(
    server_spec: str, resolved: str | dict[str, Any] | ClientTransport
) -> str | dict[str, Any] | ClientTransport:
    """Return the transport to write into a generated CLI.

    A Python-file spec spawns the fastmcp beside this interpreter. The generated
    script outlives this environment, so it looks fastmcp up on PATH instead.
    Commands from server configs are written exactly as configured.
    """
    python_file = server_spec.endswith(".py") or _split_file_object(server_spec)
    if (
        python_file
        and isinstance(resolved, StdioTransport)
        and resolved.command == _fastmcp_executable()
    ):
        return StdioTransport(command="fastmcp", args=resolved.args)
    return resolved


_EXPAND_IMPORT = "from fastmcp.cli.discovery import expand_env_vars"


def _serialize_configured(value: Any, configured: Any) -> str:
    """Write `value`, or the environment variable reference it came from."""
    if isinstance(value, dict) and isinstance(configured, dict):
        items = (
            f"{key!r}: {_serialize_configured(item, configured.get(key))}"
            for key, item in value.items()
        )
        return f"{{{', '.join(items)}}}"
    if isinstance(value, list) and isinstance(configured, list):
        pairs = zip(value, configured, strict=True)
        return f"[{', '.join(_serialize_configured(*pair) for pair in pairs)}]"
    if isinstance(configured, str) and has_env_reference(configured):
        return f"expand_env_vars({configured!r})"
    return repr(value)


def serialize_transport(
    resolved: str | dict[str, Any] | ClientTransport,
) -> tuple[str, set[str]]:
    """Serialize a resolved transport to a Python expression string.

    Returns ``(expression, extra_imports)`` where *extra_imports* is a set of
    import lines needed by the expression. Raises ``ValueError`` for a transport
    that cannot be written as a Python expression.
    """
    if isinstance(resolved, str):
        return repr(resolved), set()

    configured = (
        unexpanded_configs.get(resolved)
        if isinstance(resolved, ClientTransport)
        else None
    )

    def written(field: str) -> str:
        return _serialize_configured(
            getattr(resolved, field), getattr(configured, field, None)
        )

    if isinstance(resolved, StdioTransport):
        parts = [f"command={written('command')}", f"args={written('args')}"]
        if resolved.env:
            parts.append(f"env={written('env')}")
        if resolved.cwd:
            parts.append(f"cwd={resolved.cwd!r}")
        expr = f"StdioTransport({', '.join(parts)})"
        imports = {"from fastmcp.client.transports import StdioTransport"}
        if "expand_env_vars(" in expr:
            imports.add(_EXPAND_IMPORT)
        return expr, imports

    if isinstance(resolved, (StreamableHttpTransport, SSETransport)):
        cls_name = (
            "SSETransport"
            if isinstance(resolved, SSETransport)
            else "StreamableHttpTransport"
        )
        parts = [f"url={written('url')}"]
        if resolved.headers:
            parts.append(f"headers={written('headers')}")
        if resolved.auth is not None:
            parts.append(f"auth={_serialize_auth(resolved.auth)}")
        if isinstance(resolved, SSETransport) and resolved.sse_read_timeout is not None:
            parts.append(
                f"sse_read_timeout={resolved.sse_read_timeout.total_seconds()!r}"
            )
        expr = f"{cls_name}({', '.join(parts)})"
        imports = {f"from fastmcp.client.transports import {cls_name}"}
        if "expand_env_vars(" in expr:
            imports.add(_EXPAND_IMPORT)
        return expr, imports

    if isinstance(resolved, dict):
        return repr(resolved), set()

    raise ValueError(
        f"Cannot generate a CLI for a {type(resolved).__name__}: "
        "it cannot be written as a Python expression."
    )


# ---------------------------------------------------------------------------
# Per-tool code generation
# ---------------------------------------------------------------------------


def _to_python_identifier(name: str) -> str:
    """Sanitize a string into a valid Python identifier."""
    safe = re.sub(r"[^a-zA-Z0-9_]", "_", name)
    # Underscores alone become an empty option name in cyclopts. Use the
    # documented flag fallback for the Python parameter as well.
    if safe and not safe.strip("_"):
        safe = "arg"
    if safe and safe[0].isdigit():
        safe = f"_{safe}"
    safe = safe or "_unnamed"
    if keyword.iskeyword(safe):
        safe = f"{safe}_"
    return safe


def _resolve_tool_param_flags(
    properties: dict[str, Any],
) -> dict[str, tuple[str, str | None]]:
    """Resolve CLI flags for tool parameters, disambiguating colliding names.

    Returns a mapping of ``prop_name -> (cli_flag, explicit_name)`` where:
    - ``cli_flag`` is the flag string for documentation / invocation (e.g. ``--user-id`` or ``--userId``).
    - ``explicit_name`` is the explicit flag to pass to ``cyclopts.Parameter(name=...)``,
      or ``None`` if the parameter can rely on cyclopts' default name transform.
    """
    items: list[tuple[str, str, str, str]] = []
    for prop_name in properties:
        safe_name = _to_python_identifier(prop_name)
        if safe_name in {"_call_tool", "_json_text", "isinstance", "json", "str"}:
            safe_name = f"{safe_name}_"
        default_flag = _param_to_cli_flag(prop_name)
        norm_key = default_flag.replace("_", "-")
        items.append((prop_name, safe_name, default_flag, norm_key))

    groups: dict[str, list[tuple[str, str, str]]] = defaultdict(list)
    for prop_name, safe_name, default_flag, norm_key in items:
        groups[norm_key].append((prop_name, safe_name, default_flag))

    # Fast path: no collisions anywhere in the tool
    if all(len(group) == 1 for group in groups.values()):
        return {
            prop_name: (default_flag, None) for prop_name, _, default_flag, _ in items
        }

    result: dict[str, tuple[str, str | None]] = {}
    assigned_norms: set[str] = set()

    # Pass 1: non-colliding flags claim their default
    for norm_key, group_items in groups.items():
        if len(group_items) == 1:
            prop_name, _safe_name, default_flag = group_items[0]
            result[prop_name] = (default_flag, None)
            assigned_norms.add(norm_key)

    # Pass 2: resolve colliding flags
    for norm_key, group_items in groups.items():
        if len(group_items) <= 1:
            continue

        # If exactly one matches the default flag in lowercase snake_case, let it keep the default
        exact_default = [
            (p, s, d)
            for p, s, d in group_items
            if f"--{p.replace('_', '-')}".lower() == d and p.islower()
        ]
        default_prop = exact_default[0][0] if len(exact_default) == 1 else None

        for prop_name, safe_name, default_flag in group_items:
            if prop_name == default_prop and norm_key not in assigned_norms:
                result[prop_name] = (default_flag, None)
                assigned_norms.add(norm_key)
            else:
                candidate = f"--{safe_name.rstrip('_')}"
                norm = candidate.replace("_", "-")
                if norm in assigned_norms:
                    suffix = 2
                    while f"{norm}-{suffix}" in assigned_norms:
                        suffix += 1
                    candidate = f"{candidate}-{suffix}"
                    norm = candidate.replace("_", "-")
                assigned_norms.add(norm)
                result[prop_name] = (candidate, candidate)

    return result


def _tool_function_source(tool: mcp_types.Tool) -> str:
    """Generate the source for a single ``@call_tool_app.command`` function."""
    schema = tool.input_schema
    properties = _tool_properties(schema)
    required = set(schema.get("required", []))
    param_flags = _resolve_tool_param_flags(properties)

    # Build parameter lines and track which need JSON parsing
    param_lines: list[str] = []
    call_args: list[str] = []
    json_params: list[tuple[str, str]] = []  # (prop_name, decoder)
    seen_names: dict[str, str] = {}  # safe_name -> original prop_name

    base_names = {_to_python_identifier(p) for p in properties}

    for prop_name, prop_schema in properties.items():
        py_type, needs_json = _schema_to_python_type(prop_schema)
        help_text = prop_schema.get("description", "")
        is_required = prop_name in required
        safe_name = _to_python_identifier(prop_name)
        if safe_name in {"_call_tool", "_json_text", "isinstance", "json", "str"}:
            # The command body refers to these names, so a parameter must not
            # shadow them. Cyclopts drops the trailing underscore from the flag.
            safe_name = f"{safe_name}_"

        # Disambiguate properties that sanitize to the same Python identifier
        # (a-b/a_b, user.name/user_name) instead of aborting the whole script.
        # A suffix must also not shadow a *different* property's base name
        # (a-b, a_b, a_b_2 -> a_b, a_b_3, a_b_2), or cyclopts would expect a
        # flag spelling that SKILL.md never mentions.
        base = safe_name
        suffix = 2
        while safe_name in seen_names or (
            safe_name != base and safe_name in base_names
        ):
            safe_name = f"{base}_{suffix}"
            suffix += 1
        seen_names[safe_name] = prop_name

        # For complex types, add schema to help text. An optional string takes
        # plain text, so it shows no schema and decodes only a JSON string or null.
        if _is_optional_string(prop_schema):
            json_params.append((prop_name, "_json_text"))
        elif needs_json:
            schema_help = _format_schema_for_help(prop_schema)
            help_text = f"{help_text}\\n{schema_help}" if help_text else schema_help
            json_params.append((prop_name, "json.loads"))

        _, explicit_name = param_flags[prop_name]
        flag_arg = f'name="{explicit_name}", ' if explicit_name else ""

        # Build parameter annotation
        if is_required:
            annotation = f"Annotated[{py_type}, cyclopts.Parameter({flag_arg}help={help_text!r})]"
            param_lines.append(f"    {safe_name}: {annotation},")
        else:
            # Omitted options stay omitted so the server applies its own
            # current default; the advertised default is shown in help only.
            default = prop_schema.get("default")
            default_arg = ""
            if default is not None:
                display_default = (
                    pydantic_core.to_json(default, fallback=str).decode()
                    if needs_json
                    else str(default)
                )
                default_arg = f"show_default=lambda _: {display_default!r}, "
            # A null-typed or nullable union already includes None; adding
            # another would render `None | None`, which fails at import.
            optional_type = (
                py_type if "None" in py_type.split(" | ") else f"{py_type} | None"
            )
            annotation = f"Annotated[{optional_type}, cyclopts.Parameter({flag_arg}{default_arg}help={help_text!r})]"
            param_lines.append(f"    {safe_name}: {annotation} = None,")

        call_args.append(f"{prop_name!r}: {safe_name}")

    # Function name: prefixed so that no tool name can replace one of the
    # script's own globals or builtins (a tool named "app" would replace the
    # cyclopts app). The command name comes from name= below, not from this.
    fn_name = _to_python_identifier(f"tool_{tool.name}")

    # Docstring - use single-quoted docstrings to avoid triple-quote escaping issues
    description = (tool.description or "").replace("\\", "\\\\").replace("'", "\\'")

    lines = []
    lines.append("")
    # Always pass name= to preserve the original tool name (cyclopts
    # would otherwise convert underscores to hyphens).
    lines.append(f"@call_tool_app.command(name={tool.name!r})")
    lines.append(f"async def {fn_name}(")

    if param_lines:
        lines.append("    *,")
        lines.extend(param_lines)

    lines.append(") -> None:")
    lines.append(f"    '''{description}'''")

    dict_items = ", ".join(call_args)
    if call_args:
        arguments_name = "_arguments"
        while arguments_name in seen_names:
            arguments_name += "_"
        lines.append(f"    {arguments_name} = {{{dict_items}}}")
        lines.append("    # Omit missing options before decoding explicit JSON null.")
        lines.append(
            f"    {arguments_name} = {{k: v for k, v in {arguments_name}.items() "
            f"if v is not None or k in {tuple(sorted(required))!r}}}"
        )
        for prop_name, decoder in json_params:
            value = f"{arguments_name}[{prop_name!r}]"
            lines.append(
                f"    if {prop_name!r} in {arguments_name} and isinstance({value}, str):"
            )
            lines.append(f"        {value} = {decoder}({value})")
        lines.append(f"    await _call_tool({tool.name!r}, {arguments_name})")
    else:
        lines.append(f"    await _call_tool({tool.name!r}, {{}})")
    lines.append("")

    return "\n".join(lines)


# ---------------------------------------------------------------------------
# Full script generation
# ---------------------------------------------------------------------------


def _docstring_text(text: str) -> str:
    """Escape text for use inside a triple-quoted docstring literal."""
    return text.replace("\\", "\\\\").replace('"""', '\\"\\"\\"')


def generate_cli_script(
    server_name: str,
    server_spec: str,
    transport_code: str,
    extra_imports: set[str],
    tools: list[mcp_types.Tool],
) -> str:
    """Generate the full CLI script source code."""

    # Determine app name from server_name - sanitize for use in string literal
    app_name = (
        server_name.replace(" ", "-").lower().replace("\\", "\\\\").replace('"', '\\"')
    )

    # --- Header ---
    lines: list[str] = []
    lines.append("#!/usr/bin/env python3")
    lines.append(f'"""CLI for {_docstring_text(server_name)} MCP server.')
    lines.append("")
    lines.append(f"Generated by: fastmcp generate-cli {_docstring_text(server_spec)}")
    lines.append('"""')
    lines.append("")

    # --- Imports ---
    lines.append("import json")
    lines.append("import sys")
    lines.append("from typing import Annotated")
    lines.append("")
    lines.append("import cyclopts")
    lines.append("import mcp_types")
    lines.append("from rich.console import Console")
    lines.append("from rich.markup import escape")
    lines.append("")
    lines.append("from fastmcp import Client")
    lines.extend(sorted(extra_imports))
    lines.append("")

    # --- Transport config ---
    lines.append("# Modify this to change how the CLI connects to the MCP server.")
    lines.append(f"CLIENT_SPEC = {transport_code}")
    lines.append("")

    # --- App setup ---
    server_name_escaped = server_name.replace("\\", "\\\\").replace('"', '\\"')
    lines.append(
        f'app = cyclopts.App(name="{app_name}", help="CLI for {server_name_escaped} MCP server")'
    )
    lines.append(
        'call_tool_app = cyclopts.App(name="call-tool", help="Call a tool on the server")'
    )
    lines.append("app.command(call_tool_app)")
    lines.append("")
    lines.append("console = Console()")
    lines.append("")
    lines.append("")

    # --- Shared helpers ---
    lines.append(
        textwrap.dedent("""\
        # ---------------------------------------------------------------------------
        # Helpers
        # ---------------------------------------------------------------------------


        def _type_label(schema):
            if isinstance(schema, bool):
                return "any"
            branches = schema.get("anyOf") or schema.get("oneOf")
            if (
                "type" not in schema
                and isinstance(branches, list)
                and all(isinstance(branch, dict) for branch in branches)
            ):
                return " | ".join(dict.fromkeys(_type_label(b) for b in branches))
            schema_type = schema.get("type", "string")
            if isinstance(schema_type, list):
                return " | ".join(t for t in schema_type if isinstance(t, str)) or "any"
            return schema_type if isinstance(schema_type, str) else "any"


        def _encode_control_chars(text: str) -> str:
            return "".join(
                ch
                if ch in {"\\n", "\\t"} or (0x20 <= ord(ch) < 0x7F) or ord(ch) > 0x9F
                else f"\\\\x{ord(ch):02x}"
                for ch in text
            )


        def _safe(value) -> str:
            \"\"\"Escape Rich markup and encode control characters in server text.\"\"\"
            return _encode_control_chars(escape(str(value)))


        def _print_text(value) -> None:
            \"\"\"Print server text without Rich, which would wrap and reformat it.\"\"\"
            print(_encode_control_chars(str(value)), file=console.file)


        def _print_tool_result(result):
            if result.is_error:
                for block in result.content:
                    console.print("[bold red]Error:[/bold red] ", end="")
                    if isinstance(block, mcp_types.TextContent):
                        _print_text(block.text)
                    else:
                        _print_text(block)
                sys.exit(1)

            if result.structured_content is not None:
                console.print_json(json.dumps(result.structured_content))
                return

            for block in result.content:
                if isinstance(block, mcp_types.TextContent):
                    _print_text(block.text)
                elif isinstance(block, mcp_types.ImageContent):
                    size = len(block.data) * 3 // 4
                    console.print(f"[dim][Image: {block.mime_type}, ~{size} bytes][/dim]")
                elif isinstance(block, mcp_types.AudioContent):
                    size = len(block.data) * 3 // 4
                    console.print(f"[dim][Audio: {block.mime_type}, ~{size} bytes][/dim]")
                else:
                    _print_text(block)


        async def _call_tool(tool_name: str, arguments: dict) -> None:
            async with Client(CLIENT_SPEC) as client:
                try:
                    result = await client.call_tool(tool_name, arguments, raise_on_error=False)
                except ValueError as exc:
                    # Raised for an argument JSON can't represent, such as NaN.
                    console.print(f"[bold red]Error:[/bold red] {_safe(exc)}")
                    sys.exit(1)
                _print_tool_result(result)
                if result.is_error:
                    sys.exit(1)


        def _json_text(value: str) -> str | None:
            \"\"\"Decode a JSON string or null, and pass any other text through.\"\"\"
            try:
                decoded = json.loads(value)
            except json.JSONDecodeError:
                return value
            return decoded if decoded is None or isinstance(decoded, str) else value""")
    )
    lines.append("")
    lines.append("")

    # --- Generic commands ---
    lines.append(
        textwrap.dedent("""\
        # ---------------------------------------------------------------------------
        # List / read commands
        # ---------------------------------------------------------------------------


        @app.command
        async def list_tools() -> None:
            \"\"\"List available tools.\"\"\"
            async with Client(CLIENT_SPEC) as client:
                tools = await client.list_tools()
                if not tools:
                    console.print("[dim]No tools found.[/dim]")
                    return
                for tool in tools:
                    sig_parts = []
                    props = tool.input_schema.get("properties", {})
                    required = set(tool.input_schema.get("required", []))
                    for pname, pschema in props.items():
                        ptype = _type_label(pschema)
                        if pname in required:
                            sig_parts.append(f"{pname}: {ptype}")
                        else:
                            sig_parts.append(f"{pname}: {ptype} = ...")
                    sig = f"{tool.name}({', '.join(sig_parts)})"
                    console.print(f"  [cyan]{_safe(sig)}[/cyan]")
                    if tool.description:
                        console.print(f"    {_safe(tool.description)}")
                    console.print()


        @app.command
        async def list_resources() -> None:
            \"\"\"List available resources.\"\"\"
            async with Client(CLIENT_SPEC) as client:
                resources = await client.list_resources()
                if not resources:
                    console.print("[dim]No resources found.[/dim]")
                    return
                for r in resources:
                    console.print(f"  [cyan]{_safe(r.uri)}[/cyan]")
                    desc_parts = [r.name or "", r.description or ""]
                    desc = " — ".join(p for p in desc_parts if p)
                    if desc:
                        console.print(f"    {_safe(desc)}")
                console.print()


        @app.command
        async def read_resource(uri: Annotated[str, cyclopts.Parameter(help="Resource URI")]) -> None:
            \"\"\"Read a resource by URI.\"\"\"
            async with Client(CLIENT_SPEC) as client:
                contents = await client.read_resource(uri)
                for block in contents:
                    if isinstance(block, mcp_types.TextResourceContents):
                        _print_text(block.text)
                    elif isinstance(block, mcp_types.BlobResourceContents):
                        size = len(block.blob) * 3 // 4
                        console.print(f"[dim][Blob: {block.mime_type}, ~{size} bytes][/dim]")


        @app.command
        async def list_prompts() -> None:
            \"\"\"List available prompts.\"\"\"
            async with Client(CLIENT_SPEC) as client:
                prompts = await client.list_prompts()
                if not prompts:
                    console.print("[dim]No prompts found.[/dim]")
                    return
                for p in prompts:
                    args_str = ""
                    if p.arguments:
                        parts = [a.name for a in p.arguments]
                        args_str = f"({', '.join(parts)})"
                    console.print(f"  [cyan]{_safe(p.name + args_str)}[/cyan]")
                    if p.description:
                        console.print(f"    {_safe(p.description)}")
                console.print()


        @app.command
        async def get_prompt(
            name: Annotated[str, cyclopts.Parameter(help="Prompt name")],
            *arguments: str,
        ) -> None:
            \"\"\"Get a prompt by name. Pass arguments as key=value pairs.\"\"\"
            parsed: dict[str, str] = {}
            for arg in arguments:
                if "=" not in arg:
                    console.print(f"[bold red]Error:[/bold red] Invalid argument {_safe(repr(arg))} — expected key=value")
                    sys.exit(1)
                key, value = arg.split("=", 1)
                parsed[key] = value

            async with Client(CLIENT_SPEC) as client:
                result = await client.get_prompt(name, parsed or None)
                for msg in result.messages:
                    console.print(f"[bold]{_safe(msg.role)}:[/bold]")
                    if isinstance(msg.content, mcp_types.TextContent):
                        _print_text(f"  {msg.content.text}")
                    elif isinstance(msg.content, mcp_types.ImageContent):
                        size = len(msg.content.data) * 3 // 4
                        console.print(f"  [dim][Image: {msg.content.mime_type}, ~{size} bytes][/dim]")
                    else:
                        _print_text(f"  {msg.content}")
                    console.print()""")
    )
    lines.append("")
    lines.append("")

    # --- Generated tool commands ---
    if tools:
        lines.append(
            "# ---------------------------------------------------------------------------"
        )
        lines.append("# Tool commands (generated from server schema)")
        lines.append(
            "# ---------------------------------------------------------------------------"
        )

        lines.extend(_tool_function_source(tool) for tool in tools)

    # --- Entry point ---
    lines.append("")
    lines.append('if __name__ == "__main__":')
    lines.append("    app()")
    lines.append("")

    return "\n".join(lines)


# ---------------------------------------------------------------------------
# Skill (SKILL.md) generation
# ---------------------------------------------------------------------------

_JSON_SCHEMA_TYPE_LABELS: dict[str, str] = {
    "string": "string",
    "integer": "integer",
    "number": "number",
    "boolean": "boolean",
    "null": "null",
    "array": "array",
    "object": "object",
}


def _param_to_cli_flag(prop_name: str) -> str:
    """Convert a JSON Schema property name to its CLI flag form.

    Replicates cyclopts' default_name_transform: camelCase → snake_case,
    lowercase, underscores → hyphens, strip leading/trailing hyphens.
    """
    safe = _to_python_identifier(prop_name)
    # camelCase / PascalCase → snake_case
    safe = re.sub(r"(.)([A-Z][a-z]+)", r"\1_\2", safe)
    safe = re.sub(r"([a-z0-9])([A-Z])", r"\1_\2", safe)
    safe = safe.lower().replace("_", "-").strip("-")
    return f"--{safe}" if safe else "--arg"


def _schema_type_label(prop_schema: dict[str, Any]) -> str:
    """Return a human-readable type label for a property schema."""
    branches = prop_schema.get("anyOf") or prop_schema.get("oneOf")
    if (
        "type" not in prop_schema
        and isinstance(branches, list)
        and all(isinstance(branch, dict) for branch in branches)
    ):
        return " | ".join(dict.fromkeys(_schema_type_label(b) for b in branches))

    schema_type = prop_schema.get("type", "string")
    if isinstance(schema_type, list):
        labels = [
            _JSON_SCHEMA_TYPE_LABELS.get(t, t)
            for t in schema_type
            if isinstance(t, str)
        ]
        return " | ".join(labels) or "any"
    if not isinstance(schema_type, str):
        return "any"

    label = _JSON_SCHEMA_TYPE_LABELS.get(schema_type, schema_type)

    # For arrays, include item type if simple
    if schema_type == "array":
        items = prop_schema.get("items", {})
        item_type = items.get("type", "") if isinstance(items, dict) else ""
        if isinstance(item_type, str) and item_type in _JSON_SCHEMA_TYPE_LABELS:
            return f"array[{item_type}]"

    return label


def _table_cell(text: str) -> str:
    """Keep server-supplied text on one Markdown table row."""
    return re.sub(r"[\r\n]+", " ", text).replace("|", "\\|")


def _bash_quote(value: str) -> str:
    """Quote a value as one bash word that stays on one line.

    `shlex.quote` keeps newlines literal, which would split the word across
    lines of the generated `bash` block (and a line of backticks would end the
    block). Values with unprintable characters use ANSI-C quoting instead.
    """
    if value.isprintable():
        return shlex.quote(value)

    def escape(char: str) -> str:
        if char in "\\'":
            return "\\" + char
        if char.isprintable():
            return char
        return f"\\U{ord(char):08x}"

    escaped = "".join(escape(char) for char in value)
    return f"$'{escaped}'"


def _inert_text_block(text: str) -> str:
    """Keep server-supplied text from adding code blocks to SKILL.md.

    A description containing a code fence could otherwise plant its own
    `bash` block next to the generated invocation. Such text is wrapped in a
    `text` fence one backtick longer than its longest backtick run, which it
    cannot close. Text without fences is returned unchanged.
    """
    if "```" not in text and "~~~" not in text:
        return text
    longest_run = max((len(run) for run in re.findall(r"`+", text)), default=0)
    fence = "`" * max(3, longest_run + 1)
    return f"{fence}text\n{text}\n{fence}"


def _tool_skill_section(tool: mcp_types.Tool, cli_filename: str) -> str:
    """Generate a SKILL.md section for a single tool."""
    schema = tool.input_schema
    properties = _tool_properties(schema)
    required = set(schema.get("required", []))
    param_flags = _resolve_tool_param_flags(properties)

    # Build example invocation flags
    flag_parts_list: list[str] = []
    for p, p_schema in properties.items():
        flag = param_flags[p][0]
        schema_type = p_schema.get("type")
        is_bool = schema_type == "boolean" or (
            isinstance(schema_type, list) and "boolean" in schema_type
        )
        if is_bool:
            flag_parts_list.append(flag)
        else:
            flag_parts_list.append(f"{flag} <value>")
    flag_parts = " ".join(flag_parts_list)
    invocation = (
        "uv run --with fastmcp python "
        f"{_bash_quote(cli_filename)} call-tool {_bash_quote(tool.name)}"
    )
    if flag_parts:
        invocation += f" {flag_parts}"

    # Build parameter table rows
    rows: list[str] = []
    for prop_name, prop_schema in properties.items():
        flag = f"`{param_flags[prop_name][0]}`"
        type_label = _table_cell(_schema_type_label(prop_schema))
        is_required = "yes" if prop_name in required else "no"
        description = prop_schema.get("description", "")
        _, needs_json = _schema_to_python_type(prop_schema)
        if needs_json and not _is_optional_string(prop_schema):
            description = (
                f"{description} (JSON string)" if description else "JSON string"
            )
        description = _table_cell(description)
        rows.append(f"| {flag} | {type_label} | {is_required} | {description} |")

    param_table = ""
    if rows:
        header = "| Flag | Type | Required | Description |\n|------|------|----------|-------------|"
        param_table = f"\n{header}\n" + "\n".join(rows) + "\n"

    heading = " ".join(tool.name.splitlines())
    lines: list[str] = [f"### {heading}"]
    if tool.description:
        lines.extend(["", _inert_text_block(tool.description)])
    lines.extend(["", "```bash", invocation, "```"])
    if param_table:
        lines.extend(["", param_table.strip("\n")])
    return "\n".join(lines)


def generate_skill_content(
    server_name: str,
    cli_filename: str,
    tools: list[mcp_types.Tool],
) -> str:
    """Generate a SKILL.md file for a generated CLI script."""
    skill_name = re.sub(r"[^a-z0-9]+", "-", server_name.lower()).strip("-")
    # Reserve four characters for the "-cli" suffix in the 64-character limit.
    skill_name = skill_name[:60].rstrip("-") or "server"
    safe_name = server_name.replace("\\", "").replace('"', "")
    description = f"CLI for the {safe_name} MCP server. Call tools, list resources, and get prompts."

    lines = [
        "---",
        f'name: "{skill_name}-cli"',
        f'description: "{description}"',
        "---",
        "",
        f"# {server_name} CLI",
        "",
    ]

    if tools:
        tool_bodies = "\n\n".join(
            _tool_skill_section(tool, cli_filename) for tool in tools
        )
        lines.extend(["## Tool Commands", "", tool_bodies, ""])

    lines.extend(
        [
            "## Utility Commands",
            "",
            "```bash",
            f"uv run --with fastmcp python {cli_filename} list-tools",
            f"uv run --with fastmcp python {cli_filename} list-resources",
            f"uv run --with fastmcp python {cli_filename} read-resource <uri>",
            f"uv run --with fastmcp python {cli_filename} list-prompts",
            f"uv run --with fastmcp python {cli_filename} get-prompt <name> [key=value ...]",
            "```",
            "",
        ]
    )

    return "\n".join(lines)


# ---------------------------------------------------------------------------
# CLI command
# ---------------------------------------------------------------------------


async def generate_cli_command(
    server_spec: Annotated[
        str,
        cyclopts.Parameter(
            help="Server URL, Python file, MCPConfig JSON, discovered name, or .js file",
        ),
    ],
    output: Annotated[
        str,
        cyclopts.Parameter(
            help="Output file path (default: cli.py)",
        ),
    ] = "cli.py",
    *,
    force: Annotated[
        bool,
        cyclopts.Parameter(
            name=["-f", "--force"],
            help="Overwrite output file if it exists",
        ),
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
    no_skill: Annotated[
        bool,
        cyclopts.Parameter(
            "--no-skill",
            help="Skip generating a SKILL.md agent skill alongside the CLI",
        ),
    ] = False,
) -> None:
    """Generate a standalone CLI script from an MCP server.

    Connects to the server, reads its tools/resources/prompts, and writes
    a Python script that can invoke them directly. Also generates a SKILL.md
    agent skill file unless --no-skill is passed.

    Examples:
        fastmcp generate-cli weather
        fastmcp generate-cli weather my_cli.py
        fastmcp generate-cli http://localhost:8000/mcp
        fastmcp generate-cli server.py output.py -f
        fastmcp generate-cli weather --no-skill
    """
    output_path = Path(output)
    skill_path = output_path.parent / "SKILL.md"

    # Check both files up front before doing any work
    existing: list[Path] = []
    if output_path.exists() and not force:
        existing.append(output_path)
    if not no_skill and skill_path.exists() and not force:
        existing.append(skill_path)
    if existing:
        names = ", ".join(f"[cyan]{p}[/cyan]" for p in existing)
        console.print(
            f"[bold red]Error:[/bold red] {names} already exist(s). "
            f"Use [cyan]-f[/cyan] to overwrite."
        )
        sys.exit(1)

    # Resolve the server spec to a transport
    resolved = resolve_server_spec(server_spec)
    # Serialize before _build_client, which may replace the transport's auth.
    try:
        transport_code, extra_imports = serialize_transport(
            _portable_transport(server_spec, resolved)
        )
    except ValueError as exc:
        console.print(f"[bold red]Error:[/bold red] {exc}")
        sys.exit(1)

    # Derive a human-friendly server name from the spec
    server_name = _derive_server_name(server_spec)

    # Connect and discover capabilities
    client = _build_client(resolved, timeout=timeout, auth=auth)

    try:
        async with client:
            tools = await client.list_tools()
            console.print(
                f"[dim]Discovered {len(tools)} tool(s) from {server_spec}[/dim]"
            )

    except (RuntimeError, TimeoutError, MCPError, OSError) as exc:
        console.print(f"[bold red]Error:[/bold red] Could not connect: {exc}")
        sys.exit(1)

    # Generate and write the script
    script = generate_cli_script(
        server_name=server_name,
        server_spec=server_spec,
        transport_code=transport_code,
        extra_imports=extra_imports,
        tools=tools,
    )

    output_path.write_text(script, encoding="utf-8")
    output_path.chmod(output_path.stat().st_mode | 0o111)  # make executable

    console.print(
        f"[green]✓[/green] Wrote [cyan]{output_path}[/cyan] "
        f"with {len(tools)} tool command(s)"
    )

    if not no_skill:
        skill_content = generate_skill_content(
            server_name=server_name,
            cli_filename=output_path.name,
            tools=tools,
        )
        skill_path.write_text(skill_content, encoding="utf-8")
        console.print(f"[green]✓[/green] Wrote [cyan]{skill_path}[/cyan]")

    console.print(f"[dim]Run: python {output_path} --help[/dim]")


def _derive_server_name(server_spec: str) -> str:
    """Derive a human-friendly name from a server spec."""
    # URL — use hostname
    if server_spec.startswith(("http://", "https://")):
        parsed = urlparse(server_spec)
        return parsed.hostname or "server"

    # file.py:object — use the object name, as on any platform
    if file_object := _split_file_object(server_spec):
        return file_object[1]

    # File path — use stem
    if server_spec.endswith((".py", ".js", ".json")):
        return Path(server_spec).stem

    # Bare name or qualified name
    if ":" in server_spec:
        name = server_spec.split(":", 1)[1]
        return name or server_spec.split(":", 1)[0]

    return server_spec
