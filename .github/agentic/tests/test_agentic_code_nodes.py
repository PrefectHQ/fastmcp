import ast
import json
from pathlib import Path

from flows.agentic_code_nodes import SOURCE_SHA, build_code_plans, pin

ROOT = Path(__file__).resolve().parents[1]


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
            # The key is a Secret reference, never a literal.
            assert set(node["runtime"]["env"]["PREFECT_API_KEY"]) == {"$ref"}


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
