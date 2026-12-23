"""Check every FastMCP implementation against one list of cases.

    uv run --frozen python conformance/driver.py
    uv run --frozen python conformance/driver.py --only typescript --case progress
    uv run --frozen python conformance/driver.py --url python=https://example.com/mcp

README.md explains the method. This file uses only the standard library, so it
never depends on the Python implementation it is checking.
"""

from __future__ import annotations

import argparse
import http.client
import json
import os
import queue
import random
import signal
import socket
import subprocess
import sys
import threading
import time
import tomllib
from collections.abc import Iterator
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field, replace
from datetime import UTC, datetime
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any
from urllib.parse import urlsplit

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent
MODERN, LEGACY = "2026-07-28", "2025-11-25"
META = "io.modelcontextprotocol/"
LANES = ["http", "http-legacy", "stdio", "stdio-legacy"]
GROUPS = {"basics": "Basics", "edge": "Errors and edge cases"}
TIMEOUT = 15.0


@dataclass
class Implementation:
    key: str
    name: str
    package: str
    path: str
    available: bool
    agent: list[str]
    note: str = ""
    excluded: dict[str, str] = field(default_factory=dict)


@dataclass
class Case:
    """One request and what has to come back. README.md describes the fields."""

    id: str
    name: str
    feature: str
    title: str
    method: str
    expect: dict[str, Any]
    kind: str = "fastmcp"
    group: str = "basics"
    spec: str = ""
    params: dict[str, Any] = field(default_factory=dict)
    lanes: list[str] = field(default_factory=lambda: list(LANES))
    meta: dict[str, Any] = field(default_factory=dict)
    headers: dict[str, str] = field(default_factory=dict)
    answers: dict[str, Any] = field(default_factory=dict)
    # Protocol extensions the client declares, by identifier.
    extensions: dict[str, Any] = field(default_factory=dict)
    version: str = MODERN
    auth: bool = False
    # False when no ordinary client would send this request.
    pairs: bool = True
    # Set on client cases: what the scripted server answers, by method, and
    # what the client must have sent.
    server: dict[str, Any] = field(default_factory=dict)
    sent: dict[str, Any] = field(default_factory=dict)

    @property
    def role(self) -> str:
        return "client" if self.server else "server"

    @property
    def ends_process(self) -> bool:
        """Whether this case stops the server, so it runs after every other."""
        return self.method.startswith("process/")

    @property
    def call(self) -> str:
        target = self.params.get("name") or self.params.get("uri") or ""
        arguments = self.params.get("arguments")
        shown = json.dumps(arguments, ensure_ascii=False) if arguments else ""
        return " ".join(part for part in (self.method, target, shown) if part)

    @property
    def plain(self) -> bool:
        """Whether an ordinary client could send this request."""
        return not (
            self.server
            or self.auth
            or self.headers
            or self.meta
            or self.extensions
            or self.version != MODERN
            or not self.pairs
            or self.ends_process
            or "http" not in self.lanes
        )


# ---------------------------------------------------------------- matching


def mismatch(expected: Any, actual: Any, path: str = "") -> str | None:
    """Say where `actual` breaks the pattern, or None when it matches.

    Objects match when every expected key matches; other keys are ignored.
    Lists match item by item. An object with one `$` key is a rule.
    """
    where = path or "answer"
    if isinstance(expected, dict) and len(expected) == 1:
        (rule, value), *_ = expected.items()
        if rule == "$absent":
            return None if actual is None else f"{where} should be absent"
        if rule == "$present":
            return None if actual is not None else f"{where} is missing"
        if rule == "$includes":
            ok = isinstance(actual, str) and value in actual
            return None if ok else f"{where} is {brief(actual)}, without {value!r}"
        if rule == "$includesItem":
            items = actual if isinstance(actual, list) else []
            name = value.get("name")
            closest = next((i for i in items if i.get("name") == name), None)
            return mismatch(value, closest, f"{where}[{name}]")
        if rule == "$anyOrder":
            if not isinstance(actual, list) or len(actual) != len(value):
                return f"{where} is {brief(actual)}, not {len(value)} items"
            for item in value:
                if all(mismatch(item, other) for other in actual):
                    return f"{where} has no {brief(item)}"
            return None
    if isinstance(expected, dict):
        if not isinstance(actual, dict):
            return f"{where} is {brief(actual)}, not an object"
        for key, value in expected.items():
            if problem := mismatch(value, actual.get(key), f"{path}.{key}".lstrip(".")):
                return problem
        return None
    if isinstance(expected, list):
        if not isinstance(actual, list) or len(actual) != len(expected):
            return f"{where} is {brief(actual)}, not {brief(expected)}"
        for index, (item, other) in enumerate(zip(expected, actual)):
            if problem := mismatch(item, other, f"{path}[{index}]"):
                return problem
        return None
    same = expected == actual and isinstance(expected, bool) == isinstance(actual, bool)
    return None if same else f"{where} is {brief(actual)}, not {brief(expected)}"


