"""Raw JSON-RPC to and from the processes under test, with no MCP library."""

from __future__ import annotations

import http.client
import json
import os
import queue
import signal
import socket
import subprocess
import threading
import time
from collections.abc import Iterator
from dataclasses import replace
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any
from urllib.parse import urlsplit

from cases import HERE, MODERN, Case, Implementation, brief

ROOT = HERE.parent
LEGACY = "2025-11-25"
META = "io.modelcontextprotocol/"
TIMEOUT = 10.0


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
        kind = (
            http.client.HTTPSConnection if self.secure else http.client.HTTPConnection
        )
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
        try:
            connection.request(
                "POST",
                self.path,
                json.dumps(body).encode(),
                {key: value for key, value in sent.items() if value},
            )
        except (BrokenPipeError, ConnectionResetError):
            # The server refused from the headers alone and hung up while the
            # body was on its way. Its answer is still there to read, and if
            # there is none, getresponse raises.
            pass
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
        if response.status >= 400:
            # A server may refuse before it reads the body, and then it has to
            # drop the connection. The next request opens a new one.
            self.connection.close()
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
            caching = (
                {} if method == "tools/call" else {"ttlMs": 0, "cacheScope": "private"}
            )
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
                    **(
                        {"progressToken": token} if "progress" in note["method"] else {}
                    ),
                },
            }
            for note in script["notifications"]
        ]
        body = "".join(f"data: {json.dumps(event)}\n\n" for event in [*events, reply])
        return status, "text/event-stream", body.encode()
