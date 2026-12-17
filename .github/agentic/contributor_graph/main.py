"""A page for maintainers to see the contributor graph and change it by hand.

The graph lives in a private space on the zds PDS (see flows/agentic_vouch.py).
This server is the only way to look at it in a browser. People sign in with
GitHub; only someone with write access to PrefectHQ/fastmcp can see the graph
or add to it. A vouch can carry an end date, so a maintainer can trust someone
for one PR or one week without having to remember to take it back.

The issue-link gate asks `/api/standing` whether a PR author is vouched for,
with a bearer token it keeps as a repository secret. It asks by GitHub
account id, never by login, since logins can be renamed and reused. That
answer is the only thing anyone gets without signing in.

Sign-in uses a GitHub App that exists only for this: it has no permissions and
is installed nowhere. `/setup?key=<setup token>` creates it from a manifest
(one tap on GitHub) and uses it until the server restarts; the page then says
how to keep it in GITHUB_APP.

It runs on Horizon (server.py serves `handle` as plain HTTP routes), or
locally with `python main.py`. Sessions are kept in memory, so it runs as one
process, and a restart just means signing in again.

Environment:
    BASE_URL                  this server's public URL, no trailing slash
    VOUCH_PDS, VOUCH_AUTHORITY, VOUCH_HANDLE
                              where the graph lives (same as the triage config)
    VOUCH_PASSWORD            app password for the authority account
    GATE_TOKEN                bearer token the issue-link gate sends
    SETUP_TOKEN               key for /setup
    GITHUB_APP                JSON {"client_id", "client_secret"}; see /setup
    PORT                      for `python main.py`; default 8080
"""

from __future__ import annotations

import hmac
import html
import json
import logging
import os
import re
import secrets
import sys
import threading
import time
from dataclasses import dataclass
from datetime import UTC, datetime, timedelta
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Protocol
from urllib.parse import parse_qs, urlencode, urlparse

import httpx

# Deployed, flows/ sits next to this file; in the repo, one level up.
HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
sys.path.insert(0, str(HERE.parent))

from flows.agentic_vouch import (  # noqa: E402
    VOUCH,
    Graph,
    SpaceStore,
    VouchConfig,
    current_edges,
    lapsed,
    vouch_record,
)

log = logging.getLogger("contributor-graph")
logging.basicConfig(level=logging.INFO)

REPOSITORY = "PrefectHQ/fastmcp"
GITHUB = "https://api.github.com"
LOGIN = re.compile(r"^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$")
DAYS = {1, 7, 30, 90}
# Kinds a maintainer can give an end date: trust or watch someone for a while.
TIMED = ("vouch", "skeptical")
SESSION_DAYS = 14
RECHECK = 15 * 60  # seconds between write-access checks within a session
COOKIE = "cg_session"
GRAPH_TTL = 60  # seconds between reads of the space
MAX_BODY = 16 * 1024


def now() -> datetime:
    return datetime.now(UTC)


# ---------- the sign-in app ----------


def github_app() -> dict | None:
    raw = os.environ.get("GITHUB_APP")
    if not raw:
        return None
    try:
        value = json.loads(raw)
    except ValueError:
        return None
    return value if value.get("client_id") and value.get("client_secret") else None


# ---------- the graph ----------


class GraphCache:
    """The space's records, re-read at most once a minute and after each write."""

    def __init__(self, store: SpaceStore) -> None:
        self.store = store
        self.rows: list[tuple[str, dict]] = []
        self.read_at: float | None = None  # monotonic time; None until first read
        self.lock = threading.Lock()

    def graph(self) -> Graph:
        with self.lock:
            if self.read_at is None or time.monotonic() - self.read_at > GRAPH_TTL:
                self.rows = self.store.records()
                self.read_at = time.monotonic()
            return Graph(self.rows)

    def append(self, record: dict) -> None:
        with self.lock:
            rkey = self.store.append(VOUCH, record)
            self.rows.append((rkey, {**record, "$type": VOUCH}))


def edge_view(edge: dict, at: datetime) -> dict:
    state = edge["kind"]
    if state in TIMED and lapsed(edge, at):
        state = "lapsed"
    return {
        "by": edge["by"],
        "state": state,
        "reason": edge.get("reason", ""),
        "createdAt": edge.get("createdAt"),
        "expiresAt": edge.get("expiresAt"),
        "evidence": edge.get("evidence", []),
    }


