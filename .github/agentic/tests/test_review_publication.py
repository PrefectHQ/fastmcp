import json
import threading
from http.client import RemoteDisconnected
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import jwt
import pytest
from cryptography.hazmat.primitives import serialization
from cryptography.hazmat.primitives.asymmetric import rsa

from flows.github import (
    GitHub,
    ReviewApp,
    format_review,
    post_review,
    review_client,
)

HEAD = "a" * 40
BASE = "b" * 40
BOT = "reviewer[bot]"


@pytest.fixture
def endpoint():
    private = rsa.generate_private_key(public_exponent=65537, key_size=2048)
    pem = private.private_bytes(
        serialization.Encoding.PEM,
        serialization.PrivateFormat.PKCS8,
        serialization.NoEncryption(),
    ).decode()
    state = {
        "pr": {
            "number": 7,
            "head": {"sha": HEAD},
            "state": "open",
            "merged": False,
            "draft": False,
            "title": "Repair defaults",
            "body": "Fixes #1",
            "labels": [],
            "user": {"login": "reporter"},
        },
        "reviews": [],
        "comments": [],
        "review_comments": [],
        "posts": [],
        "minimized": [],
        "revoked": False,
        "disconnect": False,
        "app_id": 42,
    }

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def respond(self, value, status=200):
            self.send_response(status)
            self.end_headers()
            if status != 204:
                self.wfile.write(json.dumps(value).encode())

        def app_auth(self):
            claims = jwt.decode(
                self.headers["Authorization"].removeprefix("Bearer "),
                private.public_key(),
                algorithms=["RS256"],
                issuer="42",
            )
            assert claims["exp"] - claims["iat"] == 360

        def do_GET(self):
            if callback := state.get("before_get"):
                callback(self.path)
            if self.path in state.get("routes", {}):
                self.respond(state["routes"][self.path])
            elif self.path == "/app":
                self.app_auth()
                self.respond({"id": state["app_id"], "slug": "reviewer"})
            elif self.path.endswith("/installation"):
                self.app_auth()
                self.respond({"id": 10, "app_id": 42, "suspended_at": None})
            elif "/reviews?" in self.path:
                self.respond(state["reviews"])
            elif "/issues/" in self.path and "/comments?" in self.path:
                self.respond(state["comments"])
            elif "/pulls/" in self.path and "/comments?" in self.path:
                self.respond(state["review_comments"])
            else:
                self.respond(state["pr"])

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            state["posts"].append((self.path, body))
            if self.path == "/app/installations/10/access_tokens":
                self.app_auth()
                self.respond({"token": "test-installation"})
                return
            assert self.headers["Authorization"] == "Bearer test-installation"
            if self.path == "/graphql":
                if state.get("minimize_fails"):
                    self.respond({"errors": [{"message": "forbidden"}]})
                    return
                state["minimized"].append(body["variables"]["id"])
                self.respond({"data": {"minimizeComment": {}}})
                return
            assert body["event"] == "COMMENT"
            review = {
                "id": len(state["reviews"]) + 1,
                "node_id": f"PRR_{len(state['reviews']) + 1}",
                "commit_id": body["commit_id"],
                "state": "COMMENTED",
                "body": body["body"],
                "user": {"login": BOT, "type": "Bot"},
                "html_url": "https://github.com/PrefectHQ/fastmcp/pull/7#review",
            }
            state["reviews"].append(review)
            if state["disconnect"]:
                state["disconnect"] = False
                self.close_connection = True
                return
            self.respond(review)

        def do_DELETE(self):
            assert self.path == "/installation/token"
            assert self.headers["Authorization"] == "Bearer test-installation"
            state["revoked"] = True
            self.respond(None, 204)

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    yield state, f"http://127.0.0.1:{server.server_port}", pem
    server.shutdown()
    server.server_close()
    thread.join()


def body(head=HEAD, base=BASE):
    summary = "**No blocking issues.** The supplied value now survives rendering."
    return format_review(7, head, base, summary, "Focused regression passes.")


def test_review_evidence_cannot_close_the_collapsed_section():
    evidence = "Evidence </details> escaped <SUMMARY>summary</SUMMARY>"
    rendered = format_review(7, HEAD, BASE, "Review recorded.", evidence)
    assert rendered.count("</details>") == 1
    assert "Evidence &lt;/details&gt; escaped &lt;SUMMARY&gt;" in rendered


