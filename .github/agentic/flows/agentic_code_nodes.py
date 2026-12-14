"""Plans whose deterministic steps run as code nodes.

A code node runs a Python script in Prefect's sandbox. Ours are all the same small
loader: it downloads this directory at the deployed commit, imports one function
and calls it with the node's inputs. The logic stays in the repository, tested like
the rest of the flows, and the plan holds only which function runs where.

Committed plans name the commit as SOURCE_SHA; `pin` puts the deployed commit in
its place when the deploy publishes them, so one plan version is one version of
the code. Code nodes get no workspace credentials of their own, so each one runs
with the `fastmcp-triage-code-nodes` service account's key from a Secret block, and
reads Variables, Secrets and artifacts the way a flow does.

Scheduled plans start on the schedules published with them and always run the
plan version active when they fire.
"""

from __future__ import annotations

import argparse
import json
import tomllib
from copy import deepcopy
from pathlib import Path

from flows.agentic_stack_plans import (
    Audit,
    Challenges,
    Digest,
    Dispositions,
    build_plans,
)

SOURCE_SHA = "__FASTMCP_SOURCE_SHA__"
AGENTIC_DIR = Path(__file__).resolve().parents[1]
ORCHESTRATION = {
    "output_selection": "exactly_one",
    "evaluate_when": "all_required_inputs_produced",
    "on_failure": {"retry": {"max_attempts": 1}},
    "limits": {"max_activations": 1, "max_concurrent": 1},
}
OBJECT = {"type": "object"}
# Work claims and triage memory reach the triage MCP server with fastmcp's Client
# (agentic_work.mcp_caller); the group that pins fastmcp for the server provides it.
CLAIMS_CLIENT = ("memory-server",)

LOADER = '''# /// script
# requires-python = "==3.12.*"
# dependencies = {dependencies}
# ///
"""Runs {module}.{function} from PrefectHQ/fastmcp .github/agentic at a fixed commit."""

import importlib
import io
import os
import sys
import tarfile
import tempfile
import urllib.request
from typing import TypedDict

SOURCE_SHA = "{sha}"


class Outputs(TypedDict, total=False):
{fields}


def main({parameters}) -> Outputs:
    url = "https://codeload.github.com/PrefectHQ/fastmcp/tar.gz/" + SOURCE_SHA
    with urllib.request.urlopen(url, timeout=120) as response:
        archive = tarfile.open(fileobj=io.BytesIO(response.read()), mode="r:gz")
    root = tempfile.mkdtemp()
    with archive:
        # The flows read .github/languages.json too, so it travels with them.
        members = [
            m
            for m in archive.getmembers()
            if "/.github/agentic/" in m.name or m.name.endswith("/.github/languages.json")
        ]
        archive.extractall(root, members=members, filter="data")
    (top,) = os.listdir(root)
    sys.path.insert(0, os.path.join(root, top, ".github", "agentic"))
    module = importlib.import_module("{module}")
    return module.{function}({arguments})
'''


def dependencies(*groups: str) -> list[str]:
    """The same packages the flows run with, plus the named dependency groups."""
    project = tomllib.loads((AGENTIC_DIR / "pyproject.toml").read_text())
    extra = [
        package
        for group in groups
        for package in project["dependency-groups"][group]
        if isinstance(package, str)
    ]
    return project["project"]["dependencies"] + extra


def code_node(
    label: str,
    entry: str,
    inputs: dict[str, dict],
    outputs: dict[str, dict],
    settings: dict,
    timeout_seconds: int,
    groups: tuple[str, ...] = (),
) -> dict:
    """A CodeNode that calls `entry` ("package.module:function") with its inputs.

    The function returns a dict keyed by the outputs it selects. `groups` names
    dependency groups the node needs beyond the flows' own packages.
    """
    module, function = entry.split(":")
    script = LOADER.format(
        dependencies=json.dumps(dependencies(*groups)),
        module=module,
        function=function,
        sha=SOURCE_SHA,
        fields="\n".join(f"    {name}: dict" for name in outputs),
        parameters=", ".join(inputs),
        arguments=", ".join(f"{name}={name}" for name in inputs),
    )
    return {
        "kind": "CodeNode",
        "label": label,
        "script": script,
        "inputs": {name: {"schema": schema} for name, schema in inputs.items()},
        "outputs": {name: {"schema": schema} for name, schema in outputs.items()},
        "runtime": {
            "env": {
                "PREFECT_API_URL": settings["prefect_api_url"],
                "PREFECT_API_KEY": {
                    "$ref": {"block_document_id": settings["service_account_block_id"]}
                },
            },
            "timeout_seconds": timeout_seconds,
        },
        "orchestration": deepcopy(ORCHESTRATION),
    }


