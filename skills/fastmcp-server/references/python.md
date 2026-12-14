# Python: FastMCP

Use the standalone `fastmcp` package. Its API differs from
`mcp.server.fastmcp` in the official Python SDK.

## Version and docs

Check the installed version with
`uv run python -c "import fastmcp; print(fastmcp.__version__)"` or the
project's own environment. In https://gofastmcp.com/llms.txt, unversioned pages
describe FastMCP 4 and pages under `/v3/` describe FastMCP 3. Read pages
through their `.md` URLs instead of loading `llms-full.txt`.

## Schemas

FastMCP builds tool schemas from type annotations and docstrings. Use
`Literal` or enums for closed choices and `Annotated[..., Field(description=...)]`
for parameter meaning. A wrapper around a tool function must keep its signature
and docstring, for example with `functools.wraps`, or the schema loses them.

## Errors

Raise `ToolError`, `ResourceError`, or `PromptError` from `fastmcp.exceptions`
for messages meant for the client. With `mask_error_details=True`, other
exceptions such as `ValueError` lose their message, while these explicit errors
stay visible, so keep backend details out of them.

## Testing

`fastmcp.Client` connects directly to a server object with no network:

```python
from fastmcp import Client

async with Client(mcp) as client:
    result = await client.call_tool("search_notes", {"query": "mcp"})
```

See https://gofastmcp.com/development/tests.md for test patterns.

## Composition and transforms

Namespaces change component names and resource URIs, but not URI text inside
prompt messages. When a prompt must work both alone and mounted, have it tell
the client to look up the resource template instead of hardcoding a child URI.
Providers added through transforms are not discoverable as skills; mount a
server instead.

## Skills

`SkillsDirectoryProvider` and `SkillCatalogProvider` serve skill files as
resources and answer `skills/list` and `skills/get`. Read
https://gofastmcp.com/servers/skills.md for the installed version.
