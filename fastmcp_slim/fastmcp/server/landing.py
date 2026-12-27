"""The page a browser sees when it opens a server's MCP endpoint."""

from __future__ import annotations

import base64
import hashlib
import html
import json
import re
import shlex
from collections.abc import Awaitable, Callable
from dataclasses import dataclass
from typing import TYPE_CHECKING
from urllib.parse import quote

from starlette.requests import Request
from starlette.responses import HTMLResponse, Response
from starlette.routing import Match, Route
from starlette.types import ASGIApp, Receive, Scope, Send

import fastmcp
from fastmcp.utilities.ui import (
    BUTTON_STYLES,
    FASTMCP_LOGO_URL,
    create_logo,
    create_page,
)

if TYPE_CHECKING:
    from fastmcp.server.server import FastMCP

FASTMCP_URL = "https://gofastmcp.com/docs"
GATEWAY_URL = "https://docs.horizon.prefect.io/servers/external"


@dataclass(frozen=True, kw_only=True)
class LandingPage:
    """Options for the default landing page.

    Args:
        show_gateway: Include steps for adding the server to FastMCP Gateway.
        extra_html: Trusted HTML to add to the bottom of the card. It is
            inserted unescaped, so never build it from visitor input.
    """

    show_gateway: bool = True
    extra_html: str | None = None


LandingPageHandler = Callable[[Request], Awaitable[Response]]


def _is_browser_visit(scope: Scope) -> bool:
    """Tell a person opening the URL apart from an MCP client."""
    if scope["type"] != "http" or scope["method"] != "GET":
        return False
    headers = Request(scope).headers
    return (
        "text/html" in headers.get("accept", "")
        and "mcp-protocol-version" not in headers
        and "mcp-session-id" not in headers
    )


class LandingPageMiddleware:
    """Answer browser visits to the MCP path and pass every other request on."""

    def __init__(self, app: ASGIApp, *, server: FastMCP, path: str) -> None:
        self.app = app
        landing_page = server.landing_page
        if callable(landing_page):
            endpoint = landing_page
        else:
            options = (
                landing_page if isinstance(landing_page, LandingPage) else LandingPage()
            )

            async def endpoint(request: Request) -> Response:
                return await _render_landing_page(request, server, options)

        self.route = Route(path, endpoint=endpoint, methods=["GET"])

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if _is_browser_visit(scope):
            match, child_scope = self.route.matches(scope)
            if match is Match.FULL:
                scope.update(child_scope)
                await self.route.handle(scope, receive, send)
                return
        await self.app(scope, receive, send)


_STYLES = """
    body { flex-direction: column; padding: 1rem 0; }
    h1 { margin-bottom: 0.25rem; }
    h1 a { color: inherit; text-decoration: none; }
    .version { font-size: 0.8125rem; color: #9ca3af; margin-bottom: 1rem; }
    .lead { font-size: 0.9375rem; line-height: 1.5; color: #4b5563; margin-bottom: 0.75rem; }
    .lead + .snippet { margin-top: 1.5rem; }
    .snippet {
        display: flex; align-items: flex-start; gap: 0.5rem; text-align: left;
        background: #f9fafb; border: 1px solid #e5e7eb; border-radius: 0.5rem;
        padding: 0.625rem 0.625rem 0.625rem 0.875rem;
    }
    .snippet pre {
        flex: 1; align-self: center; white-space: pre-wrap; overflow-wrap: anywhere;
        font-family: 'SF Mono', Monaco, Consolas, 'Courier New', monospace;
        font-size: 0.8125rem; line-height: 1.6; color: #111827;
    }
    .copy {
        padding: 0.25rem 0.625rem; font-size: 0.75rem; background: #ffffff;
        border: 1px solid #e5e7eb; color: #374151;
    }
    h2 {
        font-size: 0.875rem; font-weight: 600; color: #6b7280;
        text-align: left; margin: 1.5rem 0 0.5rem;
    }
    .client {
        position: relative; border: 1px solid #e5e7eb; border-radius: 0.5rem;
        margin-bottom: 0.5rem; overflow: hidden;
    }
    .client-input { position: absolute; opacity: 0; pointer-events: none; }
    .client-row {
        display: block; text-align: left; cursor: pointer;
        font-size: 0.875rem; font-weight: 600; color: #6b7280;
        padding: 0.625rem 0.875rem;
    }
    .client-row:hover { background: #f9fafb; }
    .client-row::before {
        content: "▶"; display: inline-block; width: 0.75rem; margin-right: 0.5rem;
        font-size: 0.75rem; transition: transform 0.25s ease;
    }
    .client-input:checked + .client-row::before { transform: rotate(90deg); }
    .client-input:focus-visible + .client-row { outline: 2px solid #2563eb; outline-offset: -2px; border-radius: 0.5rem; }
    /* A grid row can animate from 0fr to 1fr, which a height of auto cannot. */
    .reveal {
        display: grid; grid-template-rows: 0fr; visibility: hidden; text-align: left;
        transition: grid-template-rows 0.25s ease, visibility 0.25s;
    }
    .reveal > div { overflow: hidden; min-height: 0; }
    /* The left padding lines the content up with the label, past its arrow. */
    .reveal-body { padding: 0.25rem 0.875rem 0.875rem 2.125rem; }
    .client-input:checked + .client-row + .reveal {
        grid-template-rows: 1fr; visibility: visible;
    }
    @media (prefers-reduced-motion: reduce) {
        .reveal, .client-row::before { transition: none; }
    }
    .panel-steps { padding-left: 1.125rem; font-size: 0.875rem; line-height: 1.7; color: #374151; }
    .accent { color: #2563eb; }
    .cursor-link {
        display: inline-block; font-size: 0.875rem;
        font-weight: 600; text-decoration: none;
    }
    .footer { font-size: 0.8125rem; color: #9ca3af; margin: 0.25rem 1rem; text-align: center; }
    .footer a { color: #6b7280; }
    .footer img { width: 1.25rem; vertical-align: middle; margin-right: 0.25rem; }
"""

