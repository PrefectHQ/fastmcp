from pydantic import AnyUrl, ValidationError
from pytest import raises

from fastmcp.utilities.uri import resource_uri_str


def test_file_name_uri_is_preserved():
    assert resource_uri_str("file://README.md") == "file://README.md"
    assert resource_uri_str("file://notes.txt") == "file://notes.txt"


def test_namespaced_file_uri_keeps_empty_path_segment():
    assert (
        resource_uri_str("file://code//docs/readme.txt")
        == "file://code//docs/readme.txt"
    )


def test_empty_authority_file_alias_is_normalized():
    assert resource_uri_str("file:////docs/readme.txt") == "file:///docs/readme.txt"


def test_http_host_casing_and_trailing_slash_are_normalized():
    assert resource_uri_str("http://EXAMPLE.TEST") == "http://example.test/"
    assert (
        resource_uri_str("http://EXAMPLE.TEST/docs/readme")
        == "http://example.test/docs/readme"
    )


def test_invalid_uri_is_rejected():
    with raises(ValidationError, match="URL"):
        resource_uri_str("invalid")


def test_anyurl_input_uses_its_string_form():
    assert (
        resource_uri_str(AnyUrl("file:///docs/readme.txt")) == "file:///docs/readme.txt"
    )