def graph_view(graph: Graph, at: datetime) -> dict:
    """Everyone the graph has an edge for, with each edge's state right now."""
    people = []
    for person in graph.people.values():
        # Every account with an edge, even one whose old login someone else
        # holds now: the page tells them apart by account id.
        if not person.edges:
            continue
        found = graph.standing(person.login, now=at, person_id=person.id)
        people.append(
            {
                "id": person.id,
                "login": person.login,
                "standing": found["standing"],
                "until": found.get("until"),
                "edges": [edge_view(e, at) for e in person.edges.values()],
                "orgs": sorted(
                    {r["org"] for r in person.affiliations.values() if r.get("present")}
                ),
                "current": sorted(current_edges(person, at)),
            }
        )
    people.sort(key=lambda p: p["login"].lower())
    return {"people": people, "at": at.isoformat()}


# ---------- GitHub sign-in ----------


class Sessions:
    def __init__(self) -> None:
        self.items: dict[str, dict] = {}
        self.states: dict[str, float] = {}
        self.lock = threading.Lock()

    def new_state(self) -> str:
        state = secrets.token_urlsafe(24)
        with self.lock:
            cutoff = time.time() - 600
            self.states = {k: v for k, v in self.states.items() if v > cutoff}
            self.states[state] = time.time()
        return state

    def take_state(self, state: str) -> bool:
        with self.lock:
            made = self.states.pop(state, None)
        return made is not None and time.time() - made < 600

    def create(self, login: str, grant: dict | str) -> str:
        """A session for `login`, holding GitHub's token grant.

        Tokens from a GitHub App expire after hours and come with a refresh
        token; the session lasts no longer than that refresh token does.
        """
        grant = {"access_token": grant} if isinstance(grant, str) else grant
        lifetime = SESSION_DAYS * 86400
        if grant.get("refresh_token_expires_in"):
            lifetime = min(lifetime, int(grant["refresh_token_expires_in"]))
        sid = secrets.token_urlsafe(32)
        with self.lock:
            self.items[sid] = {
                "login": login,
                "expires": time.time() + lifetime,
                "checked": time.time(),
                **_token_fields(grant),
            }
        return sid

    def get(self, sid: str | None) -> dict | None:
        if not sid:
            return None
        with self.lock:
            session = self.items.get(sid)
            if session and session["expires"] < time.time():
                del self.items[sid]
                return None
            return session

    def drop(self, sid: str | None) -> None:
        with self.lock:
            self.items.pop(sid or "", None)


def _token_fields(grant: dict) -> dict:
    expires_in = grant.get("expires_in")
    return {
        "token": grant["access_token"],
        "token_expires": None if expires_in is None else time.time() + int(expires_in),
        "refresh": grant.get("refresh_token"),
    }


class SignedOut(Exception):
    """GitHub no longer accepts the session's token; sign in again."""


def github_token(session: dict) -> str:
    """The session's GitHub token, refreshed first if it has run out."""
    ends = session.get("token_expires")
    if ends is None or time.time() < ends - 60:
        return session["token"]
    gh = github_app()
    if gh is None or not session.get("refresh"):
        raise SignedOut
    response = httpx.post(
        "https://github.com/login/oauth/access_token",
        data={
            "client_id": gh["client_id"],
            "client_secret": gh["client_secret"],
            "grant_type": "refresh_token",
            "refresh_token": session["refresh"],
        },
        headers={"Accept": "application/json"},
        timeout=10,
    )
    grant = response.json() if response.status_code == 200 else {}
    if not grant.get("access_token"):
        raise SignedOut
    session.update(_token_fields(grant))
    return session["token"]


