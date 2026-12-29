"""Regression for proxy mounts preserving the URIs of multiple returned resources."""

import base64
from typing import Any

import mcp_types
import pytest
from mcp.server.lowlevel.server import Server

from fastmcp import FastMCP
from fastmcp.client import Client
from fastmcp.server import create_proxy
from fastmcp.utilities.asgi_transport import run_asgi_lifespan
from fastmcp.utilities.tests import ASGIServer


@pytest.mark.parametrize("mode", ["legacy", "auto"])
@pytest.mark.parametrize("nested", [False, True])
async def test_read_returned_child_uris_through_same_mount(
    mode: str, nested: bool
) -> None:
    names = ("bundle", "bundle/a", "bundle/b", "single")

    async def list_resources(
        ctx: Any, params: mcp_types.PaginatedRequestParams | None
    ) -> mcp_types.ListResourcesResult:
        return mcp_types.ListResourcesResult(
            resources=[
                mcp_types.Resource(name=name, uri=f"data://{name}") for name in names
            ],
        )

    def item(
        uri: str,
    ) -> mcp_types.TextResourceContents | mcp_types.BlobResourceContents:
        if uri.endswith("/b"):
            return mcp_types.BlobResourceContents(
                uri=uri,
                blob=base64.b64encode(b"\x00\x80\xff").decode(),
                mime_type="application/octet-stream",
                _meta={"key": "b"},
            )
        return mcp_types.TextResourceContents(
            uri=uri,
            text="alpha" if uri.endswith("/a") else "control",
            mime_type="text/plain",
            _meta={"key": "a" if uri.endswith("/a") else "single"},
        )

    async def read_resource(
        ctx: Any, params: mcp_types.ReadResourceRequestParams
    ) -> mcp_types.ReadResourceResult:
        uri = str(params.uri)
        if uri == "data://bundle":
            return mcp_types.ReadResourceResult(
                contents=[item("data://bundle/a"), item("data://bundle/b")]
            )
        if uri not in {f"data://{name}" for name in names}:
            raise AssertionError(f"unexpected backend resource read: {uri}")
        return mcp_types.ReadResourceResult(contents=[item(uri)])

    backend = Server(
        "independent-backend",
        on_list_resources=list_resources,
        on_read_resource=read_resource,
    )
    app = backend.streamable_http_app(stateless_http=True)
    async with run_asgi_lifespan(app):
        upstream = ASGIServer("http://127.0.0.1:8000/mcp", app, "http")
        proxy = create_proxy(upstream.transport())
        gateway = FastMCP("outer")
        if nested:
            inner = FastMCP("inner")
            inner.mount(proxy, "inner")
            gateway.mount(inner, "outer")
            prefix = "outer/inner"
        else:
            gateway.mount(proxy, "api")
            prefix = "api"
        async with Client(gateway, mode=mode) as client:
            control = await client.read_resource(f"data://{prefix}/single")
            assert [str(x.uri) for x in control] == [f"data://{prefix}/single"]
            assert isinstance(control[0], mcp_types.TextResourceContents)
            assert control[0].text == "control"
            listed = {str(r.uri) for r in await client.list_resources()}
            expected = [f"data://{prefix}/bundle/a", f"data://{prefix}/bundle/b"]
            assert set(expected) <= listed
            parent = await client.read_resource(f"data://{prefix}/bundle")
            assert [str(x.uri) for x in parent] == expected
            assert len(parent) == 2
            assert isinstance(parent[0], mcp_types.TextResourceContents)
            assert parent[0].text == "alpha"
            assert isinstance(parent[1], mcp_types.BlobResourceContents)
            assert base64.b64decode(parent[1].blob) == b"\x00\x80\xff"
            for returned in parent:
                child = await client.read_resource(str(returned.uri))
                assert len(child) == 1
                assert child[0].model_dump() == returned.model_dump()
