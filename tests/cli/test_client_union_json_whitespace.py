import pytest

from fastmcp.cli.client import parse_tool_arguments


@pytest.mark.parametrize("keyword", ["type", "anyOf", "oneOf"])
@pytest.mark.parametrize("allows_string", [False, True], ids=["non-string", "string"])
@pytest.mark.parametrize(
    ("raw", "decoded"),
    [
        pytest.param(" \t[1]\r\n", [1], id="array"),
        pytest.param('\n {"n": 1}\t', {"n": 1}, id="object"),
        pytest.param("\u00a0[1]", None, id="non-json-whitespace"),
        pytest.param(" [1", None, id="malformed-json"),
    ],
)
def test_parse_union_json_with_leading_whitespace(
    keyword: str,
    allows_string: bool,
    raw: str,
    decoded: list[int] | dict[str, int] | None,
) -> None:
    types = ["array", "object"]
    if allows_string:
        types.append("string")
    variants = types if keyword == "type" else [{"type": item} for item in types]
    schema = {"type": "object", "properties": {"v": {keyword: variants}}}

    value = parse_tool_arguments((f"v={raw}",), None, schema)["v"]

    expected = raw if allows_string or decoded is None else decoded
    assert value == expected
    assert type(value) is type(expected)
