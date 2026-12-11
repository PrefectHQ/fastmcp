//! The request headers that [`Context::http_headers`](crate::Context::http_headers)
//! hands to a handler.

use http::HeaderMap;

use super::redact::is_credential_header;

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

/// Each header as a name and a value, in order.  A value that is not
/// UTF-8 is kept lossily.
pub(super) fn to_pairs(headers: &HeaderMap) -> Vec<(String, String)> {
    let pairs = headers.iter().map(|(name, value)| {
        let value = String::from_utf8_lossy(value.as_bytes()).into_owned();
        (name.as_str().to_owned(), value)
    });
    pairs.collect()
}

/// The headers of a snapshot.  A name or value that is not a valid header
/// is left out.
pub(super) fn from_pairs(pairs: &[(String, String)]) -> HeaderMap {
    let parsed = pairs.iter().filter_map(|(name, value)| {
        let name = http::HeaderName::try_from(name).ok()?;
        Some((name, http::HeaderValue::try_from(value).ok()?))
    });
    parsed.collect()
}

/// `headers` with each credential's value marked sensitive, which makes
/// `Debug` print `Sensitive` for it and leaves the value itself unchanged.
/// A value already marked, such as one that the application's own layer
/// marked, stays marked.
pub(super) fn marked(mut headers: HeaderMap) -> HeaderMap {
    for (name, value) in &mut headers {
        if is_credential_header(name.as_str()) {
            value.set_sensitive(true);
        }
    }
    headers
}
