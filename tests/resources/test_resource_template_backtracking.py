import time

import pytest

from fastmcp import FastMCP
from fastmcp.exceptions import NotFoundError
from fastmcp.resources.template import (
    MAX_SHARED_SEGMENT_LENGTH,
    match_uri_template,
)

# Each case took seconds or more to fail before matching was bounded.
SLOW_FAILURES = [
    ("pkg://{name}@{major}.{minor}.{patch}", "pkg://x@" + "." * 2000 + "/"),
    ("pkg://{name}@{major}.{minor}.{patch}", "pkg://x@" + "." * 250 + "/"),
    ("test://a/{x}{y}/end", "test://a/" + "a" * 20000 + "/bad"),
    ("data://pair/{a}|{b}", "data://pair/" + "|" * 20000 + "/"),
    ("data://pair/{a}|{b}", "data://pair/" + "%7C" * 80 + "/"),
    ("t://a/{a}{b}{c}{d}{e}/end", "t://a/" + "a" * 150 + "/end!"),
    ("data://{a*}/{b*}/end", "data://" + "a/" * 16000),
    ("data://{a*}/{b*}/-/{a*}", "data://" + "a/-/" * 2000),
    ("x://y?{a}:{b}:{c}Z", "x://y?" + ":" * 1000),
    ("search://items?d={year}-{month}-{day}.csv", "search://items?d=" + "-" * 1000),
    ("x://{a}?{b}Z", "x://" + "?" * 20000),
]


@pytest.mark.parametrize(
    "template,uri", SLOW_FAILURES, ids=[template for template, _ in SLOW_FAILURES]
)
def test_failing_match_is_fast(template: str, uri: str):
    start = time.perf_counter()
    assert match_uri_template(uri, template) is None
    assert time.perf_counter() - start < 0.5


@pytest.mark.parametrize(
    "template,uri,expected",
    [
        (
            "pkg://{name}@{major}.{minor}.{patch}",
            "pkg://a@b@1.2.3",
            {"name": "a@b", "major": "1", "minor": "2", "patch": "3"},
        ),
        (
            "docs://x/{name}.{ext}",
            "docs://x/my.file.txt",
            {"name": "my.file", "ext": "txt"},
        ),
        ("data://pair/{a}|{b}", "data://pair/a|b|c", {"a": "a|b", "b": "c"}),
        ("test://a/{x}{y}/end", "test://a/xy/end", {"x": "x", "y": "y"}),
        (
            "resource://prefix_{name}_suffix",
            "resource://prefix_hello_world_suffix",
            {"name": "hello_world"},
        ),
        ("t://a/{a}{b}{c}/end", "t://a/xyz/end", {"a": "x", "b": "y", "c": "z"}),
        ("data://{a*}/{b*}/end", "data://x/y/z/end", {"a": "x/y", "b": "z"}),
        ("data://{a*}/{b*}/-/{a*}", "data://x/y/z/-/x", {"a": "x", "b": "y/z"}),
        ("x://y?{a}:{b}:{c}Z", "x://y?1:2:3:4Z", {"a": "1:2", "b": "3", "c": "4"}),
        (
            "search://items?d={year}-{month}-{day}.csv",
            "search://items?d=2024-01-02.csv",
            {"year": "2024", "month": "01", "day": "02"},
        ),
        ("x://{a}?{b}Z", "x://p?q?rZ", {"a": "p?q", "b": "r"}),
        (
            "search://items?q={q}{&limit}",
            "search://items?q=a%20b&limit=5",
            {"q": "a b", "limit": "5"},
        ),
    ],
)
def test_split_among_variables_is_unchanged(
    template: str, uri: str, expected: dict[str, str]
):
    assert match_uri_template(uri, template) == expected


def test_value_cannot_end_in_its_own_delimiter():
    assert match_uri_template("docs://x/a.b.", "docs://x/{name}.{ext}") is None


def test_long_segment_shared_by_variables_does_not_match():
    fits = "a" * (MAX_SHARED_SEGMENT_LENGTH - len(".txt"))
    assert match_uri_template(f"docs://x/{fits}.txt", "docs://x/{name}.{ext}") == {
        "name": fits,
        "ext": "txt",
    }
    assert match_uri_template(f"docs://x/{fits}a.txt", "docs://x/{name}.{ext}") is None


def test_long_segment_with_one_variable_still_matches():
    long = "a" * (MAX_SHARED_SEGMENT_LENGTH * 4)
    assert match_uri_template(f"docs://x/{long}", "docs://x/{name}") == {"name": long}


async def test_failing_read_is_fast():
    mcp = FastMCP("backtracking")

    @mcp.resource("data://{a*}/{b*}/end")
    def pair(a: str, b: str) -> str:
        return a + b

    start = time.perf_counter()
    with pytest.raises(NotFoundError):
        await mcp.read_resource("data://" + "a/" * 16000)
    assert time.perf_counter() - start < 0.5


def test_long_uri_still_matches_layout_matched_without_retrying():
    long = "/".join(["a"] * 16000)
    assert match_uri_template(f"data://{long}/b/end", "data://{a*}/{b*}/end") == {
        "a": long,
        "b": "b",
    }


async def test_repeated_wildcard_tries_every_split_of_an_ordinary_uri():
    mcp = FastMCP("repeated-wildcard")

    @mcp.resource("x://{a*}/{b*}/{a*}")
    def read(a: str, b: str) -> str:
        return f"{a} {b}"

    middle = "/".join(["a"] * 80)
    result = await mcp.read_resource(f"x://z/{middle}/z")
    assert result.contents[0].content == f"z {middle}"