def edge(source: dict, node: str, port: str) -> dict:
    return {"id": f"{node}.{port}", "from": source, "to": {"node": node, "input": port}}


def reporting_plan(
    role: str,
    output: type[Digest] | type[Audit],
    inputs: dict[str, dict],
    gather: str,
    deliver: str,
    settings: dict,
) -> dict:
    """gather (code) -> the role's agent -> deliver (code).

    deliver gets the gathered context too, so it can keep the facts it gathered
    (not only what the agent said about them).

    The agent node is the role plan's own, so its objective and model stay in
    agentic_stack_plans; it gets the gathered context and no instructions.
    """
    agent = deepcopy(build_plans(AGENTIC_DIR / "workflows")[role]["nodes"][role])
    del agent["inputs"]["instructions"]
    decision = output.model_json_schema()
    nodes = {
        "gather": code_node(
            "gather", gather, inputs, {"context": OBJECT}, settings, 600
        ),
        role: agent,
        "deliver": code_node(
            "deliver",
            deliver,
            {"decision": decision, "context": OBJECT},
            {"delivery": OBJECT},
            settings,
            300,
        ),
    }
    edges = [
        edge({"type": "plan_input", "input": name}, "gather", name) for name in inputs
    ]
    edges += [
        edge(
            {"type": "node_output", "node": "gather", "output": "context"},
            role,
            "context",
        ),
        edge(
            {"type": "node_output", "node": role, "output": "result"},
            "deliver",
            "decision",
        ),
        edge(
            {"type": "node_output", "node": "gather", "output": "context"},
            "deliver",
            "context",
        ),
    ]
    return {
        "schema_version": "0.5",
        "kind": "ExecutionPlan",
        "inputs": {
            name: {"schema": schema, "required": True}
            for name, schema in inputs.items()
        },
        "nodes": nodes,
        "edges": edges,
        "outputs": {
            "result": {
                "fields": {
                    "decision": {
                        "schema": decision,
                        "source": {
                            "type": "node_output",
                            "node": role,
                            "output": "result",
                        },
                    },
                    "delivery": {
                        "schema": OBJECT,
                        "source": {
                            "type": "node_output",
                            "node": "deliver",
                            "output": "delivery",
                        },
                    },
                },
                "required": ["decision", "delivery"],
            }
        },
    }


