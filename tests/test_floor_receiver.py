import hashlib
import hmac
import importlib.util
import json
import threading
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest

ROOT = Path(__file__).parents[1] / "scripts" / "floor_receiver" / "main.py"


class FakePds:
    def __init__(self) -> None:
        self.calls: list[tuple[str, dict, str]] = []
        self.expire_once = False
        self.stored: dict | None = None
        pds = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, format: str, *args: object) -> None:
                pass

            def do_GET(self):
                if pds.stored is None:
                    status, out = 400, {"error": "RecordNotFound"}
                else:
                    status, out = 200, {"value": pds.stored}
                data = json.dumps(out).encode()
                self.send_response(status)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_POST(self):
                method = self.path.rsplit("/", 1)[-1]
                body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                auth = self.headers.get("Authorization", "")
                pds.calls.append((method, body, auth))
                status, out = 200, {"uri": "at://x", "cid": "c"}
                if method == "com.atproto.server.createSession":
                    out = {"did": "did:x", "accessJwt": "a1", "refreshJwt": "r1"}
                elif method == "com.atproto.server.refreshSession":
                    out = {"did": "did:x", "accessJwt": "a2", "refreshJwt": "r2"}
                elif pds.expire_once and auth == "Bearer a1":
                    pds.expire_once = False
                    status, out = 400, {"error": "ExpiredToken"}
                data = json.dumps(out).encode()
                self.send_response(status)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def puts(self) -> list[dict]:
        return [b for m, b, _ in self.calls if m.endswith("putRecord")]


