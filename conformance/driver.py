"""Run the cross-language conformance scenarios and write the results.

Every available implementation in implementations.toml serves the fixture
server, and every available implementation's client observes it, so each
server is checked with each client. The driver then grades the observations
against scenarios.toml and writes results.json and RESULTS.md next to this
file (or into --out).

    uv run python conformance/driver.py
    uv run python conformance/driver.py --server python --client typescript

It uses only the standard library, so the driver itself never depends on the
Python implementation it is checking.
"""

from __future__ import annotations

import argparse
import json
import os
import signal
import socket
import subprocess
import sys
import time
import tomllib
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent

PASS, FAIL, MISSING = "pass", "fail", "missing"
MARKS = {
    "pass": "✅",
    "partial": "🟡",
    "fail": "❌",
    "excluded": "⛔",
    "unchecked": "❔",
    "unavailable": "·",
}


@dataclass
class Implementation:
    key: str
    name: str
    package: str
    path: str
    available: bool
    serve: list[str]
    observe: list[str]
    note: str = ""
    excluded: dict[str, str] = field(default_factory=dict)


@dataclass
class Scenario:
    id: str
    feature: str
    kind: str
    title: str
    expect: dict[str, Any]
    observation: str
    observe: list[str] = field(default_factory=list)
    spec: str = ""
    role: str = "server"


def load_implementations() -> tuple[str, dict[str, Implementation]]:
    data = tomllib.loads((HERE / "implementations.toml").read_text())
    impls = {
        key: Implementation(key=key, **value)
        for key, value in data["implementations"].items()
    }
    return data["reference"], impls


def load_scenarios() -> list[Scenario]:
    data = tomllib.loads((HERE / "scenarios.toml").read_text())
    return [
        Scenario(**{"observation": entry["id"], **entry}) for entry in data["scenario"]
    ]


def load_features() -> list[dict[str, str]]:
    return tomllib.loads((HERE / "features.toml").read_text())["feature"]


# ---------------------------------------------------------------- running


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def fill(command: list[str], **values: str) -> list[str]:
    return [part.format(**values) for part in command]


def wait_for_port(port: int, process: subprocess.Popen[bytes], timeout: float) -> None:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if process.poll() is not None:
            raise RuntimeError(f"server exited with code {process.returncode}")
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=0.5):
                return
        except OSError:
            time.sleep(0.2)
    raise RuntimeError(f"server did not listen on port {port} within {timeout:.0f}s")


def stop(process: subprocess.Popen[bytes]) -> None:
    # uv and npx start the agent as a child, so signal the whole group.
    try:
        os.killpg(process.pid, signal.SIGTERM)
        process.wait(timeout=10)
    except ProcessLookupError:
        pass
    except subprocess.TimeoutExpired:
        os.killpg(process.pid, signal.SIGKILL)
        process.wait()


def observe_server(
    server: Implementation, clients: list[Implementation], log_dir: Path
) -> dict[str, dict[str, Any]]:
    """Start one fixture server and collect every client's observations of it."""
    port = free_port()
    url = f"http://127.0.0.1:{port}/mcp"
    results: dict[str, dict[str, Any]] = {}
    with (log_dir / f"server-{server.key}.log").open("wb") as log:
        process = subprocess.Popen(
            fill(server.serve, port=str(port)),
            cwd=ROOT,
            stdout=log,
            stderr=subprocess.STDOUT,
            start_new_session=True,
        )
        try:
            wait_for_port(port, process, timeout=120)
            for client in clients:
                results[client.key] = run_client(client, url, server, log_dir)
        except RuntimeError as exc:
            for client in clients:
                results.setdefault(client.key, {"error": f"server: {exc}"})
        finally:
            stop(process)
    return results


def run_client(
    client: Implementation, url: str, server: Implementation, log_dir: Path
) -> dict[str, Any]:
    print(f"  {client.name} client -> {server.name} server", file=sys.stderr)
    try:
        completed = subprocess.run(
            fill(client.observe, url=url),
            cwd=ROOT,
            capture_output=True,
            timeout=180,
        )
    except subprocess.TimeoutExpired:
        return {"error": "client timed out"}
    (log_dir / f"client-{client.key}-vs-{server.key}.log").write_bytes(completed.stderr)
    if completed.returncode != 0:
        return {"error": f"client exited with code {completed.returncode}"}
    lines = completed.stdout.decode().strip().splitlines()
    try:
        return {"observations": json.loads(lines[-1])}
    except (IndexError, json.JSONDecodeError):
        return {"error": "client printed no JSON observations"}


# ---------------------------------------------------------------- grading


