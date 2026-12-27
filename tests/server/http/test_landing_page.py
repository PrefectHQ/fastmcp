import re

import httpx2
import pytest
from mcp_types import Icon
from starlette.requests import Request
from starlette.responses import PlainTextResponse, Response

from fastmcp import FastMCP
from fastmcp.server.auth import StaticTokenVerifier
from fastmcp.server.auth.oauth_proxy.ui import create_consent_html, create_error_html
from fastmcp.server.branding import Branding
from fastmcp.server.landing import LandingPage

BROWSER = {"accept": "text/html,application/xhtml+xml,*/*;q=0.8"}


async def get(
    server: FastMCP,
    headers: dict[str, str] = BROWSER,
    *,
    stateless_http: bool = False,
) -> httpx2.Response:
    app = server.http_app(stateless_http=stateless_http)
    transport = httpx2.ASGITransport(app=app)
    async with app.lifespan(app):
        async with httpx2.AsyncClient(
            transport=transport, base_url="http://testserver"
        ) as client:
            return await client.get("/mcp", headers=headers)


@pytest.mark.parametrize("stateless_http", [False, True])
async def test_browser_sees_landing_page(stateless_http: bool):
    server = FastMCP("Reminders", version="1.2.3", description="Remember things.")

    response = await get(server, stateless_http=stateless_http)

    assert response.status_code == 200
    assert response.headers["content-type"].startswith("text/html")
    assert "Remember things." in response.text
    assert "v1.2.3" in response.text
    assert "claude mcp add --transport http reminders" in response.text


@pytest.mark.parametrize(
    "headers",
    [
        {"accept": "text/event-stream"},
        {**BROWSER, "mcp-protocol-version": "2025-11-25"},
        {**BROWSER, "mcp-session-id": "abc"},
    ],
)
async def test_mcp_requests_skip_landing_page(headers: dict[str, str]):
    response = await get(FastMCP("Reminders"), headers)

    assert response.headers["content-type"] == "application/json"


async def test_stateless_get_from_client_is_still_not_allowed():
    response = await get(
        FastMCP(), {"accept": "text/event-stream"}, stateless_http=True
    )

    assert response.status_code == 405


async def test_landing_page_can_be_turned_off():
    response = await get(FastMCP(landing_page=False))

    assert response.status_code != 200


async def test_landing_page_can_be_replaced():
    async def page(request: Request) -> Response:
        return PlainTextResponse("mine")

    response = await get(FastMCP(landing_page=page))

    assert response.text == "mine"


async def test_page_always_says_it_is_an_mcp_server():
    response = await get(FastMCP(description="Remember things."))

    assert "This is an MCP server." in response.text


async def test_clients_are_listed_in_order():
    response = await get(FastMCP())

    labels = re.findall(
        r'<label class="client-row"[^>]*>([^<]+)</label>', response.text
    )
    assert labels == [
        "FastMCP Gateway",
        "ChatGPT",
        "Codex",
        "Claude",
        "Claude Code",
        "Grok Build (Cursor)",
        "Other",
    ]


async def test_server_values_are_escaped():
    server = FastMCP("<script>alert(1)</script>", description="<img onerror=x>")

    response = await get(server)

    assert "<script>alert(1)</script>" not in response.text
    assert "<img onerror=x>" not in response.text


async def test_page_loads_without_sign_in_on_a_server_with_auth():
    response = await get(FastMCP(auth=StaticTokenVerifier(tokens={})))

    assert response.status_code == 200


async def test_server_icon_is_the_only_logo_in_the_card():
    icon = "https://example.com/icon.png"

    without_icon = await get(FastMCP())
    with_icon = await get(FastMCP(icons=[Icon(src=icon)]))

    assert 'class="logo"' not in without_icon.text
    assert f'<img src="{icon}"' in with_icon.text


async def test_gateway_can_be_left_out():
    server = FastMCP(landing_page=LandingPage(show_gateway=False))

    response = await get(server)

    assert "FastMCP Gateway" not in response.text
    assert 'href="https://gofastmcp.com/docs"' in response.text


async def test_branding_sets_accent_color():
    server = FastMCP(branding=Branding(accent_color="#7c3aed"))

    response = await get(server)

    assert "#7c3aed" in response.text


@pytest.mark.parametrize("color", ["red", "#12345", "#fff; } body {"])
def test_accent_color_must_be_hex(color: str):
    with pytest.raises(ValueError, match="hex color"):
        Branding(accent_color=color)


def test_consent_and_error_pages_use_branding():
    branding = Branding(accent_color="#7c3aed")
    server = FastMCP("Reminders", branding=branding)

    consent = create_consent_html(
        client_id="client",
        redirect_uri="http://localhost/callback",
        scopes=[],
        txn_id="txn",
        csrf_token="csrf",
        branding=branding,
    )
    error = create_error_html("Error", "Something failed.", server=server)

    assert "#7c3aed" in consent
    assert "#7c3aed" in error


async def test_landing_page_leaves_the_mcp_route_in_place():
    paths = [getattr(route, "path", None) for route in FastMCP().http_app().routes]

    assert paths.count("/mcp") == 1
