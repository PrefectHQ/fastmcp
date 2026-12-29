# /// script
# requires-python = ">=3.10"
# dependencies = ["fastmcp==4.2.8"]
#
# [tool.uv]
# exclude-newer = "2026-12-10T00:00:00Z"
# ///
"""Golden authorization-server vectors from Python FastMCP and the MCP SDK.

    vectors.py generate <dir>
        Writes the vector files below into <dir>.

    vectors.py check <dir>
        Computes every vector again and exits non-zero when Python's answer
        differs from the committed one, so a FastMCP or MCP SDK upgrade that
        changes a verdict is caught.

Regenerate with:

    uv run --script oauth/testdata/vectors.py generate oauth/testdata

The files:

- urls.json: what pydantic's AnyUrl makes of a string, which Python uses to
  normalize every redirect URI before it compares one.
- redirect.json: Python FastMCP's redirect URI checks (redirect_validation.py
  and ProxyDCRClient's loopback rule) over a cross product of URIs and
  patterns, and build_client_redirect and construct_redirect_uri.
- cimd.json: which client ID metadata documents Python accepts, which client
  IDs it takes for a document URL, and the cache lifetime it reads from
  response headers.
- keys.json: the keys Python's OAuth proxy derives from its settings.
- http.json: HTTP requests to Python FastMCP's OAuthProvider routes over an
  InMemoryOAuthProvider, and the status, headers, and body of each answer.
  Values the server makes up, such as a client ID or a code, are saved under
  a name and written as {{name}} wherever they appear later.
"""

import asyncio
import base64
import hashlib
import json
import re
import sys
from pathlib import Path
from urllib.parse import parse_qs, urlencode, urlparse, urlunparse

from mcp.server.auth.provider import construct_redirect_uri
from mcp.server.auth.settings import ClientRegistrationOptions, RevocationOptions
from mcp.shared.auth import OAuthClientInformationFull
from pydantic import AnyUrl, BaseModel, ConfigDict, ValidationError
from starlette.applications import Starlette
from starlette.routing import Route

from fastmcp.server.auth.cimd import CIMDDocument, CIMDFetcher
from fastmcp.server.auth.handlers.authorize import AuthorizationHandler
from fastmcp.server.auth.jwt_issuer import derive_jwt_key
from fastmcp.server.auth.oauth_proxy.models import ProxyDCRClient
from fastmcp.server.auth.providers.in_memory import InMemoryOAuthProvider
from fastmcp.server.auth.redirect_validation import (
    build_client_redirect,
    is_loopback_host,
    is_redirect_uri_allowed_for_application_type,
    matches_allowed_pattern,
    validate_redirect_uri,
)

GENERATED_WITH = "fastmcp 4.2.8, mcp 2.3.0"

# ---------------------------------------------------------------------------
# URLs and redirect URIs
# ---------------------------------------------------------------------------

URIS = [
    "http://localhost:3000/callback",
    "http://localhost:51353/callback",
    "http://localhost/callback",
    "http://localhost:80/callback",
    "http://localhost:3000",
    "http://localhost:3000/",
    "http://LOCALHOST:3000/Callback",
    "HTTP://localhost:3000/callback",
    "http://localhost.:3000/callback",
    "http://app.localhost:3000/callback",
    "http://localhost.evil.com/callback",
    "http://notlocalhost/callback",
    "http://127.0.0.1:3000/callback",
    "http://127.0.0.2/callback",
    "http://127.1/cb",
    "http://0x7f.1/cb",
    "http://[::1]:3000/callback",
    "http://[::1]/callback",
    "http://[0:0:0:0:0:0:0:1]:3000/callback",
    "http://example.com/callback",
    "http://example.com:80/callback",
    "http://example.com:3000/callback",
    "https://app.example.com/callback",
    "https://app.example.com:443/callback",
    "https://app.example.com/cb",
    "https://app.example.com/cb?a=1&b=2",
    "https://app.example.com/cb?b=2&a=1",
    "https://app.example.com/cb?tenant=acme",
    "https://app.example.com/cb#frag",
    "https://app.example.com/cb#",
    "https://app.example.com/auth/callback",
    "https://app.example.com/auth/deep/callback",
    "https://api.example.com/callback",
    "https://example.com/callback",
    "https://evil.com/x.example.com",
    "https://evil.com/.example.com/cb",
    "https://evil.com\\.example.com/cb",
    "https://trusted.example.com\\@attacker.example/cb",
    "http://localhost\\@attacker.example/cb",
    "http://evil.com\\.localhost/cb",
    "http://localhost@evil.com/callback",
    "http://user:pass@localhost:3000/callback",
    "http://127.0.0.1@evil.com/callback",
    "https://app.example.com/cb/../steal",
    "https://app.example.com/cb/%2e%2e/steal",
    "https://app.example.com/cb/%2E%2e/steal",
    "https://app.example.com/cb/./x",
    "https://app.example.com/cb/..\\steal",
    "https://app.example.com/cb/.. ",
    "https://app.example.com/oauth/callback/foo/..",
    "https://app.example.com/a%20b",
    "https://app.example.com/a b",
    "https://APP.Example.COM/CB",
    "https://app.example.com./cb",
    "https://xn--bcher-kva.example/cb",
    "https://bücher.example/cb",
    "https://app.example.com/cb\t",
    " https://app.example.com/cb",
    "https://app.example.com/cb%0a",
    "javascript:alert(1)",
    "JavaScript:alert(1)//",
    "data:text/html,<script>alert(1)</script>",
    "file:///tmp/callback",
    "vbscript:msgbox(1)",
    "myapp://callback",
    "myapp:///callback",
    "myapp://",
    "MyApp://Callback",
    "com.example.app:/callback",
    "vscode://vscode.github-authentication/did-authenticate",
    "urn:ietf:wg:oauth:2.0:oob",
    "cursor://anysphere.cursor-retrieval/oauth/callback",
    "",
    "not a url",
    "/relative/path",
    "http://",
    "https:///cb",
    "http://localhost:99999/cb",
    "http://localhost:abc/cb",
    "http://[::1/cb",
    "http://256.256.256.256/cb",
    "http://1.2.3.4.5/cb",
    "http://192.168.0.1/cb",
    "http://10.0.0.1:8080/cb",
    "https://app.example.com:8443/cb",
    "https://app.example.com/cb?",
    "https://app.example.com/cb?flag",
    "https://app.example.com/cb?iss=x&iss=y",
    "https://app.example.com/%7Euser",
    "https://app.example.com/~user",
]

PATTERNS = [
    "http://localhost:*",
    "http://127.0.0.1:*",
    "http://localhost:*/callback",
    "http://localhost",
    "http://localhost/callback",
    "http://localhost:3000/callback",
    "http://localhost:8080/callback",
    "http://localhost:3000/*",
    "http://[::1]/callback",
    "http://[::1]:*",
    "http://127.0.0.1/callback",
    "http://example.com/callback",
    "https://*.example.com/*",
    "https://*.example.com/callback",
    "https://app.example.com/*",
    "https://app.example.com/cb",
    "https://app.example.com/cb/*",
    "https://app.example.com/auth/*",
    "https://app.example.com/cb?a=1&b=2",
    "https://app.example.com/cb?tenant=*",
    "https://app.example.com/",
    "https://app.example.com:*/cb",
    "myapp://callback",
    "myapp://*",
    "com.example.app:/callback",
    "*",
]

