"""Which backend item URIs a proxy preserves in multi-resource reads (#7877).

Unit tests for `_resource_contents_from_backend`: distinct URIs are
preserved — child items, other schemes, other authorities, query strings,
and encoded spellings alike. HTTP(S) items use the same canonical spelling
as the proxy listing; non-HTTP(S) items retain their original spelling. An
item that repeats the backend request URI stays unset and keeps the
request-URI fallback on the wire.
"""

import base64

import mcp_types
import pytest

from fastmcp.server.providers.proxy import _resource_contents_from_backend


class TestBackendItemUriPolicy:
    @pytest.mark.parametrize(
        ("item_uri", "expected"),
        [
            ("data://bundle", None),
            ("data://bundle/a", "data://bundle/a"),
            ("data://other/x", "data://other/x"),
            ("file://logs/today", "file://logs/today"),
            ("data://other-host/x", "data://other-host/x"),
            ("data://bundle/a?ver=2", "data://bundle/a?ver=2"),
            ("data://%62undle/a", "data://%62undle/a"),
            ("data://%62undle", "data://%62undle"),
        ],
        ids=[
            "request-uri-falls-back",
            "child-preserved",
            "unrelated-preserved",
            "other-scheme-preserved",
            "other-authority-preserved",
            "query-string-preserved",
            "encoded-child-spelling-kept-verbatim",
            "encoded-request-alias-kept-verbatim",
        ],
    )
    def test_item_uri_policy(self, item_uri: str, expected: str | None) -> None:
        result = mcp_types.ReadResourceResult(
            contents=[mcp_types.TextResourceContents(uri=item_uri, text="x")]
        )
        contents = _resource_contents_from_backend(result, "data://bundle")
        assert contents[0].uri == expected

    @pytest.mark.parametrize(
        ("backend_uri", "item_uri", "expected"),
        [
            ("http://example.test/a", "http://EXAMPLE.test:80/a", None),
            ("https://example.test/", "https://EXAMPLE.test", None),
            (
                "http://example.test/a",
                "http://OTHER.test:80/Child?Mode=Raw#Part",
                "http://other.test/Child?Mode=Raw#Part",
            ),
            ("data://bundle", "file://code//docs", "file://code//docs"),
            ("data://bundle", "data://EXAMPLE.test/A", "data://EXAMPLE.test/A"),
        ],
    )
    def test_uri_spelling_matches_proxy_listing(
        self, backend_uri: str, item_uri: str, expected: str | None
    ) -> None:
        result = mcp_types.ReadResourceResult(
            contents=[mcp_types.TextResourceContents(uri=item_uri, text="x")]
        )
        assert _resource_contents_from_backend(result, backend_uri)[0].uri == expected

    def test_blob_item_uri_preserved(self) -> None:
        result = mcp_types.ReadResourceResult(
            contents=[
                mcp_types.BlobResourceContents(
                    uri="data://bundle/b", blob=base64.b64encode(b"\x01").decode()
                )
            ]
        )
        contents = _resource_contents_from_backend(result, "data://bundle")
        assert contents[0].uri == "data://bundle/b"
        assert contents[0].content == b"\x01"
