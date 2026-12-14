"""Resource templates that name a variable more than once (RFC 6570 allows it)."""

import pytest
from mcp.types import TextResourceContents

from fastmcp import Client, FastMCP
from fastmcp.exceptions import McpError
from fastmcp.resources.template import expand_uri_template, match_uri_template


@pytest.mark.parametrize(
    "uri_template, uri, expected",
    [
        ("data://{tenant}/{tenant}", "data://acme/acme", {"tenant": "acme"}),
        ("data://{tenant}/{tenant}", "data://acme/other", None),
        ("data://{tenant}/x/{tenant}", "data://a%2Fb/x/a%2Fb", {"tenant": "a/b"}),
        ("data://{tenant*}/{tenant}", "data://acme/acme", {"tenant": "acme"}),
        ("data://{path*}/-/{path*}", "data://a/b/-/a/b", {"path": "a/b"}),
        ("data://{path*}/-/{path*}", "data://a/b/-/a/c", None),
        ("data://x?a={t}&b={t}", "data://x?a=1&b=1", {"t": "1"}),
        ("data://x?a={t}&b={t}", "data://x?a=1&b=2", None),
        ("data://{tenant}{?tenant}", "data://acme", {"tenant": "acme"}),
    ],
)
def test_repeated_variable_must_match_its_first_occurrence(
    uri_template: str, uri: str, expected: dict[str, str] | None
):
    assert match_uri_template(uri, uri_template) == expected


def test_distinct_names_sharing_a_group_still_do_not_match():
    assert match_uri_template("data://1/2", "data://{a.b}/{a_b}") is None
    assert match_uri_template("data://1/1", "data://{a.b}/{a_b}") is None


def test_repeated_variable_round_trips_through_expand():
    uri = expand_uri_template("data://{tenant}/{tenant}", {"tenant": "a b"})
    assert uri == "data://a%20b/a%20b"
    assert match_uri_template(uri, "data://{tenant}/{tenant}") == {"tenant": "a b"}


async def test_template_with_repeated_variable_is_readable():
    mcp = FastMCP("repeated")

    @mcp.resource("data://{tenant}/{tenant}")
    def item(tenant: str) -> str:
        return f"tenant={tenant}"

    async with Client(mcp) as client:
        result = await client.read_resource("data://acme/acme")
        assert isinstance(result[0], TextResourceContents)
        assert result[0].text == "tenant=acme"

        with pytest.raises(McpError, match="Resource not found"):
            await client.read_resource("data://acme/other")
