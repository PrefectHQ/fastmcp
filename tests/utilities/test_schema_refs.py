"""Every place that follows a local `$ref` finds the same target.

The cases are plain data so that FastMCP in other languages can run them too.
"""

import json
from pathlib import Path
from typing import Any

import pytest

from fastmcp.utilities.json_schema import (
    UnresolvableReference,
    resolve_definition_ref,
    resolve_local_ref,
)

CASES = json.loads(
    (Path(__file__).parents[2] / "conformance" / "schema-refs.json").read_text()
)["cases"]


@pytest.mark.parametrize("case", CASES, ids=lambda case: case["name"])
def test_shared_case(case: dict[str, Any]):
    if case.get("unresolvable"):
        with pytest.raises(UnresolvableReference):
            resolve_local_ref(case["document"], case["ref"])
    else:
        assert resolve_local_ref(case["document"], case["ref"]) == case["target"]


@pytest.mark.parametrize("root", ["$defs", "components/schemas"])
def test_definition_ref(root: str):
    definitions = {"Order": {"properties": {"address": {"title": "order address"}}}}
    ref = f"#/{root}/Order/properties/address"

    assert resolve_definition_ref(definitions, ref) == {"title": "order address"}
    assert resolve_definition_ref(definitions, f"#/{root}/address") is None
    assert resolve_definition_ref(None, ref) is None
    assert resolve_definition_ref(definitions, f"#/{root}") is None
    assert resolve_definition_ref(definitions, "#") is None