def brief(value: Any, limit: int = 160) -> str:
    text = json.dumps(value, ensure_ascii=False)
    return text if len(text) <= limit else text[: limit - 1] + "…"


# ---------------------------------------------------------------- the wire


def request_params(case: Case, extra: dict[str, Any], modern: bool) -> dict[str, Any]:
    params = {**case.params, **extra}
    meta: dict[str, Any] = {}
    if modern:
        capabilities = {
            method.split("/")[0]: {"form": {}} if "elicit" in method else {}
            for method in case.answers
        }
        if case.extensions:
            capabilities["extensions"] = case.extensions
        meta = {
            f"{META}protocolVersion": case.version,
            f"{META}clientInfo": {"name": "conformance", "version": "1"},
            f"{META}clientCapabilities": capabilities,
        }
    for key, value in case.meta.items():
        if value == {"$absent": True}:
            meta.pop(key, None)
        else:
            meta[key] = value
    return {**params, "_meta": meta} if meta else params


class HttpWire:
    """Raw JSON-RPC over Streamable HTTP, in either protocol era."""

    def __init__(self, url: str, modern: bool):
        parts = urlsplit(url)
        self.modern = modern
        self.secure = parts.scheme == "https"
        self.host, self.port = parts.hostname or "", parts.port
        self.path = parts.path or "/"
        self.session: dict[str, str] = {}
        self.connection = self._connect()
        self.next_id = 0

    def _connect(self) -> http.client.HTTPConnection:
        kind = http.client.HTTPSConnection if self.secure else http.client.HTTPConnection
        return kind(self.host, self.port, timeout=TIMEOUT)

    def close(self) -> None:
        self.connection.close()

    def _post(
        self, connection: http.client.HTTPConnection, body: Any, headers: dict[str, str]
    ) -> http.client.HTTPResponse:
        sent = {
            "content-type": "application/json",
            "accept": "application/json, text/event-stream",
            **self.session,
            **headers,
        }
        connection.request(
            "POST",
            self.path,
            json.dumps(body).encode(),
            {key: value for key, value in sent.items() if value},
        )
        return connection.getresponse()

    def start_session(self) -> None:
        """Do the handshake that the legacy era needs."""
        case = Case(
            id="", name="", feature="", title="", method="initialize", expect={}
        )
        case.params = {
            "protocolVersion": LEGACY,
            "capabilities": {"elicitation": {}},
            "clientInfo": {"name": "conformance", "version": "1"},
        }
        answer = self.exchange(case)
        if "result" not in answer:
            raise RuntimeError(f"initialize failed: {brief(answer)}")
        self.session = {"mcp-protocol-version": LEGACY}
        if session_id := answer["headers"].get("mcp-session-id"):
            self.session["mcp-session-id"] = session_id
        ready = {"jsonrpc": "2.0", "method": "notifications/initialized"}
        self._post(self.connection, ready, {}).read()

    def exchange(self, case: Case, extra: dict[str, Any] | None = None) -> dict:
        self.next_id += 1
        body = {
            "jsonrpc": "2.0",
            "id": self.next_id,
            "method": case.method,
            "params": request_params(case, extra or {}, self.modern),
        }
        headers: dict[str, str] = {}
        if self.modern:
            headers = {"mcp-protocol-version": case.version, "mcp-method": case.method}
            named = (case.params.get(key) for key in ("name", "uri", "taskId"))
            if name := next(filter(None, named), None):
                headers["mcp-name"] = str(name)
        response = self._post(self.connection, body, {**headers, **case.headers})
        answer: dict[str, Any] = {
            "status": response.status,
            "headers": {key.lower(): value for key, value in response.getheaders()},
            "notifications": [],
        }
        for message in read_messages(response):
            if "method" not in message:
                keep = {k: message[k] for k in ("result", "error") if k in message}
                answer.update(keep)
            elif "id" in message:
                self._answer(case, message)
            else:
                answer["notifications"].append(message)
        return answer

    def _answer(self, case: Case, message: dict[str, Any]) -> None:
        reply = {
            "jsonrpc": "2.0",
            "id": message["id"],
            "result": case.answers.get(message["method"]),
        }
        side = self._connect()
        self._post(side, reply, {}).read()
        side.close()


