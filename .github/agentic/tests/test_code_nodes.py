import ast
import io
import json
import re
import sys
import tarfile
import tempfile
import urllib.request
from pathlib import Path

from flows.plans import SOURCE_SHA, build_code_plans, pin

ROOT = Path(__file__).resolve().parents[1]
# The steps that run contributor code, which get no credentials.
CONTRIBUTOR_CODE = {"Verify contribution", "Prove each fix", "Test them together"}


def test_committed_code_plans_match_the_generator():
    # The deploy publishes code-plans/*.json, so each file must track its builder.
    for name, entry in build_code_plans(ROOT / "workflows").items():
        assert (
            json.loads((ROOT / "code-plans" / f"{name}.json").read_text()) == entry
        ), name


def test_each_code_node_calls_a_function_with_its_inputs():
    for entry in build_code_plans(ROOT / "workflows").values():
        for node in entry["plan"]["nodes"].values():
            if node["kind"] != "CodeNode":
                continue
            tree = ast.parse(node["script"])
            (main,) = [
                item
                for item in tree.body
                if isinstance(item, ast.FunctionDef) and item.name == "main"
            ]
            assert [a.arg for a in main.args.args] == list(node["inputs"])
            assert SOURCE_SHA in node["script"]
            # The key is a Secret reference, never a literal, and the step that
            # runs contributor code gets none.
            env = node["runtime"]["env"]
            if node["label"] in CONTRIBUTOR_CODE:
                assert env == {}
            else:
                assert set(env["PREFECT_API_KEY"]) == {"$ref"}


def test_code_node_entry_points_exist():
    import importlib

    for entry in build_code_plans(ROOT / "workflows").values():
        for node in entry["plan"]["nodes"].values():
            if node["kind"] != "CodeNode":
                continue
            call = node["script"].rsplit("return module.", 1)[1]
            module = node["script"].split('import_module("', 1)[1].split('")', 1)[0]
            function = call.split("(", 1)[0]
            assert callable(getattr(importlib.import_module(module), function))


def test_pin_loads_the_deployed_commit():
    sha = "a" * 40
    for entry in build_code_plans(ROOT / "workflows").values():
        pinned = json.dumps(pin(entry["plan"], sha))
        assert SOURCE_SHA not in pinned
        assert f'SOURCE_SHA = \\"{sha}\\"' in pinned


def test_schedules_match_their_plan_inputs():
    for entry in build_code_plans(ROOT / "workflows").values():
        names = [schedule["name"] for schedule in entry["schedules"]]
        assert len(names) == len(set(names))
        for schedule in entry["schedules"]:
            assert set(schedule["parameters"]) == set(entry["plan"]["inputs"])


def test_code_nodes_carry_every_file_the_flows_read(monkeypatch, tmp_path):
    # A code node extracts only part of the repository archive. The flows also
    # read .github/languages.json, so they must import from that extract alone.
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        archive.add(ROOT / "flows", "fastmcp-sha/.github/agentic/flows", filter=_source)
        archive.add(
            ROOT.parent / "languages.json", "fastmcp-sha/.github/languages.json"
        )
    payload = buffer.getvalue()
    monkeypatch.setattr(urllib.request, "urlopen", lambda *a, **k: _Response(payload))
    monkeypatch.setattr(tempfile, "mkdtemp", lambda: str(tmp_path))
    monkeypatch.setattr(sys, "path", list(sys.path))
    for name in [k for k in sys.modules if k == "flows" or k.startswith("flows.")]:
        monkeypatch.delitem(sys.modules, name)

    plan = build_code_plans(ROOT / "workflows")["backlog"]["plan"]
    script = next(
        node["script"] for node in plan["nodes"].values() if node["kind"] == "CodeNode"
    )
    # Import the module every flow shares instead of calling the entry point.
    script = re.sub(
        r"return module\.\w+\(.*\)",
        "return module",
        script.replace(
            'import_module("flows.backlog")',
            'import_module("flows.github")',
        ),
    )
    namespace: dict = {}
    exec(compile(script, "code_node", "exec"), namespace)
    main = namespace["main"]
    module = main(*([None] * main.__code__.co_argcount))
    assert module.__file__.startswith(str(tmp_path))
    assert module.LANGUAGE_LABELS


class _Response(io.BytesIO):
    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False


def _source(info):
    return None if "__pycache__" in info.name else info