def can_write(token: str, login: str) -> bool:
    """Whether the signed-in user has write access, asked with their own token."""
    headers = {
        "Authorization": f"Bearer {token}",
        "Accept": "application/vnd.github+json",
    }
    response = httpx.get(f"{GITHUB}/repos/{REPOSITORY}", headers=headers, timeout=10)
    if response.status_code == 200:
        granted = response.json().get("permissions") or {}
        if granted:
            return bool(
                granted.get("admin") or granted.get("maintain") or granted.get("push")
            )
    response = httpx.get(
        f"{GITHUB}/repos/{REPOSITORY}/collaborators/{login}/permission",
        headers=headers,
        timeout=10,
    )
    if response.status_code != 200:
        return False
    body = response.json()
    return body.get("role_name") in {"admin", "maintain", "write"} or body.get(
        "permission"
    ) in {"admin", "write"}


def manifest(base: str) -> dict:
    return {
        "name": f"fastmcp contributor graph {secrets.token_hex(2)}",
        "url": base,
        "description": "Sign-in for the fastmcp contributor graph page. No permissions.",
        "redirect_url": f"{base}/setup/done",
        "callback_urls": [f"{base}/auth/callback"],
        "public": False,
        "default_permissions": {},
        "hook_attributes": {"url": f"{base}/health", "active": False},
        "request_oauth_on_install": False,
    }


# ---------- HTTP ----------


PAGE = (HERE / "page.html").read_bytes()


class App:
    def __init__(self, cache: GraphCache, base: str) -> None:
        self.cache = cache
        self.base = base
        self.sessions = Sessions()


class Headers(Protocol):
    def get(self, key: str, default: None = None) -> str | None: ...


@dataclass
class Reply:
    status: int
    body: bytes
    headers: dict[str, str]