def read_messages(response: http.client.HTTPResponse) -> Iterator[dict[str, Any]]:
    """Yield JSON-RPC messages from a JSON body or from an SSE stream."""
    if "text/event-stream" not in (response.getheader("content-type") or ""):
        body = response.read()
        try:
            message = json.loads(body)
        except ValueError:
            return
        if isinstance(message, dict):
            yield message
        return
    data: list[str] = []
    while line := response.readline().decode():
        if line.startswith("data:"):
            data.append(line[5:].strip())
        elif not line.strip() and data:
            if text := "\n".join(data):
                yield json.loads(text)
            data = []


class Lines:
    """A child process that speaks one JSON message per line."""

    def __init__(self, command: list[str], log: Path):
        self.log = log.open("wb")
        self.process = subprocess.Popen(
            command,
            cwd=ROOT,
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=self.log,
            start_new_session=True,
        )
        self.lines: queue.Queue[bytes] = queue.Queue()
        threading.Thread(target=self._read, daemon=True).start()

    def _read(self) -> None:
        assert self.process.stdout
        for line in self.process.stdout:
            self.lines.put(line)
        self.lines.put(b"")

    def write(self, message: Any) -> None:
        assert self.process.stdin
        self.process.stdin.write(json.dumps(message).encode() + b"\n")
        self.process.stdin.flush()

    def read(self) -> dict[str, Any]:
        try:
            line = self.lines.get(timeout=TIMEOUT)
        except queue.Empty:
            raise TimeoutError(f"no answer in {TIMEOUT:.0f}s") from None
        if not line:
            raise RuntimeError(f"process exited, see {self.log.name}")
        return json.loads(line)

    def end_input(self) -> dict[str, Any]:
        assert self.process.stdin
        self.process.stdin.close()
        return {"exited": exits(self.process)}

    def close(self) -> None:
        stop(self.process)
        self.log.close()


class StdioWire:
    """Raw JSON-RPC over a server's stdin and stdout, in either era."""

    def __init__(self, command: list[str], log: Path, modern: bool):
        self.child = Lines(command, log)
        self.modern = modern
        self.next_id = 0

    def close(self) -> None:
        self.child.close()

    def start_session(self) -> None:
        params = {
            "protocolVersion": LEGACY,
            "capabilities": {"elicitation": {}},
            "clientInfo": {"name": "conformance", "version": "1"},
        }
        self.child.write(
            {"jsonrpc": "2.0", "id": 0, "method": "initialize", "params": params}
        )
        if "result" not in (answer := self.child.read()):
            raise RuntimeError(f"initialize failed: {brief(answer)}")
        self.child.write({"jsonrpc": "2.0", "method": "notifications/initialized"})

    def exchange(self, case: Case, extra: dict[str, Any] | None = None) -> dict:
        self.next_id += 1
        self.child.write(
            {
                "jsonrpc": "2.0",
                "id": self.next_id,
                "method": case.method,
                "params": request_params(case, extra or {}, self.modern),
            }
        )
        notifications = []
        while True:
            message = self.child.read()
            if "method" not in message:
                # A late answer to an earlier request that timed out.
                if message.get("id") not in (self.next_id, None):
                    continue
                keep = {k: message[k] for k in ("result", "error") if k in message}
                return {**keep, "notifications": notifications}
            if "id" in message:
                result = case.answers.get(message["method"])
                self.child.write(
                    {"jsonrpc": "2.0", "id": message["id"], "result": result}
                )
            else:
                notifications.append(message)


Wire = HttpWire | StdioWire


def ask(wire: Wire, case: Case) -> dict[str, Any]:
    """Send the case, answering the server's input requests as they come."""
    answer = wire.exchange(case)
    result = answer.get("result")
    if (
        case.answers
        and isinstance(result, dict)
        and result.get("resultType") == "input_required"
    ):
        extra: dict[str, Any] = {
            "inputResponses": {
                key: case.answers.get(request["method"])
                for key, request in result.get("inputRequests", {}).items()
            }
        }
        if "requestState" in result:
            extra["requestState"] = result["requestState"]
        answer = wire.exchange(case, extra)
    elif isinstance(result, dict) and result.get("resultType") == "task":
        answer = finish_task(wire, case, result["taskId"])
    return answer


def exits(process: subprocess.Popen[bytes]) -> bool:
    try:
        process.wait(timeout=5)
    except subprocess.TimeoutExpired:
        return False
    return True