PATTERN_LISTS = [
    None,
    [],
    ["http://localhost:*", "http://127.0.0.1:*"],
    ["https://*.example.com/*"],
    ["https://app.example.com/cb?tenant=*", "myapp://callback"],
]

HOSTS = [
    "localhost",
    "LOCALHOST",
    "localhost.",
    "app.localhost",
    "api.app.localhost",
    "localhost.evil.com",
    "notlocalhost",
    "127.0.0.1",
    "127.5.5.5",
    "127.0.0.1.",
    "128.0.0.1",
    "::1",
    "[::1]",
    "0:0:0:0:0:0:0:1",
    "::ffff:127.0.0.1",
    "example.com",
    "",
    ".",
    "0.0.0.0",
]

# Registered and requested URIs for ProxyDCRClient's rule without patterns:
# an exact match, or a loopback URI that differs only in its port.
REGISTERED = [
    "http://localhost:3000/callback",
    "http://127.0.0.1:3000/callback",
    "http://[::1]:3000/callback",
    "http://localhost/callback",
    "http://localhost:3000/callback?x=1",
    "https://app.example.com/callback",
    "myapp://callback",
]

REQUESTED = [
    "http://localhost:3000/callback",
    "http://localhost:4000/callback",
    "http://localhost/callback",
    "http://LOCALHOST:4000/callback",
    "http://127.0.0.1:4000/callback",
    "http://[::1]:4000/callback",
    "http://localhost:4000/other",
    "http://localhost:4000/callback?x=1",
    "http://localhost:4000/callback?x=2",
    "https://localhost:4000/callback",
    "http://user@localhost:4000/callback",
    "https://app.example.com/callback",
    "https://app.example.com:8443/callback",
    "myapp://callback",
    "http://localhost:4000/callback#x",
]


def any_url(raw: str):
    try:
        return str(AnyUrl(raw))
    except Exception:
        return None


class _PreservingModel(BaseModel):
    # The MCP SDK's client metadata models keep an empty path empty.
    model_config = ConfigDict(url_preserve_empty_path=True)
    url: AnyUrl


def any_url_preserving(raw: str):
    try:
        return str(_PreservingModel(url=raw).url)
    except Exception:
        return None


# URLs whose path is empty, which the MCP SDK's client models keep empty.
EMPTY_PATH_URIS = [
    "http://localhost:3000?x=1",
    "http://localhost:3000#frag",
    "HTTPS://Example.COM:443",
    "https://example.com/",
    "https://example.com?",
    "myapp://callback",
    "http:localhost:3000",
    "http:\\\\localhost:3000",
    "https://user:pw@example.com",
]


# URLs that reach the less common branches of URL normalization: IPv4
# in other bases, IPv6, percent-encoded hosts, bad ports, dot segments,
# opaque paths, and strings that are no URL at all.
EDGE_URLS = [
    "http://0x7f.1/", "http://0177.0.0.1/", "http://127.1/", "http://4294967296/",
    "http://1.2.3.4./", "http://1.2.3.4.5/", "http://09.1.1.1/", "http://0x/", "http://1.0x/",
    "http://[::1]:8080/", "http://[1:0:0:2::3:0]/", "http://[::ffff:1.2.3.4]/", "http://[1::]/",
    "http://[fe80::1%25eth0]/", "http://[::1/", "http://[zz]/",
    "http://%41bc.example/", "http://a%2Fb/", "http://a b/", "http://exa<mple/", "http://ex%ample.com/",
    "http://example.com:99999/", "http://example.com:/", "http://example.com:8x/", "http://user@/", "http://:80/",
    "myapp://host:12/p?q#f", "myapp://ho st/", "myapp:/opaque path", "myapp:path with space", "urn:x",
    "myapp://u:p@h/a/../b", "myapp://[::1]/", "myapp://h%zz/",
    "http://example.com/a/./b/../c/%2e%2E/d", "http://example.com/a/..", "http://example.com/a/.%2E/",
    "http://example.com/?q=a b'c", "myapp://h/?q=a'b", "http://example.com/#a b", "http://example.com/a%zzb",
    "HTTP://EXAMPLE.COM:80", "http://xn--nxasmq6b.example/", "http://example.com\\path", "https:example.com",
    "", "   ", "not a url", "http://", "http://ex ample", "http://h:99999", "http://h:x/y", "://x", "1http://x",
    "http:///", "http:", "mailto:", "x", "http://?q", "http://#f", "http://\\", "a+b-c.d:x",
    "myapp:/..//evil.example/cb", "myapp:/a/..//evil.example",
    "file://host/x", "http://[::1]x/", "http://example.com/a/.", "http://example.com/a/%2e",
]


def url_error(raw: str):
    try:
        AnyUrl(raw)
    except ValidationError as e:
        return e.errors()[0]["msg"]
    return None


def url_vectors() -> list:
    return [
        {
            "input": uri,
            "url": any_url(uri),
            "url_preserving_empty_path": any_url_preserving(uri),
            "error": url_error(uri),
        }
        for uri in dict.fromkeys(URIS + PATTERNS + REGISTERED + REQUESTED + EMPTY_PATH_URIS + EDGE_URLS)
    ]


URLPARSE_INPUTS = [
    "http://h/p;a?q#f", "http://h/a;b/c;d", "myapp://h/p;x", "http://[::1]:80/p", "http://[fe80::1%eth0]/",
    "http://u:p@H/", "http://U@H/", "path;x", "//h/p", "http:///p", "mailto:a@b", "HTTP://H", "file:///x",
    "x://h", "myapp:", "myapp:/x", "myapp://", "http://[::1", "http://h]/", "1abc:x", "a.b+c-d:x",
    " \thttp://h/\n", "http://h//x", "myapp:////x", "http://h/p#f;x", "http://h?q;x", "a_b:x",
]


def urlparse_vectors() -> list:
    cases = []
    for raw in URLPARSE_INPUTS:
        try:
            u = urlparse(raw)
            case = {
                "input": raw,
                "scheme": u.scheme, "netloc": u.netloc, "path": u.path, "params": u.params,
                "query": u.query, "fragment": u.fragment, "hostname": u.hostname,
                "username": u.username, "password": u.password,
                "unparse": urlunparse(u), "with_query": urlunparse(u._replace(query="a=1")),
            }
        except ValueError:
            case = {"input": raw, "error": True}
        cases.append(case)
    return cases


