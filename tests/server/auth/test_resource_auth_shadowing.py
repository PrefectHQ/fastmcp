from collections.abc import Sequence

import pytest
from mcp import MCPError
from mcp.server.auth.middleware.auth_context import auth_context_var
from mcp.server.auth.middleware.bearer_auth import AuthenticatedUser

from fastmcp import Client, FastMCP
from fastmcp.resources import Resource
from fastmcp.server import create_proxy
from fastmcp.server.auth import AccessToken, require_scopes, restrict_tag
from fastmcp.server.middleware import Middleware
from fastmcp.server.middleware.authorization import AuthMiddleware
from fastmcp.server.providers.proxy import ProxyProvider
from fastmcp.server.transforms import GetResourceNext, Transform
from fastmcp.utilities.versions import VersionSpec


class ProtectConcreteResources(Transform):
    async def list_resources(self, resources: Sequence[Resource]) -> Sequence[Resource]:
        return [
            resource.model_copy(update={"auth": require_scopes("admin")})
            for resource in resources
        ]

    async def get_resource(
        self,
        uri: str,
        call_next: GetResourceNext,
        *,
        version: VersionSpec | None = None,
    ) -> Resource | None:
        resource = await call_next(uri, version=version)
        if resource is not None:
            return resource.model_copy(update={"auth": require_scopes("admin")})
        return None


@pytest.mark.parametrize(
    "placement", ["direct", "local", "server", "provider", "mounted"]
)
@pytest.mark.parametrize("allowed", [False, True])
async def test_concrete_resource_auth_shadows_template(
    placement: str, allowed: bool
) -> None:
    backend = FastMCP()

    @backend.resource(
        "secret://data", auth=require_scopes("admin") if placement == "direct" else None
    )
    def secret() -> str:
        return "SECRET"

    @backend.resource("secret://{name}")
    def public(name: str) -> str:
        return f"PUBLIC {name}"

    server = backend
    uri = "secret://data"
    other_uri = "secret://other"
    if placement == "local":
        backend.add_transform(ProtectConcreteResources())
    elif placement not in {"direct", "local"}:
        gateway = FastMCP()
        provider = ProxyProvider(lambda: Client(backend))
        if placement == "provider":
            provider.add_transform(ProtectConcreteResources())
        else:
            gateway.add_transform(ProtectConcreteResources())
        gateway.add_provider(provider)
        server = gateway
        if placement == "mounted":
            server = FastMCP()
            server.mount(gateway, namespace="child")
            uri = "secret://child/data"
            other_uri = "secret://child/other"

    token = AccessToken(
        token="test", client_id="test", scopes=["admin"] if allowed else []
    )
    context_token = auth_context_var.set(AuthenticatedUser(token))
    try:
        assert (await server.get_resource(uri) is not None) is allowed
        async with Client(server) as client:
            assert len(await client.list_resources()) == int(allowed)
            if allowed:
                result = await client.read_resource(uri)
                assert result[0].text == "SECRET"
            else:
                with pytest.raises(
                    MCPError, match="Unknown resource|Resource not found"
                ):
                    await client.read_resource(uri)
            result = await client.read_resource(other_uri)
            assert result[0].text == "PUBLIC other"
    finally:
        auth_context_var.reset(context_token)


def _gateway_with_report_backend(placement: str, gate: str) -> tuple[FastMCP, str]:
    backend = FastMCP()

    @backend.resource("docs://reports/board-minutes", tags={"admin"})
    def board_minutes() -> str:
        return "SECRET"

    @backend.resource("docs://reports/{name}")
    def report(name: str) -> str:
        return f"PUBLIC {name}"

    prefix = "docs://reports/"
    if placement == "proxy":
        gateway = create_proxy(backend)
    else:
        gateway = FastMCP()
        if placement == "namespaced":
            gateway.mount(backend, namespace="b")
            prefix = "docs://b/reports/"
        else:
            gateway.mount(backend)

    if gate == "middleware":
        gateway.add_middleware(
            AuthMiddleware(auth=restrict_tag("admin", scopes=["admin"]))
        )
    else:
        gateway.disable(tags={"admin"})
    return gateway, prefix


