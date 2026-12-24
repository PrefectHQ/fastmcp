"""Check every FastMCP implementation against one list of cases.

    just conformance
    just conformance --only typescript --case progress
    just conformance --url python=https://example.com/mcp

docs/method.md explains how it decides. It uses only the standard library, so
it never depends on the Python implementation it is checking.
"""

from __future__ import annotations

import argparse
import http.client
import json
import os
import random
import subprocess
import sys
import time
from collections.abc import Iterator
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

from cases import HERE, LANES, Case, Implementation, brief, load, mismatch
from wire import (
    ROOT,
    HttpWire,
    Lines,
    ScriptedServer,
    Server,
    StdioWire,
    Wire,
    ask,
    stop,
)

# The status page's sections, and the features each one holds. Client cases have
# their own section whatever feature they cover.
GROUPS = {
    "tools": (
        "Tools",
        "tools result-wrapping tool-timeouts lax-coercion metadata visibility mount",
    ),
    "context": ("Context", "context input-requests"),
    "resources": ("Resources and prompts", "resources prompts completion"),
    "extensions": ("Extensions", "apps skills tasks events"),
    "transport": ("HTTP, stdio and auth", "http stdio token-verification"),
    "client": ("Client", "client"),
}


def group_of(case: Case) -> str:
    feature = "client" if case.role == "client" else case.feature
    return next(key for key, (_, ids) in GROUPS.items() if feature in ids.split())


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
        expect = {
            k: v for k, v in case.expect.items() if lane == "http" or k != "status"
        }
        try:
            answer = ask(wire, case)
            answer.get("headers", {}).pop("date", None)
            out[case.id] = {lane: Outcome(mismatch(expect, answer), answer)}
        except (OSError, RuntimeError, ValueError, http.client.HTTPException) as exc:
            out[case.id] = {lane: Outcome(f"{type(exc).__name__}: {exc}")}
            if isinstance(exc, TimeoutError):
                broken = f"not sent, because the server hung on {case.id}"
            if isinstance(wire, HttpWire):
                wire.connection.close()
    return out


def run_http(
    url: str, lane: str, cases: list[Case], connections: int
) -> dict[str, dict[str, Outcome]]:
    """Send cases over several connections, because a deployed server is far away."""

    def share(first: int) -> dict[str, dict[str, Outcome]]:
        wire = HttpWire(url, modern=lane == "http")
        return run_server_lane(wire, lane, cases[first::connections])

    with ThreadPoolExecutor(max_workers=connections) as pool:
        shares = pool.map(share, range(connections))
        return {key: outcome for part in shares for key, outcome in part.items()}


# A field sent with its default value means the same as one left out.
DEFAULTS: dict[str, Any] = {
    "arguments": [],
    "hasMore": False,
    "idempotentHint": False,
    "isError": False,
    "required": False,
    "size": 0,
}


def is_default(key: str, value: Any) -> bool:
    default = DEFAULTS.get(key)
    return type(value) is type(default) and value == default