FNMATCH_CASES = [
    ("/a/b", "/a/?"), ("/ab", "/a?"), ("/a1", "/a[0-9]"), ("/ax", "/a[0-9]"), ("/ax", "/a[!0-9]"),
    ("/a1", "/a[!0-9]"), ("/a]", "/a[]]"), ("/a!", "/a[!]]"), ("/a]", "/a[!]]"), ("/a[", "/a["),
    ("/a[x", "/a[x"), ("/a-", "/a[a-]"), ("/a^", "/a[^]"), ("/a\\", "/a[\\]"), ("/a.b", "/a.*"),
    ("/a(b", "/a(*"), ("/a]", "/a[]"), ("/a", "/a[]"), ("/a!", "/a[!]"), ("/ab", "/a[!]"),
    ("/x/y/z", "/x/*"), ("/\n", "/?"),
    ("/b", "/[a-c]"), ("/-", "/[a-c-e]"), ("/d", "/[a-c-e]"), ("/b", "/[c-a]"), ("/b", "/[!c-a]"),
    ("/b", "/[!c-ab]"), ("/c", "/[!c-ab]"), ("/-", "/[c-?!--]"), ("/c", "/[c-?!--]"), ("/\u00e9", "/?"),
    ("/\u00e9", "/[\u00e9]"), ("/x/a/y/b/z", "/x/*/y/*/z"), ("/x/a/y/b", "/x/*/y/*/z"), ("/a", "/a*a"),
    ("/abab", "/*ab*ab"), ("/aXbXc", "/a*b*c"), ("/acb", "/a*b*c"), ("/abc", "/*x*"),
]


def fnmatch_vectors() -> list:
    from fnmatch import fnmatchcase

    return [{"name": n, "pattern": p, "match": fnmatchcase(n, p)} for n, p in FNMATCH_CASES]


def matches_registered(requested: str, registered: str) -> bool:
    client = ProxyDCRClient(
        client_id="c",
        redirect_uris=[AnyUrl(registered)],
        allowed_redirect_uri_patterns=None,
    )
    try:
        client.validate_redirect_uri(AnyUrl(requested))
        return True
    except Exception:
        return False


def redirect_vectors() -> dict:
    matches = [
        {"uri": uri, "pattern": pattern, "match": matches_allowed_pattern(uri, pattern)}
        for uri in URIS
        for pattern in PATTERNS
    ]
    validate = [
        {"uri": uri, "patterns": patterns, "valid": validate_redirect_uri(uri, patterns)}
        for uri in URIS
        for patterns in PATTERN_LISTS
    ]
    application_type = [
        {
            "uri": uri,
            "application_type": app_type,
            "allowed": is_redirect_uri_allowed_for_application_type(uri, app_type),
        }
        for uri in URIS
        for app_type in ["web", "native", None]
    ]
    loopback = [{"host": host, "loopback": is_loopback_host(host)} for host in HOSTS]
    registered = [
        {"requested": req, "registered": reg, "match": matches_registered(req, reg)}
        for req in REQUESTED
        for reg in REGISTERED
        if any_url(req) is not None
    ]
    client_redirects = [
        {"url": url, "params": list(params.items()), "iss": iss, "result": build_client_redirect(url, params, iss=iss)}
        for url, params, iss in [
            ("https://client.example.com/callback", {"code": "abc123"}, "https://as.example/"),
            ("https://client.example.com/callback?foo=bar", {"code": "abc123", "state": "s"}, "https://as.example/"),
            ("https://c.example/cb?state=a&keep=1&state=z", {"state": "b"}, "i"),
            ("https://c.example/cb?iss=tenant", {"code": "c"}, "https://as.example"),
            ("https://c.example/cb?iss=a&iss=b", {"code": "c"}, "https://as.example"),
            ("https://c.example/cb?flag", {"code": "c"}, "https://as.example"),
            ("https://c.example/cb?x=%FF%FE", {"code": "c"}, "https://as.example"),
            ("https://c.example/cb?%69ss=a", {"code": "c"}, "https://as.example"),
            ("https://c.example/cb?a=1&&b=2", {"code": "c"}, "https://as.example"),
            ("myapp://", {"code": "abc"}, "https://as.example/"),
            ("myapp:///callback", {"code": "abc"}, "https://as.example/"),
            ("myapp://callback", {"code": "abc"}, "https://as.example/"),
            ("com.example.app:/callback", {"code": "abc"}, "https://as.example/"),
            ("http://localhost:3000/cb#frag", {"error": "access_denied", "error_description": "a b&c=d"}, "http://localhost:8000/"),
            ("http://localhost:3000/cb", {"code": "a+b /?é"}, "http://localhost:8000/"),
        ]
    ]
    constructed = [
        {"base": base, "params": [[k, v] for k, v in params.items() if v is not None], "result": construct_redirect_uri(base, **params)}
        for base, params in [
            ("http://localhost:3000/callback", {"code": "abc", "state": "xyz"}),
            ("http://localhost:3000/callback?x=1&x=2&y", {"code": "abc", "state": None}),
            ("http://localhost:3000/callback?a=%20b", {"code": "a b+c", "state": "é"}),
            ("myapp://callback", {"code": "abc"}),
            ("http://localhost:3000/callback#f", {"error": "invalid_scope", "error_description": "Client was not registered with scope x"}),
        ]
    ]
    return {
        "generated_with": GENERATED_WITH,
        "matches_allowed_pattern": matches,
        "validate_redirect_uri": validate,
        "application_type": application_type,
        "is_loopback_host": loopback,
        "registered_loopback": registered,
        "build_client_redirect": client_redirects,
        "construct_redirect_uri": constructed,
    }


# ---------------------------------------------------------------------------
# Client ID metadata documents
# ---------------------------------------------------------------------------

CIMD_URL = "https://client.example.com/oauth/metadata.json"


def cimd_doc(**changes) -> dict:
    doc = {
        "client_id": CIMD_URL,
        "client_name": "Example",
        "redirect_uris": ["http://localhost:*/callback"],
    }
    for key, value in changes.items():
        if value is ...:
            doc.pop(key, None)
        else:
            doc[key] = value
    return doc


CIMD_DOCS = {
    "minimal": cimd_doc(),
    "no client_id": cimd_doc(client_id=...),
    "client_id not a URL": cimd_doc(client_id="not a url"),
    "no redirect_uris": cimd_doc(redirect_uris=...),
    "empty redirect_uris": cimd_doc(redirect_uris=[]),
    "blank redirect_uri": cimd_doc(redirect_uris=[" "]),
    "empty redirect_uri": cimd_doc(redirect_uris=[""]),
    "redirect_uri without scheme": cimd_doc(redirect_uris=["localhost:3000/cb"]),
    "relative redirect_uri": cimd_doc(redirect_uris=["/cb"]),
    "http redirect_uri without host": cimd_doc(redirect_uris=["http:///cb"]),
    "private-use scheme": cimd_doc(redirect_uris=["com.example.app:/cb"]),
    "redirect_uris not a list": cimd_doc(redirect_uris="http://localhost/cb"),
    "redirect_uri not a string": cimd_doc(redirect_uris=[1]),
    "auth none": cimd_doc(token_endpoint_auth_method="none"),
    "auth private_key_jwt": cimd_doc(token_endpoint_auth_method="private_key_jwt", jwks_uri="https://client.example.com/jwks.json"),
    "auth client_secret_post": cimd_doc(token_endpoint_auth_method="client_secret_post"),
    "auth client_secret_basic": cimd_doc(token_endpoint_auth_method="client_secret_basic"),
    "auth client_secret_jwt": cimd_doc(token_endpoint_auth_method="client_secret_jwt"),
    "auth unknown": cimd_doc(token_endpoint_auth_method="tls_client_auth"),
    "auth null": cimd_doc(token_endpoint_auth_method=None),
    "grant_types": cimd_doc(grant_types=["authorization_code", "refresh_token"]),
    "scope": cimd_doc(scope="read write"),
    "client_uri": cimd_doc(client_uri="https://client.example.com"),
    "client_uri invalid": cimd_doc(client_uri="not a url"),
    "logo_uri ftp": cimd_doc(logo_uri="ftp://client.example.com/logo.png"),
    "jwks inline": cimd_doc(jwks={"keys": []}),
    "jwks not an object": cimd_doc(jwks=[1]),
    "contacts": cimd_doc(contacts=["a@example.com"]),
    "unknown member": cimd_doc(extra_member=True),
    "client_name not a string": cimd_doc(client_name=5),
    "client_id with trailing slash": cimd_doc(client_id=CIMD_URL + "/"),
    "client_id upper-case host": cimd_doc(client_id="https://CLIENT.example.com/oauth/metadata.json"),
    "client_id other": cimd_doc(client_id="https://other.example.com/oauth/metadata.json"),
    "client_id http": cimd_doc(client_id="http://client.example.com/oauth/metadata.json"),
    "not an object": [1, 2],
}


