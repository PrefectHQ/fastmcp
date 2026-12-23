"""A proxied read reaches only the resource the proxy matched and screened."""

import time
from typing import Literal

import pytest
from mcp.shared.exceptions import MCPError

from fastmcp import Client, FastMCP
from fastmcp.resources import ResourceSecurity
from fastmcp.server import create_proxy
from fastmcp.server.providers.proxy import ProxyTemplate


@pytest.fixture
def proxy() -> FastMCP:
    backend = FastMCP("backend", resource_security=None)

    @backend.resource("res://h/docs/{path*}/meta")
    def docs_meta(path: str) -> str:
        return f"template:{path}"

    @backend.resource("res://h/docs/meta")
    def internal() -> str:
        return "internal"

    @backend.resource("res://h/files{?paths}")
    def files(paths: list[str] = []) -> str:
        return "|".join(paths)

    return create_proxy(backend)


@pytest.mark.parametrize("mode", ["auto", "legacy"])
@pytest.mark.parametrize("path", ["x%2F..", "x%2F%2E%2E", "."])
async def test_dot_segments_do_not_reach_another_resource(
    proxy: FastMCP, mode: Literal["auto", "legacy"], path: str
):
    async with Client(proxy, mode=mode) as client:
        with pytest.raises(MCPError, match="Unknown resource|not found"):
            await client.session.read_resource(f"res://h/docs/{path}/meta")


@pytest.mark.parametrize(
    "query",
    [
        "paths=safe,..%2Fprivate%2Fsecret",
        "paths=safe,%2Fetc%2Fpasswd",
        "paths=safe&paths=..%2Fsecret",
    ],
)
async def test_each_forwarded_query_value_is_screened(proxy: FastMCP, query: str):
    async with Client(proxy) as client:
        with pytest.raises(MCPError, match="Unknown resource|not found"):
            await client.read_resource(f"res://h/files?{query}")


async def test_ordinary_values_are_forwarded(proxy: FastMCP):
    async with Client(proxy) as client:
        path = await client.read_resource("res://h/docs/a%2Fv1..v2/meta")
        query = await client.read_resource("res://h/files?paths=a%2Fb,c%2Cd")

    assert path[0].text == "template:a/v1..v2"
    assert query[0].text == "a/b|c,d"


@pytest.mark.parametrize("name", ["paths", "file-paths", "file.paths", "$paths"])
def test_query_values_are_screened_whatever_the_parameter_name(name: str):
    template = ProxyTemplate(
        client_factory=lambda: Client(FastMCP()),
        uri_template=f"res://h/files{{?{name}}}",
        name="files",
        parameters={},
    )
    uri = f"res://h/files?{name}=safe,..%2Fsecret"
    params = template.matches(uri)

    assert params is not None
    assert ResourceSecurity().validate(template.security_values(uri, params))


def test_screening_a_long_query_takes_linear_time():
    template = ProxyTemplate(
        client_factory=lambda: Client(FastMCP()),
        uri_template="res://h/files{?q}",
        name="files",
        parameters={},
    )
    uri = "res://h/files?" + "&".join(["q="] * 60_000)

    start = time.perf_counter()
    values = template.security_values(uri, {"q": ""})

    assert time.perf_counter() - start < 1
    assert isinstance(values["q"], list)
    assert len(values["q"]) == 120_001