# The page's only script runs the copy buttons and keeps at most one client section
# open. The CSP allows exactly this source.
_SCRIPT = """
const sections = document.querySelectorAll('.client-input');
for (const section of sections) {
  section.addEventListener('change', () => {
    if (!section.checked) return;
    for (const other of sections) other.checked = other === section;
  });
}
for (const button of document.querySelectorAll('.copy')) {
  if (!navigator.clipboard) { button.hidden = true; continue; }
  button.addEventListener('click', async () => {
    await navigator.clipboard.writeText(button.previousElementSibling.textContent);
    button.textContent = 'Copied';
    setTimeout(() => { button.textContent = 'Copy'; }, 1500);
  });
}
"""

_SCRIPT_HASH = base64.b64encode(hashlib.sha256(_SCRIPT.encode()).digest()).decode()

_CSP = (
    "default-src 'none'; style-src 'unsafe-inline'; img-src https: data:; "
    f"script-src 'sha256-{_SCRIPT_HASH}'; base-uri 'none'"
)


def _snippet(text: str) -> str:
    return (
        f'<div class="snippet"><pre>{html.escape(text)}</pre>'
        '<button type="button" class="copy">Copy</button></div>'
    )


def _steps(*steps: str) -> str:
    items = "".join(f"<li>{step}</li>" for step in steps)
    return f'<ol class="panel-steps">{items}</ol>'


def _accordion(sections: dict[str, str]) -> str:
    """Build a list of sections that all start closed."""
    parts = []
    for index, (label, body) in enumerate(sections.items()):
        parts.append(
            f'<div class="client"><input class="client-input" type="checkbox" '
            f'id="client-{index}" aria-label="{label}">'
            f'<label class="client-row" for="client-{index}">{label}</label>'
            f'<div class="reveal"><div><div class="reveal-body">{body}</div></div></div></div>'
        )
    return "".join(parts)


def _connect_section(name: str, url: str, *, show_gateway: bool) -> str:
    slug = re.sub(r"[^a-z0-9_-]+", "-", name.lower()).strip("-") or "server"
    quoted_url = shlex.quote(url)
    config = {"mcpServers": {slug: {"url": url}}}
    cursor_config = base64.urlsafe_b64encode(json.dumps({"url": url}).encode()).decode()
    cursor_link = (
        "cursor://anysphere.cursor-deeplink/mcp/install"
        f"?name={quote(slug)}&config={cursor_config}"
    )
    sections: dict[str, str] = {}
    if show_gateway:
        sections["FastMCP Gateway"] = _steps(
            f'Add an <a class="accent" href="{GATEWAY_URL}" rel="noopener">'
            "external server</a>.",
            "Paste the server URL.",
        )
    sections |= {
        "ChatGPT": _steps(
            "On the web, open <b>Plugins</b>.",
            "Select <b>+</b>, then <b>Add custom MCP server</b>.",
            "Enter a name, paste the server URL, and finish the setup.",
        ),
        "Codex": _snippet(f"codex mcp add {slug} --url {quoted_url}"),
        "Claude": _steps(
            "Open <b>Customize → Connectors</b>.",
            "Select <b>+</b>, then <b>Add custom connector</b>.",
            "Paste the server URL and select <b>Continue</b>.",
        ),
        "Claude Code": _snippet(f"claude mcp add --transport http {slug} {quoted_url}"),
        "Grok Build (Cursor)": (
            f'<a class="cursor-link accent" href="{html.escape(cursor_link)}">'
            "Add to Grok Build (deep link)</a>"
        ),
        "Other": _snippet(json.dumps(config, indent=2)),
    }
    return "<h2>Add this server to</h2>" + _accordion(sections)


async def _render_landing_page(
    request: Request, server: FastMCP, options: LandingPage
) -> HTMLResponse:
    url = str(request.url.replace(query=""))
    name = server.name
    title = html.escape(name)
    if server.website_url:
        website = html.escape(server.website_url)
        title = f'<a href="{website}" rel="noopener noreferrer">{title} ↗</a>'

    version = ""
    # A server without its own version reports FastMCP's, which means nothing here.
    if server.version and server.version != fastmcp.__version__:
        version = f'<p class="version">v{html.escape(server.version)}</p>'

    description = ""
    if server.description:
        description = f'<p class="lead">{html.escape(server.description)}</p>'
    footer = (
        f'<img src="{FASTMCP_LOGO_URL}" alt="">'
        f'Built with <a href="{FASTMCP_URL}" rel="noopener">FastMCP</a>'
    )

    # Only the server's own icon goes up top, where a logo reads as the server's.
    logo = ""
    if server.icons:
        logo = create_logo(icon_url=server.icons[0].src, alt_text=name)
    content = f"""
        <main class="container">
            {logo}
            <h1>{title}</h1>
            {version}
            {description}
            <p class="lead">This is an MCP server. Connect it to your agent to use it.</p>
            {_snippet(url)}
            {_connect_section(name, url, show_gateway=options.show_gateway)}
            {options.extra_html or ""}
        </main>
        <p class="footer">{footer}</p>
        <script>{_SCRIPT}</script>
    """
    page = create_page(
        content=content,
        title=name,
        additional_styles=BUTTON_STYLES
        + _STYLES
        + (server.branding.styles() if server.branding else ""),
        csp_policy=_CSP,
    )
    return HTMLResponse(page, headers={"X-Frame-Options": "DENY", "Vary": "Accept"})