def cimd_vectors() -> dict:
    documents = []
    for name, doc in CIMD_DOCS.items():
        try:
            parsed = CIMDDocument.model_validate(doc)
        except Exception:
            documents.append({"name": name, "document": doc, "valid": False})
            continue
        documents.append(
            {
                "name": name,
                "document": doc,
                "valid": True,
                "parsed": json.loads(parsed.model_dump_json()),
                # Python compares the client_id it read with the URL it fetched,
                # both with trailing slashes removed.
                "matches_url": str(parsed.client_id).rstrip("/") == CIMD_URL.rstrip("/"),
            }
        )
    fetcher = CIMDFetcher()
    client_ids = [
        {"client_id": cid, "cimd": fetcher.is_cimd_client_id(cid)}
        for cid in [
            CIMD_URL,
            "https://client.example.com/",
            "https://client.example.com",
            "http://client.example.com/metadata.json",
            "HTTPS://client.example.com/metadata.json",
            "https:///metadata.json",
            "https://client.example.com/a?b=c",
            "client-123",
            "",
            "00000000-0000-4000-8000-000000000000",
            "https://client.example.com:8443/m",
        ]
    ]
    now = 1_700_000_000.0
    cache = []
    for headers in [
        {},
        {"Cache-Control": "max-age=60"},
        {"Cache-Control": "public, max-age=120"},
        {"Cache-Control": "max-age=-5"},
        {"Cache-Control": "max-age=abc"},
        {"Cache-Control": "no-store"},
        {"Cache-Control": "no-cache"},
        {"Cache-Control": "no-cache, max-age=30"},
        {"Cache-Control": "MAX-AGE=45, No-Store"},
        {"Expires": "Tue, 14 Nov 2023 22:14:20 GMT"},
        {"Expires": "Tue, 14 Nov 2023 22:13:20 GMT"},
        {"Expires": "garbage"},
        {"Expires": "Tue, 14 Nov 2023 22:14:20 GMT", "Cache-Control": "max-age=10"},
        {"ETag": '"abc"', "Last-Modified": "Tue, 14 Nov 2023 22:00:00 GMT"},
    ]:
        policy = fetcher._parse_cache_policy(headers, now)
        cache.append(
            {
                "headers": headers,
                "now": now,
                "expires_at": policy.expires_at,
                "freshness_lifetime": policy.freshness_lifetime,
                "no_store": policy.no_store,
                "must_revalidate": policy.must_revalidate,
                "etag": policy.etag,
                "last_modified": policy.last_modified,
            }
        )
    return {"generated_with": GENERATED_WITH, "url": CIMD_URL, "documents": documents, "client_ids": client_ids, "cache": cache}


# ---------------------------------------------------------------------------
# Keys
# ---------------------------------------------------------------------------


def key_vectors() -> dict:
    cases = []
    for secret in ["upstream-client-secret", "s", "ünïcödé-secret"]:
        signing = derive_jwt_key(high_entropy_material=secret, salt="fastmcp-jwt-signing-key")
        storage = derive_jwt_key(high_entropy_material=signing.decode(), salt="fastmcp-storage-encryption-key")
        cases.append(
            {
                "upstream_client_secret": secret,
                "signing_key": signing.decode(),
                "storage_key": storage.decode(),
                "storage_dir": hashlib.sha256(storage).hexdigest()[:12],
            }
        )
    for passphrase in ["a-long-passphrase", "short"]:
        signing = derive_jwt_key(low_entropy_material=passphrase, salt="fastmcp-jwt-signing-key")
        storage = derive_jwt_key(high_entropy_material=signing.decode(), salt="fastmcp-storage-encryption-key")
        cases.append(
            {
                "jwt_signing_key": passphrase,
                "signing_key": signing.decode(),
                "storage_key": storage.decode(),
                "storage_dir": hashlib.sha256(storage).hexdigest()[:12],
            }
        )
    raw = base64.urlsafe_b64encode(bytes(range(32)))
    storage = derive_jwt_key(high_entropy_material=raw.decode(), salt="fastmcp-storage-encryption-key")
    cases.append(
        {
            "jwt_signing_key_bytes": raw.decode(),
            "signing_key": raw.decode(),
            "storage_key": storage.decode(),
            "storage_dir": hashlib.sha256(storage).hexdigest()[:12],
        }
    )
    return {"generated_with": GENERATED_WITH, "cases": cases}


# ---------------------------------------------------------------------------
# HTTP
# ---------------------------------------------------------------------------

KEPT_HEADERS = (
    "content-type",
    "cache-control",
    "pragma",
    "location",
    "link",
    "access-control-allow-origin",
    "access-control-allow-methods",
    "access-control-allow-headers",
    "access-control-allow-credentials",
    "access-control-max-age",
    "allow",
    "www-authenticate",
)

VERIFIER = "a" * 43
CHALLENGE = base64.urlsafe_b64encode(hashlib.sha256(VERIFIER.encode()).digest()).decode().rstrip("=")
VERIFIER2 = "b" * 64
CHALLENGE2 = base64.urlsafe_b64encode(hashlib.sha256(VERIFIER2.encode()).digest()).decode().rstrip("=")
REDIRECT = "http://localhost:3000/callback"
FORM = {"content-type": "application/x-www-form-urlencoded"}
JSON = {"content-type": "application/json"}


def basic(user: str, password: str) -> dict:
    # The credentials hold placeholders, so the header is a template that
    # fill() base64-encodes once the placeholders are filled. The Go replay
    # does the same.
    return {"authorization": f"Basic-template {user}:{password}"}


def register(name, body, save=None, raw=None):
    return {
        "name": name,
        "method": "POST",
        "target": "/register",
        "headers": JSON,
        "body": raw if raw is not None else json.dumps(body),
        "save": save or {},
    }


def authorize(name, params, method="GET", headers=None, save=None):
    query = urlencode(params, doseq=True, safe="{}")
    if method == "GET":
        return {"name": name, "method": "GET", "target": "/authorize?" + query, "headers": headers or {}, "body": "", "save": save or {}}
    return {"name": name, "method": "POST", "target": "/authorize", "headers": {**FORM, **(headers or {})}, "body": query, "save": save or {}}