def matches(expected: Any, observed: Any) -> bool:
    if isinstance(expected, dict):
        return isinstance(observed, dict) and all(
            key in observed and matches(value, observed[key])
            for key, value in expected.items()
        )
    if isinstance(expected, list):
        return (
            isinstance(observed, list)
            and len(expected) == len(observed)
            and all(matches(e, o) for e, o in zip(expected, observed))
        )
    if isinstance(expected, bool) or isinstance(observed, bool):
        return expected is observed
    if isinstance(expected, int | float) and isinstance(observed, int | float):
        return expected == observed
    return expected == observed


def grade(
    scenarios: list[Scenario], runs: dict[str, dict[str, dict[str, Any]]]
) -> dict[str, dict[str, dict[str, dict[str, Any]]]]:
    """Grade every scenario for every server/client pair."""
    graded: dict[str, dict[str, dict[str, dict[str, Any]]]] = {}
    for server_key, by_client in runs.items():
        for client_key, run in by_client.items():
            observations = run.get("observations")
            for scenario in scenarios:
                if observations is None or scenario.observation not in observations:
                    cell = {"result": MISSING, "error": run.get("error", "")}
                else:
                    observed = observations[scenario.observation]
                    cell = {
                        "result": PASS if matches(scenario.expect, observed) else FAIL,
                        "observed": observed,
                    }
                graded.setdefault(scenario.id, {}).setdefault(server_key, {})[
                    client_key
                ] = cell
    return graded


def role_results(
    scenarios: list[Scenario],
    key: str,
    reference: str,
    graded: dict[str, dict[str, dict[str, dict[str, Any]]]],
) -> dict[str, list[str]]:
    """Results for one implementation, split by the role each scenario checks.

    A server scenario checks the implementation's server with the reference
    client, and a client scenario checks its client with the reference
    server, so a failure points at it and not at its partner.
    """
    out: dict[str, list[str]] = {}
    for scenario in scenarios:
        if scenario.role == "server":
            server_key, client_key = key, reference
        else:
            server_key, client_key = reference, key
        cell = graded.get(scenario.id, {}).get(server_key, {}).get(client_key)
        if cell is not None:
            out.setdefault(scenario.role, []).append(cell["result"])
    return out


def summarize(results: list[str]) -> str:
    if not results:
        return "unchecked"
    if all(r == PASS for r in results):
        return "pass"
    if any(r == PASS for r in results):
        return "partial"
    return "fail"


def mark_for(
    scenarios: list[Scenario],
    key: str,
    reference: str,
    graded: dict[str, dict[str, dict[str, dict[str, Any]]]],
) -> str:
    by_role = {
        role: summarize(results)
        for role, results in role_results(scenarios, key, reference, graded).items()
    }
    if not by_role:
        return MARKS["unchecked"]
    states = set(by_role.values())
    if len(states) == 1:
        return MARKS[states.pop()]
    # The roles disagree: name each role that is not passing.
    return " ".join(
        f"{MARKS[state]} {role}" for role, state in by_role.items() if state != "pass"
    )


# ---------------------------------------------------------------- report


