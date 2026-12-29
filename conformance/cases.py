"""What a conformance case is, and how an answer is matched against it."""

from __future__ import annotations

import json
import tomllib
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

HERE = Path(__file__).resolve().parent
MODERN = "2026-07-28"
LANES = ["http", "http-legacy", "stdio", "stdio-legacy"]


def load(name: str) -> dict[str, Any]:
    return tomllib.loads((HERE / name).read_text())


@dataclass
class Implementation:
    key: str
    name: str
    package: str
    path: str
    available: bool
    agent: list[str]
    note: str = ""
    # Why it doesn't speak older protocol revisions, when it doesn't. The legacy
    # lanes don't run, and a case with no other lane shows as excluded.
    modern_only: str = ""
    # The command that builds the agent, for a language that compiles.
    build: str = ""
    excluded: dict[str, str] = field(default_factory=dict)

    @property
    def built(self) -> bool:
        return not self.build or (HERE.parent / self.agent[0]).exists()

    def lanes(self, case: Case) -> list[str]:
        """The case's lanes that this implementation can run."""
        if not self.modern_only:
            return case.lanes
        return [lane for lane in case.lanes if not lane.endswith("legacy")]

    def why_excluded(self, case: Case) -> str:
        """Why the case doesn't run here, or an empty string when it does."""
        if case.feature in self.excluded:
            return self.excluded[case.feature]
        return "" if self.lanes(case) else self.modern_only


@dataclass
class Case:
    """One request and what has to come back: an entry in cases.toml."""

    id: str
    # A few words for the status page, and a sentence saying what must happen.
    name: str
    title: str
    # An id from features.toml.
    feature: str
    method: str
    # A pattern for the answer: `result` or `error`, and over HTTP `status` and
    # `headers`. `mismatch` says how patterns match.
    expect: dict[str, Any]
    # "spec" when the MCP specification requires it, "fastmcp" when our own
    # documentation does. `spec` links the passage.
    kind: str = "fastmcp"
    spec: str = ""
    params: dict[str, Any] = field(default_factory=dict)
    # Transports and protocol eras to run in.
    lanes: list[str] = field(default_factory=lambda: list(LANES))
    # Changes to the `_meta` and HTTP headers a correct client would send.
    meta: dict[str, Any] = field(default_factory=dict)
    headers: dict[str, str] = field(default_factory=dict)
    # What to reply, by method, when the server asks the client for something.
    answers: dict[str, Any] = field(default_factory=dict)
    # Protocol extensions the client declares, by identifier.
    extensions: dict[str, Any] = field(default_factory=dict)
    version: str = MODERN
    # Send it to the server that requires a token.
    auth: bool = False
    # Only holds for a server on localhost, so `--url` skips it.
    localhost: bool = False
    # False when no ordinary client would send this request.
    pairs: bool = True
    # Set on client cases: what the scripted server answers, by method, and
    # what the client must have sent.
    server: dict[str, Any] = field(default_factory=dict)
    sent: dict[str, Any] = field(default_factory=dict)
    # Set on client group cases, where `servers` replaces `server` and holds one
    # script per server name, and `sent` is by server name too. `hold` names the
    # clients the caller connects itself, before the group does, and `before` is
    # the commands that come between connecting and the request being checked.
    servers: dict[str, dict[str, Any]] = field(default_factory=dict)
    hold: list[str] = field(default_factory=list)
    before: list[dict[str, Any]] = field(default_factory=list)

    @property
    def role(self) -> str:
        return "client" if self.server or self.servers else "server"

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
            self.role == "client"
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
            for text in value if isinstance(value, list) else [value]:
                if not isinstance(actual, str) or text not in actual:
                    return f"{where} is {brief(actual)}, without {text!r}"
            return None
        if rule == "$json":
            # Languages write the same JSON or number in different ways.
            try:
                parsed = json.loads(actual)
            except (TypeError, ValueError):
                return f"{where} is {brief(actual)}, not {brief(value)}"
            return mismatch(value, parsed, where)
        if rule == "$includesItem":
            items = actual if isinstance(actual, list) else []
            for item in value if isinstance(value, list) else [value]:
                name = item.get("name")
                closest = next((i for i in items if i.get("name") == name), None)
                if problem := mismatch(item, closest, f"{where}[{name}]"):
                    return problem
            return None
        if rule == "$anyOf":
            problems = [mismatch(option, actual, where) for option in value]
            return None if None in problems else problems[0]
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