def token(name, params, headers=None, save=None, target="/token"):
    return {"name": name, "method": "POST", "target": target, "headers": {**FORM, **(headers or {})}, "body": urlencode(params, doseq=True, safe="{}"), "save": save or {}}


def get(name, target, headers=None):
    return {"name": name, "method": "GET", "target": target, "headers": headers or {}, "body": "", "save": {}}


def raw_request(name, method, target, headers=None, body=""):
    return {"name": name, "method": method, "target": target, "headers": headers or {}, "body": body, "save": {}}


def code_params(client="{{public_id}}", **extra):
    params = {
        "response_type": "code",
        "client_id": client,
        "redirect_uri": REDIRECT,
        "code_challenge": CHALLENGE,
        "code_challenge_method": "S256",
        "state": "st-1",
    }
    for key, value in extra.items():
        if value is ...:
            params.pop(key, None)
        else:
            params[key] = value
    return {k: v for k, v in params.items() if v is not ...}


def exchange(client="{{public_id}}", code="{{code}}", **extra):
    params = {
        "grant_type": "authorization_code",
        "client_id": client,
        "code": code,
        "redirect_uri": REDIRECT,
        "code_verifier": VERIFIER,
    }
    for key, value in extra.items():
        if value is ...:
            params.pop(key, None)
        else:
            params[key] = value
    return {k: v for k, v in params.items() if v is not ...}


PUBLIC_CLIENT = {"redirect_uris": [REDIRECT], "token_endpoint_auth_method": "none", "scope": "read write", "client_name": "Public <client>"}

