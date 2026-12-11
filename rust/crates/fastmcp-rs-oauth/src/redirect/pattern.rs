//! Matching a redirect URI against an allowed pattern, Python `FastMCP`'s
//! `matches_allowed_pattern` and the helpers it calls.

use super::fnmatch::fnmatch;
use super::pyurl::{ParseResult, urlparse};
use super::quote::unquote;
use super::{is_loopback_host, normalize_url};

/// Schemes a browser runs or reads from disk instead of requesting, which a
/// redirect must never use.  Python `FastMCP`'s
/// `UNSAFE_REDIRECT_URI_SCHEMES`.
const UNSAFE_SCHEMES: [&str; 4] = ["javascript", "data", "file", "vbscript"];

/// `uri` split by `urlparse`, or `None` when it cannot be split or has an
/// unsafe scheme.  Python `FastMCP`'s `_is_unsafe_redirect_uri`, inverted to
/// hand back what it parsed.
pub(super) fn parse_safe(uri: &str) -> Option<ParseResult> {
    urlparse(uri)
        .ok()
        .filter(|parsed| !UNSAFE_SCHEMES.contains(&parsed.scheme.as_str()))
}

/// Python `FastMCP`'s `_normalize_redirect_uri`: `uri` as `AnyUrl` writes
/// it, or `uri` itself when `AnyUrl` refuses it.
pub(super) fn normalize_redirect_uri(uri: &str) -> String {
    normalize_url(uri).unwrap_or_else(|_| uri.to_owned())
}

/// Python `FastMCP`'s `_parse_host_port`: the host and port of a netloc
/// after any userinfo, reading a pattern's `*` port as a port.  A `[` with
/// no `]` makes the whole rest the host.
fn parse_host_port(netloc: &str) -> (&str, Option<&str>) {
    let netloc = netloc.rsplit_once('@').map_or(netloc, |(_, host)| host);
    if let Some(bracketed) = netloc.strip_prefix('[') {
        return match bracketed.split_once(']') {
            Some((host, rest)) => (host, rest.strip_prefix(':')),
            None => (netloc, None),
        };
    }
    match netloc.rsplit_once(':') {
        Some((host, port)) => (host, Some(port)),
        None => (netloc, None),
    }
}

/// Python `FastMCP`'s `_match_host`: hosts compared in lower case, where a
/// pattern host `*.example.com` matches every name below `example.com` but
/// not `example.com` itself.
fn match_host(uri_host: &str, pattern_host: &str) -> bool {
    if uri_host.is_empty() || pattern_host.is_empty() {
        return uri_host == pattern_host;
    }
    let uri_host = uri_host.to_lowercase();
    let pattern_host = pattern_host.to_lowercase();
    match pattern_host.strip_prefix('*') {
        Some(suffix) if suffix.starts_with('.') => {
            uri_host.ends_with(suffix) && Some(uri_host.as_str()) != suffix.get(1..)
        }
        _ => uri_host == pattern_host,
    }
}

/// Python `FastMCP`'s `_match_port`: a missing or empty port reads as the
/// scheme's default (443 for https, 80 for anything else), and a pattern
/// port `*` matches any.
fn match_port(uri_port: Option<&str>, pattern_port: Option<&str>, scheme: &str) -> bool {
    if pattern_port == Some("*") {
        return true;
    }
    let default = if scheme == "https" { "443" } else { "80" };
    let uri_port = uri_port.filter(|p| !p.is_empty()).unwrap_or(default);
    let pattern_port = pattern_port.filter(|p| !p.is_empty()).unwrap_or(default);
    uri_port == pattern_port
}

/// Python `FastMCP`'s `_has_dot_segments`: a `.` or `..` segment in `path`,
/// as written or percent-decoded.  A browser resolves them when it follows
/// a redirect, which would move a URI that matched a path pattern outside
/// it.
fn has_dot_segments(path: &str) -> bool {
    [path.to_owned(), unquote(path)]
        .iter()
        .any(|candidate| candidate.split('/').any(|s| s == "." || s == ".."))
}

/// Python `FastMCP`'s `_match_path`: an empty path reads as `/`.  A pattern
/// path of `/` matches any path when the pattern has a wildcard and only
/// `/` when it does not; any other pattern path is matched with `fnmatch`.
fn match_path(uri_path: &str, pattern_path: &str, wildcard: bool) -> bool {
    let or_root = |path: &str| {
        if path.is_empty() {
            "/".to_owned()
        } else {
            path.to_owned()
        }
    };
    let (uri_path, pattern_path) = (or_root(uri_path), or_root(pattern_path));
    if pattern_path == "/" {
        return wildcard || uri_path == "/";
    }
    fnmatch(&uri_path, &pattern_path)
}