def backlog_plan(settings: dict) -> dict:
    """gather (code) -> backlog agent -> backlog_challenge agent -> deliver (code).

    The challenger sees the same evidence and the dispositions, and deliver sees all
    three, so it can check each write against what the agents read.
    """
    roles = build_plans(AGENTIC_DIR / "workflows")
    decide = deepcopy(roles["backlog"]["nodes"]["backlog"])
    del decide["inputs"]["instructions"]
    challenge = deepcopy(roles["backlog_challenge"]["nodes"]["backlog_challenge"])
    del challenge["inputs"]["instructions"]
    dispositions = Dispositions.model_json_schema()
    challenges = Challenges.model_json_schema()
    challenge["inputs"]["dispositions"] = {"schema": dispositions}
    numbers = {"type": "array", "items": {"type": "integer", "minimum": 1}}
    context = {"type": "node_output", "node": "gather", "output": "context"}
    decided = {"type": "node_output", "node": "backlog", "output": "result"}
    challenged = {
        "type": "node_output",
        "node": "backlog_challenge",
        "output": "result",
    }
    nodes = {
        "gather": code_node(
            "gather",
            "flows.agentic_backlog_pass:gather_context",
            {"numbers": numbers},
            {"context": OBJECT},
            settings,
            900,
            CLAIMS_CLIENT,
        ),
        "backlog": decide,
        "backlog_challenge": challenge,
        "deliver": code_node(
            "deliver",
            "flows.agentic_backlog_pass:deliver",
            {
                "context": OBJECT,
                "dispositions": dispositions,
                "challenges": challenges,
            },
            {"delivery": OBJECT},
            settings,
            600,
            CLAIMS_CLIENT,
        ),
    }
    edges = [
        edge({"type": "plan_input", "input": "numbers"}, "gather", "numbers"),
        edge(context, "backlog", "context"),
        edge(context, "backlog_challenge", "context"),
        edge(decided, "backlog_challenge", "dispositions"),
        edge(context, "deliver", "context"),
        edge(decided, "deliver", "dispositions"),
        edge(challenged, "deliver", "challenges"),
    ]
    return {
        "schema_version": "0.5",
        "kind": "ExecutionPlan",
        "inputs": {"numbers": {"schema": numbers, "required": True}},
        "nodes": nodes,
        "edges": edges,
        "outputs": {
            "result": {
                "fields": {
                    "dispositions": {"schema": dispositions, "source": decided},
                    "challenges": {"schema": challenges, "source": challenged},
                    "delivery": {
                        "schema": OBJECT,
                        "source": {
                            "type": "node_output",
                            "node": "deliver",
                            "output": "delivery",
                        },
                    },
                },
                "required": ["dispositions", "challenges", "delivery"],
            }
        },
    }


def build_code_plans(directory: Path) -> dict[str, dict]:
    """Each scheduled plan: the flow it is published to, its schedules, the plan."""
    settings = json.loads((directory / "stack-models.json").read_text())["code_nodes"]
    return {
        "digest": {
            "flow": "fastmcp-stack-digest",
            "schedules": [
                # 8am Chicago: the agent writes the day's digest.
                {
                    "name": "morning",
                    "schedule": {"cron": "0 8 * * *", "timezone": "America/Chicago"},
                    "parameters": {"mode": "morning"},
                },
                # Every three hours: the agent posts only what shouldn't wait for morning.
                {
                    "name": "check",
                    "schedule": {"cron": "30 */3 * * *", "timezone": "UTC"},
                    "parameters": {"mode": "check"},
                },
            ],
            "plan": reporting_plan(
                "digest",
                Digest,
                {"mode": {"type": "string", "enum": ["morning", "check"]}},
                "flows.agentic_digest:gather_context",
                "flows.agentic_digest:deliver",
                settings,
            ),
        },
        "audit": {
            "flow": "fastmcp-stack-audit",
            "schedules": [
                # 7am Chicago, before the digest: look for yesterday's wrong writes.
                {
                    "name": "daily",
                    "schedule": {"cron": "0 7 * * *", "timezone": "America/Chicago"},
                    "parameters": {"hours": 26},
                },
            ],
            "plan": reporting_plan(
                "audit",
                Audit,
                {"hours": {"type": "integer", "minimum": 1}},
                "flows.agentic_audit:gather_context",
                "flows.agentic_audit:deliver",
                settings,
            ),
        },
        "backlog": {
            "flow": "fastmcp-stack-backlog",
            "schedules": [
                # Hourly: a few backlog items to an end state; writes follow
                # github_writes.backlog.
                {
                    "name": "hourly",
                    "schedule": {"cron": "40 * * * *", "timezone": "UTC"},
                    "parameters": {"numbers": []},
                },
            ],
            "plan": backlog_plan(settings),
        },
    }


def pin(plan: dict, sha: str) -> dict:
    """The plan with every code node loading the code at `sha`."""
    return json.loads(json.dumps(plan).replace(SOURCE_SHA, sha))


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.parse_args()
    workflows = AGENTIC_DIR / "workflows"
    target = AGENTIC_DIR / "code-plans"
    target.mkdir(exist_ok=True)
    for name, entry in build_code_plans(workflows).items():
        (target / f"{name}.json").write_text(json.dumps(entry, indent=2) + "\n")