DCR_STEPS = [
    get("metadata", "/.well-known/oauth-authorization-server"),
    raw_request("metadata preflight", "OPTIONS", "/.well-known/oauth-authorization-server", {"origin": "https://inspector.example", "access-control-request-method": "GET"}),
    raw_request("metadata with origin", "GET", "/.well-known/oauth-authorization-server", {"origin": "https://inspector.example"}),
    raw_request("metadata post", "POST", "/.well-known/oauth-authorization-server", JSON, "{}"),
    get("protected resource metadata", "/.well-known/oauth-protected-resource/mcp"),
    get("openid configuration", "/.well-known/openid-configuration"),
    raw_request("metadata head", "HEAD", "/.well-known/oauth-authorization-server"),
    register("register invalid json", None, raw="{"),
    register("register not an object", None, raw="[]"),
    register("register without redirect_uris", {"client_name": "x"}),
    register("register empty redirect_uris", {"redirect_uris": []}),
    register("register null redirect_uris", {"redirect_uris": None, "token_endpoint_auth_method": "none"}, save={"noredirect_id": "json:client_id", "issued_at": "json:client_id_issued_at"}),
    register("register redirect_uri not a url", {"redirect_uris": ["not a url"]}),
    register("register unknown auth method", {"redirect_uris": [REDIRECT], "token_endpoint_auth_method": "tls_client_auth"}),
    register("register private_key_jwt", {"redirect_uris": [REDIRECT], "token_endpoint_auth_method": "private_key_jwt"}),
    register("register invalid scope", {"redirect_uris": [REDIRECT], "scope": "read admin"}),
    register("register without authorization_code", {"redirect_uris": [REDIRECT], "grant_types": ["refresh_token"]}),
    register("register jwt-bearer", {"redirect_uris": [REDIRECT], "grant_types": ["authorization_code", "urn:ietf:params:oauth:grant-type:jwt-bearer"]}),
    register("register without code response type", {"redirect_uris": [REDIRECT], "response_types": ["token"]}),
    register("register application_type other", {"redirect_uris": [REDIRECT], "application_type": "desktop"}),
    register("register unknown member", {"redirect_uris": [REDIRECT], "software_statement": "x", "made_up": 1}, save={"unknown_id": "json:client_id", "unknown_secret": "json:client_secret", "issued_at": "json:client_id_issued_at"}),
    register("register javascript redirect", {"redirect_uris": ["javascript:alert(1)"], "token_endpoint_auth_method": "none"}, save={"js_id": "json:client_id", "issued_at": "json:client_id_issued_at"}),
    register("register null scope", {"redirect_uris": [REDIRECT], "scope": None, "token_endpoint_auth_method": "none"}, save={"nullscope_id": "json:client_id", "issued_at": "json:client_id_issued_at"}),
    register("register client_credentials too", {"redirect_uris": [REDIRECT], "grant_types": ["authorization_code", "client_credentials"], "token_endpoint_auth_method": "none"}, save={"cc_id": "json:client_id", "issued_at": "json:client_id_issued_at"}),
    register("register redirect_uris with null", {"redirect_uris": [REDIRECT, None]}),
    register("register path-less redirect", {"redirect_uris": ["http://localhost:3000", "HTTP://LocalHost:80/a/../b"], "token_endpoint_auth_method": "none", "scope": "read"}, save={"pathless_id": "json:client_id", "issued_at": "json:client_id_issued_at"}),
    register("register non-string scope", {"redirect_uris": [REDIRECT], "scope": 5, "client_name": ["x"], "contacts": "a", "grant_types": "authorization_code", "response_types": None, "client_uri": "ftp://x"}),
    register("register bad client_uri", {"redirect_uris": [REDIRECT], "client_uri": "not a url", "logo_uri": 7, "jwks": {"keys": []}}),
    register("register empty body", None, raw=""),
    register(
        "register public client",
        PUBLIC_CLIENT,
        save={"public_id": "json:client_id", "issued_at": "json:client_id_issued_at"},
    ),
    register(
        "register confidential client",
        {"redirect_uris": [REDIRECT, "http://localhost:4000/cb"], "client_uri": "https://client.example.com", "logo_uri": "", "contacts": ["a@example.com"]},
        save={"post_id": "json:client_id", "post_secret": "json:client_secret", "issued_at": "json:client_id_issued_at"},
    ),
    register(
        "register basic client",
        {"redirect_uris": [REDIRECT], "token_endpoint_auth_method": "client_secret_basic", "scope": "read"},
        save={"basic_id": "json:client_id", "basic_secret": "json:client_secret", "issued_at": "json:client_id_issued_at"},
    ),
    raw_request("register preflight", "OPTIONS", "/register", {"origin": "https://inspector.example", "access-control-request-method": "POST", "access-control-request-headers": "content-type"}),
    raw_request("register get", "GET", "/register"),
    # Authorization endpoint
    authorize("authorize without client_id", code_params(client_id=...)),
    authorize("authorize unknown client", code_params(client="nobody")),
    authorize("authorize unknown client html", code_params(client="nobody"), headers={"accept": "text/html"}),
    authorize("authorize without response_type", code_params(response_type=...)),
    authorize("authorize response_type token", code_params(response_type="token")),
    authorize("authorize without code_challenge", code_params(code_challenge=...)),
    authorize("authorize plain challenge", code_params(code_challenge_method="plain")),
    authorize("authorize unregistered redirect", code_params(redirect_uri="http://localhost:3001/callback")),
    authorize("authorize redirect_uri not a url", code_params(redirect_uri="not a url")),
    authorize("authorize without redirect_uri, two registered", code_params(client="{{post_id}}", redirect_uri=...)),
    authorize("authorize invalid scope", code_params(scope="read admin")),
    authorize("authorize without state", code_params(state=..., scope="read"), save={"code_nostate": "location:code"}),
    authorize("authorize", code_params(scope="read write", resource="http://localhost:8000/mcp"), save={"code": "location:code"}),
    authorize("authorize post", code_params(scope="read"), method="POST", save={"code_post": "location:code"}),
    authorize("authorize repeated client_id", {**code_params(), "client_id": ["nobody", "{{public_id}}"]}, save={"code_repeat": "location:code"}),
    authorize("authorize double space scope", code_params(scope="read  write")),
    authorize("authorize path-less redirect", code_params(client="{{pathless_id}}", redirect_uri="http://localhost:3000")),
    authorize("authorize path-less redirect with slash", code_params(client="{{pathless_id}}", redirect_uri="http://localhost:3000/")),
    authorize("authorize path-less redirect omitted", code_params(client="{{pathless_id}}", redirect_uri=..., scope="read")),
    authorize("authorize redirect_uri empty", code_params(redirect_uri="")),
    authorize("authorize redirect_uri other spelling", code_params(redirect_uri="HTTP://LOCALHOST:3000/callback"), save={"code_spelling": "location:code"}),
    authorize("authorize client without redirect_uris", code_params(client="{{noredirect_id}}")),
    authorize("authorize javascript client", code_params(client="{{js_id}}", redirect_uri=...), save={"code_js": "location:code"}),
    authorize("authorize null scope client", code_params(client="{{nullscope_id}}", scope="read"), save={"code_nullscope_read": "location:code"}),
    authorize("authorize null scope client without scope", code_params(client="{{nullscope_id}}"), save={"code_nullscope": "location:code"}),
    raw_request("authorize head", "HEAD", "/authorize?" + urlencode(code_params(), safe="{}")),
    authorize("authorize without redirect_uri, one registered", code_params(client="{{basic_id}}", redirect_uri=..., code_challenge=CHALLENGE2, scope="read"), save={"code_basic": "location:code"}),
    authorize("authorize empty scope", code_params(scope="")),
    raw_request("authorize put", "PUT", "/authorize"),
    # Token endpoint: client authentication
    token("token without client_id", {"grant_type": "authorization_code"}),
    token("token unknown client", exchange(client="nobody")),
    token("token json body", {}, headers=JSON),
    token("token confidential without secret", exchange(client="{{post_id}}")),
    token("token confidential wrong secret", exchange(client="{{post_id}}", client_secret="wrong")),
    token("token basic client without header", exchange(client="{{basic_id}}")),
    token("token basic client wrong scheme", exchange(client="{{basic_id}}"), headers={"authorization": "Bearer x"}),
    token("token basic client bad base64", exchange(client="{{basic_id}}"), headers={"authorization": "Basic !!!"}),
    token("token basic client without colon", exchange(client="{{basic_id}}"), headers={"authorization": "Basic " + base64.b64encode(b"nocolon").decode()}),
    token("token basic client id mismatch", exchange(client="{{basic_id}}"), headers=basic("other", "{{basic_secret}}")),
    token("token basic client wrong secret", exchange(client="{{basic_id}}"), headers=basic("{{basic_id}}", "wrong")),
    # Token endpoint: request validation
    token("token without grant_type", {"client_id": "{{public_id}}"}),
    token("token unknown grant_type", {"client_id": "{{public_id}}", "grant_type": "client_credentials"}),
    token("token without code", exchange(code=...)),
    token("token without code_verifier", exchange(code_verifier=...)),
    token("token jwt-bearer not enabled", {"client_id": "{{public_id}}", "grant_type": "urn:ietf:params:oauth:grant-type:jwt-bearer", "assertion": "x"}),
    token("token unknown code", exchange(code="nope")),
    token("token other client's code", exchange(client="{{basic_id}}"), headers=basic("{{basic_id}}", "{{basic_secret}}")),
    token("token redirect mismatch", exchange(redirect_uri="http://localhost:4000/cb")),
    token("token without redirect_uri", exchange(redirect_uri=...)),
    token("token wrong verifier", exchange(code_verifier="c" * 43)),
    token("token", exchange(resource="http://localhost:8000/mcp"), save={"access": "json:access_token", "refresh": "json:refresh_token"}),
    token("token post client", exchange(code="{{code_post}}"), save={"post_access": "json:access_token", "post_refresh": "json:refresh_token"}),
    token("token repeated client_id code", exchange(code="{{code_repeat}}"), save={"repeat_access": "json:access_token", "repeat_refresh": "json:refresh_token"}),
    token("token null scope client", exchange(client="{{nullscope_id}}", code="{{code_nullscope}}"), save={"nullscope_access": "json:access_token", "nullscope_refresh": "json:refresh_token"}),
    token("token client_credentials", {"grant_type": "client_credentials", "client_id": "{{cc_id}}"}),
    token("token with origin", exchange(code="nope"), headers={"origin": "https://inspector.example"}),
    token(
        "token basic client",
        exchange(client="{{basic_id}}", code="{{code_basic}}", code_verifier=VERIFIER2, redirect_uri=...),
        headers=basic("{{basic_id}}", "{{basic_secret}}"),
        save={"basic_access": "json:access_token", "basic_refresh": "json:refresh_token"},
    ),
    token("token other spelling", exchange(code="{{code_spelling}}", redirect_uri="http://localhost:3000/callback"), save={"spelling_access": "json:access_token", "spelling_refresh": "json:refresh_token"}),
    token("token code without state", exchange(code="{{code_nostate}}"), save={"nostate_access": "json:access_token", "nostate_refresh": "json:refresh_token"}),
    # The Go provider revokes the tokens a replayed code bought, so the
    # replay uses a code whose tokens no later step needs.
    token("token replay", exchange(code="{{code_nostate}}")),
    token("refresh after code replay", {"grant_type": "refresh_token", "client_id": "{{public_id}}", "refresh_token": "{{nostate_refresh}}"}, save={"nostate_access2": "json:access_token", "nostate_refresh2": "json:refresh_token"}),
    raw_request("token preflight", "OPTIONS", "/token", {"origin": "https://inspector.example", "access-control-request-method": "POST"}),
    raw_request("token preflight wrong method", "OPTIONS", "/token", {"origin": "https://inspector.example", "access-control-request-method": "DELETE"}),
    raw_request("token preflight extra header", "OPTIONS", "/token", {"origin": "https://inspector.example", "access-control-request-method": "POST", "access-control-request-headers": "x-custom, content-type"}),
    raw_request("token preflight without origin", "OPTIONS", "/token", {"access-control-request-method": "POST"}),
    raw_request("token get", "GET", "/token"),
    raw_request("token multipart", "POST", "/token", {"content-type": "multipart/form-data; boundary=b"}, '--b\r\nContent-Disposition: form-data; name="client_id"\r\n\r\n{{public_id}}\r\n--b--\r\n'),
    raw_request("token multipart broken", "POST", "/token", {"content-type": "multipart/form-data; boundary=b"}, "not multipart"),
    raw_request("token multipart without boundary", "POST", "/token", {"content-type": "multipart/form-data"}, "x"),
    raw_request("revoke multipart broken", "POST", "/revoke", {"content-type": "multipart/form-data; boundary=b"}, "not multipart"),
    # Refresh
    token("refresh without refresh_token", {"grant_type": "refresh_token", "client_id": "{{public_id}}"}),
    token("refresh unknown token", {"grant_type": "refresh_token", "client_id": "{{public_id}}", "refresh_token": "nope"}),
    token("refresh other client's token", {"grant_type": "refresh_token", "client_id": "{{basic_id}}", "refresh_token": "{{refresh}}"}, headers=basic("{{basic_id}}", "{{basic_secret}}")),
    token("refresh wider scope", {"grant_type": "refresh_token", "client_id": "{{public_id}}", "refresh_token": "{{refresh}}", "scope": "read admin"}),
    token(
        "refresh narrower scope",
        {"grant_type": "refresh_token", "client_id": "{{public_id}}", "refresh_token": "{{refresh}}", "scope": "read"},
        save={"access2": "json:access_token", "refresh2": "json:refresh_token"},
    ),
    # Revocation
    token("revoke without token", {"client_id": "{{public_id}}"}, target="/revoke"),
    token("revoke without client_id", {"token": "{{access2}}"}, target="/revoke"),
    token("revoke bad hint", {"client_id": "{{public_id}}", "client_secret": "", "token": "{{access2}}", "token_type_hint": "id_token"}, target="/revoke"),
    token("revoke by another client", {"client_id": "{{basic_id}}", "client_secret": "", "token": "{{access2}}"}, headers=basic("{{basic_id}}", "{{basic_secret}}"), target="/revoke"),
    token("refresh after foreign revoke", {"grant_type": "refresh_token", "client_id": "{{public_id}}", "refresh_token": "{{refresh2}}", "scope": "read"}, save={"access3": "json:access_token", "refresh3": "json:refresh_token"}),
    token("revoke public with empty secret by another client", {"client_id": "{{basic_id}}", "client_secret": "", "token": "{{access3}}"}, headers=basic("{{basic_id}}", "{{basic_secret}}"), target="/revoke"),
    token("refresh after foreign revoke with empty secret", {"grant_type": "refresh_token", "client_id": "{{public_id}}", "refresh_token": "{{refresh3}}"}, save={"access4": "json:access_token", "refresh4": "json:refresh_token"}),
    token("revoke public with empty secret", {"client_id": "{{public_id}}", "client_secret": "", "token": "{{access4}}"}, target="/revoke"),
    token("refresh after own revoke", {"grant_type": "refresh_token", "client_id": "{{public_id}}", "refresh_token": "{{refresh4}}"}),
    token("revoke unknown token with empty secret", {"client_id": "{{public_id}}", "client_secret": "", "token": "nope"}, target="/revoke"),
    token("revoke refresh token by hint", {"client_id": "{{post_id}}", "client_secret": "{{post_secret}}", "token": "{{post_refresh}}", "token_type_hint": "refresh_token"}, target="/revoke"),
    token("refresh post client after revoke", {"grant_type": "refresh_token", "client_id": "{{post_id}}", "client_secret": "{{post_secret}}", "refresh_token": "{{post_refresh}}"}),
    token("revoke refresh token", {"client_id": "{{basic_id}}", "client_secret": "", "token": "{{basic_refresh}}", "token_type_hint": "refresh_token"}, headers=basic("{{basic_id}}", "{{basic_secret}}"), target="/revoke"),
    token("refresh after refresh revoke", {"grant_type": "refresh_token", "client_id": "{{basic_id}}", "refresh_token": "{{basic_refresh}}"}, headers=basic("{{basic_id}}", "{{basic_secret}}")),
    token("revoke confidential wrong secret", {"client_id": "{{post_id}}", "client_secret": "wrong", "token": "x"}, target="/revoke"),
    raw_request("revoke preflight", "OPTIONS", "/revoke", {"origin": "https://inspector.example", "access-control-request-method": "POST"}),
    # Steps where the Go provider departs from Python on purpose; the Go
    # replay states its own answers.
    token("refresh before reuse", {"grant_type": "refresh_token", "client_id": "{{public_id}}", "refresh_token": "{{spelling_refresh}}"}, save={"spelling_access2": "json:access_token", "spelling_refresh2": "json:refresh_token"}),
    token("refresh rotated token", {"grant_type": "refresh_token", "client_id": "{{public_id}}", "refresh_token": "{{spelling_refresh}}"}),
    token("refresh after reuse", {"grant_type": "refresh_token", "client_id": "{{public_id}}", "refresh_token": "{{spelling_refresh2}}"}, save={"spelling_access3": "json:access_token", "spelling_refresh3": "json:refresh_token"}),
    token("revoke public client without client_secret", {"client_id": "{{public_id}}", "token": "nope"}, target="/revoke"),
    register("register web client with a loopback redirect", {"redirect_uris": [REDIRECT], "token_endpoint_auth_method": "none", "application_type": "web"}, save={"web_id": "json:client_id", "issued_at": "json:client_id_issued_at"}),
    register("register http redirect on another host", {"redirect_uris": ["http://app.example.com/cb"], "token_endpoint_auth_method": "none"}, save={"http_id": "json:client_id", "issued_at": "json:client_id_issued_at"}),
]