def test_real_signed_app_auth_scopes_token_and_revokes_on_failure(endpoint):
    state, url, pem = endpoint
    app = ReviewApp(app_id=42, slug="reviewer", private_key_block="review-key")
    with pytest.raises(RuntimeError, match="worker failed"):
        with review_client(app, pem, url=url):
            raise RuntimeError("worker failed")
    assert state["revoked"]
    assert state["posts"][0] == (
        "/app/installations/10/access_tokens",
        {
            "repositories": ["fastmcp"],
            "permissions": {
                "pull_requests": "write",
                "contents": "read",
                "issues": "read",
                "checks": "read",
                "statuses": "read",
            },
        },
    )
    state["app_id"] = 99
    with pytest.raises(ValueError, match="configured identity"):
        with review_client(app, pem, url=url):
            pytest.fail("Wrong App admitted")
    assert len(state["posts"]) == 1


def test_lost_post_response_reconciles_one_revision_specific_review(endpoint):
    state, url, _ = endpoint
    client = GitHub("test-installation", url)
    state["disconnect"] = True
    guards = []
    with pytest.raises(RemoteDisconnected):
        post_review(client, 7, HEAD, BASE, BOT, body(), lambda: guards.append(True))
    receipt = post_review(
        client, 7, HEAD, BASE, BOT, body(), lambda: pytest.fail("Already posted")
    )
    assert receipt["status"] == "already_posted"
    assert receipt["head_sha"] == HEAD
    assert len(state["reviews"]) == len(guards) == 1


@pytest.mark.parametrize(
    "change", ["head", "draft", "hold", "author", "closed", "freshness"]
)
def test_changes_and_holds_prevent_posts(endpoint, change):
    state, url, _ = endpoint

    def guard():
        if change == "freshness":
            raise ValueError("Fresh discussion changed")
        if change == "head":
            state["pr"]["head"]["sha"] = "c" * 40
        if change == "draft":
            state["pr"]["draft"] = True
        if change == "hold":
            state["pr"]["labels"] = [{"name": "do-not-merge"}]
        if change == "author":
            state["pr"]["user"]["login"] = BOT
        if change == "closed":
            state["pr"]["state"] = "closed"

    with pytest.raises(ValueError):
        post_review(GitHub("test-installation", url), 7, HEAD, BASE, BOT, body(), guard)
    assert not state["posts"]


def test_existing_review_with_different_feedback_is_kept_not_adopted(endpoint):
    # A push event and the hourly follow-through can both start a review of one head.
    state, url, _ = endpoint
    client = GitHub("test-installation", url)
    first = post_review(client, 7, HEAD, BASE, BOT, body(), lambda: None)
    different = body().replace("now survives rendering", "is still dropped")
    result = post_review(client, 7, HEAD, BASE, BOT, different, lambda: None)
    assert result["status"] == "kept_existing_review"
    assert result["previous_review"]["review_id"] == first["review_id"]
    assert "review_id" not in result and "head_sha" not in result
    assert len(state["reviews"]) == 1


def test_existing_review_with_crlf_feedback_is_adopted(endpoint):
    state, url, _ = endpoint
    client = GitHub("test-installation", url)
    crlf = body().replace("now survives rendering.", "now survives\r\nrendering.")
    post_review(client, 7, HEAD, BASE, BOT, crlf, lambda: None)
    state["reviews"][0]["body"] = state["reviews"][0]["body"].replace("\r\n", "\n")
    receipt = post_review(client, 7, HEAD, BASE, BOT, crlf, lambda: None)
    assert receipt["status"] == "already_posted"


def test_new_head_gets_its_own_review_and_hides_the_older_one(endpoint):
    """One visible review per PR: the latest commit's, whatever it says."""
    state, url, _ = endpoint
    client = GitHub("test-installation", url)
    first = post_review(client, 7, HEAD, BASE, BOT, body(), lambda: None)
    head = "c" * 40
    state["pr"]["head"]["sha"] = head
    second = post_review(client, 7, head, BASE, BOT, body(head), lambda: None)
    assert second["status"] == "posted" and second["head_sha"] == head
    assert state["minimized"] == [f"PRR_{first['review_id']}"]


def test_a_review_that_cannot_be_hidden_still_leaves_the_new_one(endpoint):
    state, url, _ = endpoint
    state["minimize_fails"] = True
    client = GitHub("test-installation", url)
    post_review(client, 7, HEAD, BASE, BOT, body(), lambda: None)
    head = "c" * 40
    state["pr"]["head"]["sha"] = head
    second = post_review(client, 7, head, BASE, BOT, body(head), lambda: None)
    assert second["status"] == "posted"
    assert len(state["reviews"]) == 2 and state["minimized"] == []