def finish_task(wire: Wire, case: Case, task_id: str) -> dict[str, Any]:
    """Poll a background task until it ends, and return its last state."""
    poll = replace(case, method="tasks/get", params={"taskId": task_id})
    deadline = time.monotonic() + TIMEOUT
    while time.monotonic() < deadline:
        answer = wire.exchange(poll)
        if answer.get("result", {}).get("status") != "working":
            return answer
        time.sleep(0.01)
    raise TimeoutError(f"task still working after {TIMEOUT:.0f}s")


# ---------------------------------------------------------------- processes


def stop(process: subprocess.Popen[bytes]) -> None:
    try:
        os.killpg(process.pid, signal.SIGTERM)
        process.wait(timeout=5)
    except ProcessLookupError:
        pass
    except subprocess.TimeoutExpired:
        os.killpg(process.pid, signal.SIGKILL)
        process.wait()


class Server:
    """An implementation's fixture server on a local port."""

    def __init__(self, impl: Implementation, log: Path, *flags: str):
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            self.port = sock.getsockname()[1]
        self.url = f"http://127.0.0.1:{self.port}/mcp"
        self.log = log
        with log.open("wb") as out:
            self.process = subprocess.Popen(
                [*impl.agent, "serve", "--port", str(self.port), *flags],
                cwd=ROOT,
                stdout=out,
                stderr=subprocess.STDOUT,
                start_new_session=True,
            )

    def wait(self) -> str:
        deadline = time.monotonic() + 120
        while time.monotonic() < deadline:
            if self.process.poll() is not None:
                said = self.log.read_text(errors="replace").strip().splitlines()
                raise RuntimeError(f"{self.log.stem} exited: {' '.join(said[-1:])}")
            try:
                socket.create_connection(("127.0.0.1", self.port), 0.5).close()
                return self.url
            except OSError:
                time.sleep(0.02)
        raise RuntimeError("server never listened")

    def terminate(self) -> dict[str, Any]:
        """Signal only the process that was started, as a supervisor would."""
        self.process.terminate()
        exited = exits(self.process)
        try:
            socket.create_connection(("127.0.0.1", self.port), 0.5).close()
        except OSError:
            return {"exited": exited, "port": "free"}
        return {"exited": exited, "port": "still in use"}