NO_DCR_STEPS = [
    get("metadata", "/.well-known/oauth-authorization-server/auth"),
    get("root metadata", "/.well-known/oauth-authorization-server"),
    get("path-aware openid configuration", "/.well-known/openid-configuration/auth"),
    get("protected resource metadata", "/.well-known/oauth-protected-resource/api/mcp"),
    register("register is not served", {"redirect_uris": [REDIRECT]}),
    token("revoke is not served", {"client_id": "x", "token": "y"}, target="/revoke"),
]

ENHANCED_STEPS = [
    register("register public client", PUBLIC_CLIENT, save={"public_id": "json:client_id", "issued_at": "json:client_id_issued_at"}),
    register("register client with iss", {**PUBLIC_CLIENT, "redirect_uris": ["http://localhost:3000/callback?iss=x&iss=y&keep=1"]}, save={"iss_id": "json:client_id", "issued_at": "json:client_id_issued_at"}),
    authorize("authorize client with iss", code_params(client="{{iss_id}}", redirect_uri=..., scope="read"), save={"code_iss": "location:code"}),
    authorize("authorize client with iss error", code_params(client="{{iss_id}}", redirect_uri=..., scope="admin")),
    authorize("authorize unknown client without accept", code_params(client="nobody")),
    authorize("authorize unknown client missing response_type", code_params(client="nobody", response_type=...)),
    authorize("authorize without client_id", code_params(client_id=...), headers={"accept": "text/html"}),
    authorize("authorize unknown client json", code_params(client="nobody"), headers={"accept": "application/json"}),
    authorize("authorize unknown client html", code_params(client="nobody<b>"), headers={"accept": "text/html,application/xhtml+xml"}),
    authorize("authorize unknown client post", code_params(client="nobody"), method="POST"),
    authorize("authorize invalid scope", code_params(scope="admin")),
    authorize("authorize", code_params(scope="read"), save={"code": "location:code"}),
    authorize("authorize without response_type", code_params(response_type=...)),
    authorize("authorize with iss in redirect", code_params(scope="read", redirect_uri="http://localhost:3000/callback?iss=x")),
]


