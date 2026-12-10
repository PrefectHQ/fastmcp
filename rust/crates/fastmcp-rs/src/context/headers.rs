//! The request headers that [`Context::http_headers`](crate::Context::http_headers)
//! hands to a handler.

use http::HeaderMap;

/// Headers a handler should not copy onto a request to another service:
/// credentials meant for this server, hop-by-hop headers that describe this
/// connection, and headers whose values belong to this request's body.  The
/// list is the one that the Python library's `get_http_headers` strips by default.
const WITHHELD: &[&str] = &[
    "host",
    "content-length",
    "content-type",
    "connection",
    "transfer-encoding",
    "upgrade",
    "te",
    "keep-alive",
    "expect",
    "accept",
    "authorization",
    "cookie",
    "proxy-authenticate",
    "proxy-authorization",
    "proxy-connection",
    "mcp-session-id",
];

/// `headers` without the [`WITHHELD`] ones.
pub(super) fn forwardable(headers: &HeaderMap) -> HeaderMap {
    let mut kept = headers.clone();
    for name in WITHHELD {
        kept.remove(*name);
    }
    kept
}
