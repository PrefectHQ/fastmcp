from __future__ import annotations

import pytest

from fastmcp.skills._snapshot import parse_frontmatter


@pytest.mark.parametrize(
    "extra",
    [
        "name: review",
        "custom: {a: 1, a: 2}",
        "custom: {1: value}",
        "custom: 2026-10-12",
        "custom: .nan",
        "custom: .inf",
        "custom: !!binary SGVsbG8=",
        "custom: !!set {a: null}",
        "custom: &cycle [*cycle]",
        "custom: {a: &x 1, b: *x}",
        "metadata: [author, version]",
    ],
)
def test_rejects_lossy_or_invalid_frontmatter(extra: str):
    data = f"---\nname: review\ndescription: Review code\n{extra}\n---\n".encode()
    with pytest.raises(ValueError):
        parse_frontmatter(data)


@pytest.mark.parametrize(
    ("header", "expected"),
    [
        (">", "Does a thing. Use when asked.\n"),
        ("|", "Does a thing.\nUse when asked.\n"),
        (">-", "Does a thing. Use when asked."),
        ("|-", "Does a thing.\nUse when asked."),
    ],
)
@pytest.mark.parametrize("newline", ["\n", "\r\n"])
@pytest.mark.parametrize("bom", ["", "﻿"])
def test_block_scalar_descriptions_keep_yaml_line_breaks(
    header: str, expected: str, newline: str, bom: str
):
    lines = [
        "---",
        "name: review",
        f"description: {header}",
        "  Does a thing.",
        "  Use when asked.",
        "---",
        "",
        "# Review",
    ]
    data = (bom + newline.join(lines)).encode()
    assert parse_frontmatter(data).description == expected


def test_frontmatter_may_end_the_file():
    data = b"---\nname: review\ndescription: Review code\n---"
    assert parse_frontmatter(data).description == "Review code"
