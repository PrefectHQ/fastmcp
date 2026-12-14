import time

import pytest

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
]


@pytest.mark.parametrize("template,uri", SLOW_FAILURES)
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
