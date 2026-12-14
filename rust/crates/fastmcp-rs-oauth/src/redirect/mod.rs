//! Redirect URI checks and client redirects, ported from Python `FastMCP`'s
//! `fastmcp.server.auth.redirect_validation`, its OAuth proxy's rule for
//! registered redirect URIs, and the MCP SDK's `construct_redirect_uri`.
//!
//! Python reads a URL two ways: pydantic's `AnyUrl` normalizes it as a
//! browser reads it, and `urllib.parse` splits the text as written.  The
//! checks here use each one where Python does, so they reach the verdicts
//! Python reaches, on hostile URIs too.

mod anyurl;
mod fnmatch;
mod ipaddress;
mod pattern;
pub(crate) mod pyurl;
mod query;
mod quote;

pub use anyurl::{normalize_url, normalize_url_preserving_empty_path};
#[cfg(test)]
pub(crate) use fnmatch::matches as glob_matches;
pub use pattern::matches_allowed_pattern;
pub use query::{InvalidParams, add_query_params, build_client_redirect, construct_redirect_uri};

use ipaddress::ip_address;
use pattern::{normalize_redirect_uri, parse_safe};
use pyurl::{ParseResult, urlparse};

/// The patterns that allow only a browser callback on this machine, on any
/// port.  Python `FastMCP`'s `DEFAULT_LOCALHOST_PATTERNS`.
pub const DEFAULT_LOCALHOST_PATTERNS: [&str; 2] = ["http://localhost:*", "http://127.0.0.1:*"];

/// Python `FastMCP`'s `is_loopback_host`: whether `host` names this machine.
///
/// An IP address is loopback when Python's `ipaddress` says so: anything in
/// `127.0.0.0/8`, `::1`, and an IPv4-mapped address such as
/// `::ffff:127.0.0.1`.  A name is loopback when it is `localhost` or a name
/// below it such as `app.localhost` (RFC 6761 section 6.3), but not
/// `localhost.evil.com`.  Case does not matter, brackets around an IPv6
/// address and one trailing dot are ignored, and the empty host is not
/// loopback.
pub fn is_loopback_host(host: &str) -> bool {
    let host = host.to_lowercase();
    let host = host
        .strip_prefix('[')
        .and_then(|inner| inner.strip_suffix(']'))
        .unwrap_or(&host);
    let host = host.strip_suffix('.').unwrap_or(host);
    match ip_address(host) {
        Some(ip) => ip.is_loopback(),
        None => host == "localhost" || host.ends_with(".localhost"),
    }
}

/// Whether `uri` has userinfo, as `https://claude.ai@evil.example/cb` has,
/// which reads as one host and goes to another.  An OAuth proxy refuses
/// such a redirect URI whatever its patterns.
pub(crate) fn has_userinfo(uri: &str) -> bool {
    pyurl::split(uri).netloc.contains('@')
}

/// Python `FastMCP`'s `validate_redirect_uri`: whether a redirect URI is
/// allowed by `allowed_patterns`.
///
/// A missing URI is allowed, since the client's registered one is used
/// instead.  A URI with an unsafe scheme, or one `urlparse` cannot split,
/// never is.  With no patterns (`None`) any other URI is allowed, so dynamic
/// client registration keeps working; with an empty list none is.  Pass
/// [`DEFAULT_LOCALHOST_PATTERNS`] to allow only this machine.
pub fn validate_redirect_uri(uri: Option<&str>, allowed_patterns: Option<&[String]>) -> bool {
    let Some(uri) = uri else {
        return true;
    };
    parse_safe(uri).is_some()
        && allowed_patterns.is_none_or(|patterns| {
            patterns
                .iter()
                .any(|pattern| matches_allowed_pattern(uri, pattern))
        })
}

/// Python `FastMCP`'s `is_redirect_uri_allowed_for_application_type`: the
/// RFC 7591 and SEP-837 rules for which redirect URIs a client of an
/// `application_type` may use.
///
/// A `"web"` client must use `https` on a host that is not loopback.  Any
/// other client, `"native"` or unset (`None`), may use any scheme but an
/// unsafe one, and `http` only on a loopback host.  A URI with a backslash
/// in its authority is refused for every client: it normalizes to one host
/// but a browser can read another once the backslash is percent-encoded.
pub fn is_allowed_for_application_type(uri: &str, application_type: Option<&str>) -> bool {
    let Ok(raw) = urlparse(uri) else {
        return false;
    };
    let normalized = normalize_redirect_uri(uri);
    let Some(parsed) = parse_safe(&normalized).filter(|_| !raw.netloc.contains('\\')) else {
        return false;
    };
    let loopback = parsed
        .hostname()
        .is_some_and(|host| is_loopback_host(&host));
    match (application_type, parsed.scheme.as_str()) {
        (Some("web"), scheme) => scheme == "https" && !loopback,
        (_, "http") => loopback,
        _ => true,
    }
}

/// Python `FastMCP`'s OAuth proxy rule for a client that registered its
/// redirect URIs, `_matches_registered_redirect_uri`: whether `requested`
/// is one of `registered`.
///
/// Both sides are normalized as `AnyUrl` does, and a URI either side cannot
/// normalize matches nothing.  A requested URI matches a registered one
/// that is the same URI, or, when the registered URI's host is loopback, the
/// same URI on any port (RFC 8252 section 7.3), since a native client
/// listens on whatever port is free.  Neither side may carry userinfo for
/// that, and the scheme, host, path, params, query, and fragment must still
/// agree.
pub fn matches_registered_redirect_uri(requested: &str, registered: &[String]) -> bool {
    let Ok(requested) = normalize_url(requested) else {
        return false;
    };
    registered
        .iter()
        .filter_map(|uri| normalize_url(uri).ok())
        .any(|uri| uri == requested || matches_loopback_on_any_port(&requested, &uri))
}

/// Python `FastMCP`'s `_matches_registered_loopback_redirect_uri`, on two
/// normalized URIs.
fn matches_loopback_on_any_port(requested: &str, registered: &str) -> bool {
    urlparse(requested)
        .ok()
        .zip(urlparse(registered).ok())
        .is_some_and(|(req, reg)| same_but_port(&req, &reg))
}

fn same_but_port(req: &ParseResult, reg: &ParseResult) -> bool {
    let has_userinfo = |u: &ParseResult| {
        let (user, password) = u.userinfo();
        user.is_some_and(|s| !s.is_empty()) || password.is_some_and(|s| !s.is_empty())
    };
    // Python lowers the whole hostname here, an IPv6 zone included.
    let host = |u: &ParseResult| u.hostname().map(|host| host.to_lowercase());
    let reg_host = host(reg);
    !has_userinfo(req)
        && !has_userinfo(reg)
        && reg_host.as_deref().is_some_and(is_loopback_host)
        && host(req) == reg_host
        && req.scheme == reg.scheme
        && path_or_root(req) == path_or_root(reg)
        && req.params == reg.params
        && req.query == reg.query
        && req.fragment == reg.fragment
}

/// Python `FastMCP`'s `_redirect_uri_path`: an empty path reads as `/`.
fn path_or_root(u: &ParseResult) -> &str {
    if u.path.is_empty() { "/" } else { &u.path }
}
