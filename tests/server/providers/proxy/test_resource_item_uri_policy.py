"""Which backend item URIs a proxy preserves in multi-resource reads (#7877).

Unit tests for `_resource_contents_from_backend`: distinct URIs are
preserved verbatim — child items, other schemes, other authorities, query
strings, and encoded spellings alike — because the proxy lists every
backend resource and cannot distinguish a child from a reference without
inventing semantics. An item that repeats the backend request URI stays
unset and keeps the request-URI fallback on the wire.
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