@pytest.fixture
def receiver(monkeypatch):
    pds = FakePds()
    monkeypatch.delenv("PREFECT_TOKEN", raising=False)
    monkeypatch.setenv("WEBHOOK_SECRET", "s3cret")
    monkeypatch.setenv("ATPROTO_HANDLE", "fastmcp-triage.prefect.io")
    monkeypatch.setenv("ATPROTO_PASSWORD", "pw")
    monkeypatch.setenv("ATPROTO_PDS", f"http://127.0.0.1:{pds.server.server_port}")
    spec = importlib.util.spec_from_file_location("floor_receiver", ROOT)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    server = ThreadingHTTPServer(("127.0.0.1", 0), module.Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()

    def post(
        event: str,
        payload: dict,
        secret="s3cret",
        delivery="d-1",
        path="/github",
        bearer: str | None = None,
    ):
        body = json.dumps(payload).encode()
        digest = hmac.new(secret.encode(), body, hashlib.sha256).hexdigest()
        headers = {
            "X-GitHub-Event": event,
            "X-GitHub-Delivery": delivery,
            "X-Hub-Signature-256": f"sha256={digest}",
        }
        if bearer:
            headers = {"Authorization": f"Bearer {bearer}"}
        request = urllib.request.Request(
            f"http://127.0.0.1:{server.server_port}{path}",
            data=body,
            method="POST",
            headers=headers,
        )
        try:
            with urllib.request.urlopen(request) as response:
                return response.status, response.read().decode()
        except urllib.error.HTTPError as error:
            return error.code, ""

    yield post, pds
    server.shutdown()
    pds.server.shutdown()


REPO = {"full_name": "PrefectHQ/fastmcp"}
MERGED = {
    "action": "closed",
    "repository": REPO,
    "sender": {"login": "jane", "type": "User"},
    "pull_request": {"number": 7, "title": "fix", "merged": True, "html_url": "u"},
}


def test_signed_event_is_written_at_once(receiver):
    post, pds = receiver
    assert post("pull_request", MERGED, delivery="ab-12") == (202, "merged #7")
    (put,) = pds.puts()
    assert put["collection"] == "io.prefect.triage.floor.event"
    assert put["rkey"] == "whab12"
    assert put["record"]["kind"] == "merged" and put["record"]["number"] == 7


def test_bad_signature_other_repo_and_unknown_events_write_nothing(receiver):
    post, pds = receiver
    assert post("pull_request", MERGED, secret="wrong")[0] == 401
    other = {**MERGED, "repository": {"full_name": "someone/else"}}
    assert post("pull_request", other) == (202, "other repository")
    assert post("push", {"repository": REPO}) == (202, "ignored")
    assert post("ping", {"zen": "hi"}) == (200, "pong")
    assert pds.puts() == []


def test_expired_token_refreshes_instead_of_logging_in(receiver):
    post, pds = receiver
    post("pull_request", MERGED, delivery="one")
    pds.expire_once = True
    assert post("pull_request", MERGED, delivery="two")[0] == 202
    methods = [m.rsplit(".", 1)[-1] for m, _, _ in pds.calls]
    assert methods.count("createSession") == 1
    assert "refreshSession" in methods
    assert [p["rkey"] for p in pds.puts()] == ["whone", "whtwo", "whtwo"]


def ci_run(status: str, updated: str, **run) -> dict:
    return {
        "action": status,
        "repository": REPO,
        "sender": {"login": "jane", "type": "User"},
        "workflow_run": {
            "id": 123,
            "name": "Tests",
            "head_branch": "main",
            "event": "push",
            "status": status,
            "conclusion": "failure" if status == "completed" else None,
            "head_sha": "abcdef1234",
            "display_title": "Fix the thing\n\nlong body",
            "html_url": "https://github.com/PrefectHQ/fastmcp/actions/runs/123",
            "run_started_at": "2026-11-23T07:00:00Z",
            "updated_at": updated,
            **run,
        },
    }


def test_ci_run_on_main_is_one_record_that_only_moves_forward(receiver):
    post, pds = receiver
    done = ci_run("completed", "2026-11-23T07:09:00Z")
    assert post("workflow_run", done, delivery="c1") == (202, "ci Tests completed")
    (put,) = pds.puts()
    assert put["collection"] == "io.prefect.triage.floor.ci"
    assert put["rkey"] == "0000000000000123"
    assert put["record"]["conclusion"] == "failure"
    assert put["record"]["title"] == "Fix the thing"
    assert put["record"]["sha"] == "abcdef1"
    # a late "in_progress" delivery for the same run is older than what is stored
    pds.stored = put["record"]
    late = ci_run("in_progress", "2026-11-23T07:01:00Z")
    assert post("workflow_run", late, delivery="c2") == (
        202,
        "older than what is stored",
    )
    assert len(pds.puts()) == 1


def test_ci_off_main_without_a_pr_is_ignored(receiver):
    post, pds = receiver
    branch = ci_run("completed", "2026-11-23T07:09:00Z", head_branch="fix")
    fork = ci_run("completed", "2026-11-23T07:09:00Z", event="pull_request")
    assert post("workflow_run", branch)[1] == "nothing to show"
    assert post("workflow_run", fork)[1] == "nothing to show"
    assert pds.puts() == []


def test_finished_ci_on_a_pr_is_a_checks_event(receiver):
    post, pds = receiver
    run = ci_run(
        "completed",
        "2026-11-23T07:09:00Z",
        head_branch="fix",
        event="pull_request",
        pull_requests=[{"number": 42}],
    )
    assert post("workflow_run", run, delivery="p1") == (202, "checks #42 failure")
    (put,) = pds.puts()
    assert put["collection"] == "io.prefect.triage.floor.event"
    assert put["record"]["kind"] == "checks"
    assert put["record"]["workflow"] == "Tests"
    assert put["record"]["pr"] is True


RUN = {
    "event": "prefect.flow-run.Running",
    "occurred": "2026-11-23T07:35:20.123456+00:00",
    "id": "0b6a8d2e-1111-4222-8333-444455556666",
    "flow": "fastmcp-triage-intake",
    "created": "2026-11-23T07:35:12.000001+00:00",
    "start": "2026-11-23T07:35:19+00:00",
    "params": {
        "batch": {
            "groups": [{"items": [{"issue_number": 6712}, {"issue_number": 6713}]}]
        },
        "spec": {"pr_number": 6714},
        "token": "x",
    },
}


def test_prefect_run_needs_the_token_and_publishes_only_safe_fields(
    receiver, monkeypatch
):
    post, pds = receiver
    assert post_prefect(post, RUN, token=None)[0] == 401  # no token configured
    monkeypatch.setenv("PREFECT_TOKEN", "tok")
    assert post_prefect(post, RUN, token="nope")[0] == 401
    assert post_prefect(post, RUN, token="tok") == (
        202,
        "run fastmcp-triage-intake running",
    )
    (put,) = pds.puts()
    assert put["collection"] == "io.prefect.triage.floor.run"
    assert put["rkey"] == "20261123T073512-0b6a8d2e"
    record = put["record"]
    assert record["numbers"] == [6712, 6713, 6714]
    assert record["at"] == "2026-11-23T07:35:20.123456Z"
    assert set(record) == {
        "$type",
        "repo",
        "flow",
        "state",
        "numbers",
        "createdAt",
        "startedAt",
        "at",
    }
    plan = {**RUN, "flow": "fastmcp-stack-triage_review"}
    assert post_prefect(post, plan, token="tok")[0] == 202
    other = {**RUN, "flow": "someone-elses-flow"}
    assert post_prefect(post, other, token="tok")[1] == "nothing to show"


STAGE_PAYLOAD = {
    "number": 6712,
    "stage": "reproduce",
    "decision": "bug",
    "outcome": "not_reproduced",
    "destination": "Evidence needed: see the log",
}
STAGE = {
    "event": "fastmcp.triage.stage",
    "id": "1c2d3e4f-1111-4222-8333-444455556666",
    "occurred": "2026-11-24T06:00:00+00:00",
    "payload": STAGE_PAYLOAD,
}


def test_triage_stage_outcome_is_a_stage_event_with_enum_fields_only(
    receiver, monkeypatch
):
    post, pds = receiver
    monkeypatch.setenv("PREFECT_TOKEN", "tok")
    assert post_prefect(post, STAGE, token="tok") == (202, "stage reproduce #6712")
    (put,) = pds.puts()
    assert put["collection"] == "io.prefect.triage.floor.event"
    assert put["rkey"] == "st1c2d3e4f111142228333444455556666"
    record = put["record"]
    assert (record["kind"], record["outcome"], record["decision"]) == (
        "stage",
        "not_reproduced",
        "bug",
    )
    assert "destination" not in record  # free text is dropped
    unknown = {**STAGE, "payload": {**STAGE_PAYLOAD, "stage": "deploy"}}
    assert post_prefect(post, unknown, token="tok")[1] == "nothing to show"


def post_prefect(post, payload: dict, token: str | None):
    return post("prefect", payload, path="/prefect", bearer=token)


def test_state_changes_within_one_second_keep_their_order(receiver, monkeypatch):
    post, pds = receiver
    monkeypatch.setenv("PREFECT_TOKEN", "tok")
    done = {
        **RUN,
        "event": "prefect.flow-run.Completed",
        "occurred": "2026-11-23T07:35:20.9+00:00",
    }
    post_prefect(post, done, token="tok")
    pds.stored = pds.puts()[0]["record"]
    late = {**RUN, "occurred": "2026-11-23T07:35:20.1+00:00"}
    assert post_prefect(post, late, token="tok")[1] == "older than what is stored"


async def test_horizon_app_serves_the_same_routes(receiver, monkeypatch):
    import httpx

    _, pds = receiver
    server_path = ROOT.parent / "server.py"
    spec = importlib.util.spec_from_file_location("floor_receiver_server", server_path)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    body = json.dumps(MERGED).encode()
    digest = hmac.new(b"s3cret", body, hashlib.sha256).hexdigest()
    transport = httpx.ASGITransport(app=module.mcp.http_app())
    async with httpx.AsyncClient(transport=transport, base_url="http://test") as client:
        assert (await client.get("/health")).status_code == 200
        bad = await client.post(
            "/github", content=body, headers={"X-Hub-Signature-256": "sha256=0"}
        )
        assert bad.status_code == 401
        monkeypatch.setattr(module.receiver, "MAX_BODY", 10)
        big = await client.post("/github", content=b"x" * 11)
        assert big.status_code == 413
        monkeypatch.setattr(module.receiver, "MAX_BODY", 5 * 1024 * 1024)
        good = await client.post(
            "/github",
            content=body,
            headers={
                "X-GitHub-Event": "pull_request",
                "X-GitHub-Delivery": "h-1",
                "X-Hub-Signature-256": f"sha256={digest}",
            },
        )
    assert (good.status_code, good.text) == (202, "merged #7")
    (put,) = pds.puts()
    assert put["rkey"] == "whh1"
