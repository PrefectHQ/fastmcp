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


@pytest.mark.parametrize("mode", ["legacy", "auto"])
async def test_returned_http_resource_uri_matches_canonical_listing(mode: str) -> None:
    raw_parent = "http://EXAMPLE.test//docs"
    raw_child = "http://EXAMPLE.test//docs/child"
    parent_uri = "http://example.test//docs"
    child_uri = "http://example.test//docs/child"

    async def list_resources(
        ctx: Any, params: mcp_types.PaginatedRequestParams | None
    ) -> mcp_types.ListResourcesResult:
        return mcp_types.ListResourcesResult(
            resources=[
                mcp_types.Resource(name="parent", uri=raw_parent),
                mcp_types.Resource(name="child", uri=raw_child),
            ]
        )

    async def read_resource(
        ctx: Any, params: mcp_types.ReadResourceRequestParams
    ) -> mcp_types.ReadResourceResult:
        if str(params.uri) == parent_uri:
            uris = [(raw_parent, "parent"), (raw_child, "child")]
        elif str(params.uri) == child_uri:
            uris = [(raw_child, "child")]
        else:
            raise AssertionError(f"unexpected request: {params.uri}")
        return mcp_types.ReadResourceResult(
            contents=[
                mcp_types.TextResourceContents(
                    uri=uri, text=value, mime_type="text/plain"
                )
                for uri, value in uris
            ]
        )

    backend = Server(
        "canonical-http-backend",
        on_list_resources=list_resources,
        on_read_resource=read_resource,
    )
    app = backend.streamable_http_app(stateless_http=True)
    async with run_asgi_lifespan(app):
        upstream = ASGIServer("http://127.0.0.1:8000/mcp", app, "http")
        gateway = FastMCP("gateway")
        gateway.mount(create_proxy(upstream.transport()), "api")
        async with Client(gateway, mode=mode) as client:
            parent = "http://api/example.test//docs"
            child = "http://api/example.test//docs/child"
            listed = {str(r.uri) for r in await client.list_resources()}
            assert {parent, child} <= listed
            result = await client.read_resource(parent)
            assert [str(item.uri) for item in result] == [parent, child]
            assert [item.text for item in result] == ["parent", "child"]
            fetched = await client.read_resource(str(result[1].uri))
            assert [item.model_dump() for item in fetched] == [result[1].model_dump()]


@pytest.mark.parametrize("template", [False, True])
async def test_hidden_parent_mounted_twin_projects_returned_uris(
    template: bool,
) -> None:
    from fastmcp.resources import ResourceContent, ResourceResult

    child = FastMCP("child")
    gateway = FastMCP("gateway")

    def contents() -> ResourceResult:
        return ResourceResult(
            contents=[ResourceContent("visible", uri="data://bundle/child")]
        )

    if template:

        @gateway.resource("data://api/collection/{name}")
        def hidden_template(name: str) -> str:
            raise AssertionError("hidden parent template must not be called")

        @child.resource("data://collection/{name}", tags={"visible"})
        def visible_template(name: str) -> ResourceResult:
            return contents()

        request = "data://api/collection/demo"
    else:

        @gateway.resource("data://api/bundle")
        def hidden_resource() -> str:
            raise AssertionError("hidden parent resource must not be called")

        @child.resource("data://bundle", tags={"visible"})
        def visible_resource() -> ResourceResult:
            return contents()

        request = "data://api/bundle"

    @child.resource("data://bundle/child", tags={"visible"})
    def visible_child() -> str:
        return "visible"

    gateway.mount(child, "api")
    gateway.enable(tags={"visible"}, only=True)
    async with Client(gateway) as client:
        result = await client.read_resource(request)
        assert [str(item.uri) for item in result] == ["data://api/bundle/child"]
        assert result[0].text == "visible"
        fetched = await client.read_resource(str(result[0].uri))
        assert [item.model_dump() for item in fetched] == [result[0].model_dump()]