/// Python `FastMCP`'s `matches_allowed_pattern`: whether a redirect URI
/// matches an allowed pattern.
///
/// A pattern is a URL in which `*` stands for any port
/// (`http://localhost:*`), any name below a domain
/// (`https://*.example.com`), or any run of path characters, `/` included
/// (`https://app.example.com/auth/*`).  The URI is normalized as `AnyUrl`
/// does and each part compared on its own, so userinfo cannot pass another
/// host off as an allowed one.  The URI never matches when it has an unsafe
/// scheme (`javascript`, `data`, `file`, `vbscript`), userinfo, a backslash
/// in its authority, a `.` or `..` path segment, or a fragment.  A pattern
/// with a loopback host and no port matches any port (RFC 8252 section
/// 7.3).  The query must equal the pattern's, unless the pattern has a
/// wildcard and no query.
pub fn matches_allowed_pattern(uri: &str, pattern: &str) -> bool {
    matches(uri, pattern).unwrap_or(false)
}

/// [`matches_allowed_pattern`], with `None` where Python's `urlparse`
/// raises, which Python reads as no match.
fn matches(uri: &str, pattern: &str) -> Option<bool> {
    let raw = urlparse(uri).ok()?;
    let normalized = normalize_redirect_uri(uri);
    let parsed = urlparse(&normalized).ok()?;
    let pat = urlparse(pattern).ok()?;
    let refused = UNSAFE_SCHEMES.contains(&parsed.scheme.as_str())
        || parsed.netloc.contains('@')
        || raw.netloc.contains('\\')
        || has_dot_segments(&parsed.path)
        || has_dot_segments(&raw.path)
        || parsed.scheme != pat.scheme;
    if refused {
        return Some(false);
    }
    let (uri_host, uri_port) = parse_host_port(&parsed.netloc);
    let (pattern_host, pattern_port) = parse_host_port(&pat.netloc);
    let open_loopback = is_loopback_host(pattern_host) && pattern_port.is_none();
    let wildcard = pattern.contains('*');
    let query_ok = (pat.query.is_empty() && wildcard) || parsed.query == pat.query;
    Some(
        match_host(uri_host, pattern_host)
            && (open_loopback || match_port(uri_port, pattern_port, &parsed.scheme))
            && query_ok
            && !normalized.contains('#')
            && match_path(&parsed.path, &pat.path, wildcard || open_loopback),
    )
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{match_host, match_port, parse_host_port};

    #[rstest]
    #[case::plain("h", ("h", None))]
    #[case::port("h:80", ("h", Some("80")))]
    #[case::userinfo("u:p@h:1", ("h", Some("1")))]
    #[case::ipv6("[::1]:8", ("::1", Some("8")))]
    #[case::ipv6_no_port("[::1]", ("::1", None))]
    #[case::ipv6_suffix("[::1]x", ("::1", None))]
    #[case::unclosed("[::1", ("[::1", None))]
    #[case::wildcard_port("h:*", ("h", Some("*")))]
    fn parses_host_and_port(#[case] netloc: &str, #[case] want: (&str, Option<&str>)) {
        assert_eq!(parse_host_port(netloc), want);
    }

    #[rstest]
    #[case::equal("A.example", "a.EXAMPLE", true)]
    #[case::both_empty("", "", true)]
    #[case::one_empty("", "h", false)]
    #[case::subdomain("a.example.com", "*.example.com", true)]
    #[case::base_domain("example.com", "*.example.com", false)]
    #[case::other_domain("a.example.org", "*.example.com", false)]
    #[case::star_without_dot("aexample.com", "*example.com", false)]
    fn matches_hosts(#[case] uri: &str, #[case] pattern: &str, #[case] want: bool) {
        assert_eq!(match_host(uri, pattern), want);
    }

    #[rstest]
    #[case::wildcard(Some("1"), Some("*"), "http", true)]
    #[case::http_default(None, Some("80"), "http", true)]
    #[case::https_default(Some("443"), None, "https", true)]
    #[case::empty_is_default(Some(""), None, "http", true)]
    #[case::differ(Some("1"), Some("2"), "http", false)]
    fn matches_ports(
        #[case] uri: Option<&str>,
        #[case] pattern: Option<&str>,
        #[case] scheme: &str,
        #[case] want: bool,
    ) {
        assert_eq!(match_port(uri, pattern, scheme), want);
    }
}