@pytest.mark.parametrize("placement", ["mounted", "namespaced", "proxy"])
@pytest.mark.parametrize("gate", ["middleware", "disable"])
@pytest.mark.parametrize(
    "spelling",
    ["board-minute%73", "board%2Dminutes", "board%2dminutes", "board-minutes#x"]
    + ["board-minutes?"],
)
async def test_respelled_uri_does_not_bypass_concrete_resource_gate(
    placement: str, gate: str, spelling: str
) -> None:
    gateway, prefix = _gateway_with_report_backend(placement, gate)

    token = AccessToken(token="test", client_id="test", scopes=[])
    context_token = auth_context_var.set(AuthenticatedUser(token))
    try:
        async with Client(gateway) as client:
            with pytest.raises(MCPError):
                await client.read_resource(prefix + spelling)
            result = await client.read_resource(prefix + "other")
            assert result[0].text == "PUBLIC other"
    finally:
        auth_context_var.reset(context_token)


async def test_respelled_uri_reads_concrete_resource_when_authorized() -> None:
    gateway, prefix = _gateway_with_report_backend("mounted", "middleware")

    token = AccessToken(token="test", client_id="test", scopes=["admin"])
    context_token = auth_context_var.set(AuthenticatedUser(token))
    try:
        async with Client(gateway) as client:
            result = await client.read_resource(prefix + "board-minute%73")
            assert result[0].text == "SECRET"
    finally:
        auth_context_var.reset(context_token)


async def test_middleware_sees_concrete_uri_for_respelled_read() -> None:
    seen: list[str] = []

    class RecordUri(Middleware):
        async def on_read_resource(self, context, call_next):
            seen.append(str(context.message.uri))
            return await call_next(context)

    gateway, prefix = _gateway_with_report_backend("mounted", "middleware")
    gateway.middleware.clear()
    gateway.add_middleware(RecordUri())

    async with Client(gateway) as client:
        await client.read_resource(prefix + "board-minute%73")
    assert seen == [prefix + "board-minutes"]


@pytest.mark.parametrize("placement", ["mounted", "proxy"])
@pytest.mark.parametrize("gate", ["middleware", "disable"])
async def test_respelled_uri_does_not_bypass_narrower_template_gate(
    placement: str, gate: str
) -> None:
    backend = FastMCP()

    @backend.resource("docs://admin/{id}", tags={"admin"})
    def admin_doc(id: str) -> str:
        return f"SECRET {id}"

    @backend.resource("docs://{section}/{id}")
    def doc(section: str, id: str) -> str:
        return f"PUBLIC {section} {id}"

    if placement == "proxy":
        gateway = create_proxy(backend)
    else:
        gateway = FastMCP()
        gateway.mount(backend)
    if gate == "middleware":
        gateway.add_middleware(
            AuthMiddleware(auth=restrict_tag("admin", scopes=["admin"]))
        )
    else:
        gateway.disable(tags={"admin"})

    token = AccessToken(token="test", client_id="test", scopes=[])
    context_token = auth_context_var.set(AuthenticatedUser(token))
    try:
        async with Client(gateway) as client:
            with pytest.raises(MCPError):
                await client.read_resource("docs://%61dmin/5")
            result = await client.read_resource("docs://public/5")
            assert result[0].text == "PUBLIC public 5"
    finally:
        auth_context_var.reset(context_token)


@pytest.mark.parametrize(
    "uri",
    ["docs://%61dmin/a%2Fb", "docs://%61dmin/5?q=x"],
)
async def test_middleware_authorizes_final_target_of_respelled_read(uri: str) -> None:
    server = FastMCP()

    @server.resource("docs://admin/{id*}")
    def admin_path(id: str) -> str:
        return f"PUBLIC admin {id}"

    @server.resource("docs://{section}/{id}{?q}")
    def doc(section: str, id: str, q: str = "") -> str:
        return f"PUBLIC {section} {id}"

    @server.resource("docs://admin/a/b", tags={"admin"})
    def admin_ab() -> str:
        return "SECRET"

    @server.resource("docs://admin/5", tags={"admin"})
    def admin_5() -> str:
        return "SECRET"

    server.add_middleware(AuthMiddleware(auth=restrict_tag("admin", scopes=["admin"])))

    token = AccessToken(token="test", client_id="test", scopes=[])
    context_token = auth_context_var.set(AuthenticatedUser(token))
    try:
        async with Client(server) as client:
            try:
                result = await client.read_resource(uri)
            except MCPError:
                return
            assert result[0].text != "SECRET"
    finally:
        auth_context_var.reset(context_token)