class Exchange:
    """One request. Each route fills in `reply`, whichever server carries it."""

    def __init__(self, app: App, headers: Headers) -> None:
        self.app = app
        self.headers = headers
        self.reply = Reply(500, b"", {})

    # -- replies --

    def _send(
        self,
        status: int,
        body: bytes,
        kind: str,
        headers: dict[str, str] | None = None,
    ) -> None:
        self.reply = Reply(
            status,
            body,
            {
                "Content-Type": kind,
                "Cache-Control": "no-store",
                "X-Content-Type-Options": "nosniff",
                "Referrer-Policy": "no-referrer",
                **(headers or {}),
            },
        )

    def _json(self, status: int, value: object, **headers: str) -> None:
        self._send(status, json.dumps(value).encode(), "application/json", headers)

    def _redirect(self, url: str, cookie: str | None = None) -> None:
        headers = {"Location": url}
        if cookie is not None:
            headers["Set-Cookie"] = cookie
        self._send(302, b"", "text/plain", headers)

    def _html(self, status: int, text: str) -> None:
        body = (
            "<!doctype html><meta charset=utf-8>"
            '<meta name=viewport content="width=device-width,initial-scale=1">'
            "<title>Contributor graph</title>"
            '<body style="font:17px/1.5 system-ui;max-width:34rem;margin:3rem auto;padding:0 16px">'
            f"{text}</body>"
        )
        self._send(status, body.encode(), "text/html; charset=utf-8")

    def _cookie(self, value: str, max_age: int) -> str:
        return (
            f"{COOKIE}={value}; Path=/; Max-Age={max_age}; HttpOnly; Secure; "
            "SameSite=Lax"
        )

    def _session(self) -> dict | None:
        raw = self.headers.get("Cookie") or ""
        for part in raw.split(";"):
            name, _, value = part.strip().partition("=")
            if name == COOKIE:
                return self.app.sessions.get(value)
        return None

    def _sid(self) -> str | None:
        raw = self.headers.get("Cookie") or ""
        for part in raw.split(";"):
            name, _, value = part.strip().partition("=")
            if name == COOKIE:
                return value
        return None

    # -- routes --

    def get(self, path: str, query: dict[str, str]) -> None:
        try:
            route = {
                "/": self._page,
                "/health": self._health,
                "/auth/login": self._login,
                "/auth/callback": self._callback,
                "/api/me": self._me,
                "/api/graph": self._graph,
                "/api/standing": self._standing,
                "/setup": self._setup,
                "/setup/done": self._setup_done,
            }.get(path)
            if route is None:
                self._json(404, {"error": "not found"})
                return
            route(query)
        except Exception:
            log.exception("GET %s failed", path)
            self._json(500, {"error": "something went wrong"})

    def post(self, path: str, raw: bytes | None) -> None:
        """`raw` is None when the body was over MAX_BODY."""
        try:
            # A page on another site can't set this header without a
            # preflight we never answer, so it stands in for a CSRF token.
            if self.headers.get("X-Graph") != "1":
                self._json(403, {"error": "missing X-Graph header"})
                return
            if raw is None:
                self._json(413, {"error": "too big"})
                return
            body = json.loads(raw or b"{}")
            if path == "/api/vouch":
                self._vouch(body)
            elif path == "/auth/logout":
                self.app.sessions.drop(self._sid())
                self._json(200, {"ok": True}, **{"Set-Cookie": self._cookie("", 0)})
            else:
                self._json(404, {"error": "not found"})
        except ValueError as error:
            self._json(400, {"error": str(error)})
        except Exception:
            log.exception("POST %s failed", path)
            self._json(500, {"error": "something went wrong"})

    def _page(self, query: dict) -> None:
        self._send(200, PAGE, "text/html; charset=utf-8")

    def _health(self, query: dict) -> None:
        self._json(200, {"ok": True})

    def _login(self, query: dict) -> None:
        gh = github_app()
        if gh is None:
            self._html(503, "<p>GitHub sign-in isn't set up yet.</p>")
            return
        params = {
            "client_id": gh["client_id"],
            "redirect_uri": f"{self.app.base}/auth/callback",
            "state": self.app.sessions.new_state(),
        }
        self._redirect("https://github.com/login/oauth/authorize?" + urlencode(params))

    def _callback(self, query: dict) -> None:
        gh = github_app()
        if gh is None or not self.app.sessions.take_state(query.get("state", "")):
            self._html(
                400, '<p>That sign-in link is stale. <a href="/">Try again</a>.</p>'
            )
            return
        response = httpx.post(
            "https://github.com/login/oauth/access_token",
            data={
                "client_id": gh["client_id"],
                "client_secret": gh["client_secret"],
                "code": query.get("code", ""),
                "redirect_uri": f"{self.app.base}/auth/callback",
            },
            headers={"Accept": "application/json"},
            timeout=10,
        )
        grant = response.json() if response.status_code == 200 else {}
        token = grant.get("access_token")
        if not token:
            self._html(
                400, '<p>GitHub didn\'t sign you in. <a href="/">Try again</a>.</p>'
            )
            return
        user = httpx.get(
            f"{GITHUB}/user",
            headers={"Authorization": f"Bearer {token}"},
            timeout=10,
        ).json()
        login = str(user.get("login", ""))
        if not login or not can_write(token, login):
            self._html(
                403,
                f"<p>You're signed in to GitHub as {login or 'someone'}, but only "
                f"people with write access to {REPOSITORY} can see the contributor "
                "graph.</p>",
            )
            return
        sid = self.app.sessions.create(login, grant)
        log.info("%s signed in", login)
        lifetime = int(self.app.sessions.items[sid]["expires"] - time.time())
        self._redirect("/", self._cookie(sid, lifetime))

    def _maintainer(self) -> dict | None:
        """The signed-in maintainer's session, or None after replying 401/403.

        Write access is checked again every RECHECK seconds, so someone
        who loses it is signed out within minutes, not at session end.
        """
        session = self._session()
        if session is None:
            self._json(
                401,
                {
                    "error": "sign in first",
                    "signed_in": False,
                    "sign_in_ready": True,
                },
            )
            return None
        if time.time() - session.get("checked", 0) > RECHECK:
            try:
                allowed = can_write(github_token(session), session["login"])
            except SignedOut:
                allowed = False
            if not allowed:
                self.app.sessions.drop(self._sid())
                self._json(
                    401,
                    {
                        "error": "Sign in again to keep using the graph.",
                        "signed_in": False,
                        "sign_in_ready": True,
                    },
                )
                return None
            session["checked"] = time.time()
        return session

    def _me(self, query: dict) -> None:
        session = self._session()
        if session is None:
            self._json(
                401,
                {"signed_in": False, "sign_in_ready": github_app() is not None},
            )
            return
        self._json(200, {"signed_in": True, "login": session["login"]})

    def _graph(self, query: dict) -> None:
        if self._maintainer() is None:
            return
        self._json(200, graph_view(self.app.cache.graph(), now()))

    def _standing(self, query: dict) -> None:
        expected = os.environ.get("GATE_TOKEN", "")
        given = (self.headers.get("Authorization") or "").removeprefix("Bearer ")
        if not expected or not hmac.compare_digest(given, expected):
            self._json(401, {"error": "bad token"})
            return
        # Asked by GitHub account id: a login can be renamed and reused.
        person_id = query.get("id", "")
        if not re.fullmatch(r"[1-9][0-9]{0,15}", person_id):
            self._json(400, {"error": "bad id"})
            return
        found = self.app.cache.graph().standing("", now=now(), person_id=int(person_id))
        self._json(
            200,
            {
                "id": int(person_id),
                "login": found["login"],
                "standing": found["standing"],
                "until": found.get("until"),
            },
        )

    def _vouch(self, body: dict) -> None:
        session = self._maintainer()
        if session is None:
            return
        login = str(body.get("login", "")).strip().lstrip("@")
        kind = body.get("kind")
        days = body.get("days")
        reason = str(body.get("reason", "")).strip()
        if not LOGIN.match(login):
            raise ValueError("That isn't a GitHub username.")
        if kind not in ("vouch", "skeptical", "retract", "denounce"):
            raise ValueError("kind must be vouch, skeptical, retract or denounce")
        if kind in TIMED and days is not None and days not in DAYS:
            raise ValueError("days must be 1, 7, 30, 90 or left out")
        if kind in ("denounce", "skeptical") and not reason:
            raise ValueError("Say why, so the next maintainer knows.")
        by = session["login"]
        if by.lower() == login.lower():
            raise ValueError("You can't vouch for yourself.")
        try:
            token = github_token(session)
        except SignedOut:
            self.app.sessions.drop(self._sid())
            self._json(
                401,
                {"error": "Your GitHub sign-in ran out. Reload to sign in again."},
            )
            return
        # A person already on the page comes with their account id, so the
        # record goes to that account even if its login moved to someone else.
        person_id = body.get("id")
        if person_id is not None and (
            not isinstance(person_id, int)
            or isinstance(person_id, bool)
            or person_id < 1
        ):
            raise ValueError("id must be a GitHub account id")
        response = httpx.get(
            f"{GITHUB}/user/{person_id}" if person_id else f"{GITHUB}/users/{login}",
            headers={"Authorization": f"Bearer {token}"},
            timeout=10,
        )
        if response.status_code == 401:
            self.app.sessions.drop(self._sid())
            self._json(
                401,
                {"error": "Your GitHub sign-in ran out. Reload to sign in again."},
            )
            return
        if response.status_code == 404:
            raise ValueError(f"There's no GitHub account called {login}.")
        response.raise_for_status()
        user = response.json()
        at = now()
        expires = at + timedelta(days=days) if kind in TIMED and days else None
        record = vouch_record(user, kind, by, at, reason=reason, expires=expires)
        self.app.cache.append(record)
        log.info("%s: %s by %s (days=%s)", login, kind, by, days)
        graph = self.app.cache.graph()
        view = graph_view(graph, now())
        person = next(
            (p for p in view["people"] if p["id"] == int(user["id"])),
            None,
        )
        self._json(200, {"person": person, "graph": view})

    # -- one-time setup of the sign-in app --

    def _setup_key_ok(self, key: str) -> bool:
        expected = os.environ.get("SETUP_TOKEN", "")
        return bool(expected) and hmac.compare_digest(key, expected)

    def _setup(self, query: dict) -> None:
        if not self._setup_key_ok(query.get("key", "")):
            self._html(403, "<p>That setup link isn't right.</p>")
            return
        if github_app() is not None:
            self._html(
                200,
                '<p>Sign-in is already set up. <a href="/">Open the graph</a>.</p>',
            )
            return
        state = self.app.sessions.new_state()
        value = (
            json.dumps(manifest(self.app.base))
            .replace("&", "&amp;")
            .replace('"', "&quot;")
        )
        self._html(
            200,
            "<h2>Set up sign-in</h2><p>This creates a GitHub App on your account "
            "that only signs maintainers in to the contributor graph. It asks for "
            "no permissions and isn't installed anywhere.</p>"
            f'<form method=post action="https://github.com/settings/apps/new?state={state}">'
            f'<input type=hidden name=manifest value="{value}">'
            '<button style="font:inherit;padding:.7rem 1.2rem">Create it on GitHub</button></form>',
        )

    def _setup_done(self, query: dict) -> None:
        if github_app() is not None:
            self._redirect("/")
            return
        if not self.app.sessions.take_state(query.get("state", "")):
            self._html(
                400,
                "<p>That setup link is stale. Start again from the setup link.</p>",
            )
            return
        code = query.get("code", "")
        if not re.fullmatch(r"[A-Za-z0-9_-]{1,100}", code):
            self._html(400, "<p>GitHub didn't send a code back.</p>")
            return
        response = httpx.post(
            f"{GITHUB}/app-manifests/{code}/conversions",
            headers={"Accept": "application/vnd.github+json"},
            timeout=15,
        )
        if response.status_code >= 400:
            self._html(
                400, f"<p>GitHub refused the app (HTTP {response.status_code}).</p>"
            )
            return
        made = response.json()
        os.environ["GITHUB_APP"] = json.dumps(
            {"client_id": made["client_id"], "client_secret": made["client_secret"]}
        )
        log.info("sign-in app %s created", made.get("slug"))
        owner = made.get("owner") or {}
        settings = html.escape(
            f"https://github.com/organizations/{owner.get('login')}/settings/apps/{made.get('slug')}"
            if owner.get("type") == "Organization"
            else f"https://github.com/settings/apps/{made.get('slug')}"
        )
        client_id = html.escape(str(made["client_id"]))
        self._html(
            200,
            "<h2>Sign-in works</h2><p>Until this server restarts. To keep it, "
            f'generate a client secret on <a href="{settings}">the app\'s page</a> '
            "and set <code>GITHUB_APP</code> on the deployment to "
            f'<code>{{"client_id": "{client_id}", "client_secret": "&lt;that secret&gt;"}}</code>.</p>'
            '<p><a href="/auth/login">Sign in</a></p>',
        )