def render(
    reference: str,
    impls: dict[str, Implementation],
    chosen_servers: list[str],
    chosen_clients: list[str],
    scenarios: list[Scenario],
    features: list[dict[str, str]],
    graded: dict[str, dict[str, dict[str, dict[str, Any]]]],
) -> str:
    keys = list(impls)
    ran = set(chosen_servers) | set(chosen_clients)
    ref = impls[reference]
    lines = [
        "# FastMCP conformance results",
        "",
        "<!-- Generated by conformance/driver.py. Do not edit. -->",
        "",
        f"{ref.name} is the reference. A server scenario checks an implementation's server "
        f"with the {ref.name} client, and a client scenario checks its client with the "
        f"{ref.name} server, so a failure points at it and not at its partner. The pair "
        "table below shows every combination.",
        "",
        "| Mark | Meaning |",
        "| --- | --- |",
        "| ✅ | Every scenario passed |",
        "| 🟡 | Some scenarios passed |",
        "| ❌ | No scenario passed |",
        "| ⛔ | Left out on purpose (see implementations.toml) |",
        "| ❔ | No scenario covers this yet |",
        "| · | Not run (not in this repository yet, or not selected) |",
        "",
        "## Implementations",
        "",
        "| Implementation | Package | Where | Status |",
        "| --- | --- | --- | --- |",
    ]
    for key in keys:
        impl = impls[key]
        status = "run" if key in ran else (impl.note or "not selected")
        lines.append(f"| {impl.name} | {impl.package} | `{impl.path}` | {status} |")

    lines += [
        "",
        "## Which client works with which server",
        "",
        "Scenarios passed for each pair, servers down the side and clients across the top.",
        "",
        "| Server \\ Client | "
        + " | ".join(impls[c].name for c in chosen_clients)
        + " |",
        "| --- |" + " --- |" * len(chosen_clients),
    ]
    for server_key in chosen_servers:
        row = [impls[server_key].name]
        for client_key in chosen_clients:
            cells = [graded[s.id][server_key][client_key]["result"] for s in scenarios]
            passed = sum(r == PASS for r in cells)
            row.append(f"{passed}/{len(cells)}")
        lines.append("| " + " | ".join(row) + " |")

    def cell_mark(checked: list[Scenario], key: str, feature: str | None) -> str:
        impl = impls[key]
        if feature and feature in impl.excluded:
            return MARKS["excluded"]
        if key not in ran or reference not in ran:
            return MARKS["unavailable"]
        return mark_for(checked, key, reference, graded)

    header = "| " + " | ".join(impls[k].name for k in keys) + " |"
    divider = " --- |" * len(keys)
    lines += [
        "",
        "## Scenarios",
        "",
        f"| Scenario | Kind | Checks {header}",
        f"| --- | --- | --- |{divider}",
    ]
    for scenario in scenarios:
        title = (
            f"[{scenario.title}]({scenario.spec})" if scenario.spec else scenario.title
        )
        marks = [cell_mark([scenario], key, scenario.feature) for key in keys]
        lines.append(
            f"| {title} | {scenario.kind} | {scenario.role} | "
            + " | ".join(marks)
            + " |"
        )

    by_feature: dict[str, list[Scenario]] = {}
    for scenario in scenarios:
        by_feature.setdefault(scenario.feature, []).append(scenario)
    lines += ["", "## Features", ""]
    area = None
    for feature in features:
        if feature["area"] != area:
            area = feature["area"]
            lines += ["", f"### {area}", "", f"| Feature {header}", f"| --- |{divider}"]
        ids = by_feature.get(feature["id"], [])
        marks = [cell_mark(ids, key, feature["id"]) for key in keys]
        lines.append(f"| {feature['name']} | " + " | ".join(marks) + " |")

    failures = []
    for scenario in scenarios:
        for server_key in chosen_servers:
            for client_key in chosen_clients:
                cell = graded[scenario.id][server_key][client_key]
                if cell["result"] == PASS:
                    continue
                got = cell.get("observed", cell.get("error", ""))
                failures.append(
                    f"| {scenario.id} | {impls[server_key].name} | {impls[client_key].name} "
                    f"| `{json.dumps(scenario.expect)}` | `{json.dumps(got)[:200]}` |"
                )
    lines += ["", "## Failures", ""]
    if failures:
        lines += [
            "| Scenario | Server | Client | Expected | Observed |",
            "| --- | --- | --- | --- | --- |",
            *failures,
        ]
    else:
        lines.append("None.")

    differences = []
    for scenario in scenarios:
        for name in scenario.observe:
            seen: dict[str, list[str]] = {}
            for server_key in chosen_servers:
                for client_key in chosen_clients:
                    observed = graded[scenario.id][server_key][client_key].get(
                        "observed"
                    )
                    if isinstance(observed, dict) and name in observed:
                        value = json.dumps(observed[name])
                        pair = f"{impls[server_key].name} → {impls[client_key].name}"
                        seen.setdefault(value, []).append(pair)
            if len(seen) > 1:
                for value, pairs in seen.items():
                    differences.append(
                        f"| {scenario.id} | `{name}` | `{value[:80]}` | {', '.join(pairs)} |"
                    )
    lines += [
        "",
        "## Differences that are not failures",
        "",
        "Fields a scenario only observes, where implementations disagree. "
        "Pairs are written server → client.",
        "",
    ]
    if differences:
        lines += [
            "| Scenario | Field | Value | Seen with |",
            "| --- | --- | --- | --- |",
            *differences,
        ]
    else:
        lines.append("None.")
    return "\n".join(lines) + "\n"


def main() -> int:
    reference, impls = load_implementations()
    available = [key for key, impl in impls.items() if impl.available]
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--server", action="append", choices=available)
    parser.add_argument("--client", action="append", choices=available)
    parser.add_argument("--out", type=Path, default=HERE)
    args = parser.parse_args()

    servers = args.server or available
    clients = args.client or available
    scenarios = load_scenarios()
    features = load_features()
    log_dir = args.out / "logs"
    log_dir.mkdir(parents=True, exist_ok=True)

    runs: dict[str, dict[str, dict[str, Any]]] = {}
    for server_key in servers:
        print(f"{impls[server_key].name} server", file=sys.stderr)
        runs[server_key] = observe_server(
            impls[server_key], [impls[c] for c in clients], log_dir
        )

    graded = grade(scenarios, runs)
    (args.out / "results.json").write_text(
        json.dumps({"runs": runs, "graded": graded}, indent=2, sort_keys=True) + "\n"
    )
    (args.out / "RESULTS.md").write_text(
        render(reference, impls, servers, clients, scenarios, features, graded)
    )
    failed = sum(
        cell["result"] != PASS
        for by_server in graded.values()
        for by_client in by_server.values()
        for cell in by_client.values()
    )
    print(
        f"{failed} failed scenario checks; see {args.out / 'RESULTS.md'}",
        file=sys.stderr,
    )
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