def provider_dcr():
    return InMemoryOAuthProvider(
        base_url="http://localhost:8000",
        client_registration_options=ClientRegistrationOptions(enabled=True, valid_scopes=["read", "write"], default_scopes=["read"]),
        revocation_options=RevocationOptions(enabled=True),
        required_scopes=["read"],
    )


def provider_no_dcr():
    return InMemoryOAuthProvider(
        base_url="http://localhost:8000/api",
        issuer_url="http://localhost:8000/auth",
        service_documentation_url="https://docs.example.com/",
        required_scopes=["read"],
    )


def app_for(provider, mcp_path: str, enhanced: bool):
    routes = provider.get_well_known_routes(mcp_path) if not enhanced else []
    routes = [*provider.get_routes(mcp_path), *routes]
    if enhanced:
        handler = AuthorizationHandler(provider=provider, base_url=provider.base_url, issuer_url=provider.issuer_url)
        routes = [Route("/authorize", endpoint=handler.handle, methods=["GET", "POST"]), *routes]
    return Starlette(routes=routes)


SCENARIOS = [
    {
        "name": "registration and revocation",
        "provider": {
            "base_url": "http://localhost:8000",
            "registration": {"valid_scopes": ["read", "write"], "default_scopes": ["read"]},
            "revocation": True,
            "required_scopes": ["read"],
            "mcp_path": "/mcp",
        },
        "build": provider_dcr,
        "steps": DCR_STEPS,
        "enhanced": False,
    },
    {
        "name": "issuer with a path and no registration",
        "provider": {
            "base_url": "http://localhost:8000/api",
            "issuer_url": "http://localhost:8000/auth",
            "service_documentation_url": "https://docs.example.com/",
            "required_scopes": ["read"],
            "mcp_path": "/mcp",
        },
        "build": provider_no_dcr,
        "steps": NO_DCR_STEPS,
        "enhanced": False,
    },
    {
        "name": "unregistered-client page",
        "provider": {
            "base_url": "http://localhost:8000",
            "registration": {"valid_scopes": ["read", "write"], "default_scopes": ["read"]},
            "revocation": True,
            "required_scopes": ["read"],
            "mcp_path": "/mcp",
            "enhanced_authorize": True,
        },
        "build": provider_dcr,
        "steps": ENHANCED_STEPS,
        "enhanced": True,
    },
]


def fill(text: str, saved: dict) -> str:
    for name, value in saved.items():
        text = text.replace("{{" + name + "}}", value)
    match = re.fullmatch(r"Basic-template (.*)", text)
    if match:
        return "Basic " + base64.b64encode(match.group(1).encode()).decode()
    return text


def unfill(text: str, saved: dict) -> str:
    # Longest values first, so a value that contains another is replaced
    # whole.
    for name, value in sorted(saved.items(), key=lambda item: -len(item[1])):
        text = text.replace(value, "{{" + name + "}}")
    return text


async def asgi(app, method: str, target: str, headers: dict, body: str) -> dict:
    path, _, query = target.partition("?")
    data = body.encode()
    hdrs = [(b"host", b"localhost:8000")] + [(k.encode(), v.encode()) for k, v in headers.items()]
    if data:
        hdrs.append((b"content-length", str(len(data)).encode()))
    scope = {
        "type": "http",
        "asgi": {"version": "3.0"},
        "http_version": "1.1",
        "method": method,
        "scheme": "http",
        "path": path,
        "raw_path": path.encode(),
        "query_string": query.encode(),
        "root_path": "",
        "headers": hdrs,
        "client": ("127.0.0.1", 50000),
        "server": ("localhost", 8000),
        "state": {},
        "app": app,
    }
    sent = False
    messages = []

    async def receive():
        nonlocal sent
        if not sent:
            sent = True
            return {"type": "http.request", "body": data, "more_body": False}
        await asyncio.Event().wait()

    async def send(message):
        messages.append(message)

    await app(scope, receive, send)
    start = next(m for m in messages if m["type"] == "http.response.start")
    out = b"".join(m.get("body", b"") for m in messages if m["type"] == "http.response.body")
    kept = {}
    for name, value in start["headers"]:
        name = name.decode().lower()
        if name in KEPT_HEADERS:
            kept[name] = value.decode()
    # Starlette writes these from sets, whose order changes with each
    # process's string hashing, so the vectors hold them sorted.
    for name in ("allow", "access-control-allow-methods"):
        if name in kept:
            kept[name] = ", ".join(sorted(kept[name].split(", ")))
    return {"status": start["status"], "headers": kept, "body": out.decode()}


def extract(selector: str, response: dict) -> str:
    kind, _, key = selector.partition(":")
    if kind == "json":
        return str(json.loads(response["body"])[key])
    location = response["headers"]["location"]
    return parse_qs(urlparse(location).query)[key][0]


async def http_vectors() -> dict:
    scenarios = []
    for scenario in SCENARIOS:
        app = app_for(scenario["build"](), scenario["provider"]["mcp_path"], scenario["enhanced"])
        saved: dict = {}
        steps = []
        for step in scenario["steps"]:
            target = fill(step["target"], saved)
            headers = {k: fill(v, saved) for k, v in step["headers"].items()}
            response = await asgi(app, step["method"], target, headers, fill(step["body"], saved))
            for name, selector in step["save"].items():
                try:
                    saved[name] = extract(selector, response)
                except (KeyError, ValueError) as e:
                    raise RuntimeError(f"{scenario['name']}: {step['name']}: no {selector} in {response}") from e
            response["body"] = unfill(response["body"], saved)
            response["headers"] = {k: unfill(v, saved) for k, v in response["headers"].items()}
            steps.append(
                {
                    "name": step["name"],
                    "method": step["method"],
                    "target": step["target"],
                    "headers": step["headers"],
                    "body": step["body"],
                    "save": step["save"],
                    "response": response,
                }
            )
        scenarios.append({"name": scenario["name"], "provider": scenario["provider"], "steps": steps})
    return {"generated_with": GENERATED_WITH, "scenarios": scenarios}


# ---------------------------------------------------------------------------


def write(path: Path, value: dict) -> None:
    path.write_text(json.dumps(value, indent=1, ensure_ascii=False) + "\n")


async def build_all() -> dict:
    return {
        "urls.json": {
            "generated_with": GENERATED_WITH,
            "cases": url_vectors(),
            "urlparse": urlparse_vectors(),
            "fnmatch": fnmatch_vectors(),
        },
        "redirect.json": redirect_vectors(),
        "cimd.json": cimd_vectors(),
        "keys.json": key_vectors(),
        "http.json": await http_vectors(),
    }


async def main() -> int:
    command, directory = sys.argv[1], Path(sys.argv[2])
    vectors = await build_all()
    if command == "generate":
        for name, value in vectors.items():
            write(directory / name, value)
        return 0
    failed = False
    for name, value in vectors.items():
        committed = json.loads((directory / name).read_text())
        if committed != json.loads(json.dumps(value, ensure_ascii=False)):
            print(f"{name}: Python's answers differ from the committed vectors", file=sys.stderr)
            failed = True
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(asyncio.run(main()))