def handle(
    app: App, method: str, target: str, headers: Headers, body: bytes | None = b""
) -> Reply:
    """Answer one request. `body` is None when it was over MAX_BODY."""
    url = urlparse(target)
    exchange = Exchange(app, headers)
    if method == "GET":
        exchange.get(url.path, {k: v[0] for k, v in parse_qs(url.query).items()})
    elif method == "POST":
        exchange.post(url.path, body)
    else:
        exchange._json(405, {"error": "method not allowed"})
    return exchange.reply


def make_handler(app: App) -> type[BaseHTTPRequestHandler]:
    """A stdlib handler around `handle`, for running the page locally."""

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, format: str, *args: object) -> None:
            pass

        def _serve(self, method: str) -> None:
            body: bytes | None = b""
            if method == "POST":
                try:
                    length = int(self.headers.get("Content-Length") or 0)
                except ValueError:
                    length = 0
                body = None if length > MAX_BODY else self.rfile.read(length)
            reply = handle(app, method, self.path, self.headers, body)
            self.send_response(reply.status)
            self.send_header("Content-Length", str(len(reply.body)))
            for key, value in reply.headers.items():
                self.send_header(key, value)
            self.end_headers()
            self.wfile.write(reply.body)

        def do_GET(self) -> None:
            self._serve("GET")

        def do_POST(self) -> None:
            self._serve("POST")

    return Handler


def build_app() -> App:
    """The page's state, from the environment the module docstring lists."""
    config = VouchConfig(
        mode="on",
        pds=os.environ["VOUCH_PDS"],
        authority=os.environ["VOUCH_AUTHORITY"],
        handle=os.environ["VOUCH_HANDLE"],
    )
    store = SpaceStore(config, lambda: os.environ["VOUCH_PASSWORD"])
    return App(GraphCache(store), os.environ["BASE_URL"].rstrip("/"))


def main() -> None:
    port = int(os.environ.get("PORT", "8080"))
    ThreadingHTTPServer(("0.0.0.0", port), make_handler(build_app())).serve_forever()


if __name__ == "__main__":
    main()
