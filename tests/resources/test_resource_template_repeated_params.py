"""Tests for repeated parameters in resource templates."""

import itertools
import re

import pytest

from fastmcp import FastMCP
from fastmcp.resources import ResourceTemplate
from fastmcp.resources.template import build_regex


def _any_handler(**params: str) -> str:
    """Accept whichever parameters a template declares."""
    return ""


def _is_refused_as_repeated(uri_template: str) -> bool:
    """Report whether registration refuses the template for a repeat."""
    try:
        ResourceTemplate.from_function(
            fn=_any_handler, uri_template=uri_template, name="t"
        )
    except ValueError as error:
        return "captures a parameter more than once" in str(error)
    return False


class TestRepeatedParameter:
    """Test that a template capturing a parameter twice is rejected at registration."""

    @pytest.mark.parametrize(
        "uri_template, names",
        [
            ("test://{tenant}/{tenant}", "'tenant'"),
            ("test://{tenant*}/{tenant}", "'tenant'"),
            ("test://x?a={tenant}&b={tenant}", "'tenant'"),
            ("test://{a.b}/{a_b}", "'a.b' and 'a_b'"),
            ("test://{tenant}{?}{?}", "'?'"),
        ],
        ids=["path", "wildcard", "literal_query", "spellings", "empty_query"],
    )
    def test_rejects_template_capturing_a_parameter_twice(
        self, uri_template: str, names: str
    ):
        """A parameter captured twice cannot be read back, so it never matches."""

        with pytest.raises(
            ValueError,
            match=rf"captures a parameter more than once \({re.escape(names)}\)",
        ):
            ResourceTemplate.from_function(
                fn=_any_handler, uri_template=uri_template, name="repeated"
            )

    def test_issue_repro_raises_when_the_template_is_registered(self):
        """The server refuses the template instead of listing one that never matches."""

        def item(tenant: str) -> str:
            return tenant

        mcp = FastMCP()

        with pytest.raises(ValueError, match="captures a parameter more than once"):
            mcp.resource("data://{tenant}/{tenant}")(item)

    def test_query_expression_sharing_a_path_name_is_accepted(self):
        """`{?name}` never reaches the path pattern, so it is not a repeat."""

        def get_tenant(tenant: str = "") -> str:
            return tenant

        template = ResourceTemplate.from_function(
            fn=get_tenant,
            uri_template="test://{tenant}{?tenant}",
            name="shared_name",
        )
        assert template.uri_template == "test://{tenant}{?tenant}"

    def test_registration_refuses_exactly_what_the_matcher_cannot_compile(self):
        """Refusing more would reject a working template; refusing less would
        list a template that never matches.
        """

        segments = ["", "/", "?q=", "{a}", "{b}", "{a*}", "{?a}", "{{a}}", "{?}", "{_}"]
        for left, right in itertools.product(segments, repeat=2):
            uri_template = f"test://{left}{right}"
            refused = _is_refused_as_repeated(uri_template)
            assert refused == (build_regex(uri_template) is None), uri_template