def normal(value: Any) -> Any:
    """Drop what a client library may add, hide or default."""
    hidden = {"_meta", "resultType", "ttlMs", "cacheScope", "nextCursor", "$schema"}
    if isinstance(value, dict):
        return {
            k: normal(v)
            for k, v in value.items()
            if k not in hidden and v is not None and not is_default(k, v)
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
    try:
        client.write({"do": "connect", "url": url})
        connected = client.read()
    except (OSError, RuntimeError) as exc:
        return {case.id: f"connect: {exc}" for case in cases}
    if "result" not in connected:
        return {case.id: f"connect: {brief(connected)}" for case in cases}
    if connected["result"].get("era") != "modern":
        return {case.id: f"connected with {brief(connected)}" for case in cases}
    problems: dict[str, str] = {}
    broken = ""
    for case in cases:
        wire = truth[case.id].answer or {}
        if broken:
            problems[case.id] = broken
            continue
        if "result" not in wire and "error" not in wire:
            problems[case.id] = "not sent, because the server gave no JSON-RPC answer"
            continue
        try:
            got = drive(client, case)
        except (OSError, RuntimeError) as exc:
            problems[case.id] = f"client stopped answering: {exc}"
            broken = f"not sent, because the client stopped on {case.id}"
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


def last_sent(server: ScriptedServer, method: str) -> dict[str, Any] | None:
    requests = [seen for seen in server.seen if seen["body"]["method"] == method]
    return requests[-1] if requests else None


def run_scripted(client: Lines, cases: list[Case]) -> dict[str, dict[str, Outcome]]:
    """Drive a client, or a group of them, against scripted servers."""
    out: dict[str, dict[str, Outcome]] = {}
    # Every case reuses these, so there are as many as the largest group needs.
    pool = [
        ScriptedServer()
        for _ in range(max((len(c.servers) or 1 for c in cases), default=0))
    ]
    broken = ""
    for case in cases:
        if broken:
            out[case.id] = {"client": Outcome(broken)}
            continue
        for server, script in zip(pool, case.servers.values() or [case.server]):
            server.script, server.seen = script, []
        servers = dict(zip(case.servers, pool))
        connect: dict[str, Any] = {"do": "connect", "url": pool[0].url}
        if servers:
            urls = {name: server.url for name, server in servers.items()}
            connect = {"do": "connect", "servers": urls, "hold": case.hold}
        try:
            client.write(connect)
            got = client.read()
            if "result" in got and case.method != "connect":
                for step in case.before:
                    client.write({"do": "send", "params": {}, **step})
                    client.read()
                got = drive(client, case)
        except (OSError, RuntimeError) as exc:
            out[case.id] = {"client": Outcome(f"client stopped answering: {exc}")}
            broken = f"not sent, because the client stopped on {case.id}"
            continue
        sent = last_sent(pool[0], case.method)
        if servers:
            sent = {name: last_sent(s, case.method) for name, s in servers.items()}
        problem = mismatch(case.expect, got)
        if not problem and case.sent:
            problem = mismatch(case.sent, sent, "sent")
        out[case.id] = {"client": Outcome(problem, {**got, "sent": sent})}
    for server in pool:
        server.http.shutdown()
    return out


# ---------------------------------------------------------------- generated input


TEXT = [
    "",
    " ",
    "hi",
    "0",
    "null",
    "é",
    "日本語",
    "👩‍💻",
    "a\nb",
    "\u2028",
    "\x7f",
    '"\\',
    "\0",
]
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
    urls: dict[str, str], count: int, seed: int, connections: int
) -> tuple[list[str], list[str]]:
    """Return broken round trips, and calls the implementations treat differently."""
    cases = list(generated(count, seed))
    with ThreadPoolExecutor() as pool:
        lanes = {
            key: pool.submit(run_http, url, "http", cases, connections)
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
            verdicts = {
                key: verdict(run[case.id]["http"].answer) for key, run in runs.items()
            }
            if len(set(verdicts.values())) > 1:
                split[arguments] = ", ".join(f"{k} {v}" for k, v in verdicts.items())
    return broken, [f"{arguments}: {said}" for arguments, said in sorted(split.items())]


# ---------------------------------------------------------------- report


def source_commit() -> str:
    if sha := os.environ.get("GITHUB_SHA"):
        return sha
    command = ["git", "rev-parse", "HEAD"]
    done = subprocess.run(command, cwd=ROOT, capture_output=True, text=True)
    return done.stdout.strip()


def cell(
    excluded: str,
    outcomes: list[dict[str, Outcome]],
    ran: bool,
    why: str = "",
) -> dict[str, Any]:
    """One implementation's state over some cases, for the status page."""
    if excluded:
        return {"state": "excluded", "reason": excluded}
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
    observed = {
        k: answer[k] for k in ("status", "result", "error", "raised") if k in answer
    }
    lanes = [lane for lane, o in outcomes[0].items() if o.problem]
    return {
        "state": state,
        "observed": {
            **({"why": why} if why else {}),
            "problem": failed[0].problem,
            "lanes": lanes,
            **observed,
        },
    }


def site_report(
    impls: dict[str, Implementation],
    cases: list[Case],
    graded: dict[str, dict[str, dict[str, Outcome]]],
    pairs: dict[tuple[str, str], dict[str, str]],
    pair_totals: dict[tuple[str, str], int],
) -> dict[str, Any]:
    features = load("features.toml")["feature"]
    why = {(k["in"], k["case"]): k["why"] for k in load("known.toml")["known"]}
    return {
        "schema": "fastmcp-conformance/1",
        "generated_at": datetime.now(UTC).isoformat(timespec="seconds"),
        "source_commit": source_commit(),
        "reference": "python",
        "groups": {key: label for key, (label, _) in GROUPS.items()},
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
                "group": group_of(case),
                "expect": case.expect,
                "results": {
                    key: cell(
                        impl.why_excluded(case),
                        [graded.get(key, {}).get(case.id, {})],
                        key in graded,
                        why.get((key, case.id), ""),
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
                        impl.excluded.get(feature["id"], ""),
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
    cases.sort(key=lambda case: list(GROUPS).index(group_of(case)))
    if args.case:
        cases = [case for case in cases if case.id in args.case]
    chosen = {
        key: impl
        for key, impl in impls.items()
        if impl.available and (not args.only or key in args.only)
    }
    # A published table needs every language. A local run can do without one.
    unbuilt = [impl for impl in chosen.values() if not impl.built]
    if unbuilt:
        for impl in unbuilt:
            print(f"  ! {impl.name} isn't built, so it doesn't run: {impl.build}")
        if args.out or args.only:
            return 1
        chosen = {key: impl for key, impl in chosen.items() if impl.built}

    def lanes_of(key: str) -> list[str]:
        modern_only = key in impls and impls[key].modern_only
        return [x for x in LANES if not (modern_only and x.endswith("legacy"))]

    logs = (args.out or HERE) / "logs"
    logs.mkdir(parents=True, exist_ok=True)

    graded: dict[str, dict[str, dict[str, Outcome]]] = {}
    pairs: dict[tuple[str, str], dict[str, str]] = {}
    pair_totals: dict[tuple[str, str], int] = {}
    pair_cases = [case for case in cases if case.plain]
    remote = dict(entry.split("=", 1) for entry in args.url)
    connections = 8 if remote else 1
    children: list[Any] = []
    try:
        if remote:
            urls = remote
            graded = {key: {} for key in urls}
            jobs = [
                (key, lane)
                for key in urls
                for lane in lanes_of(key)
                if lane.startswith("http")
            ]
        else:
            servers = {k: Server(i, logs / f"{k}-http.log") for k, i in chosen.items()}
            children += [server.process for server in servers.values()]
            guarded = {
                k: Server(i, logs / f"{k}-auth.log", "--auth")
                for k, i in chosen.items()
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
                for lane in lanes_of(k)
                if lane.startswith("stdio")
            }
            children += wires.values()
            urls = {key: server.wait() for key, server in servers.items()}
            graded = {key: {} for key in chosen}
            jobs = [(key, lane) for key in chosen for lane in lanes_of(key)]
        started = time.monotonic()

        def lane_job(key: str, lane: str) -> tuple[str, dict[str, dict[str, Outcome]]]:
            mine = [
                c
                for c in cases_for(key)
                if c.role == "server"
                and not c.auth
                and not c.ends_process
                and not (remote and c.localhost)
                and lane in c.lanes
            ]
            if lane.startswith("http"):
                return key, run_http(urls[key], lane, mine, connections)
            return key, run_server_lane(wires[key, lane], lane, mine)

        def cases_for(key: str) -> list[Case]:
            impl = impls.get(key)
            return [c for c in cases if not (impl and impl.why_excluded(c))]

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
            return key, run_server_lane(
                wire, "http", [c for c in cases_for(key) if c.auth]
            )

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
        broken, split = compare_generated(urls, args.generate, args.seed, connections)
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
                            for lane in impls[key].lanes(case)
                        ],
                    )
                )
        finished = time.monotonic()
    finally:
        with ThreadPoolExecutor(max_workers=32) as pool:
            for child in children:
                pool.submit(
                    stop if isinstance(child, subprocess.Popen) else type(child).close,
                    child,
                )

    # ------------------------------------------------------------ verdict

    every_lane = {case.id: set(case.lanes) for case in cases if case.role == "server"}
    listed = load("known.toml")
    known = {(entry["in"], entry["case"]): entry for entry in listed["known"]}
    known_pairs = listed.get("known_pair", [])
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
    # Whether each known pair case failed anywhere, so that a fixed one is stale.
    pair_failed = {
        (index, case_id): False
        for index, entry in enumerate(known_pairs)
        for case_id in entry["cases"]
    }
    for (server, client), problems in pairs.items():
        checks += pair_totals[server, client]
        for case_id, problem in problems.items():
            covering = [
                (index, case_id)
                for index, entry in enumerate(known_pairs)
                if entry.get("client", client) == client
                and entry.get("server", server) == server
                and case_id in entry["cases"]
            ]
            pair_failed.update(dict.fromkeys(covering, True))
            if not covering:
                unexpected.append(
                    f"{client} client with {server} server, {case_id}: {problem}"
                )
    if not (args.only or args.case or remote or unbuilt):
        stale += [
            f"{who} {case_id}"
            for (index, case_id), failed_somewhere in pair_failed.items()
            if not failed_somewhere
            for who in [
                " with ".join(
                    f"{known_pairs[index][role]} {role}"
                    for role in ("client", "server")
                    if role in known_pairs[index]
                )
            ]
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