class ScriptedServer:
    """A server that answers whatever the current case tells it to."""

    def __init__(self) -> None:
        self.script: dict[str, Any] = {}
        self.seen: list[dict[str, Any]] = []
        outer = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, format: str, *args: Any) -> None:
                pass

            def do_GET(self) -> None:
                self.reply(405, "text/plain", b"")

            do_DELETE = do_GET

            def reply(self, status: int, kind: str, body: bytes) -> None:
                self.send_response(status)
                self.send_header("content-type", kind)
                self.send_header("content-length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def do_POST(self) -> None:
                size = int(self.headers.get("content-length", 0))
                message = json.loads(self.rfile.read(size))
                headers = {k.lower(): v for k, v in self.headers.items()}
                outer.seen.append({"headers": headers, "body": message})
                if "id" not in message:
                    return self.reply(202, "application/json", b"")
                self.reply(*outer.answer(message))

        self.http = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.http.daemon_threads = True
        threading.Thread(target=self.http.serve_forever, daemon=True).start()
        self.url = f"http://127.0.0.1:{self.http.server_address[1]}/mcp"

    def answer(self, message: dict[str, Any]) -> tuple[int, str, bytes]:
        method = message["method"]
        script = self.script.get(method)
        if isinstance(script, list):
            # One answer per request, and the last one repeats.
            count = sum(seen["body"].get("method") == method for seen in self.seen)
            script = script[min(count, len(script)) - 1]
        if script is None and method == "server/discover":
            capabilities = {"tools": {}, "resources": {}, "prompts": {}}
            script = {
                "result": {"supportedVersions": [MODERN], "capabilities": capabilities}
            }
        if script is None and method == "tools/list":
            script = {"result": {"tools": []}}
        if script is None:
            script = {"status": 404, "error": {"code": -32601, "message": "not here"}}
        reply: dict[str, Any] = {"jsonrpc": "2.0", "id": message["id"]}
        if "error" in script:
            reply["error"] = script["error"]
        else:
            caching = {} if method == "tools/call" else {"ttlMs": 0, "cacheScope": "private"}
            reply["result"] = {"resultType": "complete", **caching, **script["result"]}
        status = script.get("status", 200)
        if "notifications" not in script:
            return status, "application/json", json.dumps(reply).encode()
        token = message["params"].get("_meta", {}).get("progressToken")
        events = [
            {
                "jsonrpc": "2.0",
                "method": note["method"],
                "params": {
                    **note["params"],
                    **({"progressToken": token} if "progress" in note["method"] else {}),
                },
            }
            for note in script["notifications"]
        ]
        body = "".join(f"data: {json.dumps(event)}\n\n" for event in [*events, reply])
        return status, "text/event-stream", body.encode()


# ---------------------------------------------------------------- lanes


@dataclass
class Outcome:
    """What one implementation did with one case in one lane."""

    problem: str | None
    answer: Any = None


def run_server_lane(
    wire: Wire, lane: str, cases: list[Case]
) -> dict[str, dict[str, Outcome]]:
    """Send every case in one lane straight to a server."""
    out: dict[str, dict[str, Outcome]] = {}
    broken = None
    if lane.endswith("legacy"):
        try:
            wire.start_session()
        except (OSError, RuntimeError, ValueError, http.client.HTTPException) as exc:
            broken = f"{type(exc).__name__}: {exc}"
    for case in cases:
        if broken:
            out[case.id] = {lane: Outcome(broken)}
            continue
        # A case names the status modern HTTP must use. Other lanes have none,
        # or follow older rules.
        expect = {k: v for k, v in case.expect.items() if lane == "http" or k != "status"}
        try:
            answer = ask(wire, case)
            answer.get("headers", {}).pop("date", None)
            out[case.id] = {lane: Outcome(mismatch(expect, answer), answer)}
        except (OSError, RuntimeError, ValueError, http.client.HTTPException) as exc:
            out[case.id] = {lane: Outcome(f"{type(exc).__name__}: {exc}")}
            if isinstance(wire, HttpWire):
                wire.connection.close()
    return out


def normal(value: Any) -> Any:
    """Drop what a client library may add, hide or default."""
    hidden = {"_meta", "resultType", "ttlMs", "cacheScope", "nextCursor", "$schema"}
    if isinstance(value, dict):
        return {
            k: normal(v)
            for k, v in value.items()
            if k not in hidden and v is not None and not (k == "isError" and v is False)
        }
    if isinstance(value, list):
        return [normal(item) for item in value]
    return value


def drive(client: Lines, case: Case) -> dict[str, Any]:
    client.write({"do": "send", "method": case.method, "params": case.params})
    return client.read()


def run_pair(
    client: Lines, url: str, cases: list[Case], truth: dict[str, Outcome]
) -> dict[str, str]:
    """Drive a client against a real server and compare it with the raw wire."""
    client.write({"do": "connect", "url": url})
    connected = client.read()
    if "result" not in connected:
        return {case.id: f"connect: {brief(connected)}" for case in cases}
    problems: dict[str, str] = {}
    for case in cases:
        got, wire = drive(client, case), truth[case.id].answer
        if wire is None:
            continue
        if "error" in wire:
            if got.get("error", {}).get("code") != wire["error"]["code"]:
                problems[case.id] = f"got {brief(got)} for {brief(wire['error'])}"
            continue
        seen = normal(got.get("result"))
        if isinstance(seen, dict):
            seen.pop("progress", None)
        if seen != normal(wire["result"]):
            problems[case.id] = f"got {brief(got)} for {brief(wire['result'])}"
    return problems


def run_scripted(client: Lines, cases: list[Case]) -> dict[str, dict[str, Outcome]]:
    """Drive a client against the scripted server."""
    out: dict[str, dict[str, Outcome]] = {}
    server = ScriptedServer()
    for case in cases:
        server.script, server.seen = case.server, []
        client.write({"do": "connect", "url": server.url})
        got = client.read()
        if "result" in got:
            got = drive(client, case)
        requests = [seen for seen in server.seen if seen["body"]["method"] == case.method]
        sent = requests[-1] if requests else None
        problem = mismatch(case.expect, got)
        if not problem and case.sent:
            problem = mismatch(case.sent, sent, "sent")
        out[case.id] = {"client": Outcome(problem, {**got, "sent": sent})}
    server.http.shutdown()
    return out


# ---------------------------------------------------------------- generated input


TEXT = ["", " ", "hi", "0", "null", "é", "日本語", "👩‍💻", "a\nb", "\u2028", "\x7f", '"\\', "\0"]
VALUES: list[Any] = [
    0, -1, 1.0, 1.5, 1e21, 2**53, 2**53 + 1, -0.0, "1", "1.5", "true", "", "x",
    True, False, None, [], ["a"], [1], [None], {}, {"a": 1},
]  # fmt: skip


def generated(count: int, seed: int) -> Iterator[Case]:
    """Make up tool calls. The same seed always gives the same calls."""
    rng = random.Random(seed)
    for index in range(count):
        if index % 3 == 0:
            text = "".join(rng.choices(TEXT, k=rng.randint(1, 4)))
            name, arguments = "echo", {"text": text}
            expect = {"result": {"content": [{"type": "text", "text": text}]}}
        else:
            name, expect = "typed", {}
            arguments = {"count": 1, "flag": True, "tags": ["a"]}
            for key in rng.sample(["count", "flag", "tags", "ratio", "note"], k=1):
                arguments[key] = rng.choice(VALUES)
        yield Case(
            id=f"generated-{index}",
            name=name,
            feature="tools",
            title="",
            method="tools/call",
            params={"name": name, "arguments": arguments},
            expect=expect,
        )


def verdict(answer: dict[str, Any] | None) -> str:
    """Reduce an answer to what two implementations should agree on."""
    result = (answer or {}).get("result")
    if result is None or result.get("isError"):
        return "rejected"
    # Parse integers as floats so that 1 and 1.0 compare equal, as they are in JSON.
    text = json.dumps(result.get("structuredContent"), sort_keys=True)
    return json.dumps(json.loads(text, parse_int=float))


def compare_generated(
    urls: dict[str, str], count: int, seed: int
) -> tuple[list[str], list[str]]:
    """Return broken round trips, and calls the implementations treat differently."""
    cases = list(generated(count, seed))
    with ThreadPoolExecutor() as pool:
        lanes = {
            key: pool.submit(run_server_lane, HttpWire(url, modern=True), "http", cases)
            for key, url in urls.items()
        }
        runs = {key: lane.result() for key, lane in lanes.items()}
    broken, split = [], {}
    for case in cases:
        arguments = brief(case.params["arguments"])
        for key, run in runs.items():
            if problem := run[case.id]["http"].problem:
                broken.append(f"{key}: {case.name} {arguments}: {problem}")
        if case.name == "typed":
            verdicts = {key: verdict(run[case.id]["http"].answer) for key, run in runs.items()}
            if len(set(verdicts.values())) > 1:
                split[arguments] = ", ".join(f"{k} {v}" for k, v in verdicts.items())
    return broken, [f"{arguments}: {said}" for arguments, said in sorted(split.items())]


# ---------------------------------------------------------------- report


def load(name: str) -> dict[str, Any]:
    return tomllib.loads((HERE / name).read_text())


def source_commit() -> str:
    if sha := os.environ.get("GITHUB_SHA"):
        return sha
    command = ["git", "rev-parse", "HEAD"]
    done = subprocess.run(command, cwd=ROOT, capture_output=True, text=True)
    return done.stdout.strip()


def cell(
    impl: Implementation, feature: str, outcomes: list[dict[str, Outcome]], ran: bool
) -> dict[str, Any]:
    """One implementation's state over some cases, for the status page."""
    if feature in impl.excluded:
        return {"state": "excluded", "reason": impl.excluded[feature]}
    if not ran:
        return {"state": "unavailable"}
    results = [o for lanes in outcomes for o in lanes.values()]
    if not results:
        return {"state": "unchecked"}
    failed = [o for o in results if o.problem]
    if not failed:
        return {"state": "pass"}
    state = "fail" if len(failed) == len(results) else "partial"
    if len(outcomes) > 1:
        return {"state": state}
    answer = failed[0].answer or {}
    observed = {k: answer[k] for k in ("status", "result", "error", "raised") if k in answer}
    lanes = [lane for lane, o in outcomes[0].items() if o.problem]
    return {
        "state": state,
        "observed": {"problem": failed[0].problem, "lanes": lanes, **observed},
    }


def site_report(
    impls: dict[str, Implementation],
    cases: list[Case],
    graded: dict[str, dict[str, dict[str, Outcome]]],
    pairs: dict[tuple[str, str], dict[str, str]],
    pair_totals: dict[tuple[str, str], int],
) -> dict[str, Any]:
    features = load("features.toml")["feature"]
    return {
        "schema": "fastmcp-conformance/1",
        "generated_at": datetime.now(UTC).isoformat(timespec="seconds"),
        "source_commit": source_commit(),
        "reference": "python",
        "groups": GROUPS,
        "implementations": [
            {
                "key": key,
                "name": impl.name,
                "package": impl.package,
                "path": impl.path,
                "available": impl.available,
                "ran": key in graded,
                "note": impl.note,
            }
            for key, impl in impls.items()
        ],
        "pairs": [
            {
                "server": server,
                "client": client,
                "passed": pair_totals[server, client] - len(problems),
                "total": pair_totals[server, client],
                "problems": problems,
            }
            for (server, client), problems in pairs.items()
        ],
        "scenarios": [
            {
                "id": case.id,
                "title": case.title,
                "name": case.name,
                "call": case.call,
                "kind": case.kind,
                "role": case.role,
                "feature": case.feature,
                "spec": case.spec,
                "group": case.group,
                "expect": case.expect,
                "results": {
                    key: cell(
                        impl, case.feature, [graded.get(key, {}).get(case.id, {})], key in graded
                    )
                    for key, impl in impls.items()
                },
            }
            for case in cases
        ],
        "features": [
            {
                "id": feature["id"],
                "area": feature["area"],
                "name": feature["name"],
                "scenarios": [c.id for c in cases if c.feature == feature["id"]],
                "results": {
                    key: cell(
                        impl,
                        feature["id"],
                        [
                            graded.get(key, {}).get(c.id, {})
                            for c in cases
                            if c.feature == feature["id"]
                        ],
                        key in graded,
                    )
                    for key, impl in impls.items()
                },
            }
            for feature in features
        ],
    }


# ---------------------------------------------------------------- main


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--only", action="append", help="implementation to run")
    parser.add_argument("--case", action="append", help="case id to run")
    parser.add_argument("--url", action="append", default=[], metavar="NAME=URL",
                        help="check a fixture server that is already running")  # fmt: skip
    parser.add_argument("--generate", type=int, default=150, help="generated calls")
    parser.add_argument("--seed", type=int, default=0)
    parser.add_argument("--out", type=Path, help="write conformance.json here")
    parser.add_argument("--verbose", "-v", action="store_true")
    args = parser.parse_args()
    began = time.monotonic()

    impls = {
        key: Implementation(key=key, **value)
        for key, value in load("implementations.toml")["implementations"].items()
    }
    cases = [Case(**entry) for entry in load("cases.toml")["case"]]
    cases.sort(key=lambda case: list(GROUPS).index(case.group))
    if args.case:
        cases = [case for case in cases if case.id in args.case]
    chosen = {
        key: impl
        for key, impl in impls.items()
        if impl.available and (not args.only or key in args.only)
    }
    logs = (args.out or HERE) / "logs"
    logs.mkdir(parents=True, exist_ok=True)

    graded: dict[str, dict[str, dict[str, Outcome]]] = {}
    pairs: dict[tuple[str, str], dict[str, str]] = {}
    pair_totals: dict[tuple[str, str], int] = {}
    pair_cases = [case for case in cases if case.plain]
    remote = dict(entry.split("=", 1) for entry in args.url)
    children: list[Any] = []
    try:
        if remote:
            urls = remote
            graded = {key: {} for key in urls}
            jobs = [(key, lane) for key in urls for lane in ("http", "http-legacy")]
        else:
            servers = {k: Server(i, logs / f"{k}-http.log") for k, i in chosen.items()}
            children += [server.process for server in servers.values()]
            guarded = {
                k: Server(i, logs / f"{k}-auth.log", "--auth") for k, i in chosen.items()
            }
            children += [server.process for server in guarded.values()]
            clients = {
                k: Lines([*i.agent, "drive"], logs / f"{k}-client.log")
                for k, i in chosen.items()
            }
            children += clients.values()
            wires = {
                (k, lane): StdioWire(
                    [*i.agent, "serve"], logs / f"{k}-{lane}.log", lane == "stdio"
                )
                for k, i in chosen.items()
                for lane in ("stdio", "stdio-legacy")
            }
            children += wires.values()
            urls = {key: server.wait() for key, server in servers.items()}
            graded = {key: {} for key in chosen}
            jobs = [(key, lane) for key in chosen for lane in LANES]
        started = time.monotonic()

        def lane_job(key: str, lane: str) -> tuple[str, dict[str, dict[str, Outcome]]]:
            wire: Wire = (
                HttpWire(urls[key], modern=lane == "http")
                if lane.startswith("http")
                else wires[key, lane]
            )
            mine = [
                c
                for c in cases_for(key)
                if c.role == "server"
                and not c.auth
                and not c.ends_process
                and lane in c.lanes
            ]
            return key, run_server_lane(wire, lane, mine)

        def cases_for(key: str) -> list[Case]:
            excluded = impls[key].excluded if key in impls else {}
            return [case for case in cases if case.feature not in excluded]

        def ending_job(key: str, lane: str, case: Case) -> None:
            answer = (
                servers[key].terminate()
                if case.method == "process/terminate"
                else wires[key, lane].child.end_input()
            )
            problem = mismatch(case.expect, answer)
            graded[key].setdefault(case.id, {})[lane] = Outcome(problem, answer)

        def auth_job(key: str) -> tuple[str, dict[str, dict[str, Outcome]]]:
            wire = HttpWire(guarded[key].wait(), modern=True)
            return key, run_server_lane(wire, "http", [c for c in cases_for(key) if c.auth])

        def client_job(key: str) -> tuple[str, dict[str, dict[str, Outcome]]]:
            scripted = [case for case in cases_for(key) if case.role == "client"]
            return key, run_scripted(clients[key], scripted)

        with ThreadPoolExecutor(max_workers=32) as pool:
            futures = [pool.submit(lane_job, *job) for job in jobs]
            if not remote:
                futures += [pool.submit(auth_job, key) for key in chosen]
                futures += [pool.submit(client_job, key) for key in chosen]
            for future in futures:
                key, outcomes = future.result()
                for case_id, lanes in outcomes.items():
                    graded[key].setdefault(case_id, {}).update(lanes)

        if not remote:

            def pair_job(client: str) -> None:
                for server in chosen:
                    shared = [c for c in pair_cases if c.id in graded[server]]
                    truth = {c.id: graded[server][c.id]["http"] for c in shared}
                    pair_totals[server, client] = len(shared)
                    pairs[server, client] = run_pair(
                        clients[client], urls[server], shared, truth
                    )

            with ThreadPoolExecutor() as pool:
                list(pool.map(pair_job, chosen))
        broken, split = compare_generated(urls, args.generate, args.seed)
        if not remote:
            with ThreadPoolExecutor(max_workers=32) as pool:
                list(
                    pool.map(
                        lambda job: ending_job(*job),
                        [
                            (key, lane, case)
                            for key in chosen
                            for case in cases_for(key)
                            if case.ends_process
                            for lane in case.lanes
                        ],
                    )
                )
        finished = time.monotonic()
    finally:
        with ThreadPoolExecutor(max_workers=32) as pool:
            for child in children:
                pool.submit(stop if isinstance(child, subprocess.Popen) else type(child).close, child)

    # ------------------------------------------------------------ verdict

    every_lane = {case.id: set(case.lanes) for case in cases if case.role == "server"}
    known = {
        (entry["in"], entry["case"]): entry for entry in load("known.toml")["known"]
    }
    unexpected: list[str] = []
    expected: set[tuple[str, str]] = set()
    stale: list[str] = []
    checks = 0
    titles = {case.id: case.title for case in cases}
    for key, by_case in graded.items():
        for case_id, lanes in by_case.items():
            checks += len(lanes)
            failed = {lane for lane, outcome in lanes.items() if outcome.problem}
            allowed: set[str] = set()
            if entry := known.get((key, case_id)):
                expected.add((key, case_id))
                allowed = set(entry.get("lanes", every_lane.get(case_id, {"client"})))
                if fixed := (allowed & set(lanes)) - failed:
                    stale.append(f"{key} {case_id} [{', '.join(sorted(fixed))}]")
            for lane in sorted(failed - allowed):
                unexpected.append(
                    f"{key} [{lane}] {case_id}: {titles[case_id]}\n"
                    f"      {lanes[lane].problem}"
                )
    for (server, client), problems in pairs.items():
        checks += pair_totals[server, client]
        unexpected += [
            f"{client} client with {server} server, {case_id}: {problem}"
            for case_id, problem in problems.items()
        ]
    checks += args.generate * len(urls)
    unexpected += broken

    for line in unexpected:
        print(f"  ✗ {line}")
    for line in stale:
        print(f"  ✗ {line} passes now, so remove it from known.toml")
    if args.verbose:
        for where, case_id in sorted(expected):
            print(f"  · known: {where} {case_id}: {known[where, case_id]['why']}")
        for line in split:
            print(f"  · differs: {line}")
    if args.out and not remote:
        report = site_report(impls, cases, graded, pairs, pair_totals)
        (args.out / "conformance.json").write_text(
            json.dumps(report, indent=2, ensure_ascii=False) + "\n"
        )
    total = time.monotonic() - began
    print(
        f"{checks} checks over {len(cases)} cases in {total:.1f}s "
        f"({finished - started:.1f}s after startup): {len(unexpected)} unexpected, "
        f"{len(expected)} known, {len(stale)} stale, {len(split)} generated calls differ"
    )
    return 1 if unexpected or stale else 0


if __name__ == "__main__":
    sys.exit(main())
