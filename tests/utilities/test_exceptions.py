from types import SimpleNamespace

import httpx2

from fastmcp.utilities.exceptions import get_http_status_code


def test_get_http_status_code_rejects_boolean() -> None:
    req = httpx2.Request("GET", "https://example.com")
    resp = httpx2.Response(503, request=req)
    exc = httpx2.HTTPStatusError("err", request=req, response=resp)
    assert get_http_status_code(exc) == 503

    exc.response = SimpleNamespace(status_code=True)  # type: ignore[assignment]
    assert get_http_status_code(exc) is None
